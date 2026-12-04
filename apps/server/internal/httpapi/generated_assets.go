package httpapi

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

type thumbnailGenerationRequest struct {
	BlobID         string `json:"blobId"`
	IdempotencyKey string `json:"idempotencyKey"`
	Width          int64  `json:"width"`
	Height         int64  `json:"height"`
	TimestampMS    int64  `json:"timestampMs"`
}

type clipGenerationRequest struct {
	BlobID         string `json:"blobId"`
	IdempotencyKey string `json:"idempotencyKey"`
	Width          int64  `json:"width"`
	Height         int64  `json:"height"`
	StartMS        int64  `json:"startMs"`
	DurationMS     int64  `json:"durationMs"`
}

type seekAssetGenerationRequest struct {
	BlobID         string                `json:"blobId"`
	IdempotencyKey string                `json:"idempotencyKey"`
	Type           storage.SeekAssetKind `json:"type"`
	RenditionID    string                `json:"renditionId"`
	SpriteAssetID  string                `json:"spriteAssetId"`
	Width          int64                 `json:"width"`
	Height         int64                 `json:"height"`
	StartMS        int64                 `json:"startMs"`
	DurationMS     int64                 `json:"durationMs"`
	IntervalMS     int64                 `json:"intervalMs"`
	Columns        int64                 `json:"columns"`
	Rows           int64                 `json:"rows"`
}

type transcodedRenditionRequest struct {
	IdempotencyKey string                      `json:"idempotencyKey"`
	Capabilities   playbackCapabilitiesRequest `json:"capabilities"`
}

type regenerateGeneratedAssetRequest struct {
	IdempotencyKey string `json:"idempotencyKey"`
}

type generatedAssetAttemptResponse struct {
	ID            string           `json:"id"`
	JobID         string           `json:"jobId"`
	Executor      string           `json:"executor"`
	CapabilityKey string           `json:"capabilityKey"`
	Status        string           `json:"status"`
	Attempt       int64            `json:"attempt"`
	Error         jobErrorResponse `json:"error"`
	StartedAt     time.Time        `json:"startedAt"`
	CompletedAt   *time.Time       `json:"completedAt"`
}

type generatedAssetResponse struct {
	ID               string                          `json:"id"`
	LibraryID        string                          `json:"libraryId"`
	BlobID           string                          `json:"blobId"`
	Type             string                          `json:"type"`
	GeneratorVersion string                          `json:"generatorVersion"`
	IdentityDigest   string                          `json:"identityDigest"`
	Status           string                          `json:"status"`
	Checksum         string                          `json:"checksum"`
	JobID            string                          `json:"jobId"`
	Parameters       json.RawMessage                 `json:"parameters"`
	SizeBytes        int64                           `json:"sizeBytes"`
	AttemptCount     int64                           `json:"attemptCount"`
	Error            jobErrorResponse                `json:"error"`
	StaleAt          *time.Time                      `json:"staleAt"`
	CompletedAt      *time.Time                      `json:"completedAt"`
	CreatedAt        time.Time                       `json:"createdAt"`
	UpdatedAt        time.Time                       `json:"updatedAt"`
	Attempts         []generatedAssetAttemptResponse `json:"attempts"`
}

type mediaCapabilityResponse struct {
	Key         string   `json:"key"`
	DeviceID    string   `json:"deviceId"`
	TupleDigest string   `json:"tupleDigest,omitempty"`
	Backend     string   `json:"backend"`
	Operation   string   `json:"operation"`
	Packaged    bool     `json:"packaged"`
	Visible     bool     `json:"visible"`
	Usable      bool     `json:"usable"`
	Healthy     bool     `json:"healthy"`
	Eligible    bool     `json:"eligible"`
	ReasonCodes []string `json:"reasonCodes"`
}

