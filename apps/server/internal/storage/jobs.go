package storage

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
)

type JobStatus string
type JobType string

const (
	JobQueued     JobStatus = "queued"
	JobRunning    JobStatus = "running"
	JobCancelling JobStatus = "cancelling"
	JobSucceeded  JobStatus = "succeeded"
	JobFailed     JobStatus = "failed"
	JobCancelled  JobStatus = "cancelled"

	JobTypeLibraryScan      JobType = "library_scan"
	JobTypePathScan         JobType = "path_scan"
	JobTypeSyntheticMedia   JobType = "synthetic_media"
	JobTypeGeneratedAsset   JobType = "generated_asset"
	JobTypeAssistedApply    JobType = "assisted_apply"
	JobTypeMetadataProvider JobType = "metadata_provider"
	JobTypeExtensionTask    JobType = "extension_task"
	// JobTypeFingerprintBackfill queues every missing pHash in one library.
	JobTypeFingerprintBackfill JobType = "fingerprint_backfill"
	// JobTypeFingerprintRetry requeues every failed pHash in one library.
	JobTypeFingerprintRetry JobType = "fingerprint_retry"
	// JobTypeVRReclassification runs the VR detection rules over one
	// library's existing presentations, as a dry run or an apply.
	JobTypeVRReclassification JobType = "vr_reclassification"
	// JobTypePerformerIdentityBackfill runs the cross-provider performer identity check over one
	// library's existing performers, as a dry run or an apply.
	JobTypePerformerIdentityBackfill JobType = "performer_identity_backfill"
)

// jobStatuses is every job status. The unfiltered list reads each one, so a
// status missing here would hide its jobs.
var jobStatuses = []JobStatus{JobQueued, JobRunning, JobCancelling, JobSucceeded, JobFailed, JobCancelled}

// jobListWindow is how many of the newest jobs are searched for a type before
// every job of that type is read.
const jobListWindow = 1000

const (
	maxJobResultBytes = 8 * 1024
	maxJobDetailBytes = 4 * 1024
	maxJobEvents      = 200
	maxJobSubtasks    = 100
)

var (
	ErrJobNotFound        = errors.New("job not found")
	ErrInvalidJob         = errors.New("invalid job")
	ErrJobConflict        = errors.New("job state conflict")
	ErrJobLeaseLost       = errors.New("job lease lost")
	ErrJobCancellation    = errors.New("job cancellation requested")
	ErrJobSubtaskNotFound = errors.New("job subtask not found")
)

type JobProgress struct {
	Current int64
	Total   int64
	Unit    string
}

type JobError struct {
	Code    string
	Message string
}

type Job struct {
	ID                      string
	LibraryID               string
	Type                    JobType
	AssetType               string
	OwnerExtensionID        string
	IdempotencyKey          string
	ParentJobID             string
	Status                  JobStatus
	Progress                JobProgress
	Attempt                 int64
	MaxAttempts             int64
	LeaseOwner              string
	LeaseExpiresAt          *time.Time
	CancellationRequestedAt *time.Time
	ResultJSON              json.RawMessage
	RequestJSON             json.RawMessage
	Error                   JobError
	StartedAt               *time.Time
	CompletedAt             *time.Time
	UpdatedUnixNano         int64
	CreatedAt               time.Time
	UpdatedAt               time.Time
	Subtasks                []JobSubtask
}

type GeneratedAssetJobLane string

const (
	GeneratedAssetJobLaneBackground         GeneratedAssetJobLane = "background"
	GeneratedAssetJobLaneFingerprint        GeneratedAssetJobLane = "fingerprint"
	GeneratedAssetJobLaneInteractive        GeneratedAssetJobLane = "interactive"
	GeneratedAssetJobLaneInteractiveArtwork GeneratedAssetJobLane = "interactive_artwork"
	GeneratedAssetJobLaneArtwork            GeneratedAssetJobLane = "artwork"
	// GeneratedAssetJobLaneSceneOpen holds the jobs a person's playback asked
	// for, listed apart from a person's explicit requests so a
	// window of older scene-open jobs never hides one.
	GeneratedAssetJobLaneSceneOpen     GeneratedAssetJobLane = "scene_open"
	GeneratedAssetJobLaneViewedPreview GeneratedAssetJobLane = "viewed_preview"
	// GeneratedAssetJobLaneSprite holds background sprites, which decode a
	// whole video, apart from the quick thumbnails and previews.
	GeneratedAssetJobLaneSprite GeneratedAssetJobLane = "sprite"
	// GeneratedAssetJobLaneStereoPreview holds background stereo previews of
	// VR scenes, whose long encodes run apart from the background lane so
	// covers, previews and captions keep flowing.
	GeneratedAssetJobLaneStereoPreview GeneratedAssetJobLane = "stereo_preview"
	// GeneratedAssetJobLanePHashBackfill holds background fingerprints that
	// recompute a stored pHash under the preferred recipe (see
	// JobRequestPHashBackfill), apart from the first pHash of new videos.
	GeneratedAssetJobLanePHashBackfill GeneratedAssetJobLane = "phash_backfill"
	// GeneratedAssetJobLaneSeekVideo holds background seek videos, which
	// read a whole video, apart from every other presentation asset so a
	// long seek video never holds up covers, previews, or sprites.
	GeneratedAssetJobLaneSeekVideo GeneratedAssetJobLane = "seek_video"
)

type JobSubtask struct {
	ID        string
	JobID     string
	Key       string
	Label     string
	Status    JobStatus
	Progress  JobProgress
	Error     JobError
	CreatedAt time.Time
	UpdatedAt time.Time
}

type JobEvent struct {
	ID         string
	JobID      string
	LibraryID  string
	Sequence   int64
	Type       string
	Status     JobStatus
	Progress   JobProgress
	DetailJSON json.RawMessage
	CreatedAt  time.Time
}

type CreateJobParams struct {
	ID               string
	LibraryID        string
	Type             JobType
	OwnerExtensionID string
	IdempotencyKey   string
	ParentJobID      string
	MaxAttempts      int64
	ProgressTotal    int64
	ProgressUnit     string
	RequestJSON      json.RawMessage
}

type ListJobsParams struct {
	LibraryID             string
	Status                JobStatus
	Type                  JobType
	OwnerExtensionID      string
	ExcludeExtensionTasks bool
	Limit                 int
	AfterUpdatedAtNano    int64
	AfterID               string
}

type UpdateJobProgressParams struct {
	WorkerID string
	Progress JobProgress
	Detail   json.RawMessage
}

type FinishJobParams struct {
	WorkerID  string
	Status    JobStatus
	Result    json.RawMessage
	Error     JobError
	EventType string
	Detail    json.RawMessage
	// SceneCoverHold, for a cover-holding run that ends without trying its
	// scene, is written in the same transaction: the
	// job ends only if the hold is written.
	SceneCoverHold *SceneCoverHold
	// RetryScheduled marks a failed job whose work is already scheduled to
	// run again elsewhere (a rate-limited scheduled lookup whose refresh
	// target was deferred to the provider's hold). The processing summary
	// counts it as waiting to retry, not as a failure. It is
	// ignored for a status other than failed.
	RetryScheduled bool
}

type UpsertJobSubtaskParams struct {
	Key      string
	Label    string
	Status   JobStatus
	Progress JobProgress
	Error    JobError
}

const jobColumns = `id, library_id, job_type, COALESCE(owner_extension_id, ''), COALESCE(idempotency_key, ''), COALESCE(parent_job_id, ''),
	status, progress_current, progress_total, progress_unit, attempt, max_attempts, lease_owner,
	lease_expires_at, cancellation_requested_at, result_json, request_json, error_code, error_message,
	started_at, completed_at, updated_unix_nano, created_at, updated_at`

const qualifiedJobColumns = `jobs.id, jobs.library_id, jobs.job_type, COALESCE(jobs.owner_extension_id, ''),
	COALESCE(jobs.idempotency_key, ''), COALESCE(jobs.parent_job_id, ''), jobs.status, jobs.progress_current,
	jobs.progress_total, jobs.progress_unit, jobs.attempt, jobs.max_attempts, jobs.lease_owner,
	jobs.lease_expires_at, jobs.cancellation_requested_at, jobs.result_json, jobs.request_json,
	jobs.error_code, jobs.error_message, jobs.started_at, jobs.completed_at, jobs.updated_unix_nano,
	jobs.created_at, jobs.updated_at`

func (database *Database) CreateJob(ctx context.Context, params CreateJobParams) (Job, bool, error) {
	if err := validateCreateJob(params); err != nil {
		return Job{}, false, err
	}
	if _, err := database.GetLibrary(ctx, params.LibraryID); err != nil {
		return Job{}, false, err
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, false, fmt.Errorf("begin job creation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	if params.IdempotencyKey != "" {
		existing, findErr := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
			` FROM operational_jobs WHERE library_id = ? AND job_type = ? AND idempotency_key = ?`),
			params.LibraryID, params.Type, params.IdempotencyKey))
		if findErr == nil {
			if !jobRequestsEqual(existing.RequestJSON, params.RequestJSON) {
				return Job{}, false, fmt.Errorf("%w: idempotency key belongs to a different request", ErrJobConflict)
			}
			if err := database.loadJobSubtasksTx(ctx, tx, &existing); err != nil {
				return Job{}, false, err
			}
			return existing, false, nil
		}
		if !errors.Is(findErr, sql.ErrNoRows) {
			return Job{}, false, fmt.Errorf("find idempotent job: %w", findErr)
		}
	}
	if params.ParentJobID != "" {
		var parentLibrary string
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT library_id FROM operational_jobs WHERE id = ?`),
			params.ParentJobID).Scan(&parentLibrary); errors.Is(err, sql.ErrNoRows) || parentLibrary != params.LibraryID {
			return Job{}, false, fmt.Errorf("%w: parent job is not in this library", ErrInvalidJob)
		} else if err != nil {
			return Job{}, false, fmt.Errorf("validate parent job: %w", err)
		}
	}
	job, err := database.insertJobTx(ctx, tx, params)
	if err != nil {
		if isUniqueConstraintError(err) && params.IdempotencyKey != "" {
			_ = tx.Rollback()
			existing, lookupErr := database.GetJobByIdempotencyKey(ctx, params.LibraryID, params.Type, params.IdempotencyKey)
			if lookupErr == nil {
				if !jobRequestsEqual(existing.RequestJSON, params.RequestJSON) {
					return Job{}, false, fmt.Errorf("%w: idempotency key belongs to a different request", ErrJobConflict)
				}
				return existing, false, nil
			}
		}
		return Job{}, false, err
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "queued", json.RawMessage(`{}`)); err != nil {
		return Job{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, false, fmt.Errorf("commit job creation: %w", err)
	}
	return job, true, nil
}

func (database *Database) insertJobTx(ctx context.Context, tx *sql.Tx, params CreateJobParams) (Job, error) {
	id := strings.TrimSpace(params.ID)
	var err error
	if id == "" {
		id, err = newUUID()
		if err != nil {
			return Job{}, fmt.Errorf("create job identifier: %w", err)
		}
	}
	now := time.Now().UTC()
	requestJSON := normalizedJobRequest(params.RequestJSON)
	job := Job{ID: id, LibraryID: strings.TrimSpace(params.LibraryID), Type: params.Type,
		OwnerExtensionID: strings.TrimSpace(params.OwnerExtensionID),
		IdempotencyKey:   strings.TrimSpace(params.IdempotencyKey), ParentJobID: strings.TrimSpace(params.ParentJobID),
		Status: JobQueued, Progress: JobProgress{Total: params.ProgressTotal, Unit: strings.TrimSpace(params.ProgressUnit)},
		MaxAttempts: params.MaxAttempts, ResultJSON: json.RawMessage(`{}`), RequestJSON: requestJSON,
		UpdatedUnixNano: now.UnixNano(),
		CreatedAt:       now, UpdatedAt: now}
	var idempotency any
	if job.IdempotencyKey != "" {
		idempotency = job.IdempotencyKey
	}
	var parent any
	if job.ParentJobID != "" {
		parent = job.ParentJobID
	}
	_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO operational_jobs
		(id, library_id, job_type, owner_extension_id, idempotency_key, parent_job_id, status, progress_current,
		progress_total, progress_unit, attempt, max_attempts, lease_owner, lease_expires_at,
		cancellation_requested_at, result_json, request_json, error_code, error_message, next_event_sequence,
		started_at, completed_at, updated_unix_nano, created_at, updated_at, queue_class)
		VALUES (?, ?, ?, ?, ?, ?, ?, 0, ?, ?, 0, ?, '', NULL, NULL, '{}', ?, '', '', 1, NULL, NULL, ?, ?, ?, ?)`),
		job.ID, job.LibraryID, job.Type, job.OwnerExtensionID, idempotency, parent, job.Status, job.Progress.Total,
		job.Progress.Unit, job.MaxAttempts, string(job.RequestJSON), job.UpdatedUnixNano,
		formatTime(now), formatTime(now), metadataQueueClass(job.Type, job.RequestJSON))
	if err != nil {
		return Job{}, fmt.Errorf("create job: %w", err)
	}
	return job, nil
}

