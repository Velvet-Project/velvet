package httpapi

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"net/http"
	"strconv"
	"strings"
	"time"

	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

const (
	defaultJobPageSize   = 20
	maximumJobPageSize   = 50
	defaultEventPageSize = 50
	maximumEventPageSize = 100
)

type startSyntheticMediaJobRequest struct {
	IdempotencyKey string `json:"idempotencyKey"`
	ParentJobID    string `json:"parentJobId"`
}

type retryExtensionJobRequest struct {
	IdempotencyKey string `json:"idempotencyKey"`
}

type jobCursor struct {
	UpdatedUnixNano int64  `json:"updatedUnixNano"`
	ID              string `json:"id"`
}

type jobProgressResponse struct {
	Current int64  `json:"current"`
	Total   int64  `json:"total"`
	Unit    string `json:"unit"`
}

type jobErrorResponse struct {
	Code    string `json:"code"`
	Message string `json:"message"`
}

type jobSubtaskResponse struct {
	ID        string              `json:"id"`
	Key       string              `json:"key"`
	Label     string              `json:"label"`
	Status    storage.JobStatus   `json:"status"`
	Progress  jobProgressResponse `json:"progress"`
	Error     jobErrorResponse    `json:"error"`
	CreatedAt time.Time           `json:"createdAt"`
	UpdatedAt time.Time           `json:"updatedAt"`
}

type jobResponse struct {
	ResourceReadings        []string             `json:"resourceReadings,omitempty"`
	DeferralReason          string               `json:"deferralReason,omitempty"`
	ID                      string               `json:"id"`
	LibraryID               string               `json:"libraryId"`
	Type                    storage.JobType      `json:"type"`
	AssetType               string               `json:"assetType,omitempty"`
	ExtensionID             string               `json:"extensionId,omitempty"`
	IdempotencyKey          string               `json:"idempotencyKey"`
	ParentJobID             string               `json:"parentJobId"`
	Status                  storage.JobStatus    `json:"status"`
	Progress                jobProgressResponse  `json:"progress"`
	Attempt                 int64                `json:"attempt"`
	MaxAttempts             int64                `json:"maxAttempts"`
	CancellationRequestedAt *time.Time           `json:"cancellationRequestedAt"`
	Result                  json.RawMessage      `json:"result"`
	Error                   jobErrorResponse     `json:"error"`
	StartedAt               *time.Time           `json:"startedAt"`
	CompletedAt             *time.Time           `json:"completedAt"`
	CreatedAt               time.Time            `json:"createdAt"`
	UpdatedAt               time.Time            `json:"updatedAt"`
	Subtasks                []jobSubtaskResponse `json:"subtasks"`
}

type jobEventResponse struct {
	ID        string              `json:"id"`
	JobID     string              `json:"jobId"`
	Sequence  int64               `json:"sequence"`
	Type      string              `json:"type"`
	Status    storage.JobStatus   `json:"status"`
	Progress  jobProgressResponse `json:"progress"`
	Detail    json.RawMessage     `json:"detail"`
	CreatedAt time.Time           `json:"createdAt"`
}

func (handler *Handler) startSyntheticMediaJob(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	var body startSyntheticMediaJobRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if strings.TrimSpace(body.IdempotencyKey) == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request", "An idempotency key is required.")
		return
	}
	job, created, err := handler.jobs.StartSynthetic(request.Context(), request.PathValue("libraryId"),
		jobservice.StartSyntheticParams{IdempotencyKey: body.IdempotencyKey, ParentJobID: body.ParentJobID})
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, toJobResponse(job))
}

func (handler *Handler) listJobs(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireJobReader(response, request)
	if !ok {
		return
	}
	isAdmin := isAdministrativePrincipal(principal)
	limit, ok := parseJobLimit(response, request, defaultJobPageSize, maximumJobPageSize)
	if !ok {
		return
	}
	requestedType := storage.JobType(strings.TrimSpace(request.URL.Query().Get("type")))
	if requestedType == storage.JobTypeExtensionTask && !isAdmin {
		writeAuthorizationError(response, request, ErrForbidden)
		return
	}
	extensionID := legacyAwareID(request.URL.Query().Get("extensionId"))
	if extensionID != "" && (requestedType != storage.JobTypeExtensionTask || !isAdmin) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_filter", "The extension job filter is not valid.")
		return
	}
	params := storage.ListJobsParams{LibraryID: request.PathValue("libraryId"), Limit: limit + 1,
		Status: storage.JobStatus(strings.TrimSpace(request.URL.Query().Get("status"))),
		Type:   requestedType, OwnerExtensionID: extensionID, ExcludeExtensionTasks: !isAdmin}
	if cursor := strings.TrimSpace(request.URL.Query().Get("cursor")); cursor != "" {
		decoded, err := decodeJobCursor(cursor)
		if err != nil {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_job_cursor", "The job cursor is not valid.")
			return
		}
		params.AfterUpdatedAtNano = decoded.UpdatedUnixNano
		params.AfterID = decoded.ID
	}
	jobs, err := handler.jobRecords.ListJobs(request.Context(), params)
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	hasMore := len(jobs) > limit
	if hasMore {
		jobs = jobs[:limit]
	}
	items := make([]jobResponse, len(jobs))
	for index, job := range jobs {
		items[index] = handler.jobResponse(job, isAdmin)
	}
	var nextCursor *string
	if hasMore && len(jobs) > 0 {
		cursor := encodeJobCursor(jobCursor{UpdatedUnixNano: jobs[len(jobs)-1].UpdatedUnixNano, ID: jobs[len(jobs)-1].ID})
		nextCursor = &cursor
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "nextCursor": nextCursor})
}

