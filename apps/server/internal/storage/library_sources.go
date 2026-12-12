package storage

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"github.com/Velvet-Project/velvet-server/internal/sourceroot"
	"path/filepath"
	"strings"
	"time"
)

type LibrarySourceKind string

const (
	LibrarySourceKindFilesystem  LibrarySourceKind = "filesystem"
	LibrarySourceKindNetwork     LibrarySourceKind = "network"
	LibrarySourceKindObjectStore LibrarySourceKind = "object_store"
)

var (
	ErrInvalidLibrarySource  = errors.New("invalid library source")
	ErrLibrarySourceConflict = errors.New("library source already exists")
	ErrLibrarySourceNotFound = errors.New("library source not found")
	ErrLibrarySourceManaged  = errors.New("library source is system-managed")
)

type LibrarySource struct {
	Organization  *SourceOrganization
	ID            string
	LibraryID     string
	Name          string
	Kind          LibrarySourceKind
	Locator       string
	Enabled       bool
	Writable      bool
	SystemManaged bool
	// VRLibrary is the administrator's "VR library" setting: every file in
	// the source with a VR-shaped frame is VR. Off by default.
	VRLibrary   bool
	ContentType string
	CreatedAt   time.Time
	UpdatedAt   time.Time
	// DisabledReason says why Velvet disabled the source itself
	// (SourceDisabledUnresolvedLocator), or is empty.
	DisabledReason string
}

// SourceDisabledUnresolvedLocator is the reason Velvet disables a filesystem
// source whose locator is not an absolute local path.
const SourceDisabledUnresolvedLocator = "unresolved_locator"

// ErrLibrarySourceUnresolved refuses an enabled filesystem source whose
// locator is not an absolute local path.
var ErrLibrarySourceUnresolved = fmt.Errorf("%w: an enabled filesystem source needs an absolute local path",
	ErrInvalidLibrarySource)

type CreateLibrarySourceParams struct {
	Organization  *SourceOrganization
	LibraryID     string
	Name          string
	Kind          LibrarySourceKind
	Locator       string
	Enabled       bool
	Writable      bool
	SystemManaged bool
	ContentType   string
	VRLibrary     bool
}

