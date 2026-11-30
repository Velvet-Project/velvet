package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"time"
)

// Device download bounds. A preparing download is one whose package is still
// being made; a live one is preparing or ready and not yet expired.
const (
	MaxPreparingDeviceDownloadsPerAccount = 2
	MaxLiveDeviceDownloadsPerAccount      = 8
	MaxPreparingDeviceDownloads           = 8
)

var (
	ErrDeviceDownloadNotFound = errors.New("device download not found")
	ErrDeviceDownloadLimit    = errors.New("too many device downloads")
	ErrInvalidDeviceDownload  = errors.New("device download is invalid")
)

// DeviceDownload is a converted copy of one rendition packaged for one
// device. Its link works until ExpiresAt; the row stays until RetainUntil so
// the copy's offline playback grant can be refreshed. TokenDigest is the
// SHA-256 of the link's secret; the secret itself is never stored.
type DeviceDownload struct {
	ID, Environment, AccountID, InstallationID string
	LibraryID, SceneID, RenditionID            string
	RequestKey, SessionID, TokenDigest         string
	// The policy context the download was created under, so each fetch
	// through the link re-resolves the current policy.
	PolicySubject string
	PolicyRoles   []string
	DeviceClass   string
	// ContentSHA256 and SizeBytes identify the finished package; empty
	// until it is ready.
	ContentSHA256                                string
	SizeBytes                                    int64
	CreatedAt, ExpiresAt, RetainUntil, RevokedAt time.Time
}

// DeviceDownloadState is a device download with its session's status.
type DeviceDownloadState struct {
	Download DeviceDownload
	// SessionStatus is the package session's status, or "" when the
	// session is gone.
	SessionStatus string
}

const deviceDownloadColumns = `download.id,download.environment,download.account_id,download.installation_id,
	download.library_id,download.scene_id,download.rendition_id,download.request_key,download.session_id,
	download.token_digest,download.policy_subject,download.policy_roles,download.device_class,
	download.content_sha256,download.size_bytes,download.created_at,download.expires_at,download.retain_until,
	download.revoked_at,COALESCE(session.status,'')`

const deviceDownloadFrom = ` FROM device_downloads download
	LEFT JOIN playback_sessions session ON session.id=download.session_id AND session.purpose='download'`

func scanDeviceDownload(row rowScanner) (DeviceDownloadState, error) {
	var state DeviceDownloadState
	item := &state.Download
	var roles, created, expires, retain, revoked string
	err := row.Scan(&item.ID, &item.Environment, &item.AccountID, &item.InstallationID, &item.LibraryID,
		&item.SceneID, &item.RenditionID, &item.RequestKey, &item.SessionID, &item.TokenDigest,
		&item.PolicySubject, &roles, &item.DeviceClass, &item.ContentSHA256, &item.SizeBytes,
		&created, &expires, &retain, &revoked, &state.SessionStatus)
	if errors.Is(err, sql.ErrNoRows) {
		return DeviceDownloadState{}, ErrDeviceDownloadNotFound
	}
	if err != nil {
		return DeviceDownloadState{}, fmt.Errorf("read device download: %w", err)
	}
	if err := json.Unmarshal([]byte(roles), &item.PolicyRoles); err != nil {
		return DeviceDownloadState{}, fmt.Errorf("read device download roles: %w", err)
	}
	for _, field := range []struct {
		text   string
		target *time.Time
	}{{created, &item.CreatedAt}, {expires, &item.ExpiresAt}, {retain, &item.RetainUntil}, {revoked, &item.RevokedAt}} {
		if field.text == "" {
			continue
		}
		if *field.target, err = parseTime(field.text); err != nil {
			return DeviceDownloadState{}, err
		}
	}
	return state, nil
}

