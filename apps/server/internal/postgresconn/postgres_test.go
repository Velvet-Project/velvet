package postgresconn_test

import (
	"context"
	"database/sql"
	"go/ast"
	"go/parser"
	"go/token"
	"net/url"
	"os"
	"path/filepath"
	"runtime"
	"slices"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"

	"github.com/Velvet-Project/velvet-server/internal/postgresconn"
	"github.com/Velvet-Project/velvet-server/internal/testsupport/pgtest"
)

// jitOnDatabase returns a DSN for a new database whose own default is jit = on, so a connection
// that reports off proves Velvet set it, whatever the server, role or database says.
func jitOnDatabase(t *testing.T) string {
	t.Helper()
	dsn := pgtest.Empty(t)
	database, err := sql.Open("pgx", dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer database.Close()
	var name string
	if err := database.QueryRow(`SELECT current_database()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	if _, err := database.Exec(`ALTER DATABASE "` + name + `" SET jit = on`); err != nil {
		t.Fatal(err)
	}
	return dsn
}

// withParams adds connection parameters to a URL or keyword/value DSN.
func withParams(t *testing.T, dsn string, params map[string]string) string {
	t.Helper()
	parsed, err := url.Parse(dsn)
	if err != nil || (parsed.Scheme != "postgres" && parsed.Scheme != "postgresql") {
		for key, value := range params {
			dsn += " " + key + "='" + strings.ReplaceAll(value, "'", `\'`) + "'"
		}
		return dsn
	}
	query := parsed.Query()
	for key, value := range params {
		query.Set(key, value)
	}
	// pgx unescapes the query as a path, so a space must be %20, not Encode's "+".
	parsed.RawQuery = strings.ReplaceAll(query.Encode(), "+", "%20")
	return parsed.String()
}

func showJIT(t *testing.T, ctx context.Context, query func(context.Context, string, ...any) *sql.Row) string {
	t.Helper()
	var jit string
	if err := query(ctx, `SHOW jit`).Scan(&jit); err != nil {
		t.Fatal(err)
	}
	return jit
}

// Every connection Velvet opens runs with JIT off (off for good), on any
// PostgreSQL: the setting travels as a startup parameter, which outranks the server's
// configuration, ALTER SYSTEM, ALTER ROLE and ALTER DATABASE, and a DSN's own jit or
// options=-c jit=on.
func TestEveryConnectionStartsWithJITOff(t *testing.T) {
	ctx := context.Background()
	base := jitOnDatabase(t)

	control, err := sql.Open("pgx", base)
	if err != nil {
		t.Fatal(err)
	}
	defer control.Close()
	if got := showJIT(t, ctx, control.QueryRowContext); got != "on" {
		t.Fatalf("control connection JIT = %q, want on: the test would prove nothing", got)
	}

	dsns := map[string]string{
		"the database default":  base,
		"options=-c jit=on":     withParams(t, base, map[string]string{"options": "-c jit=on"}),
		"a jit=on DSN key":      withParams(t, base, map[string]string{"jit": "on"}),
		"a jit key and options": withParams(t, base, map[string]string{"jit": "on", "options": "-c jit=on"}),
	}
	for name, dsn := range dsns {
		t.Run("Open/"+name, func(t *testing.T) {
			database, err := postgresconn.Open(dsn)
			if err != nil {
				t.Fatal(err)
			}
			defer database.Close()
			// Two connections held at once: both are new, neither reuses the other's session.
			first, err := database.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer first.Close()
			second, err := database.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			defer second.Close()
			for _, conn := range []*sql.Conn{first, second} {
				if got := showJIT(t, ctx, conn.QueryRowContext); got != "off" {
					t.Errorf("JIT = %q, want off", got)
				}
			}
		})
		t.Run("ParseConfig/"+name, func(t *testing.T) {
			config, err := postgresconn.ParseConfig(dsn)
			if err != nil {
				t.Fatal(err)
			}
			conn, err := pgx.ConnectConfig(ctx, config)
			if err != nil {
				t.Fatal(err)
			}
			defer conn.Close(ctx)
			var jit string
			if err := conn.QueryRow(ctx, `SHOW jit`).Scan(&jit); err != nil || jit != "off" {
				t.Errorf("JIT = %q, %v; want off", jit, err)
			}
		})
	}

	// A configuration registered with the SQL driver (as the scan baseline registers its
	// write-counting one) resolves to JIT off too, even when it was registered with JIT on.
	t.Run("ResolveConfig/registered", func(t *testing.T) {
		registered, err := pgx.ParseConfig(base)
		if err != nil {
			t.Fatal(err)
		}
		registered.RuntimeParams["jit"] = "on"
		name := stdlib.RegisterConnConfig(registered)
		defer stdlib.UnregisterConnConfig(name)
		database, err := postgresconn.Open(name)
		if err != nil {
			t.Fatal(err)
		}
		defer database.Close()
		if got := showJIT(t, ctx, database.QueryRowContext); got != "off" {
			t.Errorf("JIT = %q, want off", got)
		}
	})
}

