package storage

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/binary"
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"
)

// MaxOfflineGrantInstallations bounds how many installations of one account
// may hold unexpired offline playback grants or grant series at once. A
// revoked installation keeps its slot until its series expire.
const MaxOfflineGrantInstallations = 16

var (
	ErrInvalidOfflineGrant           = errors.New("offline playback grant is invalid")
	ErrOfflineGrantInstallationLimit = errors.New("too many installations hold offline playback grants")
)

// OfflineGrant is the server's record of one issued offline playback grant.
// It holds opaque identifiers only, never the token.
type OfflineGrant struct {
	ID             string
	Environment    string
	AccountID      string
	InstallationID string
	LibraryID      string
	SceneID        string
	RenditionID    string
	ContentSHA256  string
	// Converted marks a grant for a device download's converted copy, not
	// the original.
	Converted bool
	IssuedAt  time.Time
	ExpiresAt time.Time
	RevokedAt time.Time // zero while not revoked
}

// OfflineGrantRevocation selects one account's grants to revoke: the listed
// grants of one installation, every grant of one installation, or (both
// empty) every grant of the account.
type OfflineGrantRevocation struct {
	Environment    string
	AccountID      string
	InstallationID string
	GrantIDs       []string
}

// Every grant belongs to a series: one account, installation and rendition.
// The series row (offline_grant_series) has a number unique within its
// account and installation, a counter of every grant ever minted for it
// (minted_through, replaced grants included), the counter up to which its
// grants are revoked (revoked_through, 0 for none), and the latest expiry of
// any grant it minted. A grant id carries its series number and counter, so a
// revoked grant whose row is gone (revoked, or replaced before the
// revocation) maps to exactly one series and still answers "revoked" until
// every grant the series minted has expired. Counters, not clocks, order a
// series, so a server clock step cannot reorder grants. A series number is
// reused only after its series has expired, that is after every grant that
// carried it has expired.
//
// Grant ids are identifiers, not credentials: every operation that takes one
// is scoped to the authenticated account (and installation), and authority to
// play comes only from the signed token. They are UUID-shaped (version 8):
// 32-bit counter, 32-bit series number and 58 random bits.
func newOfflineGrantID(counter, key int64) (string, error) {
	if counter < 1 || counter > math.MaxUint32 || key < 1 || key > math.MaxUint32 {
		return "", ErrInvalidOfflineGrant
	}
	var random [8]byte
	if _, err := rand.Read(random[:]); err != nil {
		return "", err
	}
	noise := binary.BigEndian.Uint64(random[:])
	// high: counter(32) key-high(16) version(4) key-low-part(12); low: variant(2) key(4) random(58).
	high := uint64(counter)<<32 | (uint64(key)>>16)<<16 | 0x8<<12 | (uint64(key)>>4)&0xfff
	low := uint64(0b10)<<62 | (uint64(key)&0xf)<<58 | noise&(1<<58-1)
	var value [16]byte
	binary.BigEndian.PutUint64(value[:8], high)
	binary.BigEndian.PutUint64(value[8:], low)
	text := hex.EncodeToString(value[:])
	return text[:8] + "-" + text[8:12] + "-" + text[12:16] + "-" + text[16:20] + "-" + text[20:], nil
}

// decodeOfflineGrantID returns the series counter and series number of a
// grant id this server minted; false for any other id.
func decodeOfflineGrantID(id string) (int64, int64, bool) {
	if !isLowerUUID(id) {
		return 0, 0, false
	}
	value, err := hex.DecodeString(strings.ReplaceAll(id, "-", ""))
	if err != nil || len(value) != 16 {
		return 0, 0, false
	}
	high, low := binary.BigEndian.Uint64(value[:8]), binary.BigEndian.Uint64(value[8:])
	if (high>>12)&0xf != 0x8 || low>>62 != 0b10 || high>>32 == 0 {
		return 0, 0, false
	}
	key := (high>>16)&0xffff<<16 | (high&0xfff)<<4 | (low>>58)&0xf
	return int64(high >> 32), int64(key), true
}