// MaxJobIdempotencyKeyBytes is the size limit for a job's idempotency key.
const MaxJobIdempotencyKeyBytes = 128

func validateCreateJob(params CreateJobParams) error {
	libraryID := strings.TrimSpace(params.LibraryID)
	ownerExtensionID := strings.TrimSpace(params.OwnerExtensionID)
	idempotency := strings.TrimSpace(params.IdempotencyKey)
	unit := strings.TrimSpace(params.ProgressUnit)
	if libraryID == "" || !validJobType(params.Type) || params.MaxAttempts < 1 || params.MaxAttempts > 20 ||
		params.ProgressTotal < 0 || len(idempotency) > MaxJobIdempotencyKeyBytes || len(unit) > 40 || len(params.ID) > 36 ||
		len(params.RequestJSON) > maxJobResultBytes || !validJSONObject(params.RequestJSON) ||
		len(ownerExtensionID) > 160 || strings.ContainsAny(ownerExtensionID, "\x00\r\n\t /!") ||
		(params.Type == JobTypeExtensionTask) != (ownerExtensionID != "") {
		return fmt.Errorf("%w: job creation fields are invalid", ErrInvalidJob)
	}
	return nil
}

func validJobType(jobType JobType) bool {
	return jobType == JobTypeLibraryScan || jobType == JobTypePathScan || jobType == JobTypeSyntheticMedia || jobType == JobTypeGeneratedAsset ||
		jobType == JobTypeAssistedApply || jobType == JobTypeMetadataProvider || jobType == JobTypeExtensionTask ||
		jobType == JobTypeFingerprintBackfill || jobType == JobTypeFingerprintRetry || jobType == JobTypeVRReclassification ||
		jobType == JobTypePerformerIdentityBackfill
}

func terminalJobStatus(status JobStatus) bool {
	return status == JobSucceeded || status == JobFailed || status == JobCancelled
}

func (database *Database) GetJob(ctx context.Context, libraryID, jobID string) (Job, error) {
	job, err := scanJob(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
		` FROM operational_jobs WHERE library_id = ? AND id = ?`), strings.TrimSpace(libraryID), strings.TrimSpace(jobID)))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("get job: %w", err)
	}
	if err := database.loadJobSubtasks(ctx, &job); err != nil {
		return Job{}, err
	}
	page := []Job{job}
	if err := database.loadJobAssetTypes(ctx, page); err != nil {
		return Job{}, err
	}
	job = page[0]
	return job, nil
}

func (database *Database) GetJobByIdempotencyKey(ctx context.Context, libraryID string, jobType JobType, key string) (Job, error) {
	job, err := scanJob(database.sql.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
		` FROM operational_jobs WHERE library_id = ? AND job_type = ? AND idempotency_key = ?`),
		strings.TrimSpace(libraryID), jobType, strings.TrimSpace(key)))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("get idempotent job: %w", err)
	}
	if err := database.loadJobSubtasks(ctx, &job); err != nil {
		return Job{}, err
	}
	return job, nil
}

func (database *Database) ListJobs(ctx context.Context, params ListJobsParams) ([]Job, error) {
	if strings.TrimSpace(params.LibraryID) == "" || params.Limit < 1 || params.Limit > 100 ||
		(params.Status != "" && !validJobStatus(params.Status)) || (params.Type != "" && !validJobType(params.Type)) ||
		(len(strings.TrimSpace(params.OwnerExtensionID)) > 160) ||
		(params.OwnerExtensionID != "" && params.Type != JobTypeExtensionTask) ||
		(params.ExcludeExtensionTasks && params.Type == JobTypeExtensionTask) ||
		(params.AfterID == "") != (params.AfterUpdatedAtNano == 0) {
		return nil, fmt.Errorf("%w: job list parameters are invalid", ErrInvalidJob)
	}
	var result []Job
	for _, query := range listJobsQueries(params) {
		var err error
		if result, err = database.queryJobs(ctx, query.sql, query.arguments); err != nil {
			return nil, err
		}
		if len(result) == params.Limit {
			break
		}
	}
	if err := database.loadJobSubtasksForJobs(ctx, result); err != nil {
		return nil, err
	}
	if err := database.loadJobAssetTypes(ctx, result); err != nil {
		return nil, err
	}
	return result, nil
}

type jobListQuery struct {
	sql       string
	arguments []any
}

const jobListOrder = ` ORDER BY updated_unix_nano DESC, id DESC LIMIT ?`

// listJobsQueries returns the queries for a page in the order to try them. The
// page is the first full one, or else what the last query returns.
func listJobsQueries(params ListJobsParams) []jobListQuery {
	filter, filterArguments := jobListFilter(params)
	all := jobListQuery{`SELECT ` + jobColumns + ` FROM operational_jobs WHERE library_id = ?`,
		[]any{strings.TrimSpace(params.LibraryID)}}
	if params.Status != "" {
		all.sql += ` AND status = ?`
		all.arguments = append(all.arguments, params.Status)
	}
	after, afterArguments := "", []any(nil)
	if params.AfterID != "" {
		after = ` AND (updated_unix_nano, id) < (?, ?)`
		afterArguments = []any{params.AfterUpdatedAtNano, params.AfterID}
	}
	all.sql += filter + after + jobListOrder
	all.arguments = append(append(append(all.arguments, filterArguments...), afterArguments...), params.Limit)
	// One status and one owner each have an index in list order.
	if params.Status != "" || params.OwnerExtensionID != "" {
		return []jobListQuery{all}
	}

	// The index in list order leads with the status, so the newest jobs are
	// read from each status and merged.
	newest := params.Limit
	if filter != "" {
		newest = jobListWindow
	}
	branches := make([]string, len(jobStatuses))
	var arguments []any
	for index, status := range jobStatuses {
		branches[index] = `(SELECT * FROM operational_jobs WHERE library_id = ? AND status = ?` + after + jobListOrder + `)`
		arguments = append(append(arguments, strings.TrimSpace(params.LibraryID), status), afterArguments...)
		arguments = append(arguments, newest)
	}
	merged := `(` + strings.Join(branches, ` UNION ALL `) + jobListOrder + `) jobs`
	arguments = append(arguments, newest)
	if filter == "" {
		return []jobListQuery{{`SELECT ` + jobColumns + ` FROM ` + merged + ` ORDER BY updated_unix_nano DESC, id DESC`, arguments}}
	}
	// A full page from the newest jobs is the right page. A rarer type needs
	// every job of that type.
	return []jobListQuery{{`SELECT ` + jobColumns + ` FROM ` + merged + ` WHERE TRUE` + filter + jobListOrder,
		append(append(arguments, filterArguments...), params.Limit)}, all}
}

func jobListFilter(params ListJobsParams) (string, []any) {
	filter, arguments := "", []any(nil)
	if params.Type != "" {
		filter += ` AND job_type = ?`
		arguments = append(arguments, params.Type)
	}
	if params.OwnerExtensionID != "" {
		filter += ` AND owner_extension_id = ?`
		arguments = append(arguments, strings.TrimSpace(params.OwnerExtensionID))
	}
	if params.ExcludeExtensionTasks {
		filter += ` AND job_type <> ?`
		arguments = append(arguments, JobTypeExtensionTask)
	}
	return filter, arguments
}

func (database *Database) queryJobs(ctx context.Context, query string, arguments []any) ([]Job, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("list jobs: %w", err)
	}
	defer rows.Close()
	result := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan listed job: %w", err)
		}
		result = append(result, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate jobs: %w", err)
	}
	return result, nil
}

// Resolve only assets referenced by this bounded page, using their primary keys.
// Never expose job request payloads (which can contain private locators) to clients.
func (database *Database) loadJobAssetTypes(ctx context.Context, jobs []Job) error {
	byAsset := make(map[string][]int)
	var args []any
	var placeholders []string
	for i, job := range jobs {
		if job.Type != JobTypeGeneratedAsset {
			continue
		}
		var request struct {
			AssetID string `json:"assetId"`
		}
		if json.Unmarshal(job.RequestJSON, &request) != nil || request.AssetID == "" {
			continue
		}
		if _, exists := byAsset[request.AssetID]; !exists {
			args = append(args, request.AssetID)
			placeholders = append(placeholders, "?")
		}
		byAsset[request.AssetID] = append(byAsset[request.AssetID], i)
	}
	if len(args) == 0 {
		return nil
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id,library_id,asset_type FROM generated_assets WHERE id IN (`+strings.Join(placeholders, ",")+`)`), args...)
	if err != nil {
		return fmt.Errorf("read job asset types: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		var id, library, kind string
		if err := rows.Scan(&id, &library, &kind); err != nil {
			return err
		}
		for _, i := range byAsset[id] {
			if jobs[i].LibraryID == library {
				jobs[i].AssetType = kind
			}
		}
	}
	return rows.Err()
}

// MetadataPoolBusy is a scheduling hint only. Keep two connections free
// for interactive reads on the normal 25-connection pool.
func (database *Database) MetadataPoolBusy() bool {
	stats := database.sql.Stats()
	return stats.MaxOpenConnections > 0 && stats.InUse >= max(1, stats.MaxOpenConnections-2)
}

// CountQueuedBackgroundMetadataJobs counts queued metadata provider jobs
// started by the server rather than a person: performer and studio jobs when
// people is true, and the rest otherwise. It reads the queue class each job
// was given when it was queued.
func (database *Database) CountQueuedBackgroundMetadataJobs(ctx context.Context, people bool) (int, error) {
	class := MetadataQueueBackground
	if people {
		class = MetadataQueuePeople
	}
	var count int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM operational_jobs
		WHERE job_type = ? AND status = ? AND queue_class = ?`), JobTypeMetadataProvider, JobQueued, class).Scan(&count); err != nil {
		return 0, fmt.Errorf("count queued background metadata jobs: %w", err)
	}
	return count, nil
}

