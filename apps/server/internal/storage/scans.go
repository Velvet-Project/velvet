package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"
)

type ScanJobStatus string
type ScanPhase string

var ErrScanScopeConflict = errors.New("an active scan has a different location scope")

const (
	ScanJobQueued     ScanJobStatus = "queued"
	ScanJobRunning    ScanJobStatus = "running"
	ScanJobCancelling ScanJobStatus = "cancelling"
	ScanJobCompleted  ScanJobStatus = "completed"
	ScanJobFailed     ScanJobStatus = "failed"
	ScanJobCancelled  ScanJobStatus = "cancelled"
)

const (
	ScanPhaseQueued      ScanPhase = "queued"
	ScanPhaseDiscovering ScanPhase = "discovering"
	ScanPhaseVerifying   ScanPhase = "verifying"
	ScanPhaseReconciling ScanPhase = "reconciling"
	ScanPhaseComplete    ScanPhase = "complete"
)

var (
	ErrScanJobNotFound           = errors.New("scan job not found")
	ErrInvalidScanJob            = errors.New("invalid scan job")
	ErrScanCancellationRequested = errors.New("scan cancellation requested")
)

// EmptyFileWarning keeps one source-relative example for administrators.
// The scan's shared job and events only receive the aggregate count.
type EmptyFileWarning struct {
	Count             int64  `json:"count"`
	SourceID          string `json:"sourceId"`
	FirstRelativePath string `json:"firstRelativePath"`
}

type ScanCounters struct {
	EmptyFiles     EmptyFileWarning
	NewFiles       int64
	ChangedFiles   int64
	ObservedFiles  int64
	HashedFiles    int64
	UnchangedFiles int64
	MissingFiles   int64
	FailedFiles    int64
	BytesHashed    int64
}

// Retain the original event shape on scans with no skips.
func (c ScanCounters) eventDetail(counts map[string]int64) json.RawMessage {
	if c.EmptyFiles.Count > 0 {
		counts["skippedEmptyFiles"] = c.EmptyFiles.Count
	}
	detail, _ := json.Marshal(counts)
	return detail
}

// ScanVerification is a live estimate. It is not part of persisted job history.
type ScanVerification struct {
	KnownFiles       int64 `json:"knownFiles"`
	VerifiedFiles    int64 `json:"verifiedFiles"`
	RemainingBytes   int64 `json:"remainingBytes"`
	BytesPerSecond   int64 `json:"bytesPerSecond"`
	EstimatedSeconds int64 `json:"estimatedSeconds,omitempty"`
	Restarted        bool  `json:"restarted"`
}

type ScanJob struct {
	Verification *ScanVerification
	ID           string
	LibraryID    string
	SourceID     string
	Status       ScanJobStatus
	Phase        ScanPhase
	Counters     ScanCounters
	ErrorMessage string
	StartedAt    *time.Time
	CompletedAt  *time.Time
	CreatedAt    time.Time
	UpdatedAt    time.Time
	SourceErrors []ScanSourceError
}

type ScanSourceError struct {
	SourceID string
	Code     string
	Message  string
}

type ObservedFile struct {
	ScanID           string
	LocationID       string
	LibraryID        string
	SourceID         string
	RelativePath     string
	BlobID           string
	SHA256           string
	Size             int64
	ModifiedAt       time.Time
	ObservedAt       time.Time
	ReconcileCatalog bool
	RefreshManaged   bool
	// LocationCurrent marks an unchanged file whose location and inventory rows
	// already match (FileLocation.ScanRecordCurrent): they are not rewritten and
	// only the catalog is reconciled.
	LocationCurrent bool
	SkipInspection  bool
	ArchiveMembers  []ObservedArchiveMember
	TimedAction     *ObservedTimedAction
	Fingerprints    []MediaFingerprintInput
}

type ObservedTimedAction struct {
	Axis                  string
	DetectedVersion       string
	ParseStatus           string
	DiagnosticCode        string
	ParserVersion         string
	ActionCount           int64
	FirstAtMS             int64
	LastAtMS              int64
	PositionMin           int64
	PositionMax           int64
	NormalizedActionsJSON string
	SummaryVersion        string
	HeatmapJSON           string
	AverageSpeed          float64
	PeakSpeed             float64
	ActiveDurationMS      int64
}

type ObservedArchiveMember struct {
	RelativePath string
	SHA256       string
	Size         int64
	Position     int64
}

type FileLocation struct {
	ID                       string
	LibraryID                string
	SourceID                 string
	BlobID                   string
	RelativePath             string
	Size                     int64
	ModifiedAt               time.Time
	ObservedAt               time.Time
	Available                bool
	MissingAt                *time.Time
	Inspection               MediaInspection
	Cataloged                bool
	CheapFingerprintsCurrent bool
	MD5FingerprintCurrent    bool
	// ScanRecordCurrent reports, from FindFileLocations only, that the location is
	// available and its scan inventory row is available, verified against the
	// same blob and size and modification time, so observing the file unchanged
	// would rewrite nothing but timestamps and the scan stamp.
	ScanRecordCurrent bool
	CreatedAt         time.Time
	UpdatedAt         time.Time
}

type FileLocationPage struct {
	Items   []FileLocation
	HasMore bool
	Total   int64
}

type FileLocationLookup struct {
	SourceID     string
	RelativePath string
}

const scanJobColumns = `id, library_id, status, phase, observed_files, hashed_files, unchanged_files, missing_files, failed_files,
	bytes_hashed, error_message, started_at, completed_at, created_at, updated_at, new_files, changed_files, source_id`

func (database *Database) StartScanJob(ctx context.Context, libraryID string) (ScanJob, bool, error) {
	return database.startScanJob(ctx, libraryID, "")
}

func (database *Database) StartSourceScanJob(ctx context.Context, libraryID, sourceID string) (ScanJob, bool, error) {
	source, err := database.GetLibrarySource(ctx, sourceID)
	if err != nil {
		return ScanJob{}, false, err
	}
	if source.LibraryID != libraryID {
		return ScanJob{}, false, ErrLibrarySourceNotFound
	}
	return database.startScanJob(ctx, libraryID, sourceID)
}

