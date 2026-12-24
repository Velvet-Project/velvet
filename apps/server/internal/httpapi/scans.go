package httpapi

import (
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/scanner"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type scanJobResponse struct {
	EmptyFiles     *storage.EmptyFileWarning `json:"emptyFiles,omitempty"`
	Verification   *storage.ScanVerification `json:"verification,omitempty"`
	ID             string                    `json:"id"`
	LibraryID      string                    `json:"libraryId"`
	SourceID       string                    `json:"sourceId,omitempty"`
	Status         storage.ScanJobStatus     `json:"status"`
	Phase          storage.ScanPhase         `json:"phase"`
	ObservedFiles  int64                     `json:"observedFiles"`
	HashedFiles    int64                     `json:"hashedFiles"`
	NewFiles       int64                     `json:"newFiles"`
	ChangedFiles   int64                     `json:"changedFiles"`
	UnchangedFiles int64                     `json:"unchangedFiles"`
	MissingFiles   int64                     `json:"missingFiles"`
	FailedFiles    int64                     `json:"failedFiles"`
	BytesHashed    int64                     `json:"bytesHashed"`
	Error          string                    `json:"error,omitempty"`
	StartedAt      *time.Time                `json:"startedAt"`
	CompletedAt    *time.Time                `json:"completedAt"`
	CreatedAt      time.Time                 `json:"createdAt"`
	UpdatedAt      time.Time                 `json:"updatedAt"`
	SourceErrors   []scanSourceErrorResponse `json:"sourceErrors"`
}

type fileLocationCursor struct {
	CreatedAt time.Time `json:"createdAt"`
	ID        string    `json:"id"`
}

type scanSourceErrorResponse struct {
	SourceID string `json:"sourceId"`
	Code     string `json:"code"`
	Message  string `json:"message"`
}

type fileLocationResponse struct {
	ID           string                  `json:"id"`
	LibraryID    string                  `json:"libraryId"`
	SourceID     string                  `json:"sourceId"`
	BlobID       string                  `json:"blobId"`
	RelativePath string                  `json:"relativePath"`
	Size         int64                   `json:"size"`
	ModifiedAt   time.Time               `json:"modifiedAt"`
	ObservedAt   time.Time               `json:"observedAt"`
	Available    bool                    `json:"available"`
	MissingAt    *time.Time              `json:"missingAt"`
	Inspection   mediaInspectionResponse `json:"inspection"`
	CreatedAt    time.Time               `json:"createdAt"`
	UpdatedAt    time.Time               `json:"updatedAt"`
}

type mediaInspectionResponse struct {
	Status                   storage.InspectionStatus `json:"status"`
	AttemptCount             int64                    `json:"attemptCount"`
	Container                string                   `json:"container,omitempty"`
	DurationMS               int64                    `json:"durationMs"`
	Video                    videoInspectionResponse  `json:"video"`
	Audio                    []storage.AudioStream    `json:"audio"`
	Projection               string                   `json:"projection,omitempty"`
	StereoMode               string                   `json:"stereoMode,omitempty"`
	HardwareAccelerationUsed bool                     `json:"hardwareAccelerationUsed"`
	ErrorCode                string                   `json:"errorCode,omitempty"`
	ErrorMessage             string                   `json:"errorMessage,omitempty"`
	StartedAt                *time.Time               `json:"startedAt"`
	InspectedAt              *time.Time               `json:"inspectedAt"`
}

type videoInspectionResponse struct {
	Codec     string `json:"codec,omitempty"`
	Width     int64  `json:"width"`
	Height    int64  `json:"height"`
	FrameRate string `json:"frameRate,omitempty"`
}