func (handler *Handler) getJob(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireJobReader(response, request)
	if !ok {
		return
	}
	job, err := handler.jobRecords.GetJob(request.Context(), request.PathValue("libraryId"), request.PathValue("jobId"))
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	if job.Type == storage.JobTypeExtensionTask {
		if _, ok := handler.requireAuthorization(response, request, CommandAdmin); !ok {
			return
		}
	}
	writeJSON(response, http.StatusOK, handler.jobResponse(job, isAdministrativePrincipal(principal)))
}

func (handler *Handler) jobResponse(job storage.Job, isAdmin bool) jobResponse {
	result := toJobResponse(job)
	if !isAdmin {
		return result
	}
	result.ResourceReadings = handler.jobs.ResourceReadings()
	if job.Status == storage.JobQueued {
		result.DeferralReason = handler.jobs.DeferralReason(job.ID)
	}
	return result
}

func (handler *Handler) cancelJob(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) ||
		!handler.requireJobRecords(response, request, CommandManageCatalog) {
		return
	}
	existing, err := handler.jobRecords.GetJob(request.Context(), request.PathValue("libraryId"), request.PathValue("jobId"))
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	if existing.Type == storage.JobTypeExtensionTask {
		if _, ok := handler.requireAuthorization(response, request, CommandAdmin); !ok {
			return
		}
	}
	cancel := handler.jobs.Cancel
	if existing.Type == storage.JobTypeLibraryScan {
		cancel = handler.cancelSharedScanJob
	}
	job, err := cancel(request.Context(), request.PathValue("libraryId"), request.PathValue("jobId"))
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	writeJSON(response, http.StatusAccepted, toJobResponse(job))
}

// cancelSharedScanJob cancels a library scan's shared job through the scan that
// owns it, so the scan stops and both records end canceled, and returns the
// shared job as the cancellation left it.
func (handler *Handler) cancelSharedScanJob(ctx context.Context, libraryID, jobID string) (storage.Job, error) {
	if _, err := handler.libraryScans.Cancel(ctx, libraryID, jobID); errors.Is(err, storage.ErrScanJobNotFound) {
		return storage.Job{}, storage.ErrJobNotFound
	} else if err != nil {
		return storage.Job{}, err
	}
	return handler.jobRecords.GetJob(ctx, libraryID, jobID)
}

func (handler *Handler) retryExtensionJob(response http.ResponseWriter, request *http.Request) {
	principal, ok := handler.requireAuthorization(response, request, CommandAdmin)
	if !ok || !handler.requireJobs(response, request, CommandAdmin) {
		return
	}
	var body retryExtensionJobRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if strings.TrimSpace(body.IdempotencyKey) == "" {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request", "An idempotency key is required.")
		return
	}
	role := string(RoleAdmin)
	job, created, err := handler.jobs.RetryExtensionTask(request.Context(), request.PathValue("libraryId"),
		request.PathValue("jobId"), body.IdempotencyKey, principal.Subject, role)
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, toJobResponse(job))
}

func (handler *Handler) listJobEvents(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireJobReader(response, request); !ok {
		return
	}
	limit, ok := parseJobLimit(response, request, defaultEventPageSize, maximumEventPageSize)
	if !ok {
		return
	}
	job, err := handler.jobRecords.GetJob(request.Context(), request.PathValue("libraryId"), request.PathValue("jobId"))
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	if job.Type == storage.JobTypeExtensionTask {
		if _, ok := handler.requireAuthorization(response, request, CommandAdmin); !ok {
			return
		}
	}
	after := int64(0)
	if raw := strings.TrimSpace(request.URL.Query().Get("after")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_event_cursor", "The event cursor is not valid.")
			return
		}
		after = parsed
	}
	events, err := handler.jobRecords.ListJobEvents(request.Context(), request.PathValue("libraryId"),
		request.PathValue("jobId"), after, limit+1)
	if err != nil {
		handler.writeJobError(response, request, err)
		return
	}
	hasMore := len(events) > limit
	if hasMore {
		events = events[:limit]
	}
	items := make([]jobEventResponse, len(events))
	nextAfter := after
	for index, event := range events {
		items[index] = toJobEventResponse(event)
		nextAfter = event.Sequence
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items, "nextAfter": nextAfter, "hasMore": hasMore})
}