func (database *Database) startScanJob(ctx context.Context, libraryID, sourceID string) (ScanJob, bool, error) {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return ScanJob{}, false, err
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return ScanJob{}, false, fmt.Errorf("begin scan job: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()

	existing, err := scanScanJob(transaction.QueryRowContext(ctx, database.bind(
		`SELECT `+scanJobColumns+` FROM scan_jobs WHERE library_id = ? AND active_key = ?`),
		libraryID, libraryID))
	if err == nil {
		if existing.SourceID != sourceID {
			return ScanJob{}, false, ErrScanScopeConflict
		}
		return existing, false, nil
	}
	if !errors.Is(err, sql.ErrNoRows) {
		return ScanJob{}, false, fmt.Errorf("find active scan job: %w", err)
	}

	id, err := newUUID()
	if err != nil {
		return ScanJob{}, false, fmt.Errorf("create scan job identifier: %w", err)
	}
	now := time.Now().UTC()
	job := ScanJob{ID: id, LibraryID: libraryID, SourceID: sourceID, Status: ScanJobQueued, Phase: ScanPhaseQueued, CreatedAt: now, UpdatedAt: now}
	sharedJob, err := database.insertJobTx(ctx, transaction, CreateJobParams{ID: job.ID, LibraryID: libraryID,
		Type: JobTypeLibraryScan, MaxAttempts: 1, ProgressUnit: "files"})
	if err != nil {
		return ScanJob{}, false, fmt.Errorf("create shared scan job: %w", err)
	}
	if _, err := database.appendJobEventTx(ctx, transaction, &sharedJob, "queued", json.RawMessage(`{}`)); err != nil {
		return ScanJob{}, false, fmt.Errorf("record shared scan queue event: %w", err)
	}
	_, err = transaction.ExecContext(ctx, database.bind(`INSERT INTO scan_jobs
		(id, library_id, status, phase, active_key, observed_files, hashed_files, unchanged_files, missing_files, failed_files, bytes_hashed,
		error_message, started_at, completed_at, created_at, updated_at, source_id)
		VALUES (?, ?, ?, ?, ?, 0, 0, 0, 0, 0, 0, NULL, NULL, NULL, ?, ?, ?)`),
		job.ID, job.LibraryID, job.Status, job.Phase, job.LibraryID, formatTime(job.CreatedAt), formatTime(job.UpdatedAt), sourceID)
	if err != nil {
		if isUniqueConstraintError(err) {
			_ = transaction.Rollback()
			active, lookupErr := scanScanJob(database.sql.QueryRowContext(ctx, database.bind(
				`SELECT `+scanJobColumns+` FROM scan_jobs WHERE library_id = ? AND active_key = ?`),
				libraryID, libraryID))
			if lookupErr == nil {
				if active.SourceID != sourceID {
					return ScanJob{}, false, ErrScanScopeConflict
				}
				return active, false, nil
			}
		}
		return ScanJob{}, false, fmt.Errorf("create scan job: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return ScanJob{}, false, fmt.Errorf("commit scan job: %w", err)
	}
	return job, true, nil
}

func (database *Database) GetScanJob(ctx context.Context, libraryID, scanID string) (ScanJob, error) {
	job, err := scanScanJob(database.sql.QueryRowContext(ctx, database.bind(
		`SELECT `+scanJobColumns+` FROM scan_jobs WHERE library_id = ? AND id = ?`), libraryID, scanID))
	if errors.Is(err, sql.ErrNoRows) {
		return ScanJob{}, ErrScanJobNotFound
	}
	if err != nil {
		return ScanJob{}, fmt.Errorf("get scan job: %w", err)
	}
	if err := database.loadScanSourceErrors(ctx, &job); err != nil {
		return ScanJob{}, err
	}
	return job, nil
}

func (database *Database) GetActiveScanJob(ctx context.Context, libraryID string) (ScanJob, error) {
	job, err := scanScanJob(database.sql.QueryRowContext(ctx, database.bind(
		`SELECT `+scanJobColumns+` FROM scan_jobs WHERE library_id = ? AND active_key = ?`), libraryID, libraryID))
	if errors.Is(err, sql.ErrNoRows) {
		return ScanJob{}, ErrScanJobNotFound
	}
	if err != nil {
		return ScanJob{}, fmt.Errorf("get active scan job: %w", err)
	}
	if err := database.loadScanSourceErrors(ctx, &job); err != nil {
		return ScanJob{}, err
	}
	return job, nil
}

func (database *Database) ListScanJobs(ctx context.Context, libraryID string) ([]ScanJob, error) {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return nil, err
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(
		`SELECT `+scanJobColumns+` FROM scan_jobs WHERE library_id = ? ORDER BY created_at DESC, id DESC`), libraryID)
	if err != nil {
		return nil, fmt.Errorf("list scan jobs: %w", err)
	}
	defer rows.Close()
	jobs := make([]ScanJob, 0)
	for rows.Next() {
		job, err := scanScanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan listed job: %w", err)
		}
		jobs = append(jobs, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate scan jobs: %w", err)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close scan jobs: %w", err)
	}
	for index := range jobs {
		if err := database.loadScanSourceErrors(ctx, &jobs[index]); err != nil {
			return nil, err
		}
	}
	return jobs, nil
}

func (database *Database) RecordScanSourceErrors(ctx context.Context, scanID string, sourceErrors []ScanSourceError) error {
	if len(sourceErrors) == 0 {
		return nil
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin scan source errors: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	for _, sourceError := range sourceErrors {
		if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO scan_source_errors
			(scan_id, source_id, code, message) VALUES (?, ?, ?, ?)`), scanID, sourceError.SourceID,
			sourceError.Code, sourceError.Message); err != nil {
			return fmt.Errorf("record scan source error: %w", err)
		}
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit scan source errors: %w", err)
	}
	return nil
}

// Source diagnostics are scoped to a single pass and cleared by RestartScanJob.
// Keep the nonfatal warning separate from errors when loading scan history.
const emptyFileWarningKey = "skipped_empty_files"

func (database *Database) saveEmptyFileWarning(ctx context.Context, tx scanJobExecer, scanID string, warning EmptyFileWarning) error {
	if warning.Count == 0 {
		return nil
	}
	data, err := json.Marshal(warning)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO scan_source_errors (scan_id,source_id,code,message)
 VALUES (?,?,?,?) ON CONFLICT (scan_id,source_id,code) DO UPDATE SET message=excluded.message
 WHERE scan_source_errors.message <> excluded.message`), scanID, warning.SourceID, emptyFileWarningKey, string(data))
	if err != nil {
		return fmt.Errorf("save empty file warning: %w", err)
	}
	return nil
}

