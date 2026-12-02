package storage

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"
)

// Device credential purposes. A general credential serves any media player
// protocol the gateway hosts; a deovr credential is accepted only by the
// headset adapters, DeoVR and HereSphere.
const (
	DeviceCredentialPurposeGeneral = "general"
	DeviceCredentialPurposeDeoVR   = "deovr"
)

// Device credential secret kinds. A username_code credential is the
// Core-chosen username and a 12-character code the owner made in Settings;
// a token credential is a random token a player received once
// when it redeemed a pairing code or an approved QuickConnect pairing.
const (
	DeviceCredentialUsernameCodeSecret = "username_code"
	DeviceCredentialTokenSecret        = "token"
)

var (
	ErrInvalidDeviceCredential = errors.New("device credential is invalid")
	ErrDeviceCredentialLimit   = errors.New("too many device credentials for this account")
)

// DeviceCredential is the server's record of one media player credential.
// It never holds the code: CodeDigest is a keyed digest of the
// username and code, and OwnerSeal is the owner's identity sealed under a key
// only the code can derive. AccountID is the owner's principal identity
// digest.
type DeviceCredential struct {
	ID            string
	Environment   string
	AccountID     string
	CodeDigest    string
	OwnerSeal     string
	DeviceName    string
	Purpose       string
	CreatedAt     time.Time
	LastUsedAt    time.Time // zero until first use
	ExpiresAt     time.Time
	OwnerSeenAt   time.Time
	RevokedAt     time.Time // zero while not revoked
	RevokedReason string
	// SecretKind is DeviceCredentialUsernameCodeSecret (empty means it) or
	// DeviceCredentialTokenSecret.
	SecretKind string
	// What a paired player named itself; empty for username-and-code
	// credentials.
	ClientName    string
	ClientVersion string
	DeviceID      string
}

const deviceCredentialColumns = `id, environment, account_id, code_digest, owner_seal, device_name, purpose,
	created_at, last_used_at, expires_at, owner_seen_at, revoked_at, revoked_reason, secret_kind,
	client_name, client_version, device_id`

// CreateDeviceCredential stores a new credential when the account holds
// fewer than limit unrevoked, unexpired credentials of its purpose. It first
// purges the account's revoked and expired credentials and marks the owner
// seen on every remaining one: only the signed-in owner creates credentials,
// and a player redeeming a pairing passes the time its owner made or
// approved the pairing as credential.OwnerSeenAt.
func (database *Database) CreateDeviceCredential(ctx context.Context, credential DeviceCredential, limit int, now time.Time) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin device credential: %w", err)
	}
	defer tx.Rollback()
	if err := database.createDeviceCredentialTx(ctx, tx, credential, limit, now); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit device credential: %w", err)
	}
	return nil
}

// createDeviceCredentialTx is CreateDeviceCredential inside tx.
func (database *Database) createDeviceCredentialTx(ctx context.Context, tx *sql.Tx, credential DeviceCredential, limit int, now time.Time) error {
	credential.Environment = normalizePolicyEnvironment(credential.Environment)
	if credential.SecretKind == "" {
		credential.SecretKind = DeviceCredentialUsernameCodeSecret
	}
	if !validDeviceCredential(credential) || limit < 1 || !credential.ExpiresAt.After(now) {
		return ErrInvalidDeviceCredential
	}
	if err := database.lockDeviceCredentials(ctx, tx, credential.Environment, credential.AccountID); err != nil {
		return err
	}
	stamp := grantTime(now)
	if err := database.retireDeviceCredentials(ctx, tx, credential.Environment, credential.AccountID, now); err != nil {
		return err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM user_device_credentials
		WHERE environment=? AND account_id=? AND (revoked_at<>'' OR expires_at<=?)`),
		credential.Environment, credential.AccountID, stamp); err != nil {
		return fmt.Errorf("purge device credentials: %w", err)
	}
	var held int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM user_device_credentials
		WHERE environment=? AND account_id=? AND purpose=?`),
		credential.Environment, credential.AccountID, credential.Purpose).Scan(&held); err != nil {
		return fmt.Errorf("count device credentials: %w", err)
	}
	if held >= limit {
		return ErrDeviceCredentialLimit
	}
	// The owner was seen now, or, for a player redeeming a pairing, when the
	// owner made or approved it.
	seen := stamp
	if !credential.OwnerSeenAt.IsZero() && !credential.OwnerSeenAt.After(now) {
		seen = grantTime(credential.OwnerSeenAt)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE user_device_credentials SET owner_seen_at=?
		WHERE environment=? AND account_id=? AND owner_seen_at<?`),
		seen, credential.Environment, credential.AccountID, seen); err != nil {
		return fmt.Errorf("mark device credential owner seen: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO user_device_credentials (`+deviceCredentialColumns+`)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, '', ?, ?, '', '', ?, ?, ?, ?)`),
		credential.ID, credential.Environment, credential.AccountID, credential.CodeDigest, credential.OwnerSeal,
		credential.DeviceName, credential.Purpose, stamp, grantTime(credential.ExpiresAt), seen, credential.SecretKind,
		credential.ClientName, credential.ClientVersion, credential.DeviceID); err != nil {
		return fmt.Errorf("record device credential: %w", err)
	}
	return nil
}