func (database *Database) CreateLibrarySource(ctx context.Context, params CreateLibrarySourceParams) (LibrarySource, error) {
	if strings.TrimSpace(params.LibraryID) == "" {
		params.LibraryID = DefaultLibraryID
	}
	params.Name = strings.TrimSpace(params.Name)
	params.Locator = strings.TrimSpace(params.Locator)
	if params.ContentType == "" {
		params.ContentType = "mixed"
	}
	if err := validateNewLibrarySource(params); err != nil {
		return LibrarySource{}, err
	}
	if err := validateEnabledLibrarySource(params); err != nil {
		return LibrarySource{}, err
	}

	id, err := newUUID()
	if err != nil {
		return LibrarySource{}, fmt.Errorf("create library source identifier: %w", err)
	}
	now := time.Now().UTC()
	source := LibrarySource{
		ID:            id,
		LibraryID:     params.LibraryID,
		Name:          params.Name,
		Kind:          params.Kind,
		Locator:       params.Locator,
		Enabled:       params.Enabled,
		Writable:      params.Writable,
		SystemManaged: params.SystemManaged,
		VRLibrary:     params.VRLibrary, ContentType: params.ContentType, Organization: params.Organization,
		CreatedAt: now,
		UpdatedAt: now,
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return LibrarySource{}, fmt.Errorf("begin create library source: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	var libraryExists int
	if err := transaction.QueryRowContext(ctx, database.bind("SELECT COUNT(*) FROM libraries WHERE id = ?"), params.LibraryID).Scan(&libraryExists); err != nil {
		return LibrarySource{}, fmt.Errorf("check source library: %w", err)
	}
	if libraryExists == 0 {
		return LibrarySource{}, ErrLibraryNotFound
	}
	organization, err := database.encodeSourceOrganization(ctx, transaction, params)
	if err != nil {
		return LibrarySource{}, err
	}
	_, err = transaction.ExecContext(ctx, database.bind(`INSERT INTO library_sources
		(id, name, name_key, kind, locator, locator_hash, enabled, writable, system_managed, vr_library, content_type, organization_json, created_at, updated_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, COALESCE(?, '{}'), ?, ?)`),
		source.ID,
		source.Name,
		strings.ToLower(source.Name),
		source.Kind,
		source.Locator,
		hashLocator(source.Locator),
		source.Enabled,
		source.Writable,
		source.SystemManaged,
		source.VRLibrary, source.ContentType, organization,
		source.CreatedAt.Format(time.RFC3339Nano),
		source.UpdatedAt.Format(time.RFC3339Nano),
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return LibrarySource{}, ErrLibrarySourceConflict
		}
		return LibrarySource{}, fmt.Errorf("create library source: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO library_source_memberships
		(library_id, source_id) VALUES (?, ?)`), source.LibraryID, source.ID); err != nil {
		return LibrarySource{}, fmt.Errorf("attach library source: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return LibrarySource{}, fmt.Errorf("commit library source: %w", err)
	}
	return source, nil
}

func (database *Database) GetLibrarySource(ctx context.Context, id string) (LibrarySource, error) {
	if strings.TrimSpace(id) == "" {
		return LibrarySource{}, ErrLibrarySourceNotFound
	}
	source, err := scanLibrarySource(database.sql.QueryRowContext(ctx, database.bind(`SELECT s.id, m.library_id, s.name, s.kind, s.locator, s.enabled, s.writable, s.system_managed, s.vr_library, s.content_type, s.organization_json, s.created_at, s.updated_at, COALESCE(s.disabled_reason, '')
		FROM library_sources s JOIN library_source_memberships m ON m.source_id = s.id WHERE s.id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return LibrarySource{}, ErrLibrarySourceNotFound
	}
	if err != nil {
		return LibrarySource{}, fmt.Errorf("get library source: %w", err)
	}
	return source, nil
}

func (database *Database) UpdateLibrarySource(ctx context.Context, id string, params CreateLibrarySourceParams) (LibrarySource, error) {
	existing, err := database.GetLibrarySource(ctx, id)
	if err != nil {
		return LibrarySource{}, err
	}
	if existing.SystemManaged {
		return LibrarySource{}, ErrLibrarySourceManaged
	}
	if strings.TrimSpace(params.LibraryID) == "" {
		params.LibraryID = existing.LibraryID
	}
	if params.LibraryID != existing.LibraryID {
		return LibrarySource{}, fmt.Errorf("%w: source cannot move between libraries", ErrInvalidLibrarySource)
	}
	params.Name = strings.TrimSpace(params.Name)
	params.Locator = strings.TrimSpace(params.Locator)
	if strings.TrimSpace(id) == "" {
		return LibrarySource{}, ErrLibrarySourceNotFound
	}
	if err := validateLibrarySource(params); err != nil {
		return LibrarySource{}, err
	}
	// A locator saved before relative ones were refused may stay as it is,
	// but only on a disabled source.
	if params.Locator != existing.Locator || params.Kind != existing.Kind {
		if err := validateNewLibrarySource(params); err != nil {
			return LibrarySource{}, err
		}
	}
	if err := validateEnabledLibrarySource(params); err != nil {
		return LibrarySource{}, err
	}
	if updateSourceAfterRead != nil {
		updateSourceAfterRead()
	}
	updatedAt := time.Now().UTC()
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return LibrarySource{}, fmt.Errorf("begin library source update: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	// What it is now, read under the lock this update takes anyway, decides:
	// enabling clears the reason Velvet disabled
	// it; enabling one it disabled for its locator reopens the work that
	// waited for it; enabling one disabled otherwise resumes its waits.
	wasEnabled, currentReason, err := database.lockLibrarySourceTx(ctx, transaction, id)
	if err != nil {
		return LibrarySource{}, err
	}
	disabledReason := currentReason
	if params.Enabled {
		disabledReason = ""
	}
	reopen := params.Enabled && currentReason == SourceDisabledUnresolvedLocator
	resume := params.Enabled && !wasEnabled && !reopen
	organization, err := database.encodeSourceOrganization(ctx, transaction, params)
	if err != nil {
		return LibrarySource{}, err
	}
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE library_sources SET
		name = ?, name_key = ?, kind = ?, locator = ?, locator_hash = ?, enabled = ?, writable = ?, vr_library = ?, content_type = COALESCE(NULLIF(?, ''), content_type), organization_json=COALESCE(?,organization_json), updated_at = ?,
		disabled_reason = ?
		WHERE id = ? AND system_managed = FALSE`),
		params.Name,
		strings.ToLower(params.Name),
		params.Kind,
		params.Locator,
		hashLocator(params.Locator),
		params.Enabled,
		params.Writable,
		params.VRLibrary, params.ContentType, organization,
		updatedAt.Format(time.RFC3339Nano),
		nullableString(disabledReason),
		id,
	)
	if err != nil {
		if isUniqueConstraintError(err) {
			return LibrarySource{}, ErrLibrarySourceConflict
		}
		return LibrarySource{}, fmt.Errorf("update library source: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return LibrarySource{}, fmt.Errorf("read updated library source count: %w", err)
	}
	if affected != 0 && reopen {
		if err := database.reopenHeldSourceWork(ctx, transaction, id, updatedAt); err != nil {
			return LibrarySource{}, err
		}
	}
	if err := transaction.Commit(); err != nil {
		return LibrarySource{}, fmt.Errorf("commit library source update: %w", err)
	}
	if affected != 0 && (resume || reopen) {
		// Whyever it was disabled, what waited for it runs again,
		// counters as they were; saving a source that
		// was already enabled resumes nothing. Once the enable has committed,
		// each wait is queued in its own short transaction, so the source row
		// is not held for all of them; what this misses, the sweep queues.
		database.resumeSourceWaits(ctx, id)
	}
	if affected == 0 {
		current, getErr := database.GetLibrarySource(ctx, id)
		if getErr != nil {
			return LibrarySource{}, getErr
		}
		if current.SystemManaged {
			return LibrarySource{}, ErrLibrarySourceManaged
		}
		return LibrarySource{}, ErrLibrarySourceNotFound
	}
	return database.GetLibrarySource(ctx, id)
}

func (database *Database) DeleteLibrarySource(ctx context.Context, id string) error {
	if strings.TrimSpace(id) == "" {
		return ErrLibrarySourceNotFound
	}
	source, err := database.GetLibrarySource(ctx, id)
	if err != nil {
		return err
	}
	if source.SystemManaged {
		return ErrLibrarySourceManaged
	}
	result, err := database.sql.ExecContext(ctx, database.bind("DELETE FROM library_sources WHERE id = ? AND system_managed = FALSE"), id)
	if err != nil {
		return fmt.Errorf("delete library source: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read deleted library source count: %w", err)
	}
	if affected == 0 {
		current, getErr := database.GetLibrarySource(ctx, id)
		if getErr != nil {
			return getErr
		}
		if current.SystemManaged {
			return ErrLibrarySourceManaged
		}
		return ErrLibrarySourceNotFound
	}
	return nil
}

func (database *Database) ListLibrarySources(ctx context.Context) ([]LibrarySource, error) {
	return database.listLibrarySources(ctx, "", nil)
}

func (database *Database) ListLibrarySourcesByLibrary(ctx context.Context, libraryID string) ([]LibrarySource, error) {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return nil, err
	}
	return database.listLibrarySources(ctx, " WHERE m.library_id = ?", []any{libraryID})
}

func (database *Database) listLibrarySources(ctx context.Context, where string, args []any) ([]LibrarySource, error) {
	query := `SELECT s.id, m.library_id, s.name, s.kind, s.locator, s.enabled, s.writable, s.system_managed, s.vr_library, s.content_type, s.organization_json, s.created_at, s.updated_at, COALESCE(s.disabled_reason, '')
		FROM library_sources s JOIN library_source_memberships m ON m.source_id = s.id` + where + ` ORDER BY s.created_at, s.id`
	rows, err := database.sql.QueryContext(ctx, database.bind(query), args...)
	if err != nil {
		return nil, fmt.Errorf("list library sources: %w", err)
	}
	defer rows.Close()

	sources := make([]LibrarySource, 0)
	for rows.Next() {
		source, err := scanLibrarySource(rows)
		if err != nil {
			return nil, err
		}
		sources = append(sources, source)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate library sources: %w", err)
	}
	return sources, nil
}

func validateLibrarySource(params CreateLibrarySourceParams) error {
	switch params.ContentType {
	case "", "mixed", "scene", "film", "gallery":
	default:
		return fmt.Errorf("%w: unsupported location content type", ErrInvalidLibrarySource)
	}
	if strings.TrimSpace(params.LibraryID) == "" {
		return fmt.Errorf("%w: library identifier is required", ErrInvalidLibrarySource)
	}
	if params.Name == "" || len(params.Name) > 120 {
		return fmt.Errorf("%w: name must contain 1 to 120 characters", ErrInvalidLibrarySource)
	}
	if params.Locator == "" || len(params.Locator) > 4096 {
		return fmt.Errorf("%w: locator must contain 1 to 4096 characters", ErrInvalidLibrarySource)
	}
	switch params.Kind {
	case LibrarySourceKindFilesystem, LibrarySourceKindNetwork, LibrarySourceKindObjectStore:
		return nil
	default:
		return fmt.Errorf("%w: unsupported kind", ErrInvalidLibrarySource)
	}
}

// validateNewLibrarySource validates a source being created, or whose
// locator is changing: a filesystem locator must be an absolute path or a URL,
// since a relative path would depend on the server's working directory.
func validateNewLibrarySource(params CreateLibrarySourceParams) error {
	if err := validateLibrarySource(params); err != nil {
		return err
	}
	if params.Kind == LibrarySourceKindFilesystem && relativeFilesystemLocator(params.Locator) {
		return fmt.Errorf("%w: a filesystem locator must be an absolute path or a URL", ErrInvalidLibrarySource)
	}
	return nil
}

// validateEnabledLibrarySource refuses an enabled filesystem source whose
// locator is not an absolute local path (relative, or a URL): Velvet reads
// such a source nowhere, so it stays disabled until it has one.
func validateEnabledLibrarySource(params CreateLibrarySourceParams) error {
	if params.Enabled && params.Kind == LibrarySourceKindFilesystem && !sourceroot.Resolved(params.Locator) {
		return ErrLibrarySourceUnresolved
	}
	return nil
}

func relativeFilesystemLocator(locator string) bool {
	return !filepath.IsAbs(locator) && !strings.Contains(locator, "://")
}

// underBase puts a relative locator under base with exactly one separator and
// every component kept as written: never cleaned, since ".." after a symlink
// means that link's parent.
func underBase(base, locator string) string {
	return strings.TrimRight(base, string(filepath.Separator)) + string(filepath.Separator) + locator
}

// SourceLocatorChange is one locator AbsolutizeRelativeSourceLocators
// rewrote, or could not (Err).
type SourceLocatorChange struct {
	SourceID string
	From     string
	To       string
	Err      error
}

// RelativeSourceLocators lists the filesystem sources saved with a relative
// locator, which are not inspected until each is given an absolute path or an
// operator names the base they were relative to.
func (database *Database) RelativeSourceLocators(ctx context.Context) ([]SourceLocatorChange, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(
		`SELECT id, locator FROM library_sources WHERE kind = ? ORDER BY id`), LibrarySourceKindFilesystem)
	if err != nil {
		return nil, fmt.Errorf("list source locators: %w", err)
	}
	return collectRelativeSourceLocators(rows)
}

// sourceLocatorRows is the part of *sql.Rows collectRelativeSourceLocators reads.
type sourceLocatorRows interface {
	Next() bool
	Scan(...any) error
	Err() error
	Close() error
}

// collectRelativeSourceLocators reads every row, and fails rather than
// return a prefix when iteration stops early.
func collectRelativeSourceLocators(rows sourceLocatorRows) ([]SourceLocatorChange, error) {
	defer func() { _ = rows.Close() }()
	var relative []SourceLocatorChange
	for rows.Next() {
		var source SourceLocatorChange
		if err := rows.Scan(&source.SourceID, &source.From); err != nil {
			return nil, fmt.Errorf("scan source locator: %w", err)
		}
		if relativeFilesystemLocator(source.From) {
			relative = append(relative, source)
		}
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list source locators: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close source locators: %w", err)
	}
	return relative, nil
}

// AbsolutizeRelativeSourceLocators rewrites each filesystem source whose
// locator is a relative path to that path joined to base, the absolute
// directory an operator names as the one those locators were relative to
// (VELVET_LEGACY_SOURCE_BASE). A row whose
// new locator collides with another source is left as it is and reported
// with Err.
func (database *Database) AbsolutizeRelativeSourceLocators(ctx context.Context, base string) ([]SourceLocatorChange, error) {
	if !filepath.IsAbs(base) {
		return nil, fmt.Errorf("make source locators absolute: base %q is not absolute", base)
	}
	changes, err := database.RelativeSourceLocators(ctx)
	if err != nil {
		return nil, err
	}
	// Only sources Velvet disabled for their locators: one an administrator
	// disabled is left alone.
	held, err := database.sourcesDisabledForTheirLocators(ctx)
	if err != nil {
		return nil, err
	}
	kept := changes[:0]
	for _, change := range changes {
		if held[change.SourceID] {
			kept = append(kept, change)
		}
	}
	changes = kept
	for index := range changes {
		changes[index].To = underBase(base, changes[index].From)
	}
	now := time.Now().UTC()
	for index, change := range changes {
		taken, err := database.convertSourceLocator(ctx, change, now)
		if taken != nil {
			changes[index].Err = taken
			continue
		}
		if err != nil {
			return changes, err
		}
	}
	return changes, nil
}

// ErrSourceLocatorChanged reports a source left unconverted because it
// changed after it was listed for conversion.
var ErrSourceLocatorChanged = errors.New("the source changed after it was listed for conversion")

// sourcesDisabledForTheirLocators are the sources Velvet disabled because
// their locators are not absolute local paths.
func (database *Database) sourcesDisabledForTheirLocators(ctx context.Context) (map[string]bool, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id FROM library_sources WHERE disabled_reason = ?`),
		SourceDisabledUnresolvedLocator)
	if err != nil {
		return nil, fmt.Errorf("list sources disabled for their locators: %w", err)
	}
	defer rows.Close()
	held := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			return nil, fmt.Errorf("scan source disabled for its locator: %w", err)
		}
		held[id] = true
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("list sources disabled for their locators: %w", err)
	}
	return held, nil
}

