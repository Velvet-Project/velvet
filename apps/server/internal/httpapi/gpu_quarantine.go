package httpapi

import (
	"context"
	"errors"
	"net/http"
	"strconv"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

// GPUQuarantineStore is the GPU quarantine list administrators review:
// files a GPU stalled on, kept off every GPU.
type GPUQuarantineStore interface {
	ListGPUQuarantine(context.Context, storage.GPUQuarantinePage) ([]storage.GPUQuarantineEntry, string, error)
	DecideGPUQuarantine(context.Context, []string, string, int64, storage.RecordAuthorizationAuditEventParams) (hardwarestall.Decided, error)
}

type gpuQuarantineEntryResponse struct {
	BlobID         string                      `json:"blobId"`
	SceneID        string                      `json:"sceneId,omitempty"`
	SceneTitle     string                      `json:"sceneTitle,omitempty"`
	LibraryID      string                      `json:"libraryId,omitempty"`
	FileName       string                      `json:"fileName,omitempty"`
	SourceClass    string                      `json:"sourceClass"`
	Media          *hardwareStallMediaResponse `json:"media,omitempty"`
	Operation      string                      `json:"operation"`
	Device         string                      `json:"device"`
	Trigger        string                      `json:"trigger,omitempty"`
	Source         string                      `json:"source,omitempty"`
	FirstStalledAt string                      `json:"firstStalledAt"`
	LastStalledAt  string                      `json:"lastStalledAt"`
	Stalls         int64                       `json:"stalls"`
	Decision       string                      `json:"decision"`
	DecidedAt      string                      `json:"decidedAt,omitempty"`
	// GPURecovered, on a gpu_failing file, says its GPU passed its probes
	// since its latest pause and is not paused now: allowing the file on the
	// GPU again is likely safe.
	GPURecovered bool `json:"gpuRecovered,omitempty"`
}

type gpuQuarantineListResponse struct {
	Items []gpuQuarantineEntryResponse `json:"items"`
	// NextCursor continues after this page; omitted after the last one.
	NextCursor       string `json:"nextCursor,omitempty"`
	QuarantinedFiles int    `json:"quarantinedFiles"`
	AwaitingReview   int    `json:"awaitingReview"`
	GPUFailing       int    `json:"gpuFailing"`
	KeptOnCPU        int    `json:"keptOnCpu"`
}

func toGPUQuarantineEntryResponse(entry storage.GPUQuarantineEntry, recovered func(device string) bool) gpuQuarantineEntryResponse {
	// A row written before stable keys names its render node or CUDA index.
	entry.Device = hardwarestall.CanonicalDeviceKey(entry.Device)
	result := gpuQuarantineEntryResponse{BlobID: entry.BlobID, SceneID: entry.SceneID,
		SceneTitle: truncateStallText(entry.SceneTitle, 500), LibraryID: entry.LibraryID,
		FileName: truncateStallText(entry.FileName, 512), SourceClass: entry.SourceClass,
		Operation: entry.Operation, Device: truncateStallText(entry.Device, 256), Trigger: entry.Trigger,
		Source: entry.Source, FirstStalledAt: entry.FirstStalledAt.UTC().Format(time.RFC3339),
		LastStalledAt: entry.LastStalledAt.UTC().Format(time.RFC3339), Stalls: entry.Stalls,
		Decision: entry.Decision}
	if entry.Decision == hardwarestall.DecisionGPUFailing && recovered != nil {
		result.GPURecovered = recovered(entry.Device)
	}
	if entry.Media != (hardwarestall.Media{}) {
		result.Media = toHardwareStallMediaResponse(entry.Media)
	}
	if entry.DecidedAt != nil {
		result.DecidedAt = entry.DecidedAt.UTC().Format(time.RFC3339)
	}
	return result
}

// listGPUQuarantine lists a page of the files kept off every GPU, those
// awaiting review first, optionally only one decision's. Administrative: it
// names scenes and files.
func (handler *Handler) listGPUQuarantine(response http.ResponseWriter, request *http.Request) {
	if _, authorized := handler.requireAuthorization(response, request, CommandAdmin); !authorized {
		return
	}
	if handler.gpuQuarantineStore == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "gpu_quarantine_unavailable",
			"The GPU quarantine list is unavailable.")
		return
	}
	query := request.URL.Query()
	page := storage.GPUQuarantinePage{Decision: query.Get("decision"), Cursor: query.Get("cursor")}
	if value := query.Get("limit"); value != "" {
		limit, err := strconv.Atoi(value)
		if err != nil || limit < 1 || limit > storage.GPUQuarantineListLimit {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "limit must be 1 to 500.")
			return
		}
		page.Limit = limit
	}
	if len(page.Cursor) > 200 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The cursor is not valid.")
		return
	}
	entries, next, err := handler.gpuQuarantineStore.ListGPUQuarantine(request.Context(), page)
	if errors.Is(err, storage.ErrGPUQuarantineInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
			"decision must be pending, keep_cpu or gpu_failing, and the cursor one this list returned.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error",
			"The GPU quarantine list could not be loaded.")
		return
	}
	result := gpuQuarantineListResponse{Items: make([]gpuQuarantineEntryResponse, 0, len(entries)), NextCursor: next}
	recovered := handler.gpuRecovered()
	for _, entry := range entries {
		result.Items = append(result.Items, toGPUQuarantineEntryResponse(entry, recovered))
	}
	counts := handler.gpuQuarantine().Counts()
	result.QuarantinedFiles, result.AwaitingReview = counts.Files, counts.AwaitingReview
	result.GPUFailing, result.KeptOnCPU = counts.GPUFailing, counts.KeptOnCPU
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, result)
}