// ListDeviceCredentials returns the account's unrevoked, unexpired
// credentials, newest first.
func (database *Database) ListDeviceCredentials(ctx context.Context, environment, accountID string, now time.Time) ([]DeviceCredential, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT `+deviceCredentialColumns+`
		FROM user_device_credentials WHERE environment=? AND account_id=? AND revoked_at='' AND expires_at>?
		ORDER BY created_at DESC, id`), normalizePolicyEnvironment(environment), accountID, grantTime(now))
	if err != nil {
		return nil, fmt.Errorf("list device credentials: %w", err)
	}
	defer rows.Close()
	credentials := []DeviceCredential{}
	for rows.Next() {
		credential, err := scanDeviceCredential(rows)
		if err != nil {
			return nil, err
		}
		credentials = append(credentials, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list device credentials: %w", err)
	}
	return credentials, nil
}

// ListAllDeviceCredentials returns every account's unrevoked, unexpired
// credentials in the environment, newest first, for administrators.
func (database *Database) ListAllDeviceCredentials(ctx context.Context, environment string, now time.Time) ([]DeviceCredential, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT `+deviceCredentialColumns+`
		FROM user_device_credentials WHERE environment=? AND revoked_at='' AND expires_at>?
		ORDER BY created_at DESC, id`), normalizePolicyEnvironment(environment), grantTime(now))
	if err != nil {
		return nil, fmt.Errorf("list all device credentials: %w", err)
	}
	defer rows.Close()
	credentials := []DeviceCredential{}
	for rows.Next() {
		credential, err := scanDeviceCredential(rows)
		if err != nil {
			return nil, err
		}
		credentials = append(credentials, credential)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list all device credentials: %w", err)
	}
	return credentials, nil
}

// RevokeAnyDeviceCredential revokes one unrevoked, unexpired credential of
// any account (an administrator) and returns the account it belonged to, or
// false when there is none.
func (database *Database) RevokeAnyDeviceCredential(ctx context.Context, environment, id, reason string, now time.Time) (string, bool, error) {
	if !isUUID(id) || !validDeviceCredentialReason(reason) {
		return "", false, nil
	}
	stamp := grantTime(now)
	var account string
	err := database.sql.QueryRowContext(ctx, database.bind(`UPDATE user_device_credentials SET revoked_at=?, revoked_reason=?
		WHERE id=? AND environment=? AND revoked_at='' AND expires_at>? RETURNING account_id`),
		stamp, reason, strings.ToLower(id), normalizePolicyEnvironment(environment), stamp).Scan(&account)
	if errors.Is(err, sql.ErrNoRows) {
		return "", false, nil
	}
	if err != nil {
		return "", false, fmt.Errorf("revoke device credential: %w", err)
	}
	return account, true, nil
}

// DeviceCredentialByDigest returns the credential whose code digest is
// digest, revoked and expired ones included, and false when none matches.
func (database *Database) DeviceCredentialByDigest(ctx context.Context, environment, digest string) (DeviceCredential, bool, error) {
	if len(digest) != 64 || !isLowerHex(digest) {
		return DeviceCredential{}, false, nil
	}
	row := database.sql.QueryRowContext(ctx, database.bind(`SELECT `+deviceCredentialColumns+`
		FROM user_device_credentials WHERE code_digest=? AND environment=?`), digest, normalizePolicyEnvironment(environment))
	credential, err := scanDeviceCredential(row)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceCredential{}, false, nil
	}
	if err != nil {
		return DeviceCredential{}, false, err
	}
	return credential, true, nil
}