// convertSourceLocator makes one source absolute in one transaction:
// its locator is rewritten, a source Velvet had
// disabled for its locator is enabled again, and the work that waited for it
// is reopened (reopenHeldSourceWork). Only another source's locator (a
// unique-constraint violation) is reported as taken; any other failure is
// err, with nothing changed.
func (database *Database) convertSourceLocator(ctx context.Context, change SourceLocatorChange, now time.Time) (
	taken error, err error) {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin source locator conversion: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE library_sources SET locator = ?,
		locator_hash = ?, updated_at = ?, enabled = TRUE, disabled_reason = NULL
		WHERE id = ? AND locator = ? AND disabled_reason = ?`), change.To, hashLocator(change.To),
		now.Format(time.RFC3339Nano), change.SourceID, change.From, SourceDisabledUnresolvedLocator)
	if err != nil {
		if isUniqueConstraintError(err) {
			return err, nil
		}
		return nil, fmt.Errorf("convert locator of source %s: %w", change.SourceID, err)
	}
	if count, err := result.RowsAffected(); err != nil {
		return nil, fmt.Errorf("convert locator of source %s: %w", change.SourceID, err)
	} else if count != 1 {
		// It changed since it was listed (enabled, given a locator, or
		// disabled by an administrator): left as it now is, nothing reopened.
		return ErrSourceLocatorChanged, nil
	}
	if err := database.reopenHeldSourceWork(ctx, transaction, change.SourceID, now); err != nil {
		return nil, err
	}
	if err := transaction.Commit(); err != nil {
		return nil, fmt.Errorf("commit source locator conversion: %w", err)
	}
	// Its waits resume with their counters, as an enable's do.
	database.resumeSourceWaits(ctx, change.SourceID)
	return nil, nil
}

// reopenHeldSourceWork reopens, in the caller's transaction, what a source
// Velvet disabled for its locator held back, for its files and for the archive
// members in them. Its inspections that
// failed as invalid_location are queued again with their attempts reset. Its
// generated assets that failed for it (source_unavailable or
// software_generation_failed) get their attempts reset, their reopen count
// raised (so repair keys derived from attempts are new), and a repair job
// queued at once whatever their kind, so no walk has to notice them. Its waits
// (source_disabled, no_readable_copy) are not reset here; they are resumed
// with their counters after the commit. Enabling such a source and converting
// it share this.
func (database *Database) reopenHeldSourceWork(ctx context.Context, transaction *sql.Tx, sourceID string,
	now time.Time) error {
	if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE media_inspections SET status = ?,
		attempt_count = 0, error_code = NULL, error_message = NULL, retry_after = NULL, started_at = NULL,
		inspected_at = NULL, updated_at = ? WHERE error_code = ? AND status IN (?, ?) AND `+sourceBlobsSQL),
		InspectionPending, formatTime(now), "invalid_location", InspectionFailed, InspectionPending,
		sourceID, sourceID); err != nil {
		return fmt.Errorf("requeue inspections of source %s: %w", sourceID, err)
	}
	// Only the failures this reopen is for have their attempts reset; the
	// waits (source_disabled, no_readable_copy) spent none and are resumed
	// with their counters after the commit (resumeSourceWaits).
	return database.requeueSourceAssetsTx(ctx, transaction, sourceID, sourceBlobsSQL, []string{"source_unavailable",
		"software_generation_failed"}, true, now)
}