// ReserveDeviceDownload records a new device download before its package
// session exists, or reuses the account's live download for the same
// installation and request (it gets the new token digest, so earlier links
// stop working). reused reports which. A new download is refused with
// ErrDeviceDownloadLimit past the per-account and server bounds.
func (database *Database) ReserveDeviceDownload(ctx context.Context, download DeviceDownload, now time.Time) (DeviceDownloadState, bool, error) {
	download.Environment = normalizePolicyEnvironment(download.Environment)
	roles, err := json.Marshal(download.PolicyRoles)
	if err != nil || !isLowerUUID(download.ID) || !validGrantAccount(download.AccountID) ||
		!isLowerUUID(download.InstallationID) || !isUUID(download.LibraryID) ||
		!validGrantAccount(download.RequestKey) || !validGrantAccount(download.TokenDigest) ||
		!validGrantAccount(download.PolicySubject) || download.SceneID == "" || len(download.SceneID) > 64 ||
		download.RenditionID == "" || len(download.RenditionID) > 64 || len(download.DeviceClass) > 16 ||
		!download.ExpiresAt.After(now) || download.RetainUntil.Before(download.ExpiresAt) {
		return DeviceDownloadState{}, false, ErrInvalidDeviceDownload
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return DeviceDownloadState{}, false, fmt.Errorf("begin device download: %w", err)
	}
	defer tx.Rollback()
	// One lock for every account: creation is rare and the server bound
	// counts all of them.
	if _, err := tx.ExecContext(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('device-downloads',0))`); err != nil {
		return DeviceDownloadState{}, false, fmt.Errorf("lock device downloads: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`DELETE FROM device_downloads WHERE retain_until<=?`), grantTime(now)); err != nil {
		return DeviceDownloadState{}, false, fmt.Errorf("purge device downloads: %w", err)
	}
	live := ` AND download.revoked_at='' AND download.expires_at>? AND (download.session_id=''
		OR session.status IN ('pending','running','ready'))`
	existing, err := scanDeviceDownload(tx.QueryRowContext(ctx, database.bind(`SELECT `+deviceDownloadColumns+deviceDownloadFrom+`
		WHERE download.environment=? AND download.account_id=? AND download.installation_id=? AND download.request_key=?`+live+`
		ORDER BY download.created_at DESC LIMIT 1`), download.Environment, download.AccountID, download.InstallationID,
		download.RequestKey, grantTime(now)))
	if err == nil {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE device_downloads SET token_digest=? WHERE id=?`),
			download.TokenDigest, existing.Download.ID); err != nil {
			return DeviceDownloadState{}, false, fmt.Errorf("renew device download link: %w", err)
		}
		if err := tx.Commit(); err != nil {
			return DeviceDownloadState{}, false, fmt.Errorf("commit device download: %w", err)
		}
		existing.Download.TokenDigest = download.TokenDigest
		return existing, true, nil
	}
	if !errors.Is(err, ErrDeviceDownloadNotFound) {
		return DeviceDownloadState{}, false, err
	}
	preparing := ` AND download.revoked_at='' AND download.expires_at>? AND (download.session_id=''
		OR session.status IN ('pending','running'))`
	var accountPreparing, accountLive, serverPreparing int
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT
		(SELECT COUNT(*)`+deviceDownloadFrom+` WHERE download.environment=? AND download.account_id=?`+preparing+`),
		(SELECT COUNT(*)`+deviceDownloadFrom+` WHERE download.environment=? AND download.account_id=?`+live+`),
		(SELECT COUNT(*)`+deviceDownloadFrom+` WHERE TRUE`+preparing+`)`),
		download.Environment, download.AccountID, grantTime(now), download.Environment, download.AccountID, grantTime(now),
		grantTime(now)).Scan(&accountPreparing, &accountLive, &serverPreparing); err != nil {
		return DeviceDownloadState{}, false, fmt.Errorf("count device downloads: %w", err)
	}
	if accountPreparing >= MaxPreparingDeviceDownloadsPerAccount || accountLive >= MaxLiveDeviceDownloadsPerAccount ||
		serverPreparing >= MaxPreparingDeviceDownloads {
		return DeviceDownloadState{}, false, ErrDeviceDownloadLimit
	}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO device_downloads
		(id,environment,account_id,installation_id,library_id,scene_id,rendition_id,request_key,session_id,token_digest,
		 policy_subject,policy_roles,device_class,content_sha256,size_bytes,created_at,expires_at,retain_until,revoked_at)
		VALUES (?,?,?,?,?,?,?,?,'',?,?,?,?,'',0,?,?,?,'')`), download.ID, download.Environment, download.AccountID,
		download.InstallationID, download.LibraryID, download.SceneID, download.RenditionID, download.RequestKey,
		download.TokenDigest, download.PolicySubject, string(roles), download.DeviceClass, grantTime(now),
		grantTime(download.ExpiresAt), grantTime(download.RetainUntil)); err != nil {
		return DeviceDownloadState{}, false, fmt.Errorf("record device download: %w", err)
	}
	if err := tx.Commit(); err != nil {
		return DeviceDownloadState{}, false, fmt.Errorf("commit device download: %w", err)
	}
	download.SessionID, download.ContentSHA256, download.SizeBytes = "", "", 0
	download.CreatedAt = now.UTC().Truncate(time.Second)
	return DeviceDownloadState{Download: download}, false, nil
}

// AttachDeviceDownloadSession names the package session of a reserved
// download.
func (database *Database) AttachDeviceDownloadSession(ctx context.Context, id, sessionID string) error {
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE device_downloads SET session_id=?
		WHERE id=? AND session_id='' AND revoked_at=''`), sessionID, id)
	if err != nil {
		return fmt.Errorf("attach device download session: %w", err)
	}
	if changed, err := result.RowsAffected(); err != nil || changed != 1 {
		return ErrDeviceDownloadNotFound
	}
	return nil
}

// DiscardDeviceDownload removes a reservation whose package was never
// planned.
func (database *Database) DiscardDeviceDownload(ctx context.Context, id string) error {
	if _, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM device_downloads WHERE id=? AND session_id=''`), id); err != nil {
		return fmt.Errorf("discard device download: %w", err)
	}
	return nil
}