// grantTime stores second-precision UTC RFC 3339, which compares as text.
func grantTime(value time.Time) string { return value.UTC().Truncate(time.Second).Format(time.RFC3339) }

// ClientDownloadReservationExpiry returns when the account's download
// reservation for the exact content ends, and false when it has none or it
// has ended.
func (database *Database) ClientDownloadReservationExpiry(ctx context.Context, environment, subjectDigest, libraryID,
	reservationID string, now time.Time) (time.Time, bool, error) {
	var stored string
	err := database.sql.QueryRowContext(ctx, database.bind(`SELECT expires_at FROM client_policy_download_items
		WHERE environment=? AND subject_digest=? AND library_id=? AND rendition_id=?`),
		normalizePolicyEnvironment(environment), subjectDigest, libraryID, reservationID).Scan(&stored)
	if errors.Is(err, sql.ErrNoRows) {
		return time.Time{}, false, nil
	}
	if err != nil {
		return time.Time{}, false, fmt.Errorf("read download reservation: %w", err)
	}
	expiresAt, err := parseTime(stored)
	if err != nil {
		return time.Time{}, false, err
	}
	return expiresAt, expiresAt.After(now), nil
}

// RecordOfflineGrant stores a newly issued grant and returns its id. The
// account's earlier grant for the same installation and rendition is dropped
// (a refresh replaces it); its series keeps counting it. A new installation
// is refused once MaxOfflineGrantInstallations installations hold unexpired
// grants or series. The new id's counter is above every grant the series
// minted, so a new grant never reads as revoked.
func (database *Database) RecordOfflineGrant(ctx context.Context, grant OfflineGrant, now time.Time) (string, error) {
	grant.Environment = normalizePolicyEnvironment(grant.Environment)
	if grant.ID != "" || !validOfflineGrant(grant) || !grant.ExpiresAt.After(now) {
		return "", ErrInvalidOfflineGrant
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return "", fmt.Errorf("begin offline grant: %w", err)
	}
	defer tx.Rollback()
	if err := database.lockOfflineGrants(ctx, tx, grant.Environment, grant.AccountID); err != nil {
		return "", err
	}
	if err := database.purgeExpiredOfflineGrants(ctx, tx, grant.Environment, grant.AccountID, now); err != nil {
		return "", err
	}
	var known, installations int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT
		(SELECT COUNT(*) FROM offline_grants WHERE environment=? AND account_id=? AND installation_id=?) +
		(SELECT COUNT(*) FROM offline_grant_series WHERE environment=? AND account_id=? AND installation_id=?)`),
		grant.Environment, grant.AccountID, grant.InstallationID, grant.Environment, grant.AccountID, grant.InstallationID).Scan(&known); err != nil {
		return "", fmt.Errorf("read offline grant installation: %w", err)
	}
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM (
		SELECT installation_id FROM offline_grants WHERE environment=? AND account_id=?
		UNION SELECT installation_id FROM offline_grant_series WHERE environment=? AND account_id=?) installations`),
		grant.Environment, grant.AccountID, grant.Environment, grant.AccountID).Scan(&installations); err != nil {
		return "", fmt.Errorf("count offline grant installations: %w", err)
	}
	if known == 0 && installations >= MaxOfflineGrantInstallations {
		return "", ErrOfflineGrantInstallationLimit
	}
	var minted, number int64
	var seriesExpiry string
	err = tx.QueryRowContext(ctx, database.bind(`SELECT minted_through, series_number, expires_at FROM offline_grant_series
		WHERE environment=? AND account_id=? AND installation_id=? AND rendition_id=?`),
		grant.Environment, grant.AccountID, grant.InstallationID, grant.RenditionID).Scan(&minted, &number, &seriesExpiry)
	if errors.Is(err, sql.ErrNoRows) {
		// A new series takes the next number free in its installation; the
		// unique index refuses a duplicate.
		err = tx.QueryRowContext(ctx, database.bind(`SELECT COALESCE(MAX(series_number),0)+1 FROM offline_grant_series
			WHERE environment=? AND account_id=? AND installation_id=?`),
			grant.Environment, grant.AccountID, grant.InstallationID).Scan(&number)
	}
	if err != nil {
		return "", fmt.Errorf("read offline grant series: %w", err)
	}
	id, err := newOfflineGrantID(minted+1, number)
	if err != nil {
		return "", fmt.Errorf("create offline grant id: %w", err)
	}
	expires := grantTime(grant.ExpiresAt)
	if seriesExpiry > expires {
		expires = seriesExpiry
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO offline_grant_series
		(environment,account_id,installation_id,rendition_id,rendition_key,series_number,minted_through,revoked_through,expires_at) VALUES (?,?,?,?,0,?,?,0,?)
		ON CONFLICT (environment,account_id,installation_id,rendition_id) DO UPDATE SET minted_through=excluded.minted_through, expires_at=excluded.expires_at`),
		grant.Environment, grant.AccountID, grant.InstallationID, grant.RenditionID, number, minted+1, expires); err != nil {
		return "", fmt.Errorf("record offline grant series: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM offline_grants
		WHERE environment=? AND account_id=? AND installation_id=? AND rendition_id=? AND revoked_at=''`),
		grant.Environment, grant.AccountID, grant.InstallationID, grant.RenditionID); err != nil {
		return "", fmt.Errorf("replace offline grant: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO offline_grants
		(id,environment,account_id,installation_id,library_id,scene_id,rendition_id,content_sha256,converted,issued_at,expires_at,revoked_at)
		VALUES (?,?,?,?,?,?,?,?,?,?,?,'')`),
		id, grant.Environment, grant.AccountID, grant.InstallationID, grant.LibraryID, grant.SceneID, grant.RenditionID,
		grant.ContentSHA256, grant.Converted, grantTime(grant.IssuedAt), grantTime(grant.ExpiresAt)); err != nil {
		return "", fmt.Errorf("record offline grant: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return "", fmt.Errorf("commit offline grant: %w", err)
	}
	return id, nil
}

// OfflineGrants returns the listed grants that belong to this account and
// installation. A revoked grant whose row is gone comes back with only its
// id, RevokedAt and ExpiresAt set. Grants of anyone else are simply absent.
// Grant rows and series are read in one transaction, from one snapshot, so a
// concurrent revocation or issue is seen entirely or not at all.
func (database *Database) OfflineGrants(ctx context.Context, environment, accountID, installationID string, ids []string, now time.Time) ([]OfflineGrant, error) {
	environment = normalizePolicyEnvironment(environment)
	if len(ids) == 0 {
		return nil, nil
	}
	if len(ids) > 1000 || !validGrantAccount(accountID) || !isLowerUUID(installationID) {
		return nil, ErrInvalidOfflineGrant
	}
	arguments := []any{environment, accountID, installationID}
	for _, id := range ids {
		if !isLowerUUID(id) {
			return nil, ErrInvalidOfflineGrant
		}
		arguments = append(arguments, id)
	}
	tx, err := database.sql.BeginTx(ctx, &sql.TxOptions{Isolation: sql.LevelRepeatableRead, ReadOnly: true})
	if err != nil {
		return nil, fmt.Errorf("begin offline grant read: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id,library_id,scene_id,rendition_id,content_sha256,converted,issued_at,expires_at,revoked_at
		FROM offline_grants WHERE environment=? AND account_id=? AND installation_id=? AND id IN (?`+strings.Repeat(",?", len(ids)-1)+`)`), arguments...)
	if err != nil {
		return nil, fmt.Errorf("read offline grants: %w", err)
	}
	var result []OfflineGrant
	found := map[string]bool{}
	for rows.Next() {
		grant := OfflineGrant{Environment: environment, AccountID: accountID, InstallationID: installationID}
		var issued, expires, revoked string
		if err := rows.Scan(&grant.ID, &grant.LibraryID, &grant.SceneID, &grant.RenditionID, &grant.ContentSHA256, &grant.Converted, &issued, &expires, &revoked); err != nil {
			rows.Close()
			return nil, fmt.Errorf("read offline grant: %w", err)
		}
		if grant.IssuedAt, err = parseTime(issued); err == nil {
			if grant.ExpiresAt, err = parseTime(expires); err == nil && revoked != "" {
				grant.RevokedAt, err = parseTime(revoked)
			}
		}
		if err != nil {
			rows.Close()
			return nil, err
		}
		found[grant.ID] = true
		result = append(result, grant)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	series, err := database.revokedOfflineGrantSeries(ctx, tx, environment, accountID, installationID, now)
	if err != nil {
		return nil, err
	}
	for _, id := range ids {
		counter, number, ok := decodeOfflineGrantID(id)
		item, known := series[number]
		if found[id] || !ok || !known || counter > item.minted || counter > item.revokedThrough {
			continue
		}
		result = append(result, OfflineGrant{ID: id, Environment: environment, AccountID: accountID, InstallationID: installationID,
			RevokedAt: now, ExpiresAt: item.expires})
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("finish offline grant read: %w", err)
	}
	return result, nil
}

