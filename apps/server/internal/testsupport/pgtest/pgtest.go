// Package pgtest gives tests their own PostgreSQL databases on the server
// named by VELVET_TEST_POSTGRES_ADMIN_DSN (Core is Postgres only).
//
// Every database a test asks for is new and is dropped when the test ends,
// so reruns against a long-lived server never see earlier rows. A migrated
// database is cloned from a template built once per key (see Clone), which
// costs a CREATE DATABASE instead of a full migration replay per test.
//
// `make test` starts a throwaway PostgreSQL 18 and sets the variable;
// see scripts/test-postgres.sh.
package pgtest

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"errors"
	"fmt"
	"hash/fnv"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/postgresconn"
	"github.com/jackc/pgx/v5/pgconn"
	_ "github.com/jackc/pgx/v5/stdlib"
)

// AdminEnvironment names the administrator connection the databases are
// created through. It must reach a database other than the ones it creates,
// usually "postgres".
const AdminEnvironment = "VELVET_TEST_POSTGRES_ADMIN_DSN"

// TemplatePrefix starts the name of every template database Clone builds.
const TemplatePrefix = "velvet_tpl_"

const operationTimeout = 2 * time.Minute

var (
	adminOnce     sync.Once
	adminDatabase *sql.DB
	adminDSN      string
	adminErr      error

	templatesMu sync.Mutex
	templates   = map[string]*templateState{}
)

type templateState struct {
	once sync.Once
	name string
	err  error
}

// AdminDSN returns the administrator DSN, or fails the test with how to get
// one: Core tests need PostgreSQL and never silently skip without it.
func AdminDSN(t testing.TB) string {
	t.Helper()
	dsn, err := adminDSNFromEnvironment()
	if err != nil {
		t.Fatal(err)
	}
	return dsn
}

func adminDSNFromEnvironment() (string, error) {
	dsn := strings.TrimSpace(os.Getenv(AdminEnvironment))
	if dsn == "" {
		return "", fmt.Errorf("%s is not set: Velvet Core tests need PostgreSQL; run `make test` "+
			"(it starts a throwaway PostgreSQL 18) or export an administrator DSN", AdminEnvironment)
	}
	// Validated before anything connects, with a fixed message: pgconn's
	// parse error quotes the DSN and redacts the password only in some
	// spellings (password = secret is quoted whole).
	if _, err := pgconn.ParseConfig(dsn); err != nil {
		return "", fmt.Errorf("%s is not a valid PostgreSQL connection string", AdminEnvironment)
	}
	return dsn, nil
}

// redact is Redact for this package's administrator DSN, applied to every
// error that leaves this package.
func redact(err error) error {
	return Redact(err, strings.TrimSpace(os.Getenv(AdminEnvironment)))
}

// Redact is err with dsn's password removed from its text: a driver or a
// template build can quote the DSN it was given, or the one DatabaseDSN
// rewrote from it. Every spelling of the password is removed
// (passwordSpellings). It keeps no wrapped error, whose text would still
// hold the password.
func Redact(err error, dsn string) error {
	if err == nil {
		return nil
	}
	message := err.Error()
	for _, spelling := range passwordSpellings(dsn) {
		message = strings.ReplaceAll(message, spelling, "[redacted]")
	}
	return errors.New(message)
}

// secretKeys are the DSN keys whose values are secrets: the password, and
// the passphrase of the client certificate's key.
// pgconn reads no other secret from a DSN; passfile, sslkey, sslcert and
// sslrootcert name files.
var secretKeys = map[string]bool{"password": true, "sslpassword": true}