// resumeSourceWaits queues again, after the enable that ended its waits has
// committed, the generated assets that waited for a source while it was
// disabled, whyever it was (source_disabled: no attempt was spent), for the
// blobs it has a usable copy of, each in its own transaction with the
// sweep's locks and checks (requeueSourceWait), at most
// sourceWaitResumePages pages of 200.
// Errors and the rest are left to the source wait sweep. Inspections need
// nothing: a disabled source's are never claimed, so they are still pending.
func (database *Database) resumeSourceWaits(ctx context.Context, sourceID string) {
	after := ""
	for page := 0; page < sourceWaitResumePages; page++ {
		rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT ga.id FROM generated_assets ga
			WHERE `+sourceWaitSQL+` AND ga.id > ? AND `+sourceAvailableBlobsSQL+`
			ORDER BY ga.id LIMIT 200`), after, sourceID, sourceID)
		if err != nil {
			return
		}
		var ids []string
		for rows.Next() {
			var id string
			if rows.Scan(&id) == nil {
				ids = append(ids, id)
			}
		}
		_ = rows.Close()
		for _, id := range ids {
			if _, err := database.requeueSourceWait(ctx, id); err != nil {
				return
			}
		}
		if len(ids) < 200 {
			return
		}
		after = ids[len(ids)-1]
	}
}

// sourceWaitResumePages bounds an enable's own resume; the sweep does the rest.
const sourceWaitResumePages = 5

// lockLibrarySourceTx locks a source row for the transaction (FOR UPDATE) and reads
// whether it is enabled and why it was disabled.
// A missing row reads as enabled with no reason, so nothing is reopened for
// it.
func (database *Database) lockLibrarySourceTx(ctx context.Context, transaction *sql.Tx, id string) (bool, string, error) {
	lock := " FOR UPDATE"
	var enabled bool
	var reason string
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT enabled, COALESCE(disabled_reason, '')
		FROM library_sources WHERE id = ?`+lock), id).Scan(&enabled, &reason)
	if errors.Is(err, sql.ErrNoRows) {
		return true, "", nil
	}
	if err != nil {
		return false, "", fmt.Errorf("read library source: %w", err)
	}
	return enabled, reason, nil
}