func (handler *Handler) listMediaCapabilities(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	capabilities, err := handler.jobs.GeneratedAssetCapabilities(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "media_capabilities_unavailable",
			"Media capabilities could not be inspected.")
		return
	}
	items := make([]mediaCapabilityResponse, len(capabilities))
	for index, capability := range capabilities {
		items[index] = mediaCapabilityResponse{Key: capability.Key, DeviceID: capability.DeviceID,
			TupleDigest: capability.TupleDigest, Backend: capability.Backend, Operation: capability.Operation,
			Packaged: capability.Packaged, Visible: capability.Visible, Usable: capability.Usable,
			Healthy: capability.Healthy, Eligible: capability.Eligible,
			ReasonCodes: append([]string{}, capability.ReasonCodes...)}
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

type mediaDeviceGraphResponse struct {
	Operation       string   `json:"operation"`
	Decode          string   `json:"decode"`
	Scale           string   `json:"scale"`
	Crop            string   `json:"crop"`
	Encode          string   `json:"encode"`
	Scaler          string   `json:"scaler,omitempty"`
	Encoder         string   `json:"encoderName"`
	Notes           []string `json:"notes"`
	Probe           string   `json:"probe"`
	ProbeReason     string   `json:"probeReason,omitempty"`
	ProbeDurationMS *int64   `json:"probeDurationMs,omitempty"`
	ProbedAt        *string  `json:"probedAt,omitempty"`
	// EncodeMode and EncodeModeFailures are additive: the encoder
	// mode a GPU encode proved, and the modes that failed with their reasons.
	EncodeMode         string                           `json:"encodeMode,omitempty"`
	EncodeModeFailures []mediaDeviceModeFailureResponse `json:"encodeModeFailures,omitempty"`
	Quarantined        bool                             `json:"quarantined"`
	Background         mediaDeviceBackgroundResponse    `json:"background"`
}

type mediaDeviceModeFailureResponse struct {
	Mode   string `json:"mode"`
	Reason string `json:"reason"`
}

type mediaDeviceBackgroundResponse struct {
	Path         string                           `json:"path"`
	Reason       string                           `json:"reason"`
	Measurements []mediaDeviceMeasurementResponse `json:"measurements"`
}

type mediaDeviceMeasurementResponse struct {
	SourceClass    string `json:"sourceClass"`
	HardwareMS     *int64 `json:"hardwareMs,omitempty"`
	SoftwareMS     int64  `json:"softwareMs"`
	HardwareFailed bool   `json:"hardwareFailed"`
	Path           string `json:"path"`
	Reason         string `json:"reason"`
	MeasuredAt     string `json:"measuredAt"`
}

type mediaDeviceResponse struct {
	DeviceID           string                     `json:"deviceId"`
	Backend            string                     `json:"backend"`
	RuntimeSelector    string                     `json:"runtimeSelector,omitempty"`
	Allowed            bool                       `json:"allowed"`
	BackgroundPinned   bool                       `json:"backgroundPinned"`
	BackgroundExcluded bool                       `json:"backgroundExcluded"`
	PlaybackRank       *int                       `json:"playbackRank,omitempty"`
	Paused             bool                       `json:"paused"`
	PausedUntil        *string                    `json:"pausedUntil,omitempty"`
	DecodeLimits       []mediaDeviceDecodeLimit   `json:"decodeLimits,omitempty"`
	Graphs             []mediaDeviceGraphResponse `json:"graphs"`
}

// mediaDeviceDecodeLimit is one decode class a device runs only so many of
// at once.
type mediaDeviceDecodeLimit struct {
	DecodeClass string `json:"decodeClass"`
	Limit       int    `json:"limit"`
	InUse       int    `json:"inUse"`
	Playback    int    `json:"playback"`
}

type mediaDeviceLostResponse struct {
	Key        string `json:"key"`
	Backend    string `json:"backend"`
	LastSeenAt string `json:"lastSeenAt"`
}

// listMediaDevices is every media device (each GPU of every vendor, then
// the CPU) with its health and, per operation, its graph and probe.
func (handler *Handler) listMediaDevices(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	reporter, ok := handler.jobs.(interface {
		MediaDevices(context.Context) ([]generatedassets.DeviceReport, error)
	})
	var devices []generatedassets.DeviceReport
	if ok {
		var err error
		if devices, err = reporter.MediaDevices(request.Context()); err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "media_devices_unavailable",
				"Media devices could not be inspected.")
			return
		}
	}
	items := make([]mediaDeviceResponse, 0, len(devices))
	for _, device := range devices {
		item := mediaDeviceResponse{DeviceID: device.DeviceID, Backend: device.Backend,
			RuntimeSelector: device.RuntimeSelector, Allowed: device.Allowed, BackgroundPinned: device.BackgroundPinned,
			BackgroundExcluded: device.BackgroundExcluded, Paused: device.Paused, Graphs: []mediaDeviceGraphResponse{}}
		if device.PlaybackRank > 0 {
			rank := device.PlaybackRank
			item.PlaybackRank = &rank
		}
		if device.Paused {
			until := device.PausedUntil.UTC().Format(time.RFC3339)
			item.PausedUntil = &until
		}
		for _, limit := range device.DecodeLimits {
			item.DecodeLimits = append(item.DecodeLimits, mediaDeviceDecodeLimit{DecodeClass: limit.Class,
				Limit: limit.Limit, InUse: limit.InUse, Playback: limit.Interactive})
		}
		for _, graph := range device.Graphs {
			entry := mediaDeviceGraphResponse{Operation: graph.Operation, Decode: graph.Decode, Scale: graph.Scale,
				Crop: graph.Crop, Encode: graph.Encode, Scaler: graph.Scaler, Encoder: graph.Encoder,
				Notes: append([]string{}, graph.Notes...), Probe: graph.Probe, ProbeReason: graph.ProbeReason,
				Quarantined: graph.Quarantined, EncodeMode: graph.EncodeMode,
				Background: mediaDeviceBackgroundResponse{Path: graph.Background, Reason: graph.BackgroundReason,
					Measurements: []mediaDeviceMeasurementResponse{}}}
			for _, measured := range graph.BackgroundMeasurements {
				measurement := mediaDeviceMeasurementResponse{SourceClass: measured.SourceClass,
					SoftwareMS: measured.Software.Milliseconds(), HardwareFailed: measured.HardwareFailed,
					MeasuredAt: measured.At.UTC().Format(time.RFC3339)}
				if !measured.HardwareFailed {
					milliseconds := measured.Hardware.Milliseconds()
					measurement.HardwareMS = &milliseconds
				}
				choice := generatedassets.BackgroundChoiceOf(measured)
				measurement.Path, measurement.Reason = map[bool]string{true: "gpu", false: "cpu"}[choice.GPU], choice.Reason
				entry.Background.Measurements = append(entry.Background.Measurements, measurement)
			}
			for _, failure := range graph.EncodeModeFailures {
				entry.EncodeModeFailures = append(entry.EncodeModeFailures,
					mediaDeviceModeFailureResponse{Mode: failure.Mode, Reason: failure.Reason})
			}
			if !graph.ProbedAt.IsZero() {
				milliseconds := graph.ProbeTime.Milliseconds()
				probedAt := graph.ProbedAt.UTC().Format(time.RFC3339)
				entry.ProbeDurationMS, entry.ProbedAt = &milliseconds, &probedAt
			}
			item.Graphs = append(item.Graphs, entry)
		}
		items = append(items, item)
	}
	lostDevices := []mediaDeviceLostResponse{}
	if lister, ok := handler.jobs.(interface {
		LostMediaDevices(context.Context) ([]generatedassets.LostDevice, error)
	}); ok {
		lost, err := lister.LostMediaDevices(request.Context())
		if err != nil {
			slog.Warn("lost GPUs could not be inspected", "error", err)
		} else {
			for _, device := range lost[:min(len(lost), 64)] {
				lostDevices = append(lostDevices, mediaDeviceLostResponse{Key: device.Key, Backend: device.Backend,
					LastSeenAt: device.LastSeen.UTC().Format(time.RFC3339)})
			}
		}
	}
	body := map[string]any{"items": items, "lostDevices": lostDevices}
	if handler.mediaRuntime != nil {
		body["ffmpeg"] = handler.mediaRuntime()
	}
	writeJSON(response, http.StatusOK, body)
}