// passwordSpellings is every way a secret of dsn (secretKeys) can be written
// in an error, longest first: as written in dsn (a URL's percent-encoded
// userinfo or query value, a keyword value with its quotes and escapes, and
// inside those quotes); decoded; quoted as DatabaseDSN writes a keyword
// value again; and query and path escaped. Every one a URL spells, the
// userinfo's and each secret query pair's, is a secret even when a later
// one overrides it.
func passwordSpellings(dsn string) []string {
	parsed, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return nil
	}
	var written, values []string
	if parsed.Password != "" {
		values = append(values, parsed.Password)
	}
	if isURLDSN(dsn) {
		for _, raw := range urlSecrets(dsn) {
			written = append(written, raw, strings.Trim(raw, " "))
			if decoded, err := url.PathUnescape(raw); err == nil {
				values = append(values, decoded, strings.Trim(decoded, " "))
			}
		}
	} else if pairs, err := keywordPairs(dsn); err == nil {
		for _, pair := range pairs {
			if secretKeys[pair.key] {
				written = append(written, pair.raw, strings.Trim(pair.raw, "'"))
				values = append(values, pair.value)
			}
		}
	}
	spellings := written
	for _, value := range values {
		if value == "" {
			continue
		}
		quoted := quoteKeywordValue(value)
		spellings = append(spellings, value, quoted, quoted[1:len(quoted)-1], url.QueryEscape(value),
			url.PathEscape(value))
	}
	kept := spellings[:0]
	for _, spelling := range spellings {
		if spelling != "" {
			kept = append(kept, spelling)
		}
	}
	slices.SortFunc(kept, func(a, b string) int { return len(b) - len(a) })
	return slices.Compact(kept)
}

// urlSecrets is every secret URL dsn spells, as written: the userinfo's
// password, and the value of each query pair whose key decodes to one of
// secretKeys (pgconn decodes both halves of a pair, and the last pair wins).
func urlSecrets(dsn string) []string {
	var secrets []string
	userinfo, rest, ok := urlUserinfo(dsn)
	if ok {
		if _, raw, ok := strings.Cut(userinfo, ":"); ok {
			secrets = append(secrets, raw)
		}
	}
	_, query, ok := strings.Cut(rest, "?")
	if !ok {
		return secrets
	}
	for _, pair := range strings.Split(query, "&") {
		rawKey, raw, ok := strings.Cut(pair, "=")
		if !ok {
			continue
		}
		if key, err := url.PathUnescape(rawKey); err == nil && secretKeys[strings.Trim(key, " ")] {
			secrets = append(secrets, raw)
		}
	}
	return secrets
}

func isURLDSN(dsn string) bool {
	return strings.HasPrefix(dsn, "postgres://") || strings.HasPrefix(dsn, "postgresql://")
}

// urlUserinfo splits a URL DSN as pgconn does (parseURLSettings): after the
// scheme, the userinfo runs to the first '@' or '/', and is there only when
// that is an '@'; a later '@', in the query say, belongs to the rest. It
// returns the userinfo, the text after the scheme and userinfo, and whether
// there is a userinfo.
func urlUserinfo(dsn string) (string, string, bool) {
	_, rest, _ := strings.Cut(dsn, "://")
	if index := strings.IndexAny(rest, "@/"); index >= 0 && rest[index] == '@' {
		return rest[:index], rest[index+1:], true
	}
	return "", rest, false
}

func admin() (*sql.DB, string, error) {
	adminOnce.Do(func() {
		adminDSN, adminErr = adminDSNFromEnvironment()
		if adminErr != nil {
			return
		}
		adminDatabase, adminErr = sql.Open("pgx", adminDSN)
		if adminErr != nil {
			adminErr = errAdminDSN
		} else {
			adminDatabase.SetMaxOpenConns(8)
			adminDatabase.SetConnMaxIdleTime(30 * time.Second)
		}
	})
	return adminDatabase, adminDSN, adminErr
}

// Empty creates a new empty database and returns its DSN. The database is
// dropped when the test ends.
func Empty(t testing.TB) string {
	t.Helper()
	dsn, drop, err := CreateEmpty(context.Background(), "velvet_test_")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	return dsn
}

// Clone creates a new database from the template for key and returns its
// DSN; the database is dropped when the test ends. The first caller with a
// key, across every test process sharing the server, builds the template by
// running build against an empty database; build must close every
// connection it opened before it returns. key must change whenever what
// build produces changes, or a long-lived server keeps serving the old
// template (a throwaway server from `make test` never has one).
func Clone(t testing.TB, key string, build func(ctx context.Context, dsn string) error) string {
	t.Helper()
	dsn, drop, err := CreateClone(context.Background(), "velvet_test_", key, build)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(drop)
	return dsn
}