// RevokeDeviceCredential revokes one of the account's unrevoked, unexpired
// credentials and reports whether it did.
func (database *Database) RevokeDeviceCredential(ctx context.Context, environment, accountID, id, reason string, now time.Time) (bool, error) {
	if !isUUID(id) || !validDeviceCredentialReason(reason) {
		return false, nil
	}
	stamp := grantTime(now)
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE user_device_credentials SET revoked_at=?, revoked_reason=?
		WHERE id=? AND environment=? AND account_id=? AND revoked_at='' AND expires_at>?`),
		stamp, reason, strings.ToLower(id), normalizePolicyEnvironment(environment), accountID, stamp)
	if err != nil {
		return false, fmt.Errorf("revoke device credential: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return false, fmt.Errorf("revoke device credential: %w", err)
	}
	return affected > 0, nil
}

// RevokeAccountDeviceCredentials revokes every unrevoked credential of the
// account and ends its live pairings, in one transaction, and returns how
// many credentials it revoked.
func (database *Database) RevokeAccountDeviceCredentials(ctx context.Context, environment, accountID, reason string, now time.Time) (int64, error) {
	environment = normalizePolicyEnvironment(environment)
	if !validGrantAccount(accountID) || !validDeviceCredentialReason(reason) {
		return 0, ErrInvalidDeviceCredential
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, fmt.Errorf("begin account device credential revocation: %w", err)
	}
	defer tx.Rollback()
	if err := database.lockDeviceCredentials(ctx, tx, environment, accountID); err != nil {
		return 0, err
	}
	revoked, err := database.revokeAccountTx(ctx, tx, environment, accountID, reason, now)
	if err != nil {
		return 0, err
	}
	if err := tx.Commit(); err != nil {
		return 0, fmt.Errorf("commit account device credential revocation: %w", err)
	}
	return revoked, nil
}

// revokeAccountTx revokes every unrevoked credential of the account inside
// tx and ends the account's live pairings (a pending code, an approved
// QuickConnect pairing), so none of them can be redeemed into a credential
// this revocation never saw. The caller holds lockDeviceCredentials for the
// account, which RedeemDevicePairing and ApproveDevicePairing also take
// before they change a pairing: a redemption either commits first, and its
// credential is revoked here, or runs after and finds its pairing expired.
func (database *Database) revokeAccountTx(ctx context.Context, tx *sql.Tx, environment, accountID, reason string, now time.Time) (int64, error) {
	// Locked in id order first, as CreateDevicePairing's sweep does, so the
	// two never take the same lapsed rows in opposite orders.
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE device_pairings SET state=?
		WHERE id IN (SELECT id FROM device_pairings WHERE environment=? AND account_id=? AND state IN (?, ?)
			ORDER BY id FOR UPDATE)`),
		DevicePairingExpired, environment, accountID, DevicePairingPending, DevicePairingApproved); err != nil {
		return 0, fmt.Errorf("end account device pairings: %w", err)
	}
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE user_device_credentials SET revoked_at=?, revoked_reason=?
		WHERE environment=? AND account_id=? AND revoked_at=''`), grantTime(now), reason, environment, accountID)
	if err != nil {
		return 0, fmt.Errorf("revoke account device credentials: %w", err)
	}
	revoked, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("revoke account device credentials: %w", err)
	}
	return revoked, nil
}

// TouchDeviceCredential records a use at usedAt unless a later one is
// already recorded. Callers coalesce these writes.
func (database *Database) TouchDeviceCredential(ctx context.Context, id string, usedAt time.Time) error {
	stamp := grantTime(usedAt)
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE user_device_credentials SET last_used_at=?
		WHERE id=? AND last_used_at<?`), stamp, id, stamp); err != nil {
		return fmt.Errorf("record device credential use: %w", err)
	}
	return nil
}

// TouchIdleDeviceCredential records a use of a credential that expires after
// idle without use: it moves the expiry to usedAt plus idle. A revoked or
// already expired credential is never revived. Callers coalesce these writes.
func (database *Database) TouchIdleDeviceCredential(ctx context.Context, id string, usedAt time.Time, idle time.Duration) error {
	stamp := grantTime(usedAt)
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE user_device_credentials SET last_used_at=?, expires_at=?
		WHERE id=? AND last_used_at<? AND revoked_at='' AND expires_at>?`),
		stamp, grantTime(usedAt.Add(idle)), id, stamp, stamp); err != nil {
		return fmt.Errorf("record device credential use: %w", err)
	}
	return nil
}

// ObserveDeviceCredentialOwner records that the account's owner made an
// authenticated request at seenAt, which keeps its credentials within the
// owner revalidation window. Callers coalesce these writes.
func (database *Database) ObserveDeviceCredentialOwner(ctx context.Context, environment, accountID string, seenAt time.Time) error {
	stamp := grantTime(seenAt)
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE user_device_credentials SET owner_seen_at=?
		WHERE environment=? AND account_id=? AND revoked_at='' AND owner_seen_at<?`),
		stamp, normalizePolicyEnvironment(environment), accountID, stamp); err != nil {
		return fmt.Errorf("record device credential owner: %w", err)
	}
	return nil
}