type offlineGrantSeriesRecord struct {
	minted, revokedThrough int64
	expires                time.Time
}

func (database *Database) revokedOfflineGrantSeries(ctx context.Context, tx *sql.Tx, environment, accountID, installationID string,
	now time.Time) (map[int64]offlineGrantSeriesRecord, error) {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT series_number,minted_through,revoked_through,expires_at FROM offline_grant_series
		WHERE environment=? AND account_id=? AND installation_id=? AND expires_at>?`), environment, accountID, installationID, grantTime(now))
	if err != nil {
		return nil, fmt.Errorf("read offline grant series: %w", err)
	}
	defer rows.Close()
	result := map[int64]offlineGrantSeriesRecord{}
	for rows.Next() {
		var number int64
		var expires string
		var record offlineGrantSeriesRecord
		if err := rows.Scan(&number, &record.minted, &record.revokedThrough, &expires); err != nil {
			return nil, fmt.Errorf("read offline grant series: %w", err)
		}
		if record.expires, err = parseTime(expires); err != nil {
			return nil, err
		}
		result[number] = record
	}
	return result, rows.Err()
}

// RevokeOfflineGrants revokes the selected unexpired grants and returns how
// many current grants it revoked. Each revoked grant's row goes, and its
// series revokes every grant it minted so far (minted_through), replaced ones
// included, until the latest of their expiries. Revoking an installation or
// the account revokes every surviving series in scope too, also one whose
// current grant has expired while a replaced one is still valid. Revoking
// twice is harmless.
func (database *Database) RevokeOfflineGrants(ctx context.Context, revocation OfflineGrantRevocation, now time.Time) (int64, error) {
	revocation.Environment = normalizePolicyEnvironment(revocation.Environment)
	if !validGrantAccount(revocation.AccountID) || revocation.InstallationID != "" && !isLowerUUID(revocation.InstallationID) ||
		len(revocation.GrantIDs) > 0 && revocation.InstallationID == "" || len(revocation.GrantIDs) > 1000 {
		return 0, ErrInvalidOfflineGrant
	}
	query := `SELECT id,installation_id,rendition_id FROM offline_grants WHERE environment=? AND account_id=? AND revoked_at='' AND expires_at>?`
	arguments := []any{revocation.Environment, revocation.AccountID, grantTime(now)}
	if revocation.InstallationID != "" {
		query += ` AND installation_id=?`
		arguments = append(arguments, revocation.InstallationID)
	}
	if len(revocation.GrantIDs) > 0 {
		query += ` AND id IN (?` + strings.Repeat(",?", len(revocation.GrantIDs)-1) + `)`
		for _, id := range revocation.GrantIDs {
			if !isLowerUUID(id) {
				return 0, ErrInvalidOfflineGrant
			}
			arguments = append(arguments, id)
		}
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin offline grant revocation: %w", err)
	}
	defer tx.Rollback()
	if err := database.lockOfflineGrants(ctx, tx, revocation.Environment, revocation.AccountID); err != nil {
		return 0, err
	}
	if err := database.purgeExpiredOfflineGrants(ctx, tx, revocation.Environment, revocation.AccountID, now); err != nil {
		return 0, err
	}
	if len(revocation.GrantIDs) == 0 {
		scope := `UPDATE offline_grant_series SET revoked_through=minted_through WHERE environment=? AND account_id=? AND expires_at>?`
		scopeArguments := []any{revocation.Environment, revocation.AccountID, grantTime(now)}
		if revocation.InstallationID != "" {
			scope += ` AND installation_id=?`
			scopeArguments = append(scopeArguments, revocation.InstallationID)
		}
		if _, err := tx.ExecContext(ctx, database.bind(scope), scopeArguments...); err != nil {
			return 0, fmt.Errorf("revoke offline grant series: %w", err)
		}
	}
	type target struct{ id, installation, rendition string }
	rows, err := tx.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return 0, fmt.Errorf("select offline grants to revoke: %w", err)
	}
	var targets []target
	for rows.Next() {
		var item target
		if err := rows.Scan(&item.id, &item.installation, &item.rendition); err != nil {
			rows.Close()
			return 0, fmt.Errorf("read offline grant to revoke: %w", err)
		}
		targets = append(targets, item)
	}
	if err := rows.Close(); err != nil {
		return 0, err
	}
	for _, item := range targets {
		result, err := tx.ExecContext(ctx, database.bind(`UPDATE offline_grant_series SET revoked_through=minted_through
			WHERE environment=? AND account_id=? AND installation_id=? AND rendition_id=?`),
			revocation.Environment, revocation.AccountID, item.installation, item.rendition)
		if err != nil {
			return 0, fmt.Errorf("record offline grant revocation: %w", err)
		}
		if changed, err := result.RowsAffected(); err != nil || changed == 0 {
			// A grant from before grant series keeps its row, marked revoked.
			if _, err := tx.ExecContext(ctx, database.bind(`UPDATE offline_grants SET revoked_at=? WHERE id=?`), grantTime(now), item.id); err != nil {
				return 0, fmt.Errorf("revoke offline grant: %w", err)
			}
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM offline_grants WHERE id=?`), item.id); err != nil {
			return 0, fmt.Errorf("revoke offline grant: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit offline grant revocation: %w", err)
	}
	return int64(len(targets)), nil
}