func (database *Database) loadScanSourceErrors(ctx context.Context, job *ScanJob) error {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT source_id, code, message
		FROM scan_source_errors WHERE scan_id = ? ORDER BY source_id, code`), job.ID)
	if err != nil {
		return fmt.Errorf("list scan source errors: %w", err)
	}
	defer rows.Close()
	job.SourceErrors = make([]ScanSourceError, 0)
	for rows.Next() {
		var sourceError ScanSourceError
		if err := rows.Scan(&sourceError.SourceID, &sourceError.Code, &sourceError.Message); err != nil {
			return fmt.Errorf("scan source error: %w", err)
		}
		if sourceError.Code == emptyFileWarningKey {
			if err := json.Unmarshal([]byte(sourceError.Message), &job.Counters.EmptyFiles); err != nil {
				return fmt.Errorf("read empty file warning: %w", err)
			}
			continue
		}
		job.SourceErrors = append(job.SourceErrors, sourceError)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate scan source errors: %w", err)
	}
	return nil
}

func (database *Database) MarkScanJobRunning(ctx context.Context, scanID string) error {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin scan start: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	now := time.Now().UTC()
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE scan_jobs
		SET status = ?, phase = ?, started_at = ?, updated_at = ? WHERE id = ? AND status = ?`),
		ScanJobRunning, ScanPhaseDiscovering, formatTime(now), formatTime(now), scanID, ScanJobQueued)
	if err != nil {
		return fmt.Errorf("mark scan job running: %w", err)
	}
	if err := requireChangedScanJob(result); err != nil {
		return err
	}
	if err := database.transitionSharedScanJobTx(ctx, transaction, scanID, JobRunning,
		JobProgress{Unit: "files"}, "started", json.RawMessage(`{}`)); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit scan start: %w", err)
	}
	return nil
}

func (database *Database) UpdateScanJobPhase(ctx context.Context, scanID string, phase ScanPhase) error {
	if phase != ScanPhaseVerifying && phase != ScanPhaseReconciling {
		return fmt.Errorf("update scan phase: invalid phase %q", phase)
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`UPDATE scan_jobs SET phase=?,updated_at=?
		WHERE id=? AND status=? AND active_key IS NOT NULL`), phase, formatTime(time.Now().UTC()), scanID, ScanJobRunning)
	if err != nil {
		return fmt.Errorf("update scan phase: %w", err)
	}
	return requireChangedScanJob(result)
}

func (database *Database) UpdateScanJobProgress(ctx context.Context, scanID string, counters ScanCounters) error {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin scan progress: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	now := time.Now().UTC()
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE scan_jobs SET
		observed_files = ?, hashed_files = ?, unchanged_files = ?, missing_files = ?, failed_files = ?, bytes_hashed = ?, updated_at = ?, new_files = ?, changed_files = ?
		WHERE id = ? AND active_key IS NOT NULL`), counters.ObservedFiles, counters.HashedFiles,
		counters.UnchangedFiles, counters.MissingFiles, counters.FailedFiles, counters.BytesHashed,
		formatTime(now), counters.NewFiles, counters.ChangedFiles, scanID)
	if err != nil {
		return fmt.Errorf("update scan progress: %w", err)
	}
	if err := requireChangedScanJob(result); err != nil {
		return err
	}
	if err := database.saveEmptyFileWarning(ctx, transaction, scanID, counters.EmptyFiles); err != nil {
		return err
	}
	detail := counters.eventDetail(map[string]int64{"hashedFiles": counters.HashedFiles,
		"newFiles": counters.NewFiles, "changedFiles": counters.ChangedFiles,
		"unchangedFiles": counters.UnchangedFiles, "failedFiles": counters.FailedFiles,
		"bytesHashed": counters.BytesHashed})
	if err := database.transitionSharedScanJobTx(ctx, transaction, scanID, JobRunning,
		JobProgress{Current: counters.ObservedFiles, Unit: "files"}, "progress", detail); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit scan progress: %w", err)
	}
	return nil
}

func (database *Database) RequestScanCancellation(ctx context.Context, libraryID, scanID string) (ScanJob, error) {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return ScanJob{}, fmt.Errorf("begin scan cancellation: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	now := time.Now().UTC()
	result, err := transaction.ExecContext(ctx, database.bind(`UPDATE scan_jobs SET status = ?, updated_at = ?
		WHERE library_id = ? AND id = ? AND status IN (?, ?)`), ScanJobCancelling, formatTime(now),
		libraryID, scanID, ScanJobQueued, ScanJobRunning)
	if err != nil {
		return ScanJob{}, fmt.Errorf("request scan cancellation: %w", err)
	}
	if changed, countErr := result.RowsAffected(); countErr != nil {
		return ScanJob{}, fmt.Errorf("read scan cancellation result: %w", countErr)
	} else if changed > 0 {
		if err := database.transitionSharedScanJobTx(ctx, transaction, scanID, JobCancelling,
			JobProgress{}, "cancellation_requested", json.RawMessage(`{}`)); err != nil {
			return ScanJob{}, err
		}
	}
	if err := transaction.Commit(); err != nil {
		return ScanJob{}, fmt.Errorf("commit scan cancellation: %w", err)
	}
	return database.GetScanJob(ctx, libraryID, scanID)
}

func (database *Database) FinishScanJob(ctx context.Context, scanID string, status ScanJobStatus, counters ScanCounters, message string) error {
	if status != ScanJobCompleted && status != ScanJobFailed && status != ScanJobCancelled {
		return fmt.Errorf("%w: unsupported terminal status %q", ErrInvalidScanJob, status)
	}
	now := time.Now().UTC()
	var errorMessage any
	if strings.TrimSpace(message) != "" {
		errorMessage = strings.TrimSpace(message)
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin terminal scan job: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	if err := database.persistTerminalScanJob(ctx, transaction, scanID, status, counters, errorMessage, now, nil); err != nil {
		return err
	}
	if err := database.finishSharedScanJobTx(ctx, transaction, scanID, status, counters, message, now); err != nil {
		return err
	}
	if err := database.discardUnresumableScanPresenceTx(ctx, transaction, scanID); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit terminal scan job: %w", err)
	}
	return nil
}

// InterruptedScans is read once by the scanner at startup before admission.
func (database *Database) InterruptedScans(ctx context.Context) ([]ScanJob, error) {
	rows, err := database.sql.QueryContext(ctx, "SELECT "+scanJobColumns+" FROM scan_jobs WHERE active_key IS NOT NULL ORDER BY created_at,id")
	if err != nil {
		return nil, fmt.Errorf("list interrupted scans: %w", err)
	}
	defer rows.Close()
	var jobs []ScanJob
	for rows.Next() {
		job, err := scanScanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("read interrupted scan: %w", err)
		}
		jobs = append(jobs, job)
	}
	return jobs, rows.Err()
}

// RestartScanJob keeps the public scan/job ID and verified content, but
// starts a new presence pass. An old stamp must never conceal a file removed
// while the server was down. No availability changes until reconciliation.
func (database *Database) RestartScanJob(ctx context.Context, job ScanJob) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	now := formatTime(time.Now().UTC())
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE scan_jobs SET status=?,phase=?,started_at=COALESCE(started_at,?),updated_at=?,
 observed_files=0,hashed_files=0,unchanged_files=0,missing_files=0,failed_files=0,bytes_hashed=0,new_files=0,changed_files=0
 WHERE id=? AND library_id=? AND source_id=? AND active_key IS NOT NULL AND status IN (?,?)`),
		ScanJobRunning, ScanPhaseDiscovering, now, now, job.ID, job.LibraryID, job.SourceID, ScanJobQueued, ScanJobRunning)
	if err != nil {
		return fmt.Errorf("restart scan: %w", err)
	}
	if err := requireChangedScanJob(result); err != nil {
		return err
	}
	for _, query := range []string{
		"DELETE FROM scan_source_errors WHERE scan_id=?",
		"DELETE FROM scan_presence_batches WHERE scan_id=?",
		"UPDATE scan_inventory_entries SET last_scan_id='' WHERE last_scan_id=?",
		"UPDATE file_locations SET last_scan_id=NULL WHERE last_scan_id=?",
		"UPDATE timed_action_locations SET last_scan_id='' WHERE last_scan_id=?",
	} {
		if _, err := tx.ExecContext(ctx, database.bind(query), job.ID); err != nil {
			return fmt.Errorf("reset interrupted scan presence: %w", err)
		}
	}
	if err := database.transitionSharedScanJobTx(ctx, tx, job.ID, JobRunning, JobProgress{Unit: "files"}, "resumed", json.RawMessage(`{}`)); err != nil {
		return err
	}
	return tx.Commit()
}