type gpuQuarantineDecisionRequest struct {
	BlobIDs  []string `json:"blobIds"`
	Decision string   `json:"decision"`
}

type gpuQuarantineDecisionResponse struct {
	Changed          []string `json:"changed"`
	QuarantinedFiles int      `json:"quarantinedFiles"`
	AwaitingReview   int      `json:"awaitingReview"`
}

// decideGPUQuarantine records an administrator's decision on one or more
// quarantined files: allow_gpu releases them (a new strong decode error
// brings them straight back), keep_cpu keeps them off every GPU for good. The decision
// takes its revision from the running process's list and is saved behind
// every stall before it; the change and an audit event per file commit
// together, and the list then follows it for each file no newer stall has
// changed since.
func (handler *Handler) decideGPUQuarantine(response http.ResponseWriter, request *http.Request) {
	principal, authorized := handler.requireAuthorization(response, request, CommandAdmin)
	if !authorized {
		return
	}
	if handler.gpuQuarantineStore == nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "gpu_quarantine_unavailable",
			"The GPU quarantine list is unavailable.")
		return
	}
	var body gpuQuarantineDecisionRequest
	if err := decodeJSONBody(response, request, &body); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The decision could not be read.")
		return
	}
	if (body.Decision != hardwarestall.DecisionAllowGPU && body.Decision != hardwarestall.DecisionKeepCPU) ||
		len(body.BlobIDs) == 0 || len(body.BlobIDs) > storage.GPUQuarantineDecisionLimit {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
			"decision must be allow_gpu or keep_cpu, for 1 to 100 files.")
		return
	}
	audit := authorizationAuditParams(request, principal, "processing.gpu_quarantine."+body.Decision, "succeeded", "")
	quarantine := handler.gpuQuarantine()
	changed, err := quarantine.Decide(request.Context(), body.Decision, body.BlobIDs,
		func(ctx context.Context, revision int64) (hardwarestall.Decided, error) {
			return handler.gpuQuarantineStore.DecideGPUQuarantine(ctx, body.BlobIDs, body.Decision, revision, audit)
		})
	if errors.Is(err, storage.ErrGPUQuarantineInvalid) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request",
			"decision must be allow_gpu or keep_cpu, for 1 to 100 files.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error",
			"The decision could not be saved.")
		return
	}
	result := gpuQuarantineDecisionResponse{Changed: changed}
	if result.Changed == nil {
		result.Changed = []string{}
	}
	counts := quarantine.Counts()
	result.QuarantinedFiles, result.AwaitingReview = counts.Files, counts.AwaitingReview
	response.Header().Set("Cache-Control", "private, no-store")
	writeJSON(response, http.StatusOK, result)
}