func (database *Database) ListRunnableJobs(ctx context.Context, jobType JobType, limit int) ([]Job, error) {
	if !validJobType(jobType) || limit < 1 || limit > 500 {
		return nil, fmt.Errorf("%w: runnable job parameters are invalid", ErrInvalidJob)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT `+jobColumns+`
		FROM operational_jobs WHERE job_type = ? AND status = ? AND claim_not_before_unix_nano <= ?
		ORDER BY created_at ASC, id ASC LIMIT ?`),
		jobType, JobQueued, time.Now().UnixNano(), limit)
	if err != nil {
		return nil, fmt.Errorf("list runnable jobs: %w", err)
	}
	defer rows.Close()
	result := make([]Job, 0, limit)
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan runnable job: %w", err)
		}
		result = append(result, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate runnable jobs: %w", err)
	}
	return result, nil
}

func (database *Database) ListRunnableGeneratedAssetJobs(ctx context.Context, lane GeneratedAssetJobLane, limit int) ([]Job, error) {
	return database.runnableGeneratedAssetJobs(ctx, lane, limit, false, nil)
}

func (database *Database) ListRunnableGeneratedAssetJobsWithoutHeavy(ctx context.Context, lane GeneratedAssetJobLane, limit int) ([]Job, error) {
	return database.runnableGeneratedAssetJobs(ctx, lane, limit, true, nil)
}

// ListRunnableGeneratedAssetJobsHolding lists lane's runnable jobs as
// ListRunnableGeneratedAssetJobs (or ...WithoutHeavy, with skipHeavy) does,
// leaving out the background lanes' jobs of the held asset types: those the
// preview generation policy keeps queued for now, so they do
// not fill the listing ahead of the lane's other work. The interactive,
// scene-open and viewed-preview lanes hold nothing.
func (database *Database) ListRunnableGeneratedAssetJobsHolding(ctx context.Context, lane GeneratedAssetJobLane, limit int,
	skipHeavy bool, held []SeekAssetKind) ([]Job, error) {
	return database.runnableGeneratedAssetJobs(ctx, lane, limit, skipHeavy, held)
}

// heldAssetTypesSQL leaves out assets of the held types, and its arguments.
func heldAssetTypesSQL(held []SeekAssetKind) (string, []any) {
	if len(held) == 0 {
		return "", nil
	}
	arguments := make([]any, 0, len(held))
	for _, kind := range held {
		arguments = append(arguments, string(kind))
	}
	return " AND assets.asset_type NOT IN (" + placeholders(len(held)) + ")", arguments
}

// A failed upload or invalidation can precede job finalization. Recovery
// follows the durable queued job, including its backoff, for both sets.
const nonSpriteQueueSQL = `(assets.status IN ('pending','running') OR assets.status IN ('failed','stale'))
 AND assets.asset_type <> 'sprite' AND assets.job_id IS NOT NULL`

const providerThumbnailSQL = `assets.asset_type = 'thumbnail' AND assets.parameters_json LIKE '%"recipeVersion":"provider-%'`

// jobOfAssetSQL reads the job of each asset by its ID. OFFSET 0 keeps every condition outside from choosing the
// index, so none but the ID may stand inside: by the job's status PostgreSQL can go through the whole queue for each
// asset when its statistics know of no queued job, which is what they say once a library is finished.
const jobOfAssetSQL = `CROSS JOIN LATERAL (SELECT * FROM operational_jobs WHERE id=assets.job_id OFFSET 0) jobs`

// jobOfAssetPlanMode is the leading argument of the reads with jobOfAssetSQL: empty, or a mode that plans them anew
// each time. A connection would keep the plan it made while hardly any job was stored, as before a first import, and
// then read the whole table for each asset. These reads run every few seconds, and a plan costs less than a millisecond.
func (database *Database) jobOfAssetPlanMode() []any {
	if !database.planSceneFilters {
		return nil // The connection string picks another mode, which plansSceneFilters leaves alone.
	}
	return []any{pgx.QueryExecModeCacheDescribe}
}

// Start with the active provider thumbnail index and read its jobs by ID, even
// when an empty lane has to skip a large video queue.
func (database *Database) runnableArtworkJobs(ctx context.Context, interactive, skipHeavy bool, limit int) ([]Job, error) {
	priority := "NOT jobs." + interactiveAssetJobSQL
	// Treat selected scene covers and portraits equally. A steady supply
	// of new portraits must not strand covers that viewers are waiting for.
	order := `EXISTS (SELECT 1 FROM catalog_artwork_bindings b WHERE b.asset_id=assets.id
       AND ((b.target_kind='performer' AND b.role='portrait') OR (b.target_kind='scene' AND b.role='cover'))) DESC, `
	if interactive {
		priority = "jobs." + interactiveAssetJobSQL + ` AND jobs.request_json NOT LIKE '%` + sceneOpenRequestFragment + `%' AND NOT jobs.` + previewOnViewJobSQL
		order = ""
	}
	query := `SELECT ` + qualifiedJobColumns + `
 FROM generated_assets assets ` + jobOfAssetSQL + `
 WHERE jobs.job_type=? AND jobs.status=? AND jobs.claim_not_before_unix_nano<=? AND ` + priority + `
 AND ` + nonSpriteQueueSQL + ` AND ` + providerThumbnailSQL + excludeHeavyBackgroundSQL(skipHeavy) + `
 ORDER BY ` + order + `jobs.created_at,jobs.id LIMIT ?`
	return database.listRunnableGeneratedAssetJobQuery(ctx, query,
		append(database.jobOfAssetPlanMode(), JobTypeGeneratedAsset, JobQueued, time.Now().UnixNano(), limit))
}

func (database *Database) runnableGeneratedAssetJobs(ctx context.Context, lane GeneratedAssetJobLane, limit int, skipHeavy bool,
	held []SeekAssetKind) ([]Job, error) {
	if limit < 1 || limit > 500 {
		return nil, fmt.Errorf("%w: runnable generated asset job parameters are invalid", ErrInvalidJob)
	}
	for _, kind := range held {
		if !PreviewGenerationAssetType(string(kind)) {
			return nil, fmt.Errorf("%w: only preview generation asset types can be held", ErrInvalidJob)
		}
	}
	if lane == GeneratedAssetJobLaneArtwork || lane == GeneratedAssetJobLaneInteractiveArtwork {
		return database.runnableArtworkJobs(ctx, lane == GeneratedAssetJobLaneInteractiveArtwork, skipHeavy, limit)
	}
	if lane == GeneratedAssetJobLaneViewedPreview {
		return database.listRunnableGeneratedAssetJobs(ctx, "jobs."+interactiveAssetJobSQL+" AND jobs."+previewOnViewJobSQL,
			[]any{JobTypeGeneratedAsset, JobQueued}, limit)
	}
	if lane == GeneratedAssetJobLaneSceneOpen {
		// Scene-open jobs are interactive ones: the interactive partial index
		// narrows them first.
		return database.listRunnableGeneratedAssetJobs(ctx, "jobs."+interactiveAssetJobSQL+" AND jobs."+sceneOpenAssetJobSQL,
			[]any{JobTypeGeneratedAsset, JobQueued}, limit)
	}
	if lane == GeneratedAssetJobLaneInteractive {
		// Splitting this OR avoids probing every background asset when neither
		// interactive source has work. Each branch has a small partial index.
		// A person's explicit requests only: scene opens have their own lane.
		arguments := []any{JobTypeGeneratedAsset, JobQueued, likeFragment(sceneOpenRequestFragment)}
		explicit, err := database.listRunnableGeneratedAssetJobs(ctx,
			"jobs."+interactiveAssetJobSQL+" AND jobs.request_json NOT LIKE ? AND NOT jobs."+previewOnViewJobSQL+" AND NOT ("+providerThumbnailSQL+")", arguments, limit)
		if err != nil {
			return nil, err
		}
		legacy, err := database.listRunnableGeneratedAssetJobSubset(ctx, `SELECT job_id FROM generated_assets WHERE `+
			legacyInteractiveThumbnailSQL+` AND job_id IS NOT NULL`, limit)
		if err != nil {
			return nil, err
		}
		result := append(explicit, legacy...)
		sort.Slice(result, func(i, j int) bool {
			if result[i].CreatedAt.Equal(result[j].CreatedAt) {
				return result[i].ID < result[j].ID
			}
			return result[i].CreatedAt.Before(result[j].CreatedAt)
		})
		if len(result) > limit {
			result = result[:limit]
		}
		return result, nil
	}
	lanePredicate, laneArguments, err := generatedAssetLanePredicate(lane, skipHeavy)
	if err != nil {
		return nil, err
	}
	heldPredicate, heldArguments := heldAssetTypesSQL(held)
	lanePredicate += heldPredicate
	laneArguments = append(laneArguments, heldArguments...)
	arguments := append([]any{JobTypeGeneratedAsset, JobQueued}, laneArguments...)
	if lane == GeneratedAssetJobLaneSprite {
		return database.listRunnableGeneratedAssetJobs(ctx, lanePredicate, arguments, limit)
	}
	// Sparse lanes would otherwise walk the entire queued sprite backlog on
	// every empty poll. Start at the active non-sprite index, probing each job
	// by ID. Keep single frames first, then finish the small text manifests
	// for already-rendered sprites before decoding more video.
	order := ""
	if lane == GeneratedAssetJobLaneBackground {
		lanePredicate += " AND NOT jobs." + previewRefreshJobSQL
		order = "(assets.asset_type='thumbnail') DESC, (assets.asset_type='vtt') DESC, "
	}
	query := `SELECT ` + qualifiedJobColumns + ` FROM generated_assets assets ` + jobOfAssetSQL + `
        WHERE jobs.job_type=? AND jobs.status=? AND ` + nonSpriteQueueSQL + ` AND ` + lanePredicate + `
        AND jobs.claim_not_before_unix_nano<=?
        ORDER BY ` + order + `jobs.created_at,jobs.id LIMIT ?`
	arguments = append(append(database.jobOfAssetPlanMode(), arguments...), time.Now().UnixNano(), limit)
	normal, err := database.listRunnableGeneratedAssetJobQuery(ctx, query, arguments)
	if err != nil || lane != GeneratedAssetJobLaneBackground {
		return normal, err
	}
	if len(normal) != 0 {
		return normal, nil
	}
	backlogged, err := previewRefreshBacklogged(ctx, database.sql)
	if err != nil || backlogged {
		return normal, err
	}
	// The queue cap means this index contains at most one active job.
	refresh := `SELECT id FROM operational_jobs WHERE job_type='generated_asset' AND status='queued' AND ` + previewRefreshJobSQL
	if len(held) > 0 {
		// The refresh replaces a preview: a held preview type holds it too.
		// The held types were checked against the policy's own above.
		quoted := make([]string, 0, len(held))
		for _, kind := range held {
			quoted = append(quoted, "'"+string(kind)+"'")
		}
		refresh += ` AND NOT EXISTS (SELECT 1 FROM generated_assets assets WHERE assets.job_id=operational_jobs.id
			AND assets.asset_type IN (` + strings.Join(quoted, ",") + `))`
	}
	if skipHeavy {
		refresh += ` AND NOT EXISTS (SELECT 1 FROM generated_assets assets WHERE assets.job_id=operational_jobs.id
			AND ` + heavyBackgroundSourceSQL + `)`
	}
	return database.listRunnableGeneratedAssetJobSubset(ctx, refresh, limit)
}

// generatedAssetLanePredicate is the predicate, over operational_jobs jobs and
// generated_assets assets, that picks a background lane's queued jobs, and
// its arguments. The interactive, scene-open and viewed-preview lanes are
// listed by their own partial indexes instead.
func generatedAssetLanePredicate(lane GeneratedAssetJobLane, skipHeavy bool) (string, []any, error) {
	var lanePredicate string
	var arguments []any
	switch lane {
	case GeneratedAssetJobLaneFingerprint:
		lanePredicate = "assets.asset_type = ? AND jobs.request_json NOT LIKE ? AND jobs.request_json NOT LIKE ?"
	case GeneratedAssetJobLanePHashBackfill:
		lanePredicate = "assets.asset_type = ? AND jobs.request_json NOT LIKE ? AND jobs.request_json LIKE ?"
	case GeneratedAssetJobLaneSprite, GeneratedAssetJobLaneStereoPreview, GeneratedAssetJobLaneSeekVideo:
		lanePredicate = "assets.asset_type = ? AND jobs.request_json NOT LIKE ? AND NOT jobs." + previewRefreshJobSQL
	case GeneratedAssetJobLaneBackground:
		lanePredicate = "assets.asset_type <> ? AND jobs.request_json NOT LIKE ? AND NOT (assets.asset_type = ? AND (assets.parameters_json NOT LIKE ? OR assets.parameters_json LIKE ?)) AND assets.asset_type <> ? AND assets.asset_type <> ? AND assets.asset_type <> ? AND NOT (" + providerThumbnailSQL + ")"
	default:
		return "", nil, fmt.Errorf("%w: generated asset job lane is invalid", ErrInvalidJob)
	}
	if skipHeavy {
		lanePredicate += " AND NOT " + heavyBackgroundSourceSQL
	}
	switch lane {
	case GeneratedAssetJobLaneFingerprint, GeneratedAssetJobLanePHashBackfill:
		arguments = append(arguments, string(SeekAssetFingerprint), likeFragment(interactiveRequestFragment),
			likeFragment(phashBackfillRequestFragment))
	case GeneratedAssetJobLaneSprite:
		arguments = append(arguments, string(SeekAssetSprite), likeFragment(interactiveRequestFragment))
	case GeneratedAssetJobLaneStereoPreview:
		arguments = append(arguments, string(SeekAssetStereoPreview), likeFragment(interactiveRequestFragment))
	case GeneratedAssetJobLaneSeekVideo:
		arguments = append(arguments, string(SeekAssetVideo), likeFragment(interactiveRequestFragment))
	case GeneratedAssetJobLaneBackground:
		arguments = append(arguments, string(SeekAssetFingerprint), likeFragment(interactiveRequestFragment), generatedAssetThumbnailType, likeFragment(recipeVersionFragment), likeFragment(emptyRecipeVersionFragment), string(SeekAssetSprite), string(SeekAssetStereoPreview), string(SeekAssetVideo))
	}
	return lanePredicate, arguments, nil
}

func excludeHeavyBackgroundSQL(skip bool) string {
	if skip {
		return " AND NOT " + heavyBackgroundSourceSQL
	}
	return ""
}

// listRunnableGeneratedAssetJobs lists queued generated asset jobs matching
// predicate, oldest first.
func (database *Database) listRunnableGeneratedAssetJobs(ctx context.Context, predicate string, arguments []any,
	limit int) ([]Job, error) {
	// A job whose claim was deferred is not offered until its backoff passes.
	query := `SELECT ` + qualifiedJobColumns + ` FROM operational_jobs jobs
		JOIN generated_assets assets ON assets.job_id = jobs.id
		WHERE jobs.job_type = ? AND jobs.status = ? AND ` + predicate + `
		AND jobs.claim_not_before_unix_nano <= ?
		ORDER BY jobs.created_at ASC, jobs.id ASC LIMIT ?`
	return database.listRunnableGeneratedAssetJobQuery(ctx, query, append(arguments, time.Now().UnixNano(), limit))
}

// Resolve the narrow partial-index asset set first, then fetch its jobs by
// primary key. Keeping these as separate queries prevents PostgreSQL from
// choosing to scan the entire background queue when the subset is empty.
func (database *Database) listRunnableGeneratedAssetJobSubset(ctx context.Context, candidateQuery string, limit int) ([]Job, error) {
	rows, err := database.sql.QueryContext(ctx, candidateQuery)
	if err != nil {
		return nil, fmt.Errorf("list asset queue candidates: %w", err)
	}
	ids := []string{}
	seen := map[string]bool{}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan asset queue candidate: %w", err)
		}
		if !seen[id] {
			ids = append(ids, id)
			seen[id] = true
		}
	}
	iterationErr := rows.Err()
	_ = rows.Close() // Release the connection before fetching jobs.
	if iterationErr != nil {
		return nil, fmt.Errorf("iterate asset queue candidates: %w", iterationErr)
	}
	result := []Job{}
	for start := 0; start < len(ids); start += 500 {
		batch := ids[start:min(start+500, len(ids))]
		arguments := []any{JobTypeGeneratedAsset, JobQueued}
		for _, id := range batch {
			arguments = append(arguments, id)
		}
		query := `SELECT ` + qualifiedJobColumns + ` FROM operational_jobs jobs
			WHERE jobs.job_type=? AND jobs.status=? AND jobs.request_json NOT LIKE '%"interactive":true%'
			AND jobs.id IN (` + strings.TrimSuffix(strings.Repeat("?,", len(batch)), ",") + `)
			AND jobs.claim_not_before_unix_nano <= ?
			ORDER BY jobs.created_at,jobs.id LIMIT ?`
		jobs, err := database.listRunnableGeneratedAssetJobQuery(ctx, query, append(arguments, time.Now().UnixNano(), limit))
		if err != nil {
			return nil, err
		}
		result = append(result, jobs...)
		sort.Slice(result, func(i, j int) bool {
			if result[i].CreatedAt.Equal(result[j].CreatedAt) {
				return result[i].ID < result[j].ID
			}
			return result[i].CreatedAt.Before(result[j].CreatedAt)
		})
		if len(result) > limit {
			result = result[:limit]
		}
	}
	return result, nil
}

func (database *Database) listRunnableGeneratedAssetJobQuery(ctx context.Context, query string, arguments []any) ([]Job, error) {
	rows, err := database.sql.QueryContext(ctx, database.bind(query), arguments...)
	if err != nil {
		return nil, fmt.Errorf("list runnable generated asset jobs: %w", err)
	}
	defer rows.Close()
	result := []Job{}
	for rows.Next() {
		job, err := scanJob(rows)
		if err != nil {
			return nil, fmt.Errorf("scan runnable generated asset job: %w", err)
		}
		result = append(result, job)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate runnable generated asset jobs: %w", err)
	}
	return result, nil
}

// PruneFinishedJobs deletes up to limit jobs that finished before the cutoff,
// oldest first, together with their events, subtasks, and generated asset
// attempts. Jobs that scene claims still name as their provenance are kept,
// since deleting the job would delete those claims, and so is a VR
// reclassification dry run while an apply that names it is unfinished, since
// its proposals are all the apply may change.
func (database *Database) PruneFinishedJobs(ctx context.Context, before time.Time, limit int) (int64, error) {
	if before.IsZero() || limit < 1 || limit > 10_000 {
		return 0, fmt.Errorf("%w: job retention parameters are invalid", ErrInvalidJob)
	}
	result, err := database.sql.ExecContext(ctx, database.bind(`DELETE FROM operational_jobs WHERE id IN (
		SELECT jobs.id FROM operational_jobs jobs
		WHERE jobs.completed_at IS NOT NULL AND jobs.completed_at < ? AND jobs.status IN (?,?,?)
		AND NOT EXISTS (SELECT 1 FROM scene_metadata_claims claim WHERE claim.job_id=jobs.id)
		AND NOT EXISTS (SELECT 1 FROM scene_catalog_entity_claims claim WHERE claim.job_id=jobs.id)
		AND NOT EXISTS (SELECT 1 FROM operational_jobs apply WHERE apply.job_type=? AND apply.status IN (?,?,?)
			AND apply.request_json LIKE '%"dryRunJobId":"' || jobs.id || '"%')
		ORDER BY jobs.completed_at LIMIT ?)`),
		formatTime(before.UTC()), JobSucceeded, JobFailed, JobCancelled, JobTypeVRReclassification, JobQueued,
		JobRunning, JobCancelling, limit)
	if err != nil {
		return 0, fmt.Errorf("prune finished jobs: %w", err)
	}
	deleted, err := result.RowsAffected()
	if err != nil {
		return 0, fmt.Errorf("count pruned finished jobs: %w", err)
	}
	return deleted, nil
}

func validJobStatus(status JobStatus) bool {
	return slices.Contains(jobStatuses, status)
}

func (database *Database) ListJobEvents(ctx context.Context, libraryID, jobID string, afterSequence int64, limit int) ([]JobEvent, error) {
	if afterSequence < 0 || limit < 1 || limit > maxJobEvents {
		return nil, fmt.Errorf("%w: event cursor or limit is invalid", ErrInvalidJob)
	}
	var belongs int
	if err := database.sql.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM operational_jobs WHERE library_id = ? AND id = ?`),
		strings.TrimSpace(libraryID), strings.TrimSpace(jobID)).Scan(&belongs); err != nil {
		return nil, fmt.Errorf("validate event job: %w", err)
	}
	if belongs == 0 {
		return nil, ErrJobNotFound
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, job_id, library_id, sequence_number,
		event_type, status, progress_current, progress_total, progress_unit, detail_json, created_at
		FROM operational_job_events WHERE job_id = ? AND sequence_number > ? ORDER BY sequence_number ASC LIMIT ?`),
		strings.TrimSpace(jobID), afterSequence, limit)
	if err != nil {
		return nil, fmt.Errorf("list job events: %w", err)
	}
	defer rows.Close()
	result := make([]JobEvent, 0, limit)
	for rows.Next() {
		var event JobEvent
		var detail, created string
		if err := rows.Scan(&event.ID, &event.JobID, &event.LibraryID, &event.Sequence, &event.Type, &event.Status,
			&event.Progress.Current, &event.Progress.Total, &event.Progress.Unit, &detail, &created); err != nil {
			return nil, fmt.Errorf("scan job event: %w", err)
		}
		event.DetailJSON = json.RawMessage(detail)
		if event.CreatedAt, err = parseTime(created); err != nil {
			return nil, fmt.Errorf("parse job event time: %w", err)
		}
		result = append(result, event)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("iterate job events: %w", err)
	}
	return result, nil
}

// ClaimJob leases jobID to workerID. A queued generated asset job that makes
// a scene's automatic frame-grab
// cover while an agent cover may still come is not claimed:
// the gate is evaluated in this transaction, after every admission wait,
// so it cannot go stale before the claim. The job is canceled, its asset
// left stale for the walk, and ErrSceneCoverAwaited returned.
func (database *Database) ClaimJob(ctx context.Context, jobID, workerID string, leaseDuration time.Duration) (Job, error) {
	workerID = strings.TrimSpace(workerID)
	if workerID == "" || len(workerID) > 191 || leaseDuration < time.Second || leaseDuration > 10*time.Minute {
		return Job{}, fmt.Errorf("%w: lease fields are invalid", ErrInvalidJob)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("begin job claim: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id = ?`),
		strings.TrimSpace(jobID)))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("get job for claim: %w", err)
	}
	now := time.Now().UTC()
	if job.Status != JobQueued && !(job.Status == JobRunning && job.LeaseExpiresAt != nil && !job.LeaseExpiresAt.After(now)) {
		return Job{}, ErrJobConflict
	}
	if job.Attempt >= job.MaxAttempts {
		return Job{}, ErrJobConflict
	}
	if job.Type == JobTypeGeneratedAsset && JobRequestPreviewRefresh(string(job.RequestJSON)) {
		backlogged, err := previewRefreshBacklogged(ctx, tx)
		if err != nil {
			_ = tx.Rollback()
			return Job{}, database.DeferJobClaim(ctx, job.ID, err)
		}
		if backlogged {
			return Job{}, ErrPreviewRefreshDeferred
		}
	}
	if job.Type == JobTypeGeneratedAsset && job.Status == JobQueued && !JobRequestInteractive(string(job.RequestJSON)) {
		// Only a scene-cover-v1 frame depends on the gate, and a gate that
		// cannot be read never fails a job: the frame
		// is not claimed yet and stays queued, never made while the gate is
		// unknown, and waits out a backoff before it is listed again (round
		// 4). The gate's statements are bounded. A person's explicit request,
		// read from the job before the gate, never waits on the gate, not even
		// on an outage (round 4).
		held, err := database.holdAwaitedSceneCoverTx(ctx, tx, job.ID)
		if err != nil {
			_ = tx.Rollback()
			return Job{}, database.DeferJobClaim(ctx, job.ID, err)
		}
		if held {
			if err := tx.Commit(); err != nil {
				if ok, deferred := database.deferTimedOutClaim(ctx, tx, job, err); ok {
					return Job{}, deferred
				}
				return Job{}, fmt.Errorf("commit held job: %w", err)
			}
			return Job{}, ErrSceneCoverAwaited
		}
	}
	previousStatus := job.Status
	previousNano := job.UpdatedUnixNano
	job.Status = JobRunning
	job.Attempt++
	job.LeaseOwner = workerID
	leaseExpires := now.Add(leaseDuration)
	job.LeaseExpiresAt = &leaseExpires
	if job.StartedAt == nil {
		job.StartedAt = &now
	}
	job.UpdatedAt = now
	job.UpdatedUnixNano = now.UnixNano()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status = ?, attempt = ?, lease_owner = ?,
		lease_expires_at = ?, started_at = COALESCE(started_at, ?), updated_unix_nano = ?, updated_at = ?,
		claim_deferrals = 0, claim_not_before_unix_nano = 0
		WHERE id = ? AND status = ? AND updated_unix_nano = ?`), job.Status, job.Attempt, workerID,
		formatTime(leaseExpires), formatTime(now), job.UpdatedUnixNano, formatTime(now), job.ID, previousStatus, previousNano)
	if previousStatus == JobQueued {
		if ok, deferred := database.deferTimedOutClaim(ctx, tx, job, err); ok {
			return Job{}, deferred
		}
	}
	if err != nil {
		return Job{}, fmt.Errorf("claim job: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return Job{}, fmt.Errorf("read job claim result: %w", err)
		}
		return Job{}, ErrJobConflict
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "started", json.RawMessage(`{}`)); err != nil {
		if previousStatus == JobQueued {
			if ok, deferred := database.deferTimedOutClaim(ctx, tx, job, err); ok {
				return Job{}, deferred
			}
		}
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		if previousStatus == JobQueued {
			if ok, deferred := database.deferTimedOutClaim(ctx, tx, job, err); ok {
				return Job{}, deferred
			}
		}
		return Job{}, fmt.Errorf("commit job claim: %w", err)
	}
	return job, nil
}

// deferTimedOutClaim turns a queued claim's write that outlasted the
// session's statement bound (a slow or blocked writer, SQLSTATE 57014) into a
// deferred claim: the claim's transaction is
// rolled back first, so nothing of it is kept, and then the job's backoff is
// recorded. It covers every write the claim makes after its gate: the
// claim's UPDATE, its start event and the commit, and a held frame's commit.
func (database *Database) deferTimedOutClaim(ctx context.Context, tx *sql.Tx, job Job, err error) (bool, error) {
	if !statementTimedOut(err) {
		return false, nil
	}
	_ = tx.Rollback()
	return true, database.DeferJobClaim(ctx, job.ID, err)
}

func (database *Database) RetryExtensionTaskJob(ctx context.Context, jobID, workerID, code, message string) (Job, error) {
	return database.retryRunningJob(ctx, jobID, workerID, code, message, JobTypeExtensionTask, "extension-task")
}

func (database *Database) RetryMetadataProviderJob(ctx context.Context, jobID, workerID, code, message string) (Job, error) {
	return database.retryRunningJob(ctx, jobID, workerID, code, message, JobTypeMetadataProvider, "metadata-provider")
}

func (database *Database) RetryPathScanJob(ctx context.Context, jobID, workerID, code, message string) (Job, error) {
	return database.retryRunningJob(ctx, jobID, workerID, code, message, JobTypePathScan, "path-scan")
}

func (database *Database) retryRunningJob(ctx context.Context, jobID, workerID, code, message string,
	expectedType JobType, step string) (Job, error) {
	code, message, workerID = strings.TrimSpace(code), strings.TrimSpace(message), strings.TrimSpace(workerID)
	if workerID == "" || code == "" || len(code) > 64 || len(message) > 1000 {
		return Job{}, ErrInvalidJob
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("begin %s retry: %w", step, err)
	}
	defer tx.Rollback()
	detail, _ := json.Marshal(map[string]string{"step": step})
	job, err := database.retryLeasedJobTx(ctx, tx, leasedJobRetry{JobID: jobID, WorkerID: workerID,
		Type: expectedType, Error: JobError{Code: code, Message: message}, Detail: detail})
	if err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("commit %s retry: %w", step, err)
	}
	return job, nil
}

// OperationalJob transitions.
//
// This module is the only writer of operational_jobs status. Each transition
// below owns its guard, clears the lease when the job leaves a worker, appends
// the job's next sequenced event and checks that exactly the guarded row
// changed. A transition with a Tx suffix joins the caller's transaction and
// never commits, so the caller's asset and event rows commit or roll back with
// the job. The transitions are:
//
//   - ClaimJob: queued, or running with an expired lease, to running ("started").
//   - retryLeasedJobTx: running under the caller's live lease, with attempts
//     left, to queued ("retry_scheduled").
//   - cancelJobTx: one of the named statuses to canceled ("cancelled").
//   - RequestJobCancellation: queued to canceled, or running to canceling.
//     It refuses a mirrored job, which is canceled through its owner.
//   - FinishJob: running or canceling under the caller's live lease, or
//     ownerless queued, to a terminal status.
//   - recoverAbandonedJob: running or canceling with an expired lease to
//     queued, failed or canceled.
//   - advanceMirroredJobTx: a mirrored job to running ("started",
//     "progress") or canceling ("cancellation_requested"). A canceling
//     job stays canceling.
//   - finishMirroredJobTx: a mirrored job to a terminal status.
//
// A mirrored job is the OperationalJob of work whose lifecycle another record
// owns and guards in the same transaction: the shared library-scan job follows
// its ScanJob. It never holds a lease, so lease recovery passes it by, and its
// transitions check only that the job of that type exists and that it never
// moves back from canceling. The owner's guard decides whether the step may
// happen.
//
// UpdateJobProgress renews a lease without changing status. Reconciliation
// cancels seek-asset jobs whose source changed through cancelJobTx.

// leasedJobRetry names the worker and job type a retry must match, and the
// error and event detail it records.
type leasedJobRetry struct {
	JobID    string
	WorkerID string
	Type     JobType
	Error    JobError
	Detail   json.RawMessage
}

// retryLeasedJobTx returns a running job to the queue for its next attempt. It
// refuses a job of another type, another worker's lease, a job not running or
// one on its final attempt with ErrJobConflict, and an expired lease with
// ErrJobLeaseLost. The attempt count is kept; ClaimJob advances it.
func (database *Database) retryLeasedJobTx(ctx context.Context, tx *sql.Tx, retry leasedJobRetry) (Job, error) {
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id=?`),
		retry.JobID))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("get job for retry: %w", err)
	}
	if job.Type != retry.Type || job.Status != JobRunning || job.LeaseOwner != retry.WorkerID ||
		job.Attempt >= job.MaxAttempts {
		return Job{}, ErrJobConflict
	}
	now := time.Now().UTC()
	if job.LeaseExpiresAt == nil || !job.LeaseExpiresAt.After(now) {
		return Job{}, ErrJobLeaseLost
	}
	previousNano := job.UpdatedUnixNano
	job.Status, job.Error, job.LeaseOwner, job.LeaseExpiresAt = JobQueued, retry.Error, "", nil
	job.UpdatedAt, job.UpdatedUnixNano = now, now.UnixNano()
	// A job returning to the queue is classified again, so admission counts
	// it in its lane even if it was queued before it had a class.
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status=?,error_code=?,error_message=?,
		lease_owner='',lease_expires_at=NULL,updated_unix_nano=?,updated_at=?,queue_class=?
		WHERE id=? AND status=? AND lease_owner=? AND updated_unix_nano=?`), JobQueued, job.Error.Code,
		job.Error.Message, job.UpdatedUnixNano, formatTime(now), metadataQueueClass(job.Type, job.RequestJSON),
		job.ID, JobRunning, retry.WorkerID, previousNano)
	if err != nil {
		return Job{}, fmt.Errorf("queue job retry: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return Job{}, fmt.Errorf("read job retry result: %w", err)
		}
		return Job{}, ErrJobConflict
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "retry_scheduled", retry.Detail); err != nil {
		return Job{}, err
	}
	return job, nil
}

// jobCancellation names the statuses a job may be canceled from, and the
// terminal error and event detail the cancellation records.
type jobCancellation struct {
	JobID  string
	From   []JobStatus
	Error  JobError
	Detail json.RawMessage
	At     time.Time
}

// cancelJobTx moves a job in one of the From statuses to canceled and records
// its terminal "cancelled" event. It reports false, and writes nothing, when
// the job has already left those statuses, so a repeated or racing
// cancellation is a no-op. It does not record a cancellation request.
func (database *Database) cancelJobTx(ctx context.Context, tx *sql.Tx, cancellation jobCancellation) (Job, bool, error) {
	if len(cancellation.From) == 0 || cancellation.At.IsZero() {
		return Job{}, false, fmt.Errorf("%w: job cancellation is invalid", ErrInvalidJob)
	}
	at := formatTime(cancellation.At)
	arguments := []any{JobCancelled, cancellation.Error.Code, cancellation.Error.Message, at, at,
		cancellation.At.UnixNano(), cancellation.JobID}
	for _, status := range cancellation.From {
		if terminalJobStatus(status) {
			return Job{}, false, fmt.Errorf("%w: a terminal job cannot be canceled", ErrInvalidJob)
		}
		arguments = append(arguments, status)
	}
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status=?,error_code=?,
		error_message=?,lease_owner='',lease_expires_at=NULL,completed_at=?,updated_at=?,updated_unix_nano=?
		WHERE id=? AND status IN (?`+strings.Repeat(",?", len(cancellation.From)-1)+`)`), arguments...)
	if err != nil {
		return Job{}, false, fmt.Errorf("cancel job: %w", err)
	}
	affected, err := result.RowsAffected()
	if err != nil {
		return Job{}, false, fmt.Errorf("read job cancellation result: %w", err)
	}
	if affected == 0 {
		return Job{}, false, nil
	}
	if affected != 1 {
		return Job{}, false, ErrJobConflict
	}
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id=?`),
		cancellation.JobID))
	if err != nil {
		return Job{}, false, fmt.Errorf("reload canceled job: %w", err)
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "cancelled", cancellation.Detail); err != nil {
		return Job{}, false, fmt.Errorf("record job cancellation: %w", err)
	}
	return job, true, nil
}

// mirroredJobAdvance names a mirrored job's next live status, the progress it
// reports and the event that records the step.
type mirroredJobAdvance struct {
	JobID    string
	Type     JobType
	Status   JobStatus
	Progress JobProgress
	Event    string
	Detail   json.RawMessage
	At       time.Time
}

// advanceMirroredJobTx moves a mirrored job to running or canceling and
// records the step's event. Running reports the given progress, keeping the
// stored unit when none is given, and counts the first start as attempt 1; a
// job already canceling records the progress but stays canceling, so the
// event carries the canceling status. Canceling keeps the stored progress
// and records the first request time. A live mirrored job carries no error
// message. It returns ErrJobNotFound when no job of that type exists.
func (database *Database) advanceMirroredJobTx(ctx context.Context, tx *sql.Tx, advance mirroredJobAdvance) (Job, error) {
	if (advance.Status != JobRunning && advance.Status != JobCancelling) || advance.At.IsZero() {
		return Job{}, fmt.Errorf("%w: mirrored job advance is invalid", ErrInvalidJob)
	}
	at := formatTime(advance.At)
	assignments := `status=CASE WHEN status=? THEN status ELSE ? END,error_message='',updated_unix_nano=?,updated_at=?`
	arguments := []any{JobCancelling, advance.Status, advance.At.UnixNano(), at}
	if advance.Status == JobCancelling {
		assignments += `,cancellation_requested_at=COALESCE(cancellation_requested_at,?)`
		arguments = append(arguments, at)
	}
	if advance.Status == JobRunning {
		assignments += `,progress_current=?,progress_total=?,
			progress_unit=CASE WHEN ?='' THEN progress_unit ELSE ? END,
			attempt=CASE WHEN attempt=0 THEN 1 ELSE attempt END,started_at=COALESCE(started_at,?)`
		arguments = append(arguments, advance.Progress.Current, advance.Progress.Total, advance.Progress.Unit,
			advance.Progress.Unit, at)
	}
	arguments = append(arguments, advance.JobID, advance.Type)
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET `+assignments+`
		WHERE id=? AND job_type=?`), arguments...)
	if err != nil {
		return Job{}, fmt.Errorf("advance mirrored job: %w", err)
	}
	job, err := database.reloadMirroredJobTx(ctx, tx, advance.JobID, result)
	if err != nil {
		return Job{}, err
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, advance.Event, advance.Detail); err != nil {
		return Job{}, fmt.Errorf("record mirrored job step: %w", err)
	}
	return job, nil
}