func (database *Database) CommitObservedFiles(ctx context.Context, files []ObservedFile) error {
	if len(files) == 0 {
		return nil
	}
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin observed file batch: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	for _, file := range files {
		if err := database.commitObservedFile(ctx, transaction, file); err != nil {
			return err
		}
	}
	if err := database.enqueueCatalogChangedTx(ctx, transaction, "catalog.scan", json.RawMessage(`{"operation":"observe"}`)); err != nil {
		return err
	}
	if err := transaction.Commit(); err != nil {
		return fmt.Errorf("commit observed file batch: %w", err)
	}
	return nil
}

func (database *Database) commitObservedFile(ctx context.Context, transaction *sql.Tx, file ObservedFile) error {
	if file.TimedAction != nil {
		return database.commitObservedTimedAction(ctx, transaction, file)
	}
	if file.LocationID != "" && file.BlobID != "" {
		if file.LocationCurrent {
			if err := database.requireObservedLocationTx(ctx, transaction, file); err != nil {
				return err
			}
		} else {
			bindingKey := timedActionMediaBindingKey(file.RelativePath)
			result, err := transaction.ExecContext(ctx, database.bind(`UPDATE file_locations SET
			observed_at = ?, last_scan_id = ?, available = ?, missing_at = NULL,
            updated_at = CASE WHEN available AND missing_at IS NULL AND timed_action_binding_key_hash IS NOT DISTINCT FROM ?
                              THEN updated_at ELSE ? END,
			timed_action_binding_key_hash = ?
			WHERE id = ? AND library_id = ? AND source_id = ? AND blob_id = ?`),
				formatTime(file.ObservedAt), file.ScanID, true, bindingKey, formatTime(file.ObservedAt), bindingKey, file.LocationID,
				file.LibraryID, file.SourceID, file.BlobID)
			if err != nil {
				return fmt.Errorf("refresh unchanged file location: %w", err)
			}
			if err := requireChangedFileLocation(result); err != nil {
				return err
			}
			if err := database.upsertVerifiedInventoryTx(ctx, transaction, file, file.BlobID); err != nil {
				return err
			}
		}
		if file.ReconcileCatalog {
			excluded, err := database.fileLocationCatalogExcludedTx(ctx, transaction, file.LocationID)
			if err != nil {
				return err
			}
			if excluded {
				return nil
			}
			if isImageCatalogPath(file.RelativePath) {
				if _, err := database.upsertCatalogImageTx(ctx, transaction, file.LibraryID, file.BlobID,
					file.RelativePath, 0, 0, file.ObservedAt); err != nil {
					return err
				}
			}
			return database.reconcileCompletedBlob(ctx, transaction, file.LibraryID, file.BlobID, file.RefreshManaged)
		}
		return nil
	}

	blobID := file.BlobID
	var blobSize int64
	var err error
	if blobID == "" {
		candidateBlobID, err := newUUID()
		if err != nil {
			return fmt.Errorf("create media blob identifier: %w", err)
		}
		insertBlob := `INSERT INTO media_blobs (id, sha256, size_bytes, created_at)
			VALUES (?, ?, ?, ?) ON CONFLICT (sha256) DO NOTHING`
		if _, err := transaction.ExecContext(ctx, database.bind(insertBlob), candidateBlobID, file.SHA256,
			file.Size, formatTime(file.ObservedAt)); err != nil {
			return fmt.Errorf("insert media blob if absent: %w", err)
		}
		if err := transaction.QueryRowContext(ctx, database.bind(
			"SELECT id, size_bytes FROM media_blobs WHERE sha256 = ?"), file.SHA256).Scan(&blobID, &blobSize); err != nil {
			return fmt.Errorf("resolve media blob: %w", err)
		}
	} else if err := transaction.QueryRowContext(ctx, database.bind(
		"SELECT size_bytes FROM media_blobs WHERE id = ?"), blobID).Scan(&blobSize); err != nil {
		return fmt.Errorf("resolve existing media blob: %w", err)
	}
	if blobSize != file.Size {
		return fmt.Errorf("resolve media blob: digest size mismatch")
	}
	if len(file.Fingerprints) > 0 {
		if err := database.upsertMediaFingerprintsTx(ctx, transaction, blobID, file.Fingerprints, file.ObservedAt); err != nil {
			return err
		}
	}
	if !file.SkipInspection {
		insertInspection := `INSERT INTO media_inspections (blob_id, status, attempt_count,
			audio_streams_json, hardware_acceleration_used, created_at, updated_at)
			VALUES (?, ?, 0, '[]', ?, ?, ?) ON CONFLICT (blob_id) DO NOTHING`
		if _, err := transaction.ExecContext(ctx, database.bind(insertInspection), blobID, InspectionPending,
			false, formatTime(file.ObservedAt), formatTime(file.ObservedAt)); err != nil {
			return fmt.Errorf("queue media inspection: %w", err)
		}
	}

	pathHash := hashLocator(file.RelativePath)
	locationID := file.LocationID
	if locationID == "" {
		err = transaction.QueryRowContext(ctx, database.bind(
			"SELECT id FROM file_locations WHERE source_id = ? AND path_hash = ?"), file.SourceID, pathHash).Scan(&locationID)
	} else {
		err = nil
	}
	if errors.Is(err, sql.ErrNoRows) {
		locationID, err = newUUID()
		if err != nil {
			return fmt.Errorf("create file location identifier: %w", err)
		}
		_, err = transaction.ExecContext(ctx, database.bind(`INSERT INTO file_locations
			(id, library_id, source_id, blob_id, relative_path, path_hash, timed_action_binding_key_hash, size_bytes, modified_at,
			observed_at, last_scan_id, available, missing_at, created_at, updated_at)
			VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, NULL, ?, ?)`),
			locationID, file.LibraryID, file.SourceID, blobID, file.RelativePath, pathHash,
			timedActionMediaBindingKey(file.RelativePath), file.Size,
			formatTime(file.ModifiedAt), formatTime(file.ObservedAt), file.ScanID, true,
			formatTime(file.ObservedAt), formatTime(file.ObservedAt))
	} else if err == nil {
		var previousBlobID string
		if err := transaction.QueryRowContext(ctx, database.bind(`SELECT blob_id FROM file_locations
			WHERE id = ? AND library_id = ? AND source_id = ?`), locationID, file.LibraryID,
			file.SourceID).Scan(&previousBlobID); err != nil {
			return fmt.Errorf("resolve previous file location blob: %w", err)
		}
		if previousBlobID != blobID {
			if err := database.recordLocationLineage(ctx, transaction, locationID, previousBlobID,
				blobID, file.ScanID, file.ObservedAt); err != nil {
				return err
			}
		}
		_, err = transaction.ExecContext(ctx, database.bind(`UPDATE file_locations SET blob_id = ?,
			relative_path = ?, timed_action_binding_key_hash = ?, size_bytes = ?, modified_at = ?, observed_at = ?, last_scan_id = ?,
			available = ?, missing_at = NULL, updated_at = ? WHERE id = ?`),
			blobID, file.RelativePath, timedActionMediaBindingKey(file.RelativePath), file.Size, formatTime(file.ModifiedAt), formatTime(file.ObservedAt),
			file.ScanID, true, formatTime(file.ObservedAt), locationID)
		if err == nil && previousBlobID != blobID {
			// The location now points to new bytes, but its old archive member
			// rows are still intact. Keep any members carried into the new archive.
			retained := make([]string, 0, len(file.ArchiveMembers))
			for _, member := range file.ArchiveMembers {
				retained = append(retained, member.SHA256)
			}
			err = database.markUnavailableGeneratedAssetsStaleTx(ctx, transaction, file.LibraryID, file.ObservedAt,
				`SELECT ?::varchar UNION SELECT ail.member_blob_id FROM archive_image_locations ail
				JOIN media_blobs mb ON mb.id=ail.member_blob_id
				WHERE ail.archive_location_id=? AND ail.available=TRUE AND mb.sha256 <> ALL(?::varchar[])`,
				previousBlobID, locationID, retained)
		}
	}
	if err != nil {
		return fmt.Errorf("persist file location: %w", err)
	}
	if err := database.upsertVerifiedInventoryTx(ctx, transaction, file, blobID); err != nil {
		return err
	}
	if len(file.ArchiveMembers) > 0 {
		excluded, excludedErr := database.fileLocationCatalogExcludedTx(ctx, transaction, locationID)
		if excludedErr != nil {
			return excludedErr
		}
		if excluded {
			return nil
		}
		return database.reconcileImageArchiveTx(ctx, transaction, file, locationID, blobID)
	}
	excluded, err := database.fileLocationCatalogExcludedTx(ctx, transaction, locationID)
	if err != nil {
		return err
	}
	if excluded {
		return nil
	}
	if isImageCatalogPath(file.RelativePath) {
		if _, err := database.upsertCatalogImageTx(ctx, transaction, file.LibraryID, blobID,
			file.RelativePath, 0, 0, file.ObservedAt); err != nil {
			return err
		}
	}
	return database.reconcileCompletedBlob(ctx, transaction, file.LibraryID, blobID, file.RefreshManaged)
}