func (handler *Handler) reprobeMediaDevices(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	if reprober, ok := handler.jobs.(interface{ ReprobeMediaDevices(context.Context) error }); ok {
		if err := reprober.ReprobeMediaDevices(request.Context()); err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "media_devices_unavailable",
				"Media devices could not be re-probed.")
			return
		}
	}
	response.WriteHeader(http.StatusAccepted)
}

func (handler *Handler) startThumbnailGeneration(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	var body thumbnailGenerationRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	asset, job, created, err := handler.jobs.StartThumbnail(request.Context(), request.PathValue("libraryId"),
		jobservice.StartThumbnailParams{BlobID: body.BlobID, IdempotencyKey: body.IdempotencyKey,
			Width: body.Width, Height: body.Height, TimestampMS: body.TimestampMS, Interactive: true})
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, map[string]any{"asset": toGeneratedAssetResponse(asset, nil), "job": toJobResponse(job),
		"created": created})
}

func (handler *Handler) startClipGeneration(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	var body clipGenerationRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	asset, job, created, err := handler.jobs.StartClip(request.Context(), request.PathValue("libraryId"),
		jobservice.StartClipParams{BlobID: body.BlobID, IdempotencyKey: body.IdempotencyKey,
			Width: body.Width, Height: body.Height, StartMS: body.StartMS, DurationMS: body.DurationMS,
			Interactive: true})
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, map[string]any{"asset": toGeneratedAssetResponse(asset, nil), "job": toJobResponse(job),
		"created": created})
}

