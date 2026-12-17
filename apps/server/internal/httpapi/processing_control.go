package httpapi

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
)

type previewSkipBody struct {
	Unit  string `json:"unit"`
	Value *int64 `json:"value"`
}

type previewSamplingBody struct {
	Start previewSkipBody `json:"start"`
	End   previewSkipBody `json:"end"`
}

func (body previewSamplingBody) policy() (storage.PreviewSampling, bool) {
	if body.Start.Value == nil || body.End.Value == nil {
		return storage.PreviewSampling{}, false
	}
	policy := storage.PreviewSampling{Start: storage.PreviewSkip{Unit: body.Start.Unit, Value: *body.Start.Value},
		End: storage.PreviewSkip{Unit: body.End.Unit, Value: *body.End.Value}}
	return policy, policy.Valid()
}

// previewGenerationBody is a change to the preview generation policy:
// the fields it names replace the stored ones.
type previewGenerationBody struct {
	Mode           *string `json:"mode"`
	TricklePerHour *int    `json:"tricklePerHour"`
	BackgroundGPU  *bool   `json:"backgroundGPU"`
}

// apply returns stored with the body's fields, and whether the result is a
// policy that can be stored. The rate only applies to the trickle: a body
// that sets another mode stores a valid rate and ignores an invalid one,
// keeping the stored rate, so the mode can change whatever the rate field
// holds. A body that sets trickle, or no mode, must name a valid rate if it
// names one.
func (body previewGenerationBody) apply(stored storage.PreviewGenerationPolicy) (storage.PreviewGenerationPolicy, bool) {
	if body.Mode == nil && body.TricklePerHour == nil && body.BackgroundGPU == nil {
		return stored, false
	}
	if body.Mode != nil {
		stored.Mode = storage.PreviewGenerationMode(*body.Mode)
	}
	if body.TricklePerHour != nil {
		switch {
		case storage.ValidPreviewTricklePerHour(*body.TricklePerHour):
			stored.TricklePerHour = *body.TricklePerHour
		case body.Mode == nil || stored.Mode == storage.PreviewGenerationTrickle:
			return stored, false
		}
	}
	if body.BackgroundGPU != nil {
		stored.BackgroundGPU = *body.BackgroundGPU
	}
	return stored, stored.Valid()
}

// previewBacklogTTL is how long a counted preview generation backlog is
// shown again: the monitor is polled every few seconds and the count reads
// every queued preview and sprite.
const previewBacklogTTL = 15 * time.Second

// previewBacklogCache keeps the last counted backlog.
type previewBacklogCache struct {
	mutex   sync.Mutex
	at      time.Time
	backlog storage.PreviewGenerationBacklog
}

type previewBacklogCounter interface {
	CountPreviewGenerationBacklog(context.Context) (storage.PreviewGenerationBacklog, error)
}

func (cache *previewBacklogCache) count(ctx context.Context, counter previewBacklogCounter) (storage.PreviewGenerationBacklog, error) {
	cache.mutex.Lock()
	defer cache.mutex.Unlock()
	if !cache.at.IsZero() && time.Since(cache.at) < previewBacklogTTL {
		return cache.backlog, nil
	}
	backlog, err := counter.CountPreviewGenerationBacklog(ctx)
	if err != nil {
		return storage.PreviewGenerationBacklog{}, err
	}
	cache.at, cache.backlog = time.Now(), backlog
	return backlog, nil
}

type processingControlStore interface {
	GetProcessingSummary(context.Context) (storage.ProcessingSummary, error)
	UpdateProcessingPolicy(context.Context, func(storage.ProcessingPolicy) storage.ProcessingPolicy) (storage.ProcessingPolicy, error)
}

// Why a processing setting the body named was refused.
const (
	policyFieldNull      = "Processing settings must not be null."
	policyFieldWrongType = "Processing settings must be a boolean (paused, metadataLookupsPaused) or a mode name."
)