func (database *Database) fileLocationCatalogExcludedTx(ctx context.Context, transaction *sql.Tx, locationID string) (bool, error) {
	var excluded bool
	if err := transaction.QueryRowContext(ctx, database.bind(`SELECT catalog_excluded FROM file_locations WHERE id=?`), locationID).Scan(&excluded); err != nil {
		return false, fmt.Errorf("read file catalog exclusion: %w", err)
	}
	return excluded, nil
}

func (database *Database) recordLocationLineage(ctx context.Context, transaction *sql.Tx, locationID,
	previousBlobID, blobID, scanID string, observedAt time.Time) error {
	lineageID, err := newUUID()
	if err != nil {
		return fmt.Errorf("create file location lineage identifier: %w", err)
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`INSERT INTO file_location_lineage
		(id, location_id, from_blob_id, to_blob_id, scan_id, observed_at)
		VALUES (?, ?, ?, ?, ?, ?)`), lineageID, locationID, previousBlobID, blobID, scanID,
		formatTime(observedAt)); err != nil {
		return fmt.Errorf("record file location lineage: %w", err)
	}
	return nil
}

// requireObservedLocationTx keeps the guard of the unchanged refresh for a
// location that is not rewritten: it must still hold the observed blob.
func (database *Database) requireObservedLocationTx(ctx context.Context, transaction *sql.Tx, file ObservedFile) error {
	var found int
	err := transaction.QueryRowContext(ctx, database.bind(`SELECT 1 FROM file_locations
		WHERE id = ? AND library_id = ? AND source_id = ? AND blob_id = ? AND available = ?`),
		file.LocationID, file.LibraryID, file.SourceID, file.BlobID, true).Scan(&found)
	if errors.Is(err, sql.ErrNoRows) {
		return errors.New("file location no longer matches the observed catalog entry")
	}
	if err != nil {
		return fmt.Errorf("check unchanged file location: %w", err)
	}
	return nil
}

func requireChangedFileLocation(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read changed file location count: %w", err)
	}
	if affected == 0 {
		return errors.New("file location no longer matches the observed catalog entry")
	}
	return nil
}

