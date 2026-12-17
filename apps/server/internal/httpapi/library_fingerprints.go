package httpapi

import (
	"context"
	"errors"
	"net/http"

	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// libraryFingerprintOperations is the optional job-service capability behind
// the library fingerprint administration routes.
type libraryFingerprintOperations interface {
	FingerprintStatus(context.Context, string) (jobservice.LibraryFingerprintStatus, error)
	StartFingerprintOperation(context.Context, string, storage.JobType, string) (storage.Job, bool, error)
}

type libraryFingerprintStatusResponse struct {
	LibraryID            string                            `json:"libraryId"`
	Videos               int64                             `json:"videos"`
	WithFingerprint      int64                             `json:"withFingerprint"`
	Missing              int64                             `json:"missing"`
	Queueable            int64                             `json:"queueable"`
	Queued               int64                             `json:"queued"`
	Running              int64                             `json:"running"`
	Failed               int64                             `json:"failed"`
	FailedByReason       []storage.FingerprintFailureCount `json:"failedByReason"`
	CompletedLast24Hours int64                             `json:"completedLast24Hours"`
	QueueMissing         *jobResponse                      `json:"queueMissing"`
	RetryFailed          *jobResponse                      `json:"retryFailed"`
}

func optionalJobResponse(job *storage.Job) *jobResponse {
	if job == nil {
		return nil
	}
	response := toJobResponse(*job)
	return &response
}

func (handler *Handler) fingerprintOperations(response http.ResponseWriter, request *http.Request) (libraryFingerprintOperations, bool) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return nil, false
	}
	operations, ok := handler.jobs.(libraryFingerprintOperations)
	if !ok {
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable",
			"Library fingerprint operations are unavailable.")
		return nil, false
	}
	return operations, true
}

func (handler *Handler) getLibraryFingerprints(response http.ResponseWriter, request *http.Request) {
	operations, ok := handler.fingerprintOperations(response, request)
	if !ok {
		return
	}
	libraryID := request.PathValue("libraryId")
	status, err := operations.FingerprintStatus(request.Context(), libraryID)
	if err != nil {
		writeLibraryFingerprintError(response, request, err)
		return
	}
	failedByReason := status.FailedByReason
	if failedByReason == nil {
		failedByReason = []storage.FingerprintFailureCount{}
	}
	writeJSON(response, http.StatusOK, libraryFingerprintStatusResponse{LibraryID: libraryID,
		Videos: status.Videos, WithFingerprint: status.WithFingerprint, Missing: status.Missing,
		Queueable: status.Queueable, Queued: status.Queued, Running: status.Running, Failed: status.Failed,
		FailedByReason: failedByReason, CompletedLast24Hours: status.CompletedLast24Hours,
		QueueMissing: optionalJobResponse(status.QueueMissing), RetryFailed: optionalJobResponse(status.RetryFailed)})
}

func (handler *Handler) queueMissingLibraryFingerprints(response http.ResponseWriter, request *http.Request) {
	handler.startLibraryFingerprintOperation(response, request, storage.JobTypeFingerprintBackfill)
}

func (handler *Handler) retryFailedLibraryFingerprints(response http.ResponseWriter, request *http.Request) {
	handler.startLibraryFingerprintOperation(response, request, storage.JobTypeFingerprintRetry)
}

func (handler *Handler) startLibraryFingerprintOperation(response http.ResponseWriter, request *http.Request,
	jobType storage.JobType) {
	operations, ok := handler.fingerprintOperations(response, request)
	if !ok {
		return
	}
	reason := ""
	if values, ok := request.URL.Query()["reason"]; ok {
		if len(values) != 1 || values[0] == "" || len(values[0]) > 64 || jobType != storage.JobTypeFingerprintRetry {
			writeLibraryFingerprintError(response, request, storage.ErrInvalidJob)
			return
		}
		reason = values[0]
	}
	job, created, err := operations.StartFingerprintOperation(request.Context(), request.PathValue("libraryId"), jobType, reason)
	if err != nil {
		writeLibraryFingerprintError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, map[string]any{"job": toJobResponse(job), "created": created})
}

func writeLibraryFingerprintError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrLibraryNotFound):
		writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
	case errors.Is(err, jobservice.ErrFingerprintGenerationUnavailable), errors.Is(err, jobservice.ErrServiceClosed):
		writeAPIError(response, request, http.StatusServiceUnavailable, "service_unavailable",
			"Fingerprint generation is unavailable on this server.")
	case errors.Is(err, storage.ErrInvalidJob):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_job_request", "The job request is not valid.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error",
			"The library fingerprint operation failed.")
	}
}