// mirroredJobFinish names a mirrored job's terminal status, final progress and
// error, and the event detail that records them.
type mirroredJobFinish struct {
	JobID    string
	Type     JobType
	Status   JobStatus
	Progress JobProgress
	Error    JobError
	Detail   json.RawMessage
	At       time.Time
}

// finishMirroredJobTx moves a mirrored job to a terminal status and records
// the event named after that status. It returns ErrJobNotFound when no job of
// that type exists.
func (database *Database) finishMirroredJobTx(ctx context.Context, tx *sql.Tx, finish mirroredJobFinish) (Job, error) {
	if !terminalJobStatus(finish.Status) || finish.At.IsZero() {
		return Job{}, fmt.Errorf("%w: mirrored job finish is invalid", ErrInvalidJob)
	}
	at := formatTime(finish.At)
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status=?,
		progress_current=?,progress_total=?,progress_unit=?,error_code=?,error_message=?,
		lease_owner='',lease_expires_at=NULL,completed_at=?,updated_unix_nano=?,updated_at=?
		WHERE id=? AND job_type=?`), finish.Status, finish.Progress.Current, finish.Progress.Total,
		finish.Progress.Unit, finish.Error.Code, finish.Error.Message, at, finish.At.UnixNano(), at,
		finish.JobID, finish.Type)
	if err != nil {
		return Job{}, fmt.Errorf("finish mirrored job: %w", err)
	}
	job, err := database.reloadMirroredJobTx(ctx, tx, finish.JobID, result)
	if err != nil {
		return Job{}, err
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, string(finish.Status), finish.Detail); err != nil {
		return Job{}, fmt.Errorf("record mirrored job finish: %w", err)
	}
	return job, nil
}

// reloadMirroredJobTx checks that a mirrored transition changed exactly its
// job and reads the job back for the transition's event.
func (database *Database) reloadMirroredJobTx(ctx context.Context, tx *sql.Tx, jobID string, result sql.Result) (Job, error) {
	affected, err := result.RowsAffected()
	if err != nil {
		return Job{}, fmt.Errorf("read mirrored job result: %w", err)
	}
	if affected == 0 {
		return Job{}, ErrJobNotFound
	}
	if affected != 1 {
		return Job{}, ErrJobConflict
	}
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id=?`), jobID))
	if err != nil {
		return Job{}, fmt.Errorf("reload mirrored job: %w", err)
	}
	return job, nil
}