func (handler *Handler) startLibraryScan(response http.ResponseWriter, request *http.Request) {
	// An absent body retains the original full-library API. Invalid scope must
	// never fall back to a full scan, including null or misspelled fields.
	var input map[string]json.RawMessage
	decodeErr := decodeJSONBody(response, request, &input)
	if (decodeErr != nil && !errors.Is(decodeErr, io.EOF)) || (decodeErr == nil && input == nil) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "Provide a scan request with an optional sourceId.")
		return
	}
	var sourceID string
	for key, value := range input {
		if key != "sourceId" || json.Unmarshal(value, &sourceID) != nil || strings.TrimSpace(sourceID) == "" || len(sourceID) > 36 {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "Provide a valid sourceId or omit it to scan the library.")
			return
		}
	}
	var job storage.ScanJob
	var created bool
	var err error
	if sourceID == "" {
		job, created, err = handler.libraryScans.Start(request.Context(), request.PathValue("libraryId"))
	} else {
		job, created, err = handler.libraryScans.StartSource(request.Context(), request.PathValue("libraryId"), sourceID)
	}
	if err != nil {
		writeScanOperationError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, toScanJobResponse(job))
}

func (handler *Handler) listLibraryScans(response http.ResponseWriter, request *http.Request) {
	jobs, err := handler.libraryScans.List(request.Context(), request.PathValue("libraryId"))
	if err != nil {
		writeScanOperationError(response, request, err)
		return
	}
	items := make([]scanJobResponse, 0, len(jobs))
	for _, job := range jobs {
		items = append(items, toScanJobResponse(job))
	}
	writeJSON(response, http.StatusOK, struct {
		Items      []scanJobResponse `json:"items"`
		NextCursor *string           `json:"nextCursor"`
	}{Items: items})
}

func (handler *Handler) getLibraryScan(response http.ResponseWriter, request *http.Request) {
	job, err := handler.libraryScans.Get(request.Context(), request.PathValue("libraryId"), request.PathValue("scanId"))
	if err != nil {
		writeScanOperationError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toScanJobResponse(job))
}

func (handler *Handler) cancelLibraryScan(response http.ResponseWriter, request *http.Request) {
	job, err := handler.libraryScans.Cancel(request.Context(), request.PathValue("libraryId"), request.PathValue("scanId"))
	if err != nil {
		writeScanOperationError(response, request, err)
		return
	}
	writeJSON(response, http.StatusAccepted, toScanJobResponse(job))
}

func (handler *Handler) listLibraryFiles(response http.ResponseWriter, request *http.Request) {
	limit, err := parseCatalogLimit(request.URL.Query().Get("limit"))
	if err != nil || limit > 200 {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
		return
	}
	var after time.Time
	var afterID string
	if encoded := strings.TrimSpace(request.URL.Query().Get("cursor")); encoded != "" {
		var cursor fileLocationCursor
		if err := decodeCursor(encoded, &cursor); err != nil || cursor.ID == "" || cursor.CreatedAt.IsZero() {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The pagination parameters are not valid.")
			return
		}
		after, afterID = cursor.CreatedAt, cursor.ID
	}
	page, err := handler.libraryScans.ListFilesPage(request.Context(), request.PathValue("libraryId"), after, afterID, limit)
	if err != nil {
		writeScanOperationError(response, request, err)
		return
	}
	items := make([]fileLocationResponse, 0, len(page.Items))
	targets := make([]discoveryTarget, 0, len(page.Items))
	for _, file := range page.Items {
		items = append(items, fileLocationResponse{
			ID: file.ID, LibraryID: file.LibraryID, SourceID: file.SourceID, BlobID: file.BlobID,
			RelativePath: file.RelativePath, Size: file.Size, ModifiedAt: file.ModifiedAt,
			ObservedAt: file.ObservedAt, Available: file.Available, MissingAt: file.MissingAt,
			Inspection: toMediaInspectionResponse(file.Inspection),
			CreatedAt:  file.CreatedAt, UpdatedAt: file.UpdatedAt,
		})
		targets = append(targets, discoveryNavigationTarget(storage.DiscoveryFile, file.ID))
	}
	var nextCursor *string
	if page.HasMore && len(page.Items) > 0 {
		last := page.Items[len(page.Items)-1]
		encoded := encodeCursor(fileLocationCursor{CreatedAt: last.CreatedAt, ID: last.ID})
		nextCursor = &encoded
	}
	writeJSON(response, http.StatusOK, struct {
		Items      []fileLocationResponse `json:"items"`
		Targets    []discoveryTarget      `json:"targets"`
		Total      int64                  `json:"total"`
		NextCursor *string                `json:"nextCursor"`
	}{Items: items, Targets: targets, Total: page.Total, NextCursor: nextCursor})
}