// CreateEmpty creates a new empty database whose name starts with prefix,
// outside a test. drop removes it.
func CreateEmpty(ctx context.Context, prefix string) (string, func(), error) {
	_, dsn, drop, err := create(ctx, prefix, "")
	return dsn, drop, redact(err)
}

// CreateNamed is CreateEmpty for a caller in another process, which drops
// the database by name (Drop).
func CreateNamed(ctx context.Context, prefix string) (name, dsn string, err error) {
	name, dsn, _, err = create(ctx, prefix, "")
	return name, dsn, redact(err)
}

// CreateClone is Clone outside a test: drop removes the database.
func CreateClone(ctx context.Context, prefix, key string, build func(context.Context, string) error) (string, func(), error) {
	template, err := ensureTemplate(ctx, key, build)
	if err != nil {
		return "", nil, redact(err)
	}
	_, dsn, drop, err := create(ctx, prefix, template)
	return dsn, drop, redact(err)
}

func create(ctx context.Context, prefix, template string) (string, string, func(), error) {
	database, dsn, err := admin()
	if err != nil {
		return "", "", nil, err
	}
	name := prefix + randomSuffix()
	ctx, cancel := context.WithTimeout(ctx, operationTimeout)
	defer cancel()
	statement := `CREATE DATABASE ` + quote(name)
	if template != "" {
		statement += ` TEMPLATE ` + quote(template)
	}
	if _, err := database.ExecContext(ctx, statement); err != nil {
		return "", "", nil, fmt.Errorf("create test database %s: %w", name, err)
	}
	target, err := DatabaseDSN(dsn, name)
	if err != nil {
		_ = dropDatabase(name)
		return "", "", nil, err
	}
	return name, target, func() { _ = dropDatabase(name) }, nil
}

// Drop removes the database name, as the drop function CreateEmpty and
// CreateClone return does, for a caller in another process.
func Drop(name string) error {
	return redact(dropDatabase(name))
}

func dropDatabase(name string) error {
	database, _, err := admin()
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(context.Background(), operationTimeout)
	defer cancel()
	_, err = database.ExecContext(ctx, `DROP DATABASE IF EXISTS `+quote(name)+` WITH (FORCE)`)
	return err
}

// ensureTemplate returns the template database for key, building it once.
// A session advisory lock serializes builders across processes; the
// template is built under a scratch name and renamed into place, so a
// template that exists is always complete.
func ensureTemplate(ctx context.Context, key string, build func(context.Context, string) error) (string, error) {
	templatesMu.Lock()
	state := templates[key]
	if state == nil {
		state = &templateState{}
		templates[key] = state
	}
	templatesMu.Unlock()
	state.once.Do(func() {
		state.name, state.err = buildTemplate(ctx, key, build)
	})
	return state.name, state.err
}