func (database *Database) UpdateJobProgress(ctx context.Context, jobID string, params UpdateJobProgressParams, leaseDuration time.Duration) (Job, error) {
	if err := validateJobProgress(params.Progress); err != nil || strings.TrimSpace(params.WorkerID) == "" ||
		len(params.Detail) > maxJobDetailBytes || !validJSONObject(params.Detail) || leaseDuration < time.Second || leaseDuration > 10*time.Minute {
		return Job{}, fmt.Errorf("%w: progress update is invalid", ErrInvalidJob)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("begin job progress: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id = ?`), jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("get job for progress: %w", err)
	}
	if job.Status == JobCancelling {
		return Job{}, ErrJobCancellation
	}
	now := time.Now().UTC()
	if job.Status != JobRunning || job.LeaseOwner != strings.TrimSpace(params.WorkerID) ||
		job.LeaseExpiresAt == nil || !job.LeaseExpiresAt.After(now) {
		return Job{}, ErrJobLeaseLost
	}
	leaseExpires := now.Add(leaseDuration)
	previousNano := job.UpdatedUnixNano
	job.Progress = params.Progress
	job.LeaseExpiresAt = &leaseExpires
	job.UpdatedAt = now
	job.UpdatedUnixNano = now.UnixNano()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET progress_current = ?, progress_total = ?,
		progress_unit = ?, lease_expires_at = ?, updated_unix_nano = ?, updated_at = ?
		WHERE id = ? AND status = ? AND lease_owner = ? AND updated_unix_nano = ?`),
		job.Progress.Current, job.Progress.Total, job.Progress.Unit, formatTime(leaseExpires), job.UpdatedUnixNano,
		formatTime(now), job.ID, JobRunning, job.LeaseOwner, previousNano)
	if err != nil {
		return Job{}, fmt.Errorf("update job progress: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return Job{}, fmt.Errorf("read job progress result: %w", err)
		}
		return Job{}, ErrJobLeaseLost
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, "progress", normalizedJobDetail(params.Detail)); err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("commit job progress: %w", err)
	}
	return job, nil
}

func validateJobProgress(progress JobProgress) error {
	if progress.Current < 0 || progress.Total < 0 || (progress.Total > 0 && progress.Current > progress.Total) ||
		len(strings.TrimSpace(progress.Unit)) > 40 {
		return ErrInvalidJob
	}
	return nil
}

func validJSONObject(value json.RawMessage) bool {
	if len(value) == 0 {
		return true
	}
	var object map[string]any
	return json.Unmarshal(value, &object) == nil && object != nil
}

func normalizedJobDetail(value json.RawMessage) json.RawMessage {
	if len(value) == 0 {
		return json.RawMessage(`{}`)
	}
	return append(json.RawMessage(nil), value...)
}

func normalizedJobRequest(value json.RawMessage) json.RawMessage {
	return normalizedJobDetail(value)
}

func jobRequestsEqual(left, right json.RawMessage) bool {
	var leftObject, rightObject map[string]any
	if json.Unmarshal(normalizedJobRequest(left), &leftObject) != nil ||
		json.Unmarshal(normalizedJobRequest(right), &rightObject) != nil {
		return false
	}
	return reflect.DeepEqual(leftObject, rightObject)
}

func (database *Database) RequestJobCancellation(ctx context.Context, libraryID, jobID string) (Job, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("begin job cancellation: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+
		` FROM operational_jobs WHERE library_id = ? AND id = ?`), strings.TrimSpace(libraryID), strings.TrimSpace(jobID)))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("get job for cancellation: %w", err)
	}
	if job.Type == JobTypeLibraryScan {
		// The ScanJob owns its shared job; canceling the shared job alone
		// would leave the scan running and be overwritten by its next step.
		return Job{}, fmt.Errorf("%w: a library scan is canceled through its scan", ErrJobConflict)
	}
	if terminalJobStatus(job.Status) || job.Status == JobCancelling {
		if err := database.loadJobSubtasksTx(ctx, tx, &job); err != nil {
			return Job{}, err
		}
		return job, nil
	}
	now := time.Now().UTC()
	previousStatus := job.Status
	previousNano := job.UpdatedUnixNano
	job.CancellationRequestedAt = &now
	job.UpdatedAt = now
	job.UpdatedUnixNano = now.UnixNano()
	if job.Status == JobQueued {
		job.Status = JobCancelled
		job.CompletedAt = &now
		job.LeaseOwner = ""
		job.LeaseExpiresAt = nil
	} else {
		job.Status = JobCancelling
	}
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status = ?,
		cancellation_requested_at = ?, completed_at = ?, lease_owner = ?, lease_expires_at = ?,
		updated_unix_nano = ?, updated_at = ? WHERE id = ? AND status = ? AND updated_unix_nano = ?`),
		job.Status, formatTime(now), nullableTime(job.CompletedAt), job.LeaseOwner, nullableTime(job.LeaseExpiresAt),
		job.UpdatedUnixNano, formatTime(now), job.ID, previousStatus, previousNano)
	if err != nil {
		return Job{}, fmt.Errorf("request job cancellation: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return Job{}, fmt.Errorf("read job cancellation result: %w", err)
		}
		return Job{}, ErrJobConflict
	}
	if job.Status == JobCancelled {
		if err := database.cancelGeneratedAssetForJobTx(ctx, tx, job, now); err != nil {
			return Job{}, err
		}
	}
	eventType := "cancellation_requested"
	if job.Status == JobCancelled {
		eventType = "cancelled"
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, eventType, json.RawMessage(`{}`)); err != nil {
		return Job{}, err
	}
	if err := database.loadJobSubtasksTx(ctx, tx, &job); err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("commit job cancellation: %w", err)
	}
	return job, nil
}