func (handler *Handler) startSeekAssetGeneration(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	var body seekAssetGenerationRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	if body.Type == storage.SeekAssetStereoPreview {
		// Stereo previews are requested by the presentation walk with the
		// server's configured eye size; the public seek types exclude them.
		writeAPIError(response, request, http.StatusBadRequest, "invalid_generated_asset_request", "The generated asset request is not valid.")
		return
	}
	asset, job, created, err := handler.jobs.StartSeekAsset(request.Context(), request.PathValue("libraryId"),
		jobservice.StartSeekAssetParams{BlobID: body.BlobID, IdempotencyKey: body.IdempotencyKey,
			Kind: body.Type, RenditionID: body.RenditionID, SpriteAssetID: body.SpriteAssetID,
			Width: body.Width, Height: body.Height, StartMS: body.StartMS, DurationMS: body.DurationMS,
			IntervalMS: body.IntervalMS, Columns: body.Columns, Rows: body.Rows, Interactive: true})
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, map[string]any{"asset": toGeneratedAssetResponse(asset, nil), "job": toJobResponse(job),
		"created": created})
}

func (handler *Handler) startTranscodedRendition(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	var body transcodedRenditionRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	capabilities := body.Capabilities
	asset, job, created, err := handler.jobs.StartTranscodedRendition(request.Context(), request.PathValue("libraryId"),
		jobservice.StartTranscodedRenditionParams{RenditionID: request.PathValue("renditionId"),
			IdempotencyKey: body.IdempotencyKey, Client: transcode.Client{Containers: capabilities.Containers,
				VideoCodecs: capabilities.VideoCodecs, AudioCodecs: capabilities.AudioCodecs,
				SubtitleFormats: capabilities.SubtitleFormats, HDRFormats: capabilities.HDRFormats, HEVCHDR: capabilities.HEVCHDR,
				MaxWidth: capabilities.MaxWidth, MaxHeight: capabilities.MaxHeight, MaxBitrate: capabilities.MaxBitrate,
				AllowRemux: capabilities.AllowRemux, AllowTranscode: capabilities.AllowTranscode},
			Projections: capabilities.Projections, StereoLayouts: capabilities.StereoLayouts,
			VRViewModes: capabilities.VRViewModes})
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, map[string]any{"asset": toGeneratedAssetResponse(asset, nil), "job": toJobResponse(job),
		"created": created})
}