func toMediaInspectionResponse(inspection storage.MediaInspection) mediaInspectionResponse {
	audio := inspection.Audio
	if audio == nil {
		audio = make([]storage.AudioStream, 0)
	}
	return mediaInspectionResponse{
		Status: inspection.Status, AttemptCount: inspection.AttemptCount,
		Container: inspection.Container, DurationMS: inspection.DurationMS,
		Video: videoInspectionResponse{Codec: inspection.VideoCodec, Width: inspection.Width,
			Height: inspection.Height, FrameRate: inspection.FrameRate},
		Audio: audio, Projection: inspection.Projection, StereoMode: inspection.StereoMode,
		HardwareAccelerationUsed: inspection.HardwareAccelerationUsed,
		ErrorCode:                inspection.ErrorCode, ErrorMessage: inspection.ErrorMessage,
		StartedAt: inspection.StartedAt, InspectedAt: inspection.InspectedAt,
	}
}

func writeScanOperationError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrLibraryNotFound):
		writeAPIError(response, request, http.StatusNotFound, "library_not_found", "The library was not found.")
	case errors.Is(err, storage.ErrLibrarySourceNotFound):
		writeAPIError(response, request, http.StatusNotFound, "source_not_found", "The library location was not found.")
	case errors.Is(err, storage.ErrScanScopeConflict):
		writeAPIError(response, request, http.StatusConflict, "scan_scope_conflict", "Another scan is active. Wait for it to finish or cancel it before scanning a different location.")
	case errors.Is(err, scanner.ErrSourceNotScannable):
		writeAPIError(response, request, http.StatusUnprocessableEntity, "source_not_scannable", "Only enabled filesystem locations can be scanned.")
	case errors.Is(err, storage.ErrScanJobNotFound):
		writeAPIError(response, request, http.StatusNotFound, "scan_not_found", "The library scan was not found.")
	case errors.Is(err, scanner.ErrNoEnabledSources):
		writeAPIError(response, request, http.StatusUnprocessableEntity, "no_enabled_sources", "The library has no enabled sources to scan.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The library scan operation failed.")
	}
}

func toScanJobResponse(job storage.ScanJob) scanJobResponse {
	response := scanJobResponse{
		Verification: job.Verification,
		ID:           job.ID, LibraryID: job.LibraryID, SourceID: job.SourceID, Status: job.Status, Phase: job.Phase,
		ObservedFiles: job.Counters.ObservedFiles, HashedFiles: job.Counters.HashedFiles,
		NewFiles: job.Counters.NewFiles, ChangedFiles: job.Counters.ChangedFiles,
		UnchangedFiles: job.Counters.UnchangedFiles, MissingFiles: job.Counters.MissingFiles,
		FailedFiles: job.Counters.FailedFiles, BytesHashed: job.Counters.BytesHashed,
		Error: job.ErrorMessage, StartedAt: job.StartedAt, CompletedAt: job.CompletedAt,
		CreatedAt: job.CreatedAt, UpdatedAt: job.UpdatedAt,
	}
	if job.Counters.EmptyFiles.Count > 0 {
		response.EmptyFiles = &job.Counters.EmptyFiles
	}
	response.SourceErrors = make([]scanSourceErrorResponse, 0, len(job.SourceErrors))
	for _, sourceError := range job.SourceErrors {
		response.SourceErrors = append(response.SourceErrors, scanSourceErrorResponse{
			SourceID: sourceError.SourceID, Code: sourceError.Code, Message: sourceError.Message,
		})
	}
	return response
}