// DeviceCredentialRetirementMargin is how long a retired credential's digest
// is remembered after the credential's own expiry.
const DeviceCredentialRetirementMargin = 30 * 24 * time.Hour

// retireDeviceCredentials remembers the digests of the account's revoked and
// expired credentials before their rows are purged, until each credential's
// expiry plus the margin, and drops retirements that have lapsed.
func (database *Database) retireDeviceCredentials(ctx context.Context, tx *sql.Tx, environment, accountID string, now time.Time) error {
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM user_device_credential_retirements
		WHERE environment=? AND expires_at<=?`), environment, grantTime(now)); err != nil {
		return fmt.Errorf("expire device credential retirements: %w", err)
	}
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT code_digest, expires_at FROM user_device_credentials
		WHERE environment=? AND account_id=? AND (revoked_at<>'' OR expires_at<=?)`), environment, accountID, grantTime(now))
	if err != nil {
		return fmt.Errorf("read retiring device credentials: %w", err)
	}
	type retiring struct {
		digest  string
		expires time.Time
	}
	var retire []retiring
	for rows.Next() {
		var digest, expiresAt string
		if err := rows.Scan(&digest, &expiresAt); err != nil {
			rows.Close()
			return fmt.Errorf("read retiring device credentials: %w", err)
		}
		expires, err := time.Parse(time.RFC3339, expiresAt)
		if err != nil {
			rows.Close()
			return fmt.Errorf("read retiring device credential expiry: %w", err)
		}
		retire = append(retire, retiring{digest: digest, expires: expires.Add(DeviceCredentialRetirementMargin)})
	}
	if err := rows.Close(); err != nil {
		return err
	}
	for _, item := range retire {
		if !item.expires.After(now) {
			continue
		}
		if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO user_device_credential_retirements
			(code_digest, environment, expires_at) VALUES (?, ?, ?) ON CONFLICT (environment, code_digest) DO NOTHING`),
			item.digest, environment, grantTime(item.expires)); err != nil {
			return fmt.Errorf("retire device credential: %w", err)
		}
	}
	return nil
}

// DeviceCredentialRetired reports whether digest belongs to a credential that
// was revoked or expired and whose row is gone: it is known, not a guess.
func (database *Database) DeviceCredentialRetired(ctx context.Context, environment, digest string, now time.Time) (bool, error) {
	if len(digest) != 64 || !isLowerHex(digest) {
		return false, nil
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM user_device_credential_retirements
		WHERE code_digest=? AND environment=? AND expires_at>?`), digest, normalizePolicyEnvironment(environment),
		grantTime(now)).Scan(&count); err != nil {
		return false, fmt.Errorf("read device credential retirement: %w", err)
	}
	return count > 0, nil
}

// logoutRevocationFault, when set by a test, fails a logout revocation after
// its token id is claimed and before the credentials are revoked.
var logoutRevocationFault func() error

// RevokeAccountOnLogout claims a back-channel logout token id (a digest)
// until replayUntil, revokes every unrevoked credential of the account and
// ends its live pairings, in one transaction: all commit or none does. claimed is false, and nothing
// changes, when the id was already claimed by a committed logout (a replay).
// A transaction that fails leaves no claim, so the identity provider's retry
// is not a replay. Lapsed ids are dropped first.
func (database *Database) RevokeAccountOnLogout(ctx context.Context, environment, tokenDigest string, replayUntil time.Time,
	accountID, reason string, now time.Time) (revoked int64, claimed bool, err error) {
	environment = normalizePolicyEnvironment(environment)
	if len(tokenDigest) != 64 || !isLowerHex(tokenDigest) || !replayUntil.After(now) ||
		!validGrantAccount(accountID) || !validDeviceCredentialReason(reason) {
		return 0, false, ErrInvalidDeviceCredential
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, fmt.Errorf("begin logout revocation: %w", err)
	}
	defer tx.Rollback()
	// The account lock comes first, as in every account credential write.
	if err := database.lockDeviceCredentials(ctx, tx, environment, accountID); err != nil {
		return 0, false, err
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM oidc_logout_token_ids
		WHERE environment=? AND expires_at<=?`), environment, grantTime(now)); err != nil {
		return 0, false, fmt.Errorf("expire logout token ids: %w", err)
	}
	inserted, err := tx.ExecContext(ctx, database.bind(`INSERT INTO oidc_logout_token_ids
		(token_digest, environment, expires_at) VALUES (?, ?, ?) ON CONFLICT (environment, token_digest) DO NOTHING`),
		tokenDigest, environment, grantTime(replayUntil))
	if err != nil {
		return 0, false, fmt.Errorf("record logout token id: %w", err)
	}
	if count, err := inserted.RowsAffected(); err != nil {
		return 0, false, fmt.Errorf("record logout token id: %w", err)
	} else if count != 1 {
		return 0, false, nil
	}
	if logoutRevocationFault != nil {
		if err := logoutRevocationFault(); err != nil {
			return 0, false, err
		}
	}
	if revoked, err = database.revokeAccountTx(ctx, tx, environment, accountID, reason, now); err != nil {
		return 0, false, err
	}
	if err := tx.Commit(); err != nil {
		return 0, false, fmt.Errorf("commit logout revocation: %w", err)
	}
	return revoked, true, nil
}

// lockDeviceCredentials serializes one account's credential writes: creation,
// so the limit holds, account-wide revocation, and pairing approval and
// redemption, so a revocation sees every credential its account's pairings
// could mint. It is the first lock each of those transactions takes, before
// any pairing or credential row, so they always lock in the same order.
func (database *Database) lockDeviceCredentials(ctx context.Context, tx *sql.Tx, environment, accountID string) error {
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended($1,0))`, "device-credentials:"+environment+":"+accountID); err != nil {
		return fmt.Errorf("lock device credentials: %w", err)
	}
	return nil
}