func (handler *Handler) listGeneratedAssets(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobRecords(response, request, CommandManageCatalog) {
		return
	}
	limit, ok := parseJobLimit(response, request, 25, 100)
	if !ok {
		return
	}
	status := storage.GeneratedAssetStatus(strings.TrimSpace(request.URL.Query().Get("status")))
	if status != "" && !validGeneratedAssetStatus(status) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_asset_status", "The generated asset status is not valid.")
		return
	}
	assets, err := handler.jobRecords.ListGeneratedAssets(request.Context(), request.PathValue("libraryId"), status, limit)
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	items := make([]generatedAssetResponse, len(assets))
	for index, asset := range assets {
		items[index] = toGeneratedAssetResponse(asset, nil)
	}
	writeJSON(response, http.StatusOK, map[string]any{"items": items})
}

func (handler *Handler) getGeneratedAsset(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	asset, attempts, err := handler.jobs.GetGeneratedAsset(request.Context(), request.PathValue("libraryId"), request.PathValue("assetId"))
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	writeJSON(response, http.StatusOK, toGeneratedAssetResponse(asset, attempts))
}

func (handler *Handler) regenerateGeneratedAsset(response http.ResponseWriter, request *http.Request) {
	if !handler.requireJobs(response, request, CommandManageCatalog) {
		return
	}
	var body regenerateGeneratedAssetRequest
	if !handler.decodeCatalogBody(response, request, &body) {
		return
	}
	asset, job, created, err := handler.jobs.RegenerateThumbnail(request.Context(), request.PathValue("libraryId"),
		request.PathValue("assetId"), body.IdempotencyKey)
	if err != nil {
		handler.writeGeneratedAssetError(response, request, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusAccepted
	}
	writeJSON(response, status, map[string]any{"asset": toGeneratedAssetResponse(asset, nil), "job": toJobResponse(job),
		"created": created})
}

func (handler *Handler) writeGeneratedAssetError(response http.ResponseWriter, request *http.Request, err error) {
	switch {
	case errors.Is(err, storage.ErrGeneratedAssetNotFound):
		writeAPIError(response, request, http.StatusNotFound, "generated_asset_not_found", "The generated asset or source was not found.")
	case errors.Is(err, storage.ErrGeneratedAssetInvalid), errors.Is(err, storage.ErrInvalidJob):
		writeAPIError(response, request, http.StatusBadRequest, "invalid_generated_asset_request", "The generated asset request is not valid.")
	case errors.Is(err, storage.ErrJobConflict):
		writeAPIError(response, request, http.StatusConflict, "job_conflict", "The generated asset job conflicts with an existing request.")
	default:
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The generated asset operation failed.")
	}
}

func toGeneratedAssetResponse(asset storage.GeneratedAsset, attempts []storage.GeneratedAssetAttempt) generatedAssetResponse {
	result := generatedAssetResponse{ID: asset.ID, LibraryID: asset.LibraryID, BlobID: asset.BlobID, Type: asset.Type,
		GeneratorVersion: asset.GeneratorVersion, IdentityDigest: asset.IdentityDigest, Status: asset.Status,
		Checksum: asset.Checksum, JobID: asset.JobID, Parameters: asset.Parameters, SizeBytes: asset.SizeBytes,
		AttemptCount: asset.AttemptCount, Error: jobErrorResponse(asset.Error), StaleAt: asset.StaleAt,
		CompletedAt: asset.CompletedAt, CreatedAt: asset.CreatedAt, UpdatedAt: asset.UpdatedAt,
		Attempts: make([]generatedAssetAttemptResponse, len(attempts))}
	for index, attempt := range attempts {
		result.Attempts[index] = generatedAssetAttemptResponse{ID: attempt.ID, JobID: attempt.JobID,
			Executor: attempt.Executor, CapabilityKey: attempt.CapabilityKey, Status: attempt.Status, Attempt: attempt.Attempt,
			Error: jobErrorResponse(attempt.Error), StartedAt: attempt.StartedAt, CompletedAt: attempt.CompletedAt}
	}
	return result
}

func validGeneratedAssetStatus(status storage.GeneratedAssetStatus) bool {
	switch status {
	case storage.GeneratedAssetPending, storage.GeneratedAssetRunning, storage.GeneratedAssetReady,
		storage.GeneratedAssetFailed, storage.GeneratedAssetStale:
		return true
	default:
		return false
	}
}