func buildTemplate(ctx context.Context, key string, build func(context.Context, string) error) (string, error) {
	database, dsn, err := admin()
	if err != nil {
		return "", err
	}
	ctx, cancel := context.WithTimeout(ctx, 10*time.Minute)
	defer cancel()
	name := TemplatePrefix + templateDigest(key)
	var conn *sql.Conn
	err = postgresconn.RetryConnect(ctx, func() error { var e error; conn, e = database.Conn(ctx); return e })
	if err != nil {
		return "", fmt.Errorf("reserve template connection: %w", err)
	}
	defer conn.Close()
	lock := int64(templateLockKey(name))
	if _, err := conn.ExecContext(ctx, `SELECT pg_advisory_lock($1)`, lock); err != nil {
		return "", fmt.Errorf("lock template %s: %w", name, err)
	}
	defer func() { _, _ = conn.ExecContext(context.WithoutCancel(ctx), `SELECT pg_advisory_unlock($1)`, lock) }()
	var present bool
	if err := conn.QueryRowContext(ctx, `SELECT EXISTS (SELECT 1 FROM pg_database WHERE datname = $1)`,
		name).Scan(&present); err != nil {
		return "", fmt.Errorf("find template %s: %w", name, err)
	}
	if present {
		return name, nil
	}
	scratch := name + "_build"
	if _, err := conn.ExecContext(ctx, `DROP DATABASE IF EXISTS `+quote(scratch)+` WITH (FORCE)`); err != nil {
		return "", fmt.Errorf("clear template build %s: %w", scratch, err)
	}
	if _, err := conn.ExecContext(ctx, `CREATE DATABASE `+quote(scratch)); err != nil {
		return "", fmt.Errorf("create template build %s: %w", scratch, err)
	}
	target, err := DatabaseDSN(dsn, scratch)
	if err == nil {
		err = build(ctx, target)
	}
	if err != nil {
		_, _ = conn.ExecContext(context.WithoutCancel(ctx), `DROP DATABASE IF EXISTS `+quote(scratch)+` WITH (FORCE)`)
		return "", fmt.Errorf("build template %s: %w", name, err)
	}
	// A closed pool's backends can still be exiting; a rename needs none.
	if _, err := conn.ExecContext(ctx, `SELECT pg_terminate_backend(pid) FROM pg_stat_activity
		WHERE datname = $1 AND pid <> pg_backend_pid()`, scratch); err != nil {
		return "", fmt.Errorf("release template build %s: %w", scratch, err)
	}
	for attempt := 0; ; attempt++ {
		_, err = conn.ExecContext(ctx, `ALTER DATABASE `+quote(scratch)+` RENAME TO `+quote(name))
		if err == nil || attempt == 50 || !strings.Contains(err.Error(), "being accessed by other users") {
			break
		}
		time.Sleep(100 * time.Millisecond)
	}
	if err != nil {
		return "", fmt.Errorf("publish template %s: %w", name, err)
	}
	if _, err := conn.ExecContext(ctx, `ALTER DATABASE `+quote(name)+` WITH IS_TEMPLATE true`); err != nil {
		return "", fmt.Errorf("mark template %s: %w", name, err)
	}
	return name, nil
}

// DatabaseDSN is dsn naming database name instead of its own, with every
// other connection value kept. It accepts URL and keyword/value DSNs and
// drops every database override the DSN carries: dbname and its alias
// database, which in a URL's query override its path. A URL keeps every
// other byte as written, so its PostgreSQL percent-escaping and query
// separators survive. A keyword/value DSN is written again pair by pair with
// quoted values: there, kept means equivalent values (pgconn parses the
// same), not the same text, and a trailing escape ends where pgconn ends it. The result is refused
// unless it selects name on the same server, as the same user, with the
// same password and runtime parameters, so a test never writes the
// administrator's database. No error quotes the DSN.
func DatabaseDSN(dsn, name string) (string, error) {
	original, err := pgconn.ParseConfig(dsn)
	if err != nil {
		return "", errAdminDSN
	}
	var target string
	if isURLDSN(dsn) {
		target = urlNamingDatabase(dsn, name)
	} else {
		pairs, err := keywordPairs(dsn)
		if err != nil {
			return "", errAdminDSN
		}
		kept := make([]string, 0, len(pairs)+1)
		for _, pair := range pairs {
			if !databaseKey(pair.key) {
				kept = append(kept, pair.key+"="+quoteKeywordValue(pair.value))
			}
		}
		target = strings.Join(append(kept, "dbname="+quoteKeywordValue(name)), " ")
	}
	parsed, err := pgconn.ParseConfig(target)
	if err != nil || parsed.Database != name || parsed.Host != original.Host || parsed.Port != original.Port ||
		parsed.User != original.User || parsed.Password != original.Password ||
		!maps.Equal(parsed.RuntimeParams, original.RuntimeParams) {
		return "", fmt.Errorf("the administrator DSN cannot be pointed at test database %s; "+
			"use a URL or keyword/value DSN without a service file", name)
	}
	return target, nil
}

// errAdminDSN never quotes the DSN: pgconn's parse errors do, with a
// password redacted only in some spellings.
var errAdminDSN = errors.New("the PostgreSQL administrator DSN is not a valid connection string")

// databaseKey reports a DSN key that selects the database.
func databaseKey(key string) bool {
	return key == "dbname" || key == "database"
}