// sourceBlobsSQL selects a source's blobs: its files and its archives' members.
const sourceBlobsSQL = `(blob_id IN (SELECT blob_id FROM file_locations WHERE source_id = ?)
	OR blob_id IN (SELECT member_blob_id FROM archive_image_locations WHERE source_id = ?))`

// sourceAvailableBlobsSQL selects the blobs a source has a usable copy of,
// as a claim reads one (usableFileCopySQL, usableArchiveCopySQL: a member
// counts only while its archive file is available too).
const sourceAvailableBlobsSQL = `(blob_id IN (SELECT fl.blob_id FROM file_locations fl
		JOIN library_sources ls ON ls.id = fl.source_id WHERE fl.source_id = ? AND ` + usableFileCopySQL + `)
	OR blob_id IN (SELECT ail.member_blob_id FROM archive_image_locations ail
		JOIN file_locations fl ON fl.id = ail.archive_location_id JOIN library_sources ls ON ls.id = ail.source_id
		WHERE ail.source_id = ? AND ` + usableArchiveCopySQL + `))`

// requeueAfterList, when set by a test, runs after requeueSourceAssetsTx
// lists the assets it queues, with their ids, before it queues any.
var requeueAfterList func(ids []string)

// requeueSourceAssetsTx queues a repair job at once, under a fresh key, for
// each generated asset of a source's blobs (blobsSQL) that failed with one of
// codes; with reopened, it also resets their attempts and raises their
// reopen count. Each asset is locked and read again first (the source is
// already locked: one order, sources then assets), and one that is no longer
// that failure (a repair walk queued it meanwhile) is skipped, not an error.
// A seek manifest whose sprite is not ready is
// left stale: its sprite's completion and the repair walk repair a stale
// manifest whatever its attempts.
func (database *Database) requeueSourceAssetsTx(ctx context.Context, transaction *sql.Tx, sourceID, blobsSQL string,
	codes []string, reopened bool, now time.Time) error {
	placeholders := strings.TrimSuffix(strings.Repeat("?, ", len(codes)), ", ")
	args := []any{GeneratedAssetFailed}
	for _, code := range codes {
		args = append(args, code)
	}
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT id, library_id FROM generated_assets
		WHERE status = ? AND error_code IN (`+placeholders+`) AND `+blobsSQL+` ORDER BY id`),
		append(args, sourceID, sourceID)...)
	if err != nil {
		return fmt.Errorf("list generated assets of source %s: %w", sourceID, err)
	}
	type heldAsset struct{ id, libraryID string }
	var held []heldAsset
	for rows.Next() {
		var asset heldAsset
		if err := rows.Scan(&asset.id, &asset.libraryID); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan generated asset of source %s: %w", sourceID, err)
		}
		held = append(held, asset)
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return fmt.Errorf("list generated assets of source %s: %w", sourceID, err)
	}
	if err := rows.Close(); err != nil {
		return err
	}
	if requeueAfterList != nil {
		ids := make([]string, 0, len(held))
		for _, asset := range held {
			ids = append(ids, asset.id)
		}
		requeueAfterList(ids)
	}
	key := fmt.Sprintf("source-reopen-%s-%d", sourceID, now.UnixNano())
	lock := " FOR UPDATE"
	for _, held := range held {
		asset, err := scanGeneratedAsset(transaction.QueryRowContext(ctx, database.bind(`SELECT `+generatedAssetColumns+
			` FROM generated_assets WHERE id=?`+lock), held.id))
		if err != nil {
			return fmt.Errorf("get generated asset %s: %w", held.id, err)
		}
		if asset.Status != string(GeneratedAssetFailed) {
			continue // queued meanwhile: nothing to do
		}
		listed := false
		for _, code := range codes {
			listed = listed || asset.Error.Code == code
		}
		if !listed {
			continue // it failed again for another reason meanwhile
		}
		if reopened {
			if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE generated_assets SET attempt_count = 0,
				retry_after = NULL, reopen_count = COALESCE(reopen_count, 0) + 1 WHERE id = ?`), held.id); err != nil {
				return fmt.Errorf("reset generated asset %s: %w", held.id, err)
			}
		}
		if err := database.resumeHeldAssetTx(ctx, transaction, asset, key, now); err != nil {
			return err
		}
	}
	return nil
}