// DeviceDownload returns one of the account's downloads, revoked and
// expired ones included, until its row is retained no longer.
func (database *Database) DeviceDownload(ctx context.Context, environment, accountID, id string, now time.Time) (DeviceDownloadState, error) {
	if !isLowerUUID(id) || !validGrantAccount(accountID) {
		return DeviceDownloadState{}, ErrDeviceDownloadNotFound
	}
	return scanDeviceDownload(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+deviceDownloadColumns+deviceDownloadFrom+`
		WHERE download.id=? AND download.environment=? AND download.account_id=? AND download.retain_until>?`),
		id, normalizePolicyEnvironment(environment), accountID, grantTime(now)))
}

// DeviceDownloadByToken returns the unrevoked, unexpired download whose link
// secret has this digest.
func (database *Database) DeviceDownloadByToken(ctx context.Context, tokenDigest string, now time.Time) (DeviceDownloadState, error) {
	if !validGrantAccount(tokenDigest) {
		return DeviceDownloadState{}, ErrDeviceDownloadNotFound
	}
	return scanDeviceDownload(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+deviceDownloadColumns+deviceDownloadFrom+`
		WHERE download.token_digest=? AND download.revoked_at='' AND download.expires_at>?`), tokenDigest, grantTime(now)))
}

// SetDeviceDownloadContent records the finished package's identity once.
func (database *Database) SetDeviceDownloadContent(ctx context.Context, id, contentSHA256 string, sizeBytes int64) error {
	if !validGrantAccount(contentSHA256) || sizeBytes < 1 {
		return ErrInvalidDeviceDownload
	}
	if _, err := database.sql.ExecContext(ctx, database.bind(`UPDATE device_downloads SET content_sha256=?,size_bytes=?
		WHERE id=? AND content_sha256=''`), contentSHA256, sizeBytes, id); err != nil {
		return fmt.Errorf("record device download content: %w", err)
	}
	return nil
}

// DeviceDownloadRevocation selects downloads to end: one by id, one
// installation's, or (both empty) every download of the account.
type DeviceDownloadRevocation struct {
	Environment, AccountID, InstallationID, ID string
}

// RevokeDeviceDownloads ends the selected downloads' links and packages: the
// rows are marked revoked and their sessions revoked and expired, so the
// next cleanup removes the files. The row stays for grant refresh. It
// returns the ended package sessions.
func (database *Database) RevokeDeviceDownloads(ctx context.Context, revocation DeviceDownloadRevocation, now time.Time) ([]string, error) {
	environment := normalizePolicyEnvironment(revocation.Environment)
	if !validGrantAccount(revocation.AccountID) || revocation.InstallationID != "" && !isLowerUUID(revocation.InstallationID) ||
		revocation.ID != "" && !isLowerUUID(revocation.ID) {
		return nil, ErrInvalidDeviceDownload
	}
	query := `UPDATE device_downloads SET revoked_at=? WHERE environment=? AND account_id=? AND revoked_at=''`
	arguments := []any{grantTime(now), environment, revocation.AccountID}
	if revocation.ID != "" {
		query += ` AND id=?`
		arguments = append(arguments, revocation.ID)
	}
	if revocation.InstallationID != "" {
		query += ` AND installation_id=?`
		arguments = append(arguments, revocation.InstallationID)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin device download revocation: %w", err)
	}
	defer tx.Rollback()
	rows, err := tx.QueryContext(ctx, database.bind(query+` RETURNING session_id`), arguments...)
	if err != nil {
		return nil, fmt.Errorf("revoke device downloads: %w", err)
	}
	sessions := []string{}
	for rows.Next() {
		var session string
		if err := rows.Scan(&session); err != nil {
			rows.Close()
			return nil, fmt.Errorf("revoke device downloads: %w", err)
		}
		if session != "" {
			sessions = append(sessions, session)
		}
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("revoke device downloads: %w", err)
	}
	for _, session := range sessions {
		if _, err := tx.ExecContext(ctx, database.bind(`UPDATE playback_sessions SET status='revoked',expires_at=?,updated_at=?
			WHERE id=? AND purpose='download'`), formatTime(now), formatTime(now), session); err != nil {
			return nil, fmt.Errorf("end device download package: %w", err)
		}
	}
	if err := tx.Commit(); err != nil {
		return nil, fmt.Errorf("commit device download revocation: %w", err)
	}
	return sessions, nil
}