// lockOfflineGrants serializes one account's grant writes, so the
// installation limit holds.
func (database *Database) lockOfflineGrants(ctx context.Context, tx *sql.Tx, environment, accountID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "offline-grants:"+environment+":"+accountID); err != nil {
		return fmt.Errorf("lock offline grants: %w", err)
	}
	return nil
}

func (database *Database) purgeExpiredOfflineGrants(ctx context.Context, tx *sql.Tx, environment, accountID string, now time.Time) error {
	for _, table := range []string{"offline_grants", "offline_grant_series"} {
		if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM `+table+` WHERE environment=? AND account_id=? AND expires_at<=?`),
			environment, accountID, grantTime(now)); err != nil {
			return fmt.Errorf("expire offline grants: %w", err)
		}
	}
	return nil
}

func validOfflineGrant(grant OfflineGrant) bool {
	if !isLowerUUID(grant.InstallationID) || !validGrantAccount(grant.AccountID) || !isUUID(grant.LibraryID) ||
		len(grant.ContentSHA256) != 64 || !isLowerHex(grant.ContentSHA256) || !grant.ExpiresAt.After(grant.IssuedAt) {
		return false
	}
	for _, id := range []string{grant.SceneID, grant.RenditionID} {
		if id == "" || len(id) > 64 {
			return false
		}
	}
	return true
}

func validGrantAccount(value string) bool { return len(value) == 64 && isLowerHex(value) }

func isLowerUUID(value string) bool { return isUUID(value) && strings.ToLower(value) == value }