// postgresOpeners are, per package, the functions that open a PostgreSQL connection or pool,
// hand the SQL driver a configuration, or build a configuration that skips this package's JIT
// setting. database/sql's Open counts unless it names a known non-PostgreSQL driver literally
// (pgx registers itself as both "pgx" and "pgx/v5"); Register counts because a pgx driver
// registered under another name opens PostgreSQL unseen; a pgx connector for OpenDB comes from
// stdlib.GetConnector, counted already.
var postgresOpeners = map[string][]string{
	"database/sql":                    {"Open", "OpenDB", "Register"},
	"github.com/jackc/pgx/v5":         {"Connect", "ConnectConfig", "ParseConfig", "ParseConfigWithOptions"},
	"github.com/jackc/pgx/v5/pgconn":  {"Connect", "ConnectConfig", "ConnectWithOptions"}, // its ParseConfig only validates a DSN
	"github.com/jackc/pgx/v5/pgxpool": {"New", "NewWithConfig", "ParseConfig"},
	"github.com/jackc/pgx/v5/stdlib":  {"OpenDB", "OpenDBFromPool", "RegisterConnConfig", "GetConnector"},
}

// nonPostgresDrivers are the database/sql driver names that open no PostgreSQL.
var nonPostgresDrivers = map[string]bool{`"sqlite3"`: true, `"sqlite"`: true}

// The files outside tests allowed to open PostgreSQL directly, and how many openers each uses.
// Each takes its configuration from this package (or, for the test harness, only creates and
// drops test databases). A new file, or a new opener in one of these, must do the same and be
// counted here, so JIT stays off on every connection Core and its commands open.
var postgresOpenersAllowed = map[string]int{
	"cmd/velvet-scan-baseline/writes.go":    1, // registers postgresconn.ParseConfig's configuration
	"internal/postgresconn/postgres.go":     3, // this package, the only pgx.ParseConfig
	"internal/storage/database.go":          3, // opens postgresconn.ResolveConfig's configuration: requests, diagnostics, trigram setup
	"internal/testsupport/pgtest/pgtest.go": 1, // the test harness's administrator connection
}

func TestPostgreSQLOpenerCountSeesEveryWayIn(t *testing.T) {
	source := `package p

import (
	"database/sql"

	"github.com/jackc/pgx/v5"
	"github.com/jackc/pgx/v5/stdlib"
)

func open(dsn string) {
	sql.Open("pgx/v5", dsn)
	sql.Register("other", &stdlib.Driver{})
	pgx.ParseConfig(dsn)
	sql.Open("sqlite3", ":memory:")
}
`
	path := filepath.Join(t.TempDir(), "p.go")
	if err := os.WriteFile(path, []byte(source), 0o600); err != nil {
		t.Fatal(err)
	}
	count, problems, err := postgresOpenerUses(path)
	if err != nil {
		t.Fatal(err)
	}
	if count != 3 || len(problems) != 0 {
		t.Fatalf("counted %d openers (%v); want 3: pgx/v5, Register and ParseConfig, not SQLite", count, problems)
	}
}