func (database *Database) FinishJob(ctx context.Context, jobID string, params FinishJobParams) (Job, error) {
	if !terminalJobStatus(params.Status) || len(params.Result) > maxJobResultBytes || !validJSONObject(params.Result) ||
		len(strings.TrimSpace(params.Error.Code)) > 64 || len(strings.TrimSpace(params.Error.Message)) > 1000 ||
		len(params.Detail) > maxJobDetailBytes || !validJSONObject(params.Detail) {
		return Job{}, fmt.Errorf("%w: terminal job fields are invalid", ErrInvalidJob)
	}
	if params.Status == JobFailed && strings.TrimSpace(params.Error.Code) == "" {
		return Job{}, fmt.Errorf("%w: failed jobs require an error code", ErrInvalidJob)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, fmt.Errorf("begin job completion: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id = ?`), jobID))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, ErrJobNotFound
	}
	if err != nil {
		return Job{}, fmt.Errorf("get job for completion: %w", err)
	}
	if terminalJobStatus(job.Status) {
		if job.Status != params.Status {
			return Job{}, ErrJobConflict
		}
		if err := database.loadJobSubtasksTx(ctx, tx, &job); err != nil {
			return Job{}, err
		}
		return job, nil
	}
	workerID := strings.TrimSpace(params.WorkerID)
	now := time.Now().UTC()
	// A worker may only settle its current, unexpired lease. Recovery can
	// leave the job queued or give it to another worker while the old call
	// is still unwinding. Ownerless queued failure remains available to
	// dispatch admission; it must not accept a retired worker's completion.
	if (job.Status == JobRunning || job.Status == JobCancelling) &&
		(workerID == "" || job.LeaseOwner != workerID || job.LeaseExpiresAt == nil || !job.LeaseExpiresAt.After(now)) {
		return Job{}, ErrJobLeaseLost
	}
	if job.Status == JobQueued && workerID != "" {
		return Job{}, ErrJobLeaseLost
	}
	if job.Status == JobCancelling && params.Status != JobCancelled {
		return Job{}, ErrJobCancellation
	}
	previousStatus := job.Status
	previousNano := job.UpdatedUnixNano
	job.Status = params.Status
	job.ResultJSON = normalizedJobDetail(params.Result)
	job.Error = JobError{Code: strings.TrimSpace(params.Error.Code), Message: strings.TrimSpace(params.Error.Message)}
	job.LeaseOwner = ""
	job.LeaseExpiresAt = nil
	job.CompletedAt = &now
	job.UpdatedAt = now
	job.UpdatedUnixNano = now.UnixNano()
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status = ?, result_json = ?,
		error_code = ?, error_message = ?, retry_scheduled = ?, lease_owner = '', lease_expires_at = NULL, completed_at = ?,
		updated_unix_nano = ?, updated_at = ? WHERE id = ? AND status = ? AND updated_unix_nano = ?`),
		job.Status, string(job.ResultJSON), job.Error.Code, job.Error.Message,
		params.Status == JobFailed && params.RetryScheduled, formatTime(now), job.UpdatedUnixNano,
		formatTime(now), job.ID, previousStatus, previousNano)
	if err != nil {
		return Job{}, fmt.Errorf("finish job: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return Job{}, fmt.Errorf("read job completion result: %w", err)
		}
		return Job{}, ErrJobConflict
	}
	if job.Type == JobTypeGeneratedAsset && (job.Status == JobFailed || job.Status == JobCancelled) {
		if err := database.recoverGeneratedAssetTx(ctx, tx, job, now); err != nil {
			return Job{}, err
		}
	}
	if params.SceneCoverHold != nil {
		if err := database.writeSceneCoverHoldTx(ctx, tx, *params.SceneCoverHold); err != nil {
			return Job{}, fmt.Errorf("write the run's scene cover hold: %w", err)
		}
	}
	eventType := strings.TrimSpace(params.EventType)
	if eventType == "" {
		eventType = string(job.Status)
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, eventType, normalizedJobDetail(params.Detail)); err != nil {
		return Job{}, err
	}
	if err := database.loadJobSubtasksTx(ctx, tx, &job); err != nil {
		return Job{}, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, fmt.Errorf("commit job completion: %w", err)
	}
	return job, nil
}

func nullableTime(value *time.Time) any {
	if value == nil {
		return nil
	}
	return formatTime(*value)
}

func (database *Database) UpsertJobSubtask(ctx context.Context, jobID string, params UpsertJobSubtaskParams) (JobSubtask, error) {
	params.Key = strings.TrimSpace(params.Key)
	params.Label = strings.TrimSpace(params.Label)
	params.Error.Code = strings.TrimSpace(params.Error.Code)
	params.Error.Message = strings.TrimSpace(params.Error.Message)
	if params.Key == "" || len(params.Key) > 80 || params.Label == "" || len(params.Label) > 160 ||
		!validJobStatus(params.Status) || params.Status == JobCancelling || validateJobProgress(params.Progress) != nil ||
		len(params.Error.Code) > 64 || len(params.Error.Message) > 1000 {
		return JobSubtask{}, fmt.Errorf("%w: subtask fields are invalid", ErrInvalidJob)
	}
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return JobSubtask{}, fmt.Errorf("begin subtask update: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	var parentStatus JobStatus
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT status FROM operational_jobs WHERE id = ?`), jobID).Scan(&parentStatus); errors.Is(err, sql.ErrNoRows) {
		return JobSubtask{}, ErrJobNotFound
	} else if err != nil {
		return JobSubtask{}, fmt.Errorf("get subtask job: %w", err)
	}
	if terminalJobStatus(parentStatus) {
		return JobSubtask{}, ErrJobConflict
	}
	existing, err := scanJobSubtask(tx.QueryRowContext(ctx, database.bind(`SELECT id, job_id, subtask_key, label,
		status, progress_current, progress_total, error_code, error_message, created_at, updated_at
		FROM operational_job_subtasks WHERE job_id = ? AND subtask_key = ?`), jobID, params.Key))
	now := time.Now().UTC()
	if errors.Is(err, sql.ErrNoRows) {
		var count int
		if err := tx.QueryRowContext(ctx, database.bind(`SELECT COUNT(*) FROM operational_job_subtasks WHERE job_id = ?`), jobID).Scan(&count); err != nil {
			return JobSubtask{}, fmt.Errorf("count job subtasks: %w", err)
		}
		if count >= maxJobSubtasks {
			return JobSubtask{}, fmt.Errorf("%w: subtask limit reached", ErrInvalidJob)
		}
		id, idErr := newUUID()
		if idErr != nil {
			return JobSubtask{}, fmt.Errorf("create subtask identifier: %w", idErr)
		}
		existing = JobSubtask{ID: id, JobID: jobID, Key: params.Key, CreatedAt: now}
		_, err = tx.ExecContext(ctx, database.bind(`INSERT INTO operational_job_subtasks
			(id, job_id, subtask_key, label, status, progress_current, progress_total, error_code,
			error_message, created_at, updated_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`),
			existing.ID, jobID, params.Key, params.Label, params.Status, params.Progress.Current,
			params.Progress.Total, params.Error.Code, params.Error.Message, formatTime(now), formatTime(now))
	} else if err == nil {
		_, err = tx.ExecContext(ctx, database.bind(`UPDATE operational_job_subtasks SET label = ?, status = ?,
			progress_current = ?, progress_total = ?, error_code = ?, error_message = ?, updated_at = ?
			WHERE id = ?`), params.Label, params.Status, params.Progress.Current, params.Progress.Total,
			params.Error.Code, params.Error.Message, formatTime(now), existing.ID)
	} else {
		return JobSubtask{}, fmt.Errorf("get job subtask: %w", err)
	}
	if err != nil {
		return JobSubtask{}, fmt.Errorf("write job subtask: %w", err)
	}
	existing.Label = params.Label
	existing.Status = params.Status
	existing.Progress = params.Progress
	existing.Error = params.Error
	existing.UpdatedAt = now
	if err := tx.Commit(); err != nil {
		return JobSubtask{}, fmt.Errorf("commit subtask update: %w", err)
	}
	return existing, nil
}