func (database *Database) CompleteScanJob(ctx context.Context, scanID, libraryID string, sourceIDs []string, counters ScanCounters) (ScanCounters, error) {
	transaction, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return counters, fmt.Errorf("begin completed scan reconciliation: %w", err)
	}
	defer func() { _ = transaction.Rollback() }()
	var currentStatus ScanJobStatus
	var existingMissingFiles int64
	if err := transaction.QueryRowContext(ctx, database.bind(
		`SELECT status, missing_files FROM scan_jobs WHERE id = ? AND library_id = ?`),
		scanID, libraryID).Scan(&currentStatus, &existingMissingFiles); errors.Is(err, sql.ErrNoRows) {
		return counters, ErrScanJobNotFound
	} else if err != nil {
		return counters, fmt.Errorf("read scan before reconciliation: %w", err)
	}
	if currentStatus == ScanJobCompleted {
		counters.MissingFiles = existingMissingFiles
		return counters, nil
	}
	if currentStatus == ScanJobCancelling {
		return counters, ErrScanCancellationRequested
	}
	if currentStatus != ScanJobRunning {
		return counters, fmt.Errorf("%w: cannot complete scan in status %q", ErrInvalidScanJob, currentStatus)
	}

	now := time.Now().UTC()
	if len(sourceIDs) > 0 {
		placeholders := strings.TrimSuffix(strings.Repeat("?,", len(sourceIDs)), ",")
		// A path the scan recorded as present was seen, like a stamped row.
		presence, err := database.loadScanPresenceTx(ctx, transaction, []string{scanID})
		if err != nil {
			return counters, err
		}
		if _, err := database.markUnobservedMissingTx(ctx, transaction, "scan_inventory_entries", libraryID,
			sourceIDs, scanID, presence, now); err != nil {
			return counters, fmt.Errorf("mark unobserved scan inventory missing: %w", err)
		}
		counters.MissingFiles, err = database.markUnobservedMissingTx(ctx, transaction, "file_locations", libraryID,
			sourceIDs, scanID, presence, now)
		if err != nil {
			return counters, fmt.Errorf("mark unobserved file locations missing: %w", err)
		}
		// Replacements were handled at observation. Only newly missing locations
		// can now invalidate derivatives, including thumbnails of archive members.
		if counters.MissingFiles > 0 {
			if err := database.markUnavailableGeneratedAssetsStaleTx(ctx, transaction, libraryID, now,
				`WITH missing AS (SELECT id,blob_id FROM file_locations
				WHERE library_id=? AND source_id=ANY(?::varchar[]) AND available=FALSE AND missing_at=?)
				SELECT blob_id FROM missing UNION SELECT ail.member_blob_id FROM archive_image_locations ail
				JOIN missing ON missing.id=ail.archive_location_id WHERE ail.available=TRUE`,
				libraryID, sourceIDs, formatTime(now)); err != nil {
				return counters, err
			}
		}
		timedMissing, err := database.markUnobservedMissingTx(ctx, transaction, "timed_action_locations", libraryID,
			sourceIDs, scanID, presence, now)
		if err != nil {
			return counters, fmt.Errorf("mark unobserved timed-action locations missing: %w", err)
		}
		counters.MissingFiles += timedMissing
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE media_timed_action_bindings SET
			enabled=?,updated_at=? WHERE enabled=TRUE AND asset_id IN (SELECT taa.id FROM timed_action_assets taa
			WHERE NOT EXISTS (SELECT 1 FROM timed_action_locations tal WHERE tal.asset_id=taa.id AND tal.available=?))`),
			false, formatTime(now), true); err != nil {
			return counters, fmt.Errorf("disable unavailable timed-action bindings: %w", err)
		}
		if _, err := transaction.ExecContext(ctx, database.bind(`UPDATE archive_image_locations
			SET available=? WHERE available=TRUE AND library_id=? AND source_id IN (`+placeholders+`) AND NOT EXISTS (
				SELECT 1 FROM file_locations fl WHERE fl.id=archive_image_locations.archive_location_id
				AND fl.available=?
			)`), append([]any{false, libraryID}, appendStringArguments(sourceIDs, true)...)...); err != nil {
			return counters, fmt.Errorf("mark unavailable archive image members missing: %w", err)
		}
		if err := database.reconcileFolderGalleriesForSourcesTx(ctx, transaction, libraryID, sourceIDs, now); err != nil {
			return counters, err
		}
	}
	expectedStatus := ScanJobRunning
	if err := database.persistTerminalScanJob(ctx, transaction, scanID, ScanJobCompleted, counters,
		nil, now, &expectedStatus); err != nil {
		return counters, err
	}
	if err := database.finishSharedScanJobTx(ctx, transaction, scanID, ScanJobCompleted, counters, "", now); err != nil {
		return counters, err
	}
	if err := database.enqueueCatalogChangedTx(ctx, transaction, "catalog.scan", json.RawMessage(`{"operation":"complete"}`)); err != nil {
		return counters, err
	}
	if _, err := transaction.ExecContext(ctx, database.bind(`DELETE FROM scan_presence_batches WHERE scan_id=?`), scanID); err != nil {
		return counters, fmt.Errorf("discard completed scan presence: %w", err)
	}
	if err := transaction.Commit(); err != nil {
		return counters, fmt.Errorf("commit completed scan reconciliation: %w", err)
	}
	return counters, nil
}

type scanJobExecer interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
}

func (database *Database) persistTerminalScanJob(ctx context.Context, executor scanJobExecer, scanID string,
	status ScanJobStatus, counters ScanCounters, errorMessage any, completedAt time.Time,
	expectedStatus *ScanJobStatus) error {
	query := `UPDATE scan_jobs SET status = ?, phase = CASE WHEN ? = ? AND phase IN (?, ?) THEN phase ELSE ? END,
		active_key = NULL, observed_files = ?, hashed_files = ?,
		unchanged_files = ?, missing_files = ?, failed_files = ?, bytes_hashed = ?, error_message = ?,
		completed_at = ?, updated_at = ?, new_files = ?, changed_files = ? WHERE id = ?`
	arguments := []any{status, status, ScanJobCancelled, ScanPhaseVerifying, ScanPhaseReconciling, ScanPhaseComplete,
		counters.ObservedFiles, counters.HashedFiles, counters.UnchangedFiles,
		counters.MissingFiles, counters.FailedFiles, counters.BytesHashed, errorMessage,
		formatTime(completedAt), formatTime(completedAt), counters.NewFiles, counters.ChangedFiles, scanID}
	if expectedStatus != nil {
		query += ` AND status = ? AND active_key IS NOT NULL`
		arguments = append(arguments, *expectedStatus)
	}
	result, err := executor.ExecContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return fmt.Errorf("persist terminal scan job: %w", err)
	}
	if err := requireChangedScanJob(result); err != nil {
		return err
	}
	return database.saveEmptyFileWarning(ctx, executor, scanID, counters.EmptyFiles)
}

// transitionSharedScanJobTx moves a ScanJob's shared job to running or
// canceling in the ScanJob's transaction, after the ScanJob's own guarded
// update.
func (database *Database) transitionSharedScanJobTx(ctx context.Context, transaction *sql.Tx, scanID string,
	status JobStatus, progress JobProgress, eventType string, detail json.RawMessage) error {
	_, err := database.advanceMirroredJobTx(ctx, transaction, mirroredJobAdvance{JobID: scanID,
		Type: JobTypeLibraryScan, Status: status, Progress: progress, Event: eventType, Detail: detail,
		At: time.Now().UTC()})
	if errors.Is(err, ErrJobNotFound) {
		return fmt.Errorf("%w: shared scan job is missing", ErrInvalidScanJob)
	}
	if err != nil {
		return fmt.Errorf("update shared scan job: %w", err)
	}
	return nil
}

// finishSharedScanJobTx moves a ScanJob's shared job to the terminal status
// matching the ScanJob's, in the ScanJob's transaction.
func (database *Database) finishSharedScanJobTx(ctx context.Context, transaction *sql.Tx, scanID string,
	status ScanJobStatus, counters ScanCounters, message string, completedAt time.Time) error {
	finish := mirroredJobFinish{JobID: scanID, Type: JobTypeLibraryScan, Status: JobFailed,
		Progress: JobProgress{Current: counters.ObservedFiles, Unit: "files"},
		Error:    JobError{Code: "scan_failed", Message: strings.TrimSpace(message)}, At: completedAt}
	switch status {
	case ScanJobCompleted:
		finish.Status, finish.Error.Code = JobSucceeded, ""
	case ScanJobCancelled:
		finish.Status, finish.Error.Code = JobCancelled, ""
	}
	finish.Detail = counters.eventDetail(map[string]int64{"observedFiles": counters.ObservedFiles,
		"hashedFiles": counters.HashedFiles, "unchangedFiles": counters.UnchangedFiles,
		"missingFiles": counters.MissingFiles, "failedFiles": counters.FailedFiles,
		"bytesHashed": counters.BytesHashed})
	_, err := database.finishMirroredJobTx(ctx, transaction, finish)
	if errors.Is(err, ErrJobNotFound) {
		return fmt.Errorf("%w: shared scan job is missing", ErrInvalidScanJob)
	}
	if err != nil {
		return fmt.Errorf("finish shared scan job: %w", err)
	}
	return nil
}

func appendStringArguments(values []string, trailing ...any) []any {
	arguments := make([]any, 0, len(values)+len(trailing))
	for _, value := range values {
		arguments = append(arguments, value)
	}
	return append(arguments, trailing...)
}

const fileLocationProjection = `fl.id, fl.library_id, fl.source_id,
	fl.blob_id, fl.relative_path, fl.size_bytes, fl.modified_at, fl.observed_at, fl.available,
	fl.missing_at, fl.created_at, fl.updated_at, mi.status, mi.attempt_count, mi.container,
	mi.duration_ms, mi.video_codec, mi.width, mi.height, mi.frame_rate, mi.audio_streams_json,
	mi.projection, mi.stereo_mode, mi.subtitle_codec, mi.hdr_format, mi.bit_depth,
	mi.hardware_acceleration_used, mi.error_code, mi.error_message,
	mi.started_at, mi.inspected_at,
	EXISTS (SELECT 1 FROM media_fingerprints mf WHERE mf.blob_id=fl.blob_id
		AND mf.algorithm='oshash' AND mf.algorithm_version='opensubtitles-v1'),
	EXISTS (SELECT 1 FROM media_fingerprints mf WHERE mf.blob_id=fl.blob_id
		AND mf.algorithm='md5' AND mf.algorithm_version='rfc1321-v1'),
	EXISTS (SELECT 1 FROM scanner_renditions sr
		WHERE sr.library_id = fl.library_id AND sr.blob_id = fl.blob_id) AND fl.catalog_excluded = FALSE`

func (database *Database) ListFileLocations(ctx context.Context, libraryID string) ([]FileLocation, error) {
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return nil, err
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT `+fileLocationProjection+`
		FROM file_locations fl LEFT JOIN media_inspections mi ON mi.blob_id = fl.blob_id
		WHERE fl.library_id = ? ORDER BY fl.source_id, fl.relative_path`), libraryID)
	if err != nil {
		return nil, fmt.Errorf("list file locations: %w", err)
	}
	defer rows.Close()
	locations := make([]FileLocation, 0)
	for rows.Next() {
		location, err := scanFileLocation(rows)
		if err != nil {
			return nil, err
		}
		locations = append(locations, location)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate file locations: %w", err)
	}
	return locations, nil
}