func TestOnlyThisPackageConfiguresPostgreSQLConnections(t *testing.T) {
	_, here, _, _ := runtime.Caller(0)
	root := filepath.Join(filepath.Dir(here), "..", "..")
	found := map[string]int{}
	err := filepath.WalkDir(root, func(path string, entry os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if entry.IsDir() {
			switch entry.Name() {
			case "node_modules", "testdata", ".git":
				return filepath.SkipDir
			}
			return nil
		}
		if !strings.HasSuffix(path, ".go") || strings.HasSuffix(path, "_test.go") {
			return nil
		}
		relative, _ := filepath.Rel(root, path)
		count, problems, err := postgresOpenerUses(path)
		if err != nil {
			return err
		}
		for _, problem := range problems {
			t.Errorf("%s: %s", filepath.ToSlash(relative), problem)
		}
		if count > 0 {
			found[filepath.ToSlash(relative)] = count
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	for path, count := range found {
		allowed, ok := postgresOpenersAllowed[path]
		switch {
		case !ok:
			t.Errorf("%s opens PostgreSQL itself; take the configuration from postgresconn so JIT stays off", path)
		case count != allowed:
			t.Errorf("%s uses %d PostgreSQL openers, %d allowed; a new one must take its configuration from postgresconn, then update postgresOpenersAllowed", path, count, allowed)
		}
	}
	for path := range postgresOpenersAllowed {
		if found[path] == 0 {
			t.Errorf("%s no longer opens PostgreSQL; remove it from postgresOpenersAllowed", path)
		}
	}
}

// postgresOpenerUses counts the references in one Go file to a PostgreSQL opener, under whatever
// name the file imports its package; a dot or blank import of one of those packages is a problem,
// since its openers could then be used unseen.
func postgresOpenerUses(path string) (int, []string, error) {
	file, err := parser.ParseFile(token.NewFileSet(), path, nil, parser.SkipObjectResolution)
	if err != nil {
		return 0, nil, err
	}
	names := map[string][]string{}
	var problems []string
	for _, spec := range file.Imports {
		importPath, _ := strconv.Unquote(spec.Path.Value)
		openers, ok := postgresOpeners[importPath]
		if !ok {
			continue
		}
		name := importPath[strings.LastIndex(importPath, "/")+1:]
		if importPath == "github.com/jackc/pgx/v5" {
			name = "pgx"
		}
		if spec.Name != nil {
			name = spec.Name.Name
		}
		switch name {
		case ".":
			problems = append(problems, "dot-imports "+importPath)
		case "_":
			if importPath != "github.com/jackc/pgx/v5/stdlib" { // registers the driver only
				problems = append(problems, "blank-imports "+importPath)
			}
		default:
			names[name] = openers
		}
	}
	// sql.Open with a known non-PostgreSQL driver named literally (SQLite) opens no PostgreSQL.
	otherDriver := map[*ast.SelectorExpr]bool{}
	count := 0
	ast.Inspect(file, func(node ast.Node) bool {
		if call, ok := node.(*ast.CallExpr); ok && len(call.Args) > 0 {
			if selector, ok := call.Fun.(*ast.SelectorExpr); ok && selector.Sel.Name == "Open" {
				if driver, ok := call.Args[0].(*ast.BasicLit); ok && driver.Kind == token.STRING && nonPostgresDrivers[driver.Value] {
					otherDriver[selector] = true
				}
			}
		}
		selector, ok := node.(*ast.SelectorExpr)
		if !ok || otherDriver[selector] {
			return true
		}
		if pkg, ok := selector.X.(*ast.Ident); ok && slices.Contains(names[pkg.Name], selector.Sel.Name) {
			count++
		}
		return true
	})
	return count, problems, nil
}