func (database *Database) RecoverAbandonedJobs(ctx context.Context, now time.Time, limit int) ([]Job, error) {
	result, err := database.RecoverExpiredJobLeases(ctx, now, limit)
	if ctx.Err() != nil || errors.Is(err, ErrInvalidJob) {
		return result, err
	}
	return result, errors.Join(err, database.reconcileTerminalGeneratedAssets(ctx, now.UTC(), limit))
}

// expiredJobLeasesSQL names its statuses, so PostgreSQL can prove the predicate of
// operational_jobs_processing_summary_idx under any plan and never reads the finished jobs.
const expiredJobLeasesSQL = `SELECT id FROM operational_jobs
	WHERE status IN ('` + string(JobRunning) + `','` + string(JobCancelling) + `') AND lease_expires_at<=?
	ORDER BY lease_expires_at,id LIMIT ?`

// RecoverExpiredJobLeases is the part of RecoverAbandonedJobs a start waits for: it returns the jobs a stopped
// worker held to the queue. It reads only running jobs, never the queue, however long that is.
func (database *Database) RecoverExpiredJobLeases(ctx context.Context, now time.Time, limit int) ([]Job, error) {
	if limit < 1 || limit > 500 {
		return nil, fmt.Errorf("%w: recovery limit is invalid", ErrInvalidJob)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(expiredJobLeasesSQL), formatTime(now.UTC()), limit)
	if err != nil {
		return nil, fmt.Errorf("find abandoned jobs: %w", err)
	}
	ids := make([]string, 0, limit)
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return nil, fmt.Errorf("scan abandoned job: %w", err)
		}
		ids = append(ids, id)
	}
	if err := rows.Close(); err != nil {
		return nil, fmt.Errorf("close abandoned jobs: %w", err)
	}
	if err := rows.Err(); err != nil {
		return nil, fmt.Errorf("read abandoned jobs: %w", err)
	}
	result := make([]Job, 0, len(ids))
	var failures []error
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return result, err
		}
		job, recovered, err := database.recoverAbandonedJob(ctx, id, now.UTC())
		if err != nil {
			failures = append(failures, err)
			continue
		}
		if recovered {
			result = append(result, job)
		}
	}
	return result, errors.Join(failures...)
}

// Reconcile legacy failures without retrying terminal jobs or touching completed
// artifacts. Select and recheck the current job inside one transaction so a
// concurrent regeneration cannot settle the replacement attempt.
func (database *Database) reconcileTerminalGeneratedAssets(ctx context.Context, now time.Time, limit int) error {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return fmt.Errorf("begin terminal asset recovery: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	// The asset statuses are literals, not parameters, so both databases can
	// prove the generated_assets_active_job_idx predicate and start from the
	// few active assets instead of every historical failed job.
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT DISTINCT j.id FROM generated_assets a
		JOIN operational_jobs j ON j.id=a.job_id
		WHERE a.status IN ('`+string(GeneratedAssetPending)+`','`+string(GeneratedAssetRunning)+`')
		AND j.job_type=? AND j.status IN (?,?)
		ORDER BY j.id LIMIT ?`), JobTypeGeneratedAsset, JobFailed, JobCancelled, limit)
	if err != nil {
		return fmt.Errorf("find terminal generated assets: %w", err)
	}
	var ids []string
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			_ = rows.Close()
			return fmt.Errorf("scan terminal asset job: %w", err)
		}
		ids = append(ids, id)
	}
	readErr := rows.Err()
	closeErr := rows.Close()
	if readErr != nil {
		return fmt.Errorf("read terminal asset jobs: %w", readErr)
	}
	if closeErr != nil {
		return fmt.Errorf("close terminal asset jobs: %w", closeErr)
	}
	for _, id := range ids {
		job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id=?`), id))
		if err != nil {
			return fmt.Errorf("get terminal asset job: %w", err)
		}
		if job.Status == JobFailed || job.Status == JobCancelled {
			if err := database.recoverGeneratedAssetTx(ctx, tx, job, now); err != nil {
				return err
			}
		}
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("commit terminal asset recovery: %w", err)
	}
	return nil
}