func (database *Database) ListFileLocationsPage(ctx context.Context, libraryID string, after time.Time, afterID string, limit int) (FileLocationPage, error) {
	if limit < 1 || limit > 200 {
		return FileLocationPage{}, ErrDiscoveryInvalid
	}
	if _, err := database.GetLibrary(ctx, libraryID); err != nil {
		return FileLocationPage{}, err
	}
	var total int64
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM file_locations WHERE library_id=?`), libraryID).Scan(&total); err != nil {
		return FileLocationPage{}, fmt.Errorf("count file locations: %w", err)
	}
	query := `SELECT ` + fileLocationProjection + ` FROM file_locations fl
		LEFT JOIN media_inspections mi ON mi.blob_id = fl.blob_id WHERE fl.library_id=?`
	arguments := []any{libraryID}
	if !after.IsZero() {
		query += ` AND (fl.created_at>? OR (fl.created_at=? AND fl.id>?))`
		arguments = append(arguments, formatTime(after), formatTime(after), afterID)
	}
	query += ` ORDER BY fl.created_at,fl.id LIMIT ?`
	arguments = append(arguments, limit+1)
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return FileLocationPage{}, fmt.Errorf("list file location page: %w", err)
	}
	defer rows.Close()
	items := make([]FileLocation, 0, limit+1)
	for rows.Next() {
		location, err := scanFileLocation(rows)
		if err != nil {
			return FileLocationPage{}, err
		}
		items = append(items, location)
	}
	if err := rows.Err(); err != nil {
		return FileLocationPage{}, fmt.Errorf("iterate file location page: %w", err)
	}
	hasMore := len(items) > limit
	if hasMore {
		items = items[:limit]
	}
	return FileLocationPage{Items: items, HasMore: hasMore, Total: total}, nil
}

func (database *Database) FindFileLocations(ctx context.Context, libraryID string, lookups []FileLocationLookup) ([]FileLocation, error) {
	if len(lookups) == 0 {
		return []FileLocation{}, nil
	}
	clauses := make([]string, 0, len(lookups))
	arguments := make([]any, 0, len(lookups)*2+1)
	arguments = append(arguments, libraryID)
	for _, lookup := range lookups {
		clauses = append(clauses, "(source_id = ? AND path_hash = ?)")
		arguments = append(arguments, lookup.SourceID, hashLocator(lookup.RelativePath))
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT `+fileLocationProjection+`,
		COALESCE(fl.timed_action_binding_key_hash, ''), `+fileLocationScanRecordCurrentSQL+`
		FROM file_locations fl LEFT JOIN media_inspections mi ON mi.blob_id = fl.blob_id
		WHERE fl.library_id = ? AND (`+strings.Join(clauses, " OR ")+`)
		ORDER BY fl.source_id, fl.relative_path`), arguments...)
	if err != nil {
		return nil, fmt.Errorf("find file locations: %w", err)
	}
	defer rows.Close()
	locations := make([]FileLocation, 0, len(lookups))
	for rows.Next() {
		var bindingKey string
		var recordCurrent bool
		location, err := scanFileLocation(rows, &bindingKey, &recordCurrent)
		if err != nil {
			return nil, err
		}
		location.ScanRecordCurrent = recordCurrent && location.Available &&
			bindingKey == timedActionMediaBindingKey(location.RelativePath)
		locations = append(locations, location)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate found file locations: %w", err)
	}
	return locations, nil
}