// presentPolicyField decodes a processing setting the body named into
// *target, leaving it nil when the body left the setting out. It returns why
// a setting present as null or of the wrong type is refused, or "".
func presentPolicyField[T any](raw json.RawMessage, target **T) string {
	if raw == nil {
		return ""
	}
	if bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
		return policyFieldNull
	}
	var value T
	decoder := json.NewDecoder(bytes.NewReader(raw))
	decoder.DisallowUnknownFields()
	if decoder.Decode(&value) != nil {
		return policyFieldWrongType
	}
	*target = &value
	return ""
}

func (handler *Handler) processingMonitor(response http.ResponseWriter, request *http.Request) {
	if _, ok := handler.requireAuthorization(response, request, CommandAdmin); !ok {
		return
	}
	store, ok := handler.jobRecords.(processingControlStore)
	if !ok {
		writeAPIError(response, request, http.StatusServiceUnavailable, "processing_unavailable", "Processing controls are unavailable.")
		return
	}
	if request.Method == http.MethodPut || request.Method == http.MethodPatch {
		var raw struct {
			Paused                json.RawMessage `json:"paused"`
			Mode                  json.RawMessage `json:"mode"`
			MetadataLookupsPaused json.RawMessage `json:"metadataLookupsPaused"`
			PreviewSampling       json.RawMessage `json:"previewSampling"`
			BackgroundCPUPercent  json.RawMessage `json:"backgroundCPUPercent"`
			PreviewGeneration     json.RawMessage `json:"previewGeneration"`
		}
		if !handler.decodeCatalogBody(response, request, &raw) {
			return
		}
		// A field present as null is refused rather than read as absent, so a
		// body like {"paused":null,"mode":"low"} changes nothing.
		var body struct {
			Paused                *bool
			Mode                  *string
			MetadataLookupsPaused *bool
			PreviewSampling       *previewSamplingBody
			BackgroundCPUPercent  *int
			PreviewGeneration     *previewGenerationBody
		}
		for _, problem := range []string{presentPolicyField(raw.Paused, &body.Paused),
			presentPolicyField(raw.Mode, &body.Mode),
			presentPolicyField(raw.MetadataLookupsPaused, &body.MetadataLookupsPaused)} {
			if problem != "" {
				writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy", problem)
				return
			}
		}
		if problem := presentPolicyField(raw.PreviewSampling, &body.PreviewSampling); problem != "" {
			if problem == policyFieldWrongType {
				problem = "Preview sampling must contain a start and end skip."
			}
			writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy", problem)
			return
		}
		if problem := presentPolicyField(raw.BackgroundCPUPercent, &body.BackgroundCPUPercent); problem != "" ||
			(body.BackgroundCPUPercent != nil && !storage.ValidBackgroundCPUPercent(*body.BackgroundCPUPercent)) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy",
				"Choose a whole processor percentage from 10 to 100.")
			return
		}
		if problem := presentPolicyField(raw.PreviewGeneration, &body.PreviewGeneration); problem != "" ||
			(body.PreviewGeneration != nil && !validPreviewGenerationBody(*body.PreviewGeneration)) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy",
				"Choose background, trickle or on_demand_only, a whole number of starts an hour from 1 to 600, and whether the trickle may use the GPU.")
			return
		}
		if request.Method == http.MethodPut && (body.Paused == nil || body.Mode == nil) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy", "Paused and mode are required.")
			return
		}
		if body.Paused == nil && body.Mode == nil && body.MetadataLookupsPaused == nil && body.PreviewSampling == nil &&
			body.BackgroundCPUPercent == nil && body.PreviewGeneration == nil {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy",
				"Name at least one processing setting.")
			return
		}
		var sampling *storage.PreviewSampling
		if body.PreviewSampling != nil {
			value, valid := body.PreviewSampling.policy()
			if !valid {
				writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy",
					"Choose an integer from 0 to 600 seconds or 0 to 45 percent for each preview skip.")
				return
			}
			sampling = &value
		}
		// Only the fields the body names are written, over whatever is stored
		// at write time: a PATCH from one control never re-applies another
		// control's field from a stale page, and a PUT from a client that
		// predates metadataLookupsPaused keeps the stored value.
		_, err := store.UpdateProcessingPolicy(request.Context(), func(policy storage.ProcessingPolicy) storage.ProcessingPolicy {
			if body.Paused != nil {
				policy.Paused = *body.Paused
			}
			if body.Mode != nil {
				policy.Mode = *body.Mode
			}
			if body.MetadataLookupsPaused != nil {
				policy.MetadataLookupsPaused = *body.MetadataLookupsPaused
			}
			if body.BackgroundCPUPercent != nil {
				policy.BackgroundCPUPercent = *body.BackgroundCPUPercent
			}
			if sampling != nil {
				policy.PreviewSampling = sampling
			}
			if body.PreviewGeneration != nil {
				// Applied over the stored policy at write time, like every
				// other field; validated above against the default, and again
				// by the store.
				next, _ := body.PreviewGeneration.apply(policy.PreviewGenerationPolicy())
				policy.PreviewGeneration = &next
			}
			return policy
		})
		if errors.Is(err, storage.ErrProcessingPolicyInvalid) {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_processing_policy", "Choose low, standard, or high processing intensity.")
			return
		}
		if err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "processing_update_failed", "Processing settings could not be saved.")
			return
		}
	}
	summary, err := store.GetProcessingSummary(request.Context())
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "processing_read_failed", "Processing activity could not be loaded.")
		return
	}
	items := make([]jobResponse, 0, len(summary.ActiveJobs))
	for _, job := range summary.ActiveJobs {
		items = append(items, handler.jobResponse(job, true))
	}
	var stall hardwarestall.State
	if handler.hardwareStall != nil {
		stall = handler.hardwareStall.State()
	}
	quarantineCounts := handler.gpuQuarantine().Counts()
	reasons := make([]map[string]any, 0, len(summary.FailedReasons))
	for _, reason := range summary.FailedReasons {
		reasons = append(reasons, map[string]any{"code": truncateStallText(reason.Code, 64), "count": reason.Count})
	}
	result := map[string]any{"paused": summary.Paused, "mode": summary.Mode,
		"backgroundCPUPercent":  summary.CPUPercent(),
		"metadataLookupsPaused": summary.MetadataLookupsPaused, "previewSampling": summary.PreviewWindow(), "queued": summary.Queued,
		"running": summary.Running, "failed": summary.Failed, "rateLimited": summary.RateLimited,
		"failedReasons": reasons, "activeJobs": items,
		"hardwareStall":     toHardwareStallStatusResponse(stall, quarantineCounts),
		"previewGeneration": previewGenerationResponse(summary.PreviewGenerationPolicy())}
	if counter, ok := store.(previewBacklogCounter); ok {
		backlog, err := handler.previewBacklog.count(request.Context(), counter)
		if err != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "processing_read_failed", "Processing activity could not be loaded.")
			return
		}
		result["previewBacklog"] = map[string]any{"previews": backlog.Previews,
			"stereoPreviews": backlog.StereoPreviews, "scrubbers": backlog.Sprites, "oldestDueAt": backlog.OldestDueAt, "lastAssetSuccessAt": backlog.LastAssetSuccessAt}
	}
	if runner, ok := handler.jobs.(interface {
		HeavyBackgroundMode(context.Context) generatedassets.HeavyBackgroundMode
	}); ok {
		if mode := runner.HeavyBackgroundMode(request.Context()); mode != generatedassets.HeavyBackgroundNormal {
			if queue, ok := store.(interface {
				CountHeavyBackgroundJobs(context.Context) (int64, error)
			}); ok {
				count, err := queue.CountHeavyBackgroundJobs(request.Context())
				if err != nil {
					writeAPIError(response, request, http.StatusInternalServerError, "processing_read_failed", "Processing activity could not be loaded.")
					return
				}
				result["heavyBackground"] = map[string]any{"mode": mode, "queued": count}
			}
		}
	}
	writeJSON(response, http.StatusOK, result)
}

// validPreviewGenerationBody reports whether body names at least one field
// and every field it names is valid, whatever the stored policy holds.
func validPreviewGenerationBody(body previewGenerationBody) bool {
	_, valid := body.apply(storage.DefaultPreviewGeneration())
	return valid
}

func previewGenerationResponse(policy storage.PreviewGenerationPolicy) map[string]any {
	return map[string]any{"mode": policy.Mode, "tricklePerHour": policy.TricklePerHour,
		"backgroundGPU": policy.BackgroundGPU}
}