func (database *Database) recoverAbandonedJob(ctx context.Context, id string, now time.Time) (Job, bool, error) {
	tx, err := database.sql.BeginTx(ctx, nil)
	if err != nil {
		return Job{}, false, fmt.Errorf("begin abandoned job recovery: %w", err)
	}
	defer func() { _ = tx.Rollback() }()
	job, err := scanJob(tx.QueryRowContext(ctx, database.bind(`SELECT `+jobColumns+` FROM operational_jobs WHERE id = ?`), id))
	if errors.Is(err, sql.ErrNoRows) {
		return Job{}, false, nil
	}
	if err != nil {
		return Job{}, false, fmt.Errorf("get abandoned job: %w", err)
	}
	if (job.Status != JobRunning && job.Status != JobCancelling) || job.LeaseExpiresAt == nil || job.LeaseExpiresAt.After(now) {
		return Job{}, false, nil
	}
	previousStatus := job.Status
	previousNano := job.UpdatedUnixNano
	eventType := "retry_queued"
	if job.Status == JobCancelling {
		job.Status = JobCancelled
		job.CompletedAt = &now
		eventType = "cancelled"
	} else if job.Attempt >= job.MaxAttempts {
		job.Status = JobFailed
		job.Error = JobError{Code: "worker_abandoned", Message: "The worker lease expired before the operation completed."}
		job.CompletedAt = &now
		eventType = "failed"
	} else {
		job.Status = JobQueued
	}
	job.LeaseOwner = ""
	job.LeaseExpiresAt = nil
	job.UpdatedAt = now
	job.UpdatedUnixNano = now.UnixNano()
	// A requeued job is classified again, as on retry.
	result, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET status = ?, lease_owner = '',
		lease_expires_at = NULL, error_code = ?, error_message = ?, completed_at = ?, updated_unix_nano = ?,
		updated_at = ?, queue_class = ? WHERE id = ? AND status = ? AND updated_unix_nano = ?`), job.Status, job.Error.Code,
		job.Error.Message, nullableTime(job.CompletedAt), job.UpdatedUnixNano, formatTime(now),
		metadataQueueClass(job.Type, job.RequestJSON), job.ID, previousStatus, previousNano)
	if err != nil {
		return Job{}, false, fmt.Errorf("recover abandoned job: %w", err)
	}
	if count, err := result.RowsAffected(); err != nil || count != 1 {
		if err != nil {
			return Job{}, false, fmt.Errorf("read abandoned recovery result: %w", err)
		}
		return Job{}, false, nil
	}
	if job.Type == JobTypeGeneratedAsset {
		if err := database.recoverGeneratedAssetTx(ctx, tx, job, now); err != nil {
			return Job{}, false, err
		}
	}
	if job.Type == JobTypeMetadataProvider && job.Status == JobFailed {
		if err := database.restoreAbandonedRunHoldTx(ctx, tx, job, now); err != nil {
			return Job{}, false, err
		}
	}
	if _, err := database.appendJobEventTx(ctx, tx, &job, eventType,
		json.RawMessage(`{"code":"worker_lease_expired"}`)); err != nil {
		return Job{}, false, err
	}
	if err := tx.Commit(); err != nil {
		return Job{}, false, fmt.Errorf("commit abandoned recovery: %w", err)
	}
	return job, true, nil
}

func (database *Database) appendJobEventTx(ctx context.Context, tx *sql.Tx, job *Job, eventType string, detail json.RawMessage) (JobEvent, error) {
	eventType = strings.TrimSpace(eventType)
	if eventType == "" || len(eventType) > 40 || len(detail) > maxJobDetailBytes || !validJSONObject(detail) {
		return JobEvent{}, fmt.Errorf("%w: job event is invalid", ErrInvalidJob)
	}
	var sequence int64
	if err := tx.QueryRowContext(ctx, database.bind(`SELECT next_event_sequence FROM operational_jobs WHERE id = ?`), job.ID).Scan(&sequence); err != nil {
		return JobEvent{}, fmt.Errorf("read job event sequence: %w", err)
	}
	if sequence < 1 {
		return JobEvent{}, fmt.Errorf("%w: job event sequence is invalid", ErrInvalidJob)
	}
	id, err := newUUID()
	if err != nil {
		return JobEvent{}, fmt.Errorf("create job event identifier: %w", err)
	}
	now := time.Now().UTC()
	event := JobEvent{ID: id, JobID: job.ID, LibraryID: job.LibraryID, Sequence: sequence,
		Type: eventType, Status: job.Status, Progress: job.Progress, DetailJSON: normalizedJobDetail(detail), CreatedAt: now}
	if _, err := tx.ExecContext(ctx, database.bind(`INSERT INTO operational_job_events
		(id, job_id, library_id, sequence_number, event_type, status, progress_current, progress_total,
		progress_unit, detail_json, created_at) VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`), event.ID,
		event.JobID, event.LibraryID, event.Sequence, event.Type, event.Status, event.Progress.Current,
		event.Progress.Total, event.Progress.Unit, string(event.DetailJSON), formatTime(event.CreatedAt)); err != nil {
		return JobEvent{}, fmt.Errorf("append job event: %w", err)
	}
	if _, err := tx.ExecContext(ctx, database.bind(`UPDATE operational_jobs SET next_event_sequence = ? WHERE id = ?`),
		sequence+1, job.ID); err != nil {
		return JobEvent{}, fmt.Errorf("advance job event sequence: %w", err)
	}
	return event, nil
}

func scanJob(scanner interface{ Scan(...any) error }) (Job, error) {
	var job Job
	var ownerExtensionID, idempotency, parent string
	var leaseExpires, cancellationRequested, started, completed sql.NullString
	var resultJSON, requestJSON, created, updated string
	err := scanner.Scan(&job.ID, &job.LibraryID, &job.Type, &ownerExtensionID, &idempotency, &parent, &job.Status,
		&job.Progress.Current, &job.Progress.Total, &job.Progress.Unit, &job.Attempt, &job.MaxAttempts,
		&job.LeaseOwner, &leaseExpires, &cancellationRequested, &resultJSON, &requestJSON, &job.Error.Code,
		&job.Error.Message, &started, &completed, &job.UpdatedUnixNano, &created, &updated)
	if err != nil {
		return Job{}, err
	}
	job.IdempotencyKey = idempotency
	job.OwnerExtensionID = ownerExtensionID
	job.ParentJobID = parent
	job.ResultJSON = json.RawMessage(resultJSON)
	job.RequestJSON = json.RawMessage(requestJSON)
	if job.CreatedAt, err = parseTime(created); err != nil {
		return Job{}, fmt.Errorf("parse job created time: %w", err)
	}
	if job.UpdatedAt, err = parseTime(updated); err != nil {
		return Job{}, fmt.Errorf("parse job updated time: %w", err)
	}
	if job.LeaseExpiresAt, err = parseOptionalTime(leaseExpires); err != nil {
		return Job{}, fmt.Errorf("parse job lease expiry: %w", err)
	}
	if job.CancellationRequestedAt, err = parseOptionalTime(cancellationRequested); err != nil {
		return Job{}, fmt.Errorf("parse job cancellation time: %w", err)
	}
	if job.StartedAt, err = parseOptionalTime(started); err != nil {
		return Job{}, fmt.Errorf("parse job started time: %w", err)
	}
	if job.CompletedAt, err = parseOptionalTime(completed); err != nil {
		return Job{}, fmt.Errorf("parse job completed time: %w", err)
	}
	return job, nil
}

func scanJobSubtask(scanner interface{ Scan(...any) error }) (JobSubtask, error) {
	var subtask JobSubtask
	var created, updated string
	if err := scanner.Scan(&subtask.ID, &subtask.JobID, &subtask.Key, &subtask.Label, &subtask.Status,
		&subtask.Progress.Current, &subtask.Progress.Total, &subtask.Error.Code, &subtask.Error.Message,
		&created, &updated); err != nil {
		return JobSubtask{}, err
	}
	var err error
	if subtask.CreatedAt, err = parseTime(created); err != nil {
		return JobSubtask{}, fmt.Errorf("parse subtask created time: %w", err)
	}
	if subtask.UpdatedAt, err = parseTime(updated); err != nil {
		return JobSubtask{}, fmt.Errorf("parse subtask updated time: %w", err)
	}
	return subtask, nil
}

func (database *Database) loadJobSubtasks(ctx context.Context, job *Job) error {
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, job_id, subtask_key, label,
		status, progress_current, progress_total, error_code, error_message, created_at, updated_at
		FROM operational_job_subtasks WHERE job_id = ? ORDER BY created_at ASC, id ASC`), job.ID)
	if err != nil {
		return fmt.Errorf("list job subtasks: %w", err)
	}
	defer rows.Close()
	job.Subtasks = make([]JobSubtask, 0)
	for rows.Next() {
		subtask, err := scanJobSubtask(rows)
		if err != nil {
			return fmt.Errorf("scan job subtask: %w", err)
		}
		job.Subtasks = append(job.Subtasks, subtask)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate job subtasks: %w", err)
	}
	return nil
}

func (database *Database) loadJobSubtasksForJobs(ctx context.Context, jobs []Job) error {
	if len(jobs) == 0 {
		return nil
	}
	placeholders := strings.TrimSuffix(strings.Repeat("?,", len(jobs)), ",")
	arguments := make([]any, len(jobs))
	byID := make(map[string]int, len(jobs))
	for index := range jobs {
		arguments[index] = jobs[index].ID
		byID[jobs[index].ID] = index
		jobs[index].Subtasks = make([]JobSubtask, 0)
	}
	rows, err := database.sql.QueryContext(ctx, database.bind(`SELECT id, job_id, subtask_key, label,
		status, progress_current, progress_total, error_code, error_message, created_at, updated_at
		FROM operational_job_subtasks WHERE job_id IN (`+placeholders+`) ORDER BY job_id, created_at, id`),
		arguments...)
	if err != nil {
		return fmt.Errorf("list page job subtasks: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		subtask, err := scanJobSubtask(rows)
		if err != nil {
			return fmt.Errorf("scan page job subtask: %w", err)
		}
		index, ok := byID[subtask.JobID]
		if !ok {
			return fmt.Errorf("%w: subtask belongs to an unexpected job", ErrInvalidJob)
		}
		jobs[index].Subtasks = append(jobs[index].Subtasks, subtask)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate page job subtasks: %w", err)
	}
	return nil
}

func (database *Database) loadJobSubtasksTx(ctx context.Context, tx *sql.Tx, job *Job) error {
	rows, err := tx.QueryContext(ctx, database.bind(`SELECT id, job_id, subtask_key, label,
		status, progress_current, progress_total, error_code, error_message, created_at, updated_at
		FROM operational_job_subtasks WHERE job_id = ? ORDER BY created_at ASC, id ASC`), job.ID)
	if err != nil {
		return fmt.Errorf("list job subtasks in transaction: %w", err)
	}
	defer rows.Close()
	job.Subtasks = make([]JobSubtask, 0)
	for rows.Next() {
		subtask, err := scanJobSubtask(rows)
		if err != nil {
			return fmt.Errorf("scan transactional job subtask: %w", err)
		}
		job.Subtasks = append(job.Subtasks, subtask)
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("iterate transactional job subtasks: %w", err)
	}
	return nil
}