func scanScanJob(row rowScanner) (ScanJob, error) {
	var job ScanJob
	var errorMessage, startedAt, completedAt sql.NullString
	var createdAt, updatedAt string
	if err := row.Scan(&job.ID, &job.LibraryID, &job.Status, &job.Phase, &job.Counters.ObservedFiles,
		&job.Counters.HashedFiles, &job.Counters.UnchangedFiles, &job.Counters.MissingFiles,
		&job.Counters.FailedFiles, &job.Counters.BytesHashed,
		&errorMessage, &startedAt, &completedAt, &createdAt, &updatedAt, &job.Counters.NewFiles, &job.Counters.ChangedFiles, &job.SourceID); err != nil {
		return ScanJob{}, err
	}
	job.ErrorMessage = errorMessage.String
	var err error
	job.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return ScanJob{}, err
	}
	job.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return ScanJob{}, err
	}
	job.StartedAt, err = parseOptionalTime(startedAt)
	if err != nil {
		return ScanJob{}, err
	}
	job.CompletedAt, err = parseOptionalTime(completedAt)
	if err != nil {
		return ScanJob{}, err
	}
	return job, nil
}

// fileLocationScanRecordCurrentSQL is true when a location and its scan
// inventory row already hold what an unchanged observation would write.
const fileLocationScanRecordCurrentSQL = `(fl.missing_at IS NULL AND EXISTS (SELECT 1 FROM scan_inventory_entries si
		WHERE si.source_id = fl.source_id AND si.path_hash = fl.path_hash AND si.library_id = fl.library_id
		AND si.relative_path = fl.relative_path AND si.available = TRUE AND si.missing_at IS NULL
		AND si.blob_id = fl.blob_id AND si.verified_at IS NOT NULL
		AND si.size_bytes = fl.size_bytes AND si.modified_at = fl.modified_at))`

func scanFileLocation(row rowScanner, extra ...any) (FileLocation, error) {
	var location FileLocation
	var modifiedAt, observedAt, createdAt, updatedAt string
	var missingAt sql.NullString
	var inspectionStatus, container, videoCodec, frameRate, audioJSON, projection, stereoMode sql.NullString
	var subtitleCodec, hdrFormat sql.NullString
	var errorCode, errorMessage, inspectionStartedAt, inspectedAt sql.NullString
	var attemptCount, durationMS, width, height, bitDepth sql.NullInt64
	var hardwareAccelerationUsed sql.NullBool
	destinations := append([]any{&location.ID, &location.LibraryID, &location.SourceID, &location.BlobID,
		&location.RelativePath, &location.Size, &modifiedAt, &observedAt, &location.Available,
		&missingAt, &createdAt, &updatedAt, &inspectionStatus, &attemptCount, &container,
		&durationMS, &videoCodec, &width, &height, &frameRate, &audioJSON, &projection, &stereoMode,
		&subtitleCodec, &hdrFormat, &bitDepth, &hardwareAccelerationUsed, &errorCode, &errorMessage, &inspectionStartedAt, &inspectedAt,
		&location.CheapFingerprintsCurrent, &location.MD5FingerprintCurrent, &location.Cataloged}, extra...)
	if err := row.Scan(destinations...); err != nil {
		return FileLocation{}, fmt.Errorf("scan file location: %w", err)
	}
	var err error
	location.ModifiedAt, err = parseTime(modifiedAt)
	if err != nil {
		return FileLocation{}, err
	}
	location.ObservedAt, err = parseTime(observedAt)
	if err != nil {
		return FileLocation{}, err
	}
	location.MissingAt, err = parseOptionalTime(missingAt)
	if err != nil {
		return FileLocation{}, err
	}
	location.CreatedAt, err = parseTime(createdAt)
	if err != nil {
		return FileLocation{}, err
	}
	location.UpdatedAt, err = parseTime(updatedAt)
	if err != nil {
		return FileLocation{}, err
	}
	location.Inspection = MediaInspection{
		Status: InspectionStatus(inspectionStatus.String), AttemptCount: attemptCount.Int64,
		Container: container.String, DurationMS: durationMS.Int64, VideoCodec: videoCodec.String,
		Width: width.Int64, Height: height.Int64, FrameRate: frameRate.String,
		Projection: projection.String, StereoMode: stereoMode.String,
		SubtitleCodec: subtitleCodec.String, HDRFormat: hdrFormat.String, BitDepth: bitDepth.Int64,
		HardwareAccelerationUsed: hardwareAccelerationUsed.Bool,
		ErrorCode:                errorCode.String, ErrorMessage: errorMessage.String,
	}
	location.Inspection.Audio = make([]AudioStream, 0)
	if audioJSON.Valid && audioJSON.String != "" {
		if err := json.Unmarshal([]byte(audioJSON.String), &location.Inspection.Audio); err != nil {
			return FileLocation{}, fmt.Errorf("decode stored audio streams: %w", err)
		}
	}
	location.Inspection.StartedAt, err = parseOptionalTime(inspectionStartedAt)
	if err != nil {
		return FileLocation{}, err
	}
	location.Inspection.InspectedAt, err = parseOptionalTime(inspectedAt)
	if err != nil {
		return FileLocation{}, err
	}
	return location, nil
}

func requireChangedScanJob(result sql.Result) error {
	affected, err := result.RowsAffected()
	if err != nil {
		return fmt.Errorf("read changed scan job count: %w", err)
	}
	if affected == 0 {
		return ErrScanJobNotFound
	}
	return nil
}

func formatTime(value time.Time) string {
	return value.UTC().Format(time.RFC3339Nano)
}

func parseTime(value string) (time.Time, error) {
	parsed, err := time.Parse(time.RFC3339Nano, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("parse stored time: %w", err)
	}
	return parsed, nil
}

func parseOptionalTime(value sql.NullString) (*time.Time, error) {
	if !value.Valid {
		return nil, nil
	}
	parsed, err := parseTime(value.String)
	if err != nil {
		return nil, err
	}
	return &parsed, nil
}
