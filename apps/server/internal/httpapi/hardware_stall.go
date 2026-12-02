package httpapi

import (
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
)

// HardwareStallReporter is the process's GPU stall breaker
// (hardwarestall.Breaker), shown on the processing monitor.
type HardwareStallReporter interface {
	State() hardwarestall.State
}

type hardwareStallStatusResponse struct {
	PausedDevices     []pausedHardwareDeviceResponse `json:"pausedDevices"`
	LastStall         *hardwareStallEventResponse    `json:"lastStall"`
	LastPlaybackStall *hardwareStallEventResponse    `json:"lastPlaybackStall"`
	// QuarantinedFiles are the files kept off every GPU after a strong
	// decode error on them; QuarantineAwaitingReview those no administrator
	// has decided on yet.
	QuarantinedFiles         int `json:"quarantinedFiles"`
	QuarantineAwaitingReview int `json:"quarantineAwaitingReview"`
	// QuarantineGPUFailing are the quarantined files that failed on a GPU
	// found failing, waiting for an administrator.
	QuarantineGPUFailing int `json:"quarantineGpuFailing"`
	// QuarantineListNotLoaded is set while the stored list has not loaded
	// yet: every file decodes in software until it does (fail closed).
	QuarantineListNotLoaded bool `json:"quarantineListNotLoaded,omitempty"`
}

type pausedHardwareDeviceResponse struct {
	Device        string                      `json:"device"`
	TrippedAt     string                      `json:"trippedAt"`
	SoftwareUntil string                      `json:"softwareUntil"`
	Cause         *hardwareStallEventResponse `json:"cause,omitempty"`
}

type hardwareStallEventResponse struct {
	Device              string                      `json:"device"`
	Source              string                      `json:"source"`
	Stage               string                      `json:"stage,omitempty"`
	SessionID           string                      `json:"sessionId,omitempty"`
	SceneID             string                      `json:"sceneId,omitempty"`
	Reason              string                      `json:"reason"`
	At                  string                      `json:"at"`
	Trigger             string                      `json:"trigger,omitempty"`
	Operation           string                      `json:"operation,omitempty"`
	Media               *hardwareStallMediaResponse `json:"media,omitempty"`
	StallTimeoutSeconds int64                       `json:"stallTimeoutSeconds,omitempty"`
	// DistinctFiles is set when the device paused because that many
	// different files stalled on it within WindowSeconds.
	DistinctFiles int   `json:"distinctFiles,omitempty"`
	WindowSeconds int64 `json:"windowSeconds,omitempty"`
}

type hardwareStallMediaResponse struct {
	Codec  string `json:"codec,omitempty"`
	Width  int64  `json:"width,omitempty"`
	Height int64  `json:"height,omitempty"`
	// BitDepth is the decoded sample depth (8, 10, 12) when known.
	BitDepth int  `json:"bitDepth,omitempty"`
	VR       bool `json:"vr,omitempty"`
}

func toHardwareStallStatusResponse(state hardwarestall.State, counts hardwarestall.QuarantineCounts) hardwareStallStatusResponse {
	result := hardwareStallStatusResponse{PausedDevices: make([]pausedHardwareDeviceResponse, 0, len(state.Open)),
		LastStall: toHardwareStallEventResponse(state.LastStall), LastPlaybackStall: toHardwareStallEventResponse(state.LastPlaybackStall),
		QuarantinedFiles: max(counts.Files, 0), QuarantineAwaitingReview: max(counts.AwaitingReview, 0),
		QuarantineGPUFailing: max(counts.GPUFailing, 0), QuarantineListNotLoaded: counts.NotLoaded}
	for _, device := range state.Open {
		cause := device.Cause
		var causeResponse *hardwareStallEventResponse
		if cause.Device != "" {
			causeResponse = toHardwareStallEventResponse(&cause)
		}
		result.PausedDevices = append(result.PausedDevices, pausedHardwareDeviceResponse{Device: truncateStallText(device.Device, 256),
			TrippedAt: device.TrippedAt.UTC().Format(time.RFC3339), SoftwareUntil: device.OpenUntil.UTC().Format(time.RFC3339),
			Cause: causeResponse})
		if len(result.PausedDevices) == 64 {
			break
		}
	}
	return result
}

func toHardwareStallEventResponse(stall *hardwarestall.Stall) *hardwareStallEventResponse {
	if stall == nil {
		return nil
	}
	result := &hardwareStallEventResponse{Device: truncateStallText(stall.Device, 256), Source: stall.Source, Stage: stall.Stage,
		SessionID: truncateStallText(stall.SessionID, 64), SceneID: truncateStallText(stall.SceneID, 64), Reason: truncateStallText(stall.Reason, 512),
		At: stall.At.UTC().Format(time.RFC3339), Trigger: truncateStallText(stall.Trigger, 64),
		Operation: truncateStallText(stall.Operation, 64), StallTimeoutSeconds: int64(stall.Timeout.Round(time.Second) / time.Second)}
	if stall.DistinctFiles > 0 {
		result.DistinctFiles = stall.DistinctFiles
		result.WindowSeconds = int64(hardwarestall.DeviceFileWindow / time.Second)
	}
	if media := stall.Media; media != (hardwarestall.Media{}) {
		result.Media = toHardwareStallMediaResponse(media)
	}
	return result
}

func truncateStallText(value string, limit int) string {
	if len(value) > limit {
		return value[:limit]
	}
	return value
}

func toHardwareStallMediaResponse(media hardwarestall.Media) *hardwareStallMediaResponse {
	return &hardwareStallMediaResponse{Codec: truncateStallText(media.Codec, 32), Width: max(media.Width, 0),
		Height: max(media.Height, 0), BitDepth: max(media.BitDepth, 0), VR: media.VR}
}

// gpuQuarantine is the breaker's GPU quarantine list, nil without one.
// gpuRecovered reports whether a device has recovered since its latest
// pause (hardwarestall.Breaker.DeviceRecovered), or is nil without a
// breaker.
func (handler *Handler) gpuRecovered() func(device string) bool {
	if source, ok := handler.hardwareStall.(interface {
		DeviceRecovered(string) bool
	}); ok && source != nil {
		return source.DeviceRecovered
	}
	return nil
}

func (handler *Handler) gpuQuarantine() *hardwarestall.Quarantine {
	if source, ok := handler.hardwareStall.(interface {
		Quarantine() *hardwarestall.Quarantine
	}); ok && source != nil {
		return source.Quarantine()
	}
	return nil
}