func (handler *Handler) requireJobs(response http.ResponseWriter, request *http.Request, command Command) bool {
	if err := handler.authorize(request, command); err != nil {
		writeAuthorizationError(response, request, err)
		return false
	}
	return true
}

// requireJobRecords guards reads of durable job records and generated assets.
func (handler *Handler) requireJobRecords(response http.ResponseWriter, request *http.Request, command Command) bool {
	if err := handler.authorize(request, command); err != nil {
		writeAuthorizationError(response, request, err)
		return false
	}
	return true
}

func (handler *Handler) requireJobReader(response http.ResponseWriter, request *http.Request) (Principal, bool) {
	principal, ok := handler.requireAuthorization(response, request, CommandReadCatalogScene)
	if !ok {
		return Principal{}, false
	}
	if principal.Kind != PrincipalOIDCUser && !isAdministrativePrincipal(principal) {
		writeAuthorizationError(response, request, ErrForbidden)
		return Principal{}, false
	}
	return principal, true
}

func (handler *Handler) writeJobError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrJobNotFound):
		writeAPIError(response, request, http.StatusNotFound, "job_not_found", "The job was not found.")
	case errors.Is(err, storage.ErrInvalidJob):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request", "The job request is not valid.")
	case errors.Is(err, storage.ErrJobConflict), errors.Is(err, storage.ErrJobLeaseLost):
		writeAPIError(response, request, http.StatusConflict, "job_conflict", "The job state changed. Reload it before retrying.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The job operation failed.")
	}
}

func parseJobLimit(response http.ResponseWriter, request *http.Request, defaultValue, maximum int) (int, bool) {
	value := defaultValue
	if raw := strings.TrimSpace(request.URL.Query().Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > maximum {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_limit", "The limit is not valid.")
			return 0, false
		}
		value = parsed
	}
	return value, true
}

func encodeJobCursor(cursor jobCursor) string {
	encoded, _ := json.Marshal(cursor)
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func decodeJobCursor(value string) (jobCursor, error) {
	decoded, err := base64.RawURLEncoding.DecodeString(value)
	if err != nil {
		return jobCursor{}, err
	}
	var cursor jobCursor
	if err := json.Unmarshal(decoded, &cursor); err != nil || cursor.UpdatedUnixNano <= 0 || strings.TrimSpace(cursor.ID) == "" {
		return jobCursor{}, errors.New("invalid job cursor")
	}
	return cursor, nil
}

func toJobResponse(job storage.Job) jobResponse {
	subtasks := make([]jobSubtaskResponse, len(job.Subtasks))
	for index, subtask := range job.Subtasks {
		subtasks[index] = jobSubtaskResponse{ID: subtask.ID, Key: subtask.Key, Label: subtask.Label,
			Status: subtask.Status, Progress: toJobProgressResponse(subtask.Progress),
			Error:     jobErrorResponse{Code: subtask.Error.Code, Message: subtask.Error.Message},
			CreatedAt: subtask.CreatedAt, UpdatedAt: subtask.UpdatedAt}
	}
	return jobResponse{ID: job.ID, LibraryID: job.LibraryID, Type: job.Type, AssetType: job.AssetType, ExtensionID: job.OwnerExtensionID,
		IdempotencyKey: job.IdempotencyKey, ParentJobID: job.ParentJobID, Status: job.Status,
		Progress: toJobProgressResponse(job.Progress), Attempt: job.Attempt, MaxAttempts: job.MaxAttempts,
		CancellationRequestedAt: job.CancellationRequestedAt, Result: job.ResultJSON,
		Error: jobErrorResponse{Code: job.Error.Code, Message: job.Error.Message}, StartedAt: job.StartedAt,
		CompletedAt: job.CompletedAt, CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt, Subtasks: subtasks}
}

func toJobEventResponse(event storage.JobEvent) jobEventResponse {
	return jobEventResponse{ID: event.ID, JobID: event.JobID, Sequence: event.Sequence, Type: event.Type,
		Status: event.Status, Progress: toJobProgressResponse(event.Progress), Detail: event.DetailJSON,
		CreatedAt: event.CreatedAt}
}

func toJobProgressResponse(progress storage.JobProgress) jobProgressResponse {
	return jobProgressResponse{Current: progress.Current, Total: progress.Total, Unit: progress.Unit}
}