// DisableUnresolvedSources disables, in one transaction, every enabled
// filesystem source whose locator is not an absolute local path (relative,
// or a URL), recording SourceDisabledUnresolvedLocator. A disabled source is
// read nowhere: not scanned, inspected, generated from, played or probed. It
// returns every such source, already disabled ones included, so startup can
// name them.
func (database *Database) DisableUnresolvedSources(ctx context.Context) ([]SourceLocatorChange, error) {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return nil, fmt.Errorf("begin disabling unresolved sources: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	rows, err := transaction.QueryContext(ctx, database.bind(`SELECT id, locator, enabled FROM library_sources
		WHERE kind = ? AND system_managed = FALSE ORDER BY id`), LibrarySourceKindFilesystem)
	if err != nil {
		return nil, fmt.Errorf("list source locators: %w", err)
	}
	var unresolved []SourceLocatorChange
	var enabled []string
	for rows.Next() {
		var source SourceLocatorChange
		var isEnabled bool
		if err := rows.Scan(&source.SourceID, &source.From, &isEnabled); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan source locator: %w", err)
		}
		if !sourceroot.Resolved(source.From) {
			unresolved = append(unresolved, source)
			if isEnabled {
				enabled = append(enabled, source.SourceID)
			}
		}
	}
	if err := rows.Err(); err != nil {
		_ = rows.Close()
		return nil, fmt.Errorf("list source locators: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, err
	}
	now := time.Now().UTC().Format(time.RFC3339Nano)
	for _, id := range enabled {
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE library_sources SET enabled = ?,
			disabled_reason = ?, updated_at = ? WHERE id = ?`), false, SourceDisabledUnresolvedLocator, now,
			id); err != nil {
			return nil, fmt.Errorf("disable source %s: %w", id, err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return nil, fmt.Errorf("commit disabling unresolved sources: %w", err)
	}
	return unresolved, nil
}