// urlNamingDatabase is the URL dsn with its path set to name and its
// database query parameters removed; every other byte is kept exactly,
// including the separators of the query pairs left (a trailing '&' too).
func urlNamingDatabase(dsn, name string) string {
	schemeEnd := strings.Index(dsn, "://") + len("://")
	userinfo, rest, hasUserinfo := urlUserinfo(dsn)
	prefix := dsn[:schemeEnd]
	if hasUserinfo {
		prefix += userinfo + "@"
	}
	// The host list runs to the path or the query.
	hostEnd := len(rest)
	if index := strings.IndexAny(rest, "/?"); index >= 0 {
		hostEnd = index
	}
	target := prefix + rest[:hostEnd] + "/" + url.PathEscape(name)
	question := strings.IndexByte(rest[hostEnd:], '?')
	if question < 0 {
		return target
	}
	segments := strings.Split(rest[hostEnd+question+1:], "&")
	kept := segments[:0]
	for _, segment := range segments {
		rawKey, _, _ := strings.Cut(segment, "=")
		if key, err := url.PathUnescape(rawKey); segment != "" && err == nil && databaseKey(key) {
			continue
		}
		kept = append(kept, segment)
	}
	return target + "?" + strings.Join(kept, "&")
}

// keywordPair is one key=value of a keyword/value DSN: its value unescaped,
// and raw, the value's text as written (quotes and escapes included).
type keywordPair struct {
	key, value, raw string
}

// keywordPairs splits a keyword/value DSN as pgconn does
// (parseKeywordValueSettings): whitespace around '=' is allowed, a value is
// single-quoted or runs to the next whitespace, a backslash escapes the next
// character, and a trailing backslash ends an unquoted value and is dropped.
func keywordPairs(dsn string) ([]keywordPair, error) {
	pairs := []keywordPair{}
	rest := strings.TrimLeft(dsn, keywordSpace)
	for rest != "" {
		equals := strings.IndexByte(rest, '=')
		if equals < 0 {
			return nil, errAdminDSN
		}
		key := strings.Trim(rest[:equals], keywordSpace)
		if key == "" || strings.ContainsAny(key, keywordSpace) {
			return nil, errAdminDSN
		}
		rest = strings.TrimLeft(rest[equals+1:], keywordSpace)
		var value strings.Builder
		raw := ""
		switch {
		case rest == "":
		case rest[0] != '\'':
			end := 0
			for end < len(rest) && !strings.ContainsRune(keywordSpace, rune(rest[end])) {
				if rest[end] == '\\' {
					end++
					if end == len(rest) {
						break
					}
				}
				value.WriteByte(rest[end])
				end++
			}
			raw = rest[:end]
			rest = strings.TrimLeft(rest[end:], keywordSpace)
		default:
			end := 1
			for {
				if end >= len(rest) {
					return nil, errAdminDSN
				}
				if rest[end] == '\'' {
					break
				}
				if rest[end] == '\\' {
					end++
					if end >= len(rest) {
						return nil, errAdminDSN
					}
				}
				value.WriteByte(rest[end])
				end++
			}
			raw = rest[:end+1]
			rest = strings.TrimLeft(rest[end+1:], keywordSpace)
		}
		pairs = append(pairs, keywordPair{key: key, value: value.String(), raw: raw})
	}
	return pairs, nil
}

// keywordSpace is the whitespace pgconn separates keyword/value pairs with.
const keywordSpace = " \t\n\r\v\f"

func quoteKeywordValue(value string) string {
	return "'" + strings.NewReplacer(`\`, `\\`, `'`, `\'`).Replace(value) + "'"
}

func templateDigest(key string) string {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte(key))
	return fmt.Sprintf("%016x", hash.Sum64())
}

func templateLockKey(name string) uint64 {
	hash := fnv.New64a()
	_, _ = hash.Write([]byte("pgtest:" + name))
	return hash.Sum64() >> 1
}

func randomSuffix() string {
	buffer := make([]byte, 8)
	_, _ = rand.Read(buffer)
	return hex.EncodeToString(buffer)
}

func quote(name string) string {
	return `"` + strings.ReplaceAll(name, `"`, `""`) + `"`
}