func scanDeviceCredential(row rowScanner) (DeviceCredential, error) {
	var credential DeviceCredential
	var createdAt, lastUsedAt, expiresAt, ownerSeenAt, revokedAt string
	if err := row.Scan(&credential.ID, &credential.Environment, &credential.AccountID, &credential.CodeDigest,
		&credential.OwnerSeal, &credential.DeviceName, &credential.Purpose, &createdAt, &lastUsedAt, &expiresAt,
		&ownerSeenAt, &revokedAt, &credential.RevokedReason, &credential.SecretKind, &credential.ClientName,
		&credential.ClientVersion, &credential.DeviceID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return DeviceCredential{}, err
		}
		return DeviceCredential{}, fmt.Errorf("read device credential: %w", err)
	}
	for _, field := range []struct {
		value  string
		target *time.Time
	}{{createdAt, &credential.CreatedAt}, {lastUsedAt, &credential.LastUsedAt}, {expiresAt, &credential.ExpiresAt},
		{ownerSeenAt, &credential.OwnerSeenAt}, {revokedAt, &credential.RevokedAt}} {
		if field.value == "" {
			continue
		}
		parsed, err := time.Parse(time.RFC3339, field.value)
		if err != nil {
			return DeviceCredential{}, fmt.Errorf("read device credential time: %w", err)
		}
		*field.target = parsed.UTC()
	}
	return credential, nil
}

func validDeviceCredential(credential DeviceCredential) bool {
	name := credential.DeviceName
	return isLowerUUID(credential.ID) && validGrantAccount(credential.AccountID) &&
		len(credential.CodeDigest) == 64 && isLowerHex(credential.CodeDigest) &&
		credential.OwnerSeal != "" && len(credential.OwnerSeal) <= 4096 &&
		(credential.Purpose == DeviceCredentialPurposeGeneral || credential.Purpose == DeviceCredentialPurposeDeoVR) &&
		(name != "" || credential.SecretKind == DeviceCredentialTokenSecret) &&
		strings.TrimSpace(name) == name && utf8.ValidString(name) && utf8.RuneCountInString(name) <= 100 &&
		(credential.SecretKind == DeviceCredentialUsernameCodeSecret || credential.SecretKind == DeviceCredentialTokenSecret &&
			credential.Purpose == DeviceCredentialPurposeGeneral) &&
		validDeviceClientField(credential.ClientName, 100) && validDeviceClientField(credential.ClientVersion, 64) &&
		validDeviceClientField(credential.DeviceID, 100)
}

// validDeviceClientField accepts an optional, trimmed, printable value of at
// most limit characters, as a player names its client or device.
func validDeviceClientField(value string, limit int) bool {
	if value == "" {
		return true
	}
	if strings.TrimSpace(value) != value || !utf8.ValidString(value) || utf8.RuneCountInString(value) > limit {
		return false
	}
	for _, character := range value {
		if character < 0x20 || character == 0x7f {
			return false
		}
	}
	return true
}

func validDeviceCredentialReason(reason string) bool {
	if reason == "" || len(reason) > 32 {
		return false
	}
	for _, character := range reason {
		if !(character >= 'a' && character <= 'z' || character == '_') {
			return false
		}
	}
	return true
}