type rowScanner interface {
	Scan(dest ...any) error
}

func scanLibrarySource(row rowScanner) (LibrarySource, error) {
	var source LibrarySource
	var createdAt, updatedAt, organization string
	if err := row.Scan(&source.ID, &source.LibraryID, &source.Name, &source.Kind, &source.Locator, &source.Enabled, &source.Writable, &source.SystemManaged, &source.VRLibrary, &source.ContentType, &organization, &createdAt, &updatedAt, &source.DisabledReason); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return LibrarySource{}, err
		}
		return LibrarySource{}, fmt.Errorf("scan library source: %w", err)
	}
	if organization != "{}" {
		if err := json.Unmarshal([]byte(organization), &source.Organization); err != nil {
			return LibrarySource{}, fmt.Errorf("decode source organization: %w", err)
		}
	}
	var err error
	source.CreatedAt, err = time.Parse(time.RFC3339Nano, createdAt)
	if err != nil {
		return LibrarySource{}, fmt.Errorf("parse library source created time: %w", err)
	}
	source.UpdatedAt, err = time.Parse(time.RFC3339Nano, updatedAt)
	if err != nil {
		return LibrarySource{}, fmt.Errorf("parse library source updated time: %w", err)
	}
	return source, nil
}

func hashLocator(locator string) string {
	hash := sha256.Sum256([]byte(locator))
	return hex.EncodeToString(hash[:])
}

func isUniqueConstraintError(err error) bool {
	message := strings.ToLower(err.Error())
	return strings.Contains(message, "unique constraint") || strings.Contains(message, "duplicate entry")
}

func newUUID() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	value[6] = (value[6] & 0x0f) | 0x40
	value[8] = (value[8] & 0x3f) | 0x80
	return formatUUID(value), nil
}

func newUUIDv7() (string, error) {
	var value [16]byte
	if _, err := rand.Read(value[:]); err != nil {
		return "", err
	}
	milliseconds := uint64(time.Now().UTC().UnixMilli())
	value[0] = byte(milliseconds >> 40)
	value[1] = byte(milliseconds >> 32)
	value[2] = byte(milliseconds >> 24)
	value[3] = byte(milliseconds >> 16)
	value[4] = byte(milliseconds >> 8)
	value[5] = byte(milliseconds)
	value[6] = (value[6] & 0x0f) | 0x70
	value[8] = (value[8] & 0x3f) | 0x80
	return formatUUID(value), nil
}

func formatUUID(value [16]byte) string {
	encoded := hex.EncodeToString(value[:])
	return encoded[0:8] + "-" + encoded[8:12] + "-" + encoded[12:16] + "-" + encoded[16:20] + "-" + encoded[20:32]
}
