package httpapi

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"time"
	"unicode/utf8"

	"github.com/Velvet-Project/velvet-server/internal/confinedfile"
	jobservice "github.com/Velvet-Project/velvet-server/internal/jobs"
	"github.com/Velvet-Project/velvet-server/internal/playback"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

type playbackPlanRequest struct {
	EditionID      string                       `json:"editionId"`
	PresentationID string                       `json:"presentationId"`
	RenditionID    string                       `json:"renditionId"`
	DeliveryMode   string                       `json:"deliveryMode"`
	RenditionClass string                       `json:"renditionClass"`
	XRMode         string                       `json:"xrMode"`
	FlatEyeMode    string                       `json:"flatEyeMode"`
	Capabilities   *playbackCapabilitiesRequest `json:"capabilities"`
	// PreviewOnly lets the headset gateway check a rung without opening a playback session.
	PreviewOnly bool `json:"previewOnly"`
	// InstallationID is the client's random id for this account on this
	// device; it scopes remembered direct-play failures to the device.
	InstallationID   string                           `json:"installationId"`
	DirectPlayFailed *playbackDirectPlayFailedRequest `json:"directPlayFailed"`
	// Network is a buffering report or step-up ask about the client's current session.
	Network *playbackNetworkRequest `json:"network"`
	// StartPositionMS asks the stream to start there.
	StartPositionMS int64 `json:"startPositionMs"`
	// AudioStreamIndex picks a source audio stream from the plan's audioStreams.
	AudioStreamIndex int64 `json:"audioStreamIndex"`
	// downloadLifetime, never decoded, makes the session a device
	// download's package.
	downloadLifetime time.Duration
}

type playbackDirectPlayFailedRequest struct {
	Reason      string `json:"reason"`
	RenditionID string `json:"renditionId"`
}

type playbackNetworkRequest struct {
	Action        string `json:"action"`
	FromSessionID string `json:"fromSessionId"`
	MeasuredKbps  *int64 `json:"measuredKbps"`
}

type playbackNetworkCapResponse struct {
	Bitrate   int64 `json:"bitrate"`
	CanStepUp bool  `json:"canStepUp"`
}

type playbackCapabilitiesRequest struct {
	Containers              []string `json:"containers"`
	VideoCodecs             []string `json:"videoCodecs"`
	AudioCodecs             []string `json:"audioCodecs"`
	SubtitleFormats         []string `json:"subtitleFormats"`
	HDRFormats              []string `json:"hdrFormats"`
	HEVCHDR                 bool     `json:"hevcHdr"`
	MaxWidth                int64    `json:"maxWidth"`
	MaxHeight               int64    `json:"maxHeight"`
	MaxBitrate              int64    `json:"maxBitrate"`
	MaxFrameRate            float64  `json:"maxFrameRate"`
	MaxH264Level            int64    `json:"maxH264Level"`
	MaxHEVCLevel            int64    `json:"maxHevcLevel"`
	Projections             []string `json:"projections"`
	StereoLayouts           []string `json:"stereoLayouts"`
	VRViewModes             []string `json:"vrViewModes"`
	PreferredSourceIDs      []string `json:"preferredSourceIds"`
	DevicePresentationClass string   `json:"devicePresentationClass"`
	AllowRemux              bool     `json:"allowRemux"`
	AllowTranscode          bool     `json:"allowTranscode"`
}

type playbackPlanResponse struct {
	SceneID           string                       `json:"sceneId"`
	EditionID         string                       `json:"editionId"`
	Presentation      playbackPresentationResponse `json:"presentation"`
	Rendition         playbackRenditionResponse    `json:"rendition"`
	Replica           playbackReplicaResponse      `json:"replica"`
	Intent            string                       `json:"intent"`
	Executor          playbackExecutorResponse     `json:"executorPlan"`
	StreamPlan        playbackStreamPlanResponse   `json:"streamPlan"`
	ReasonCodes       []string                     `json:"reasonCodes"`
	Fallbacks         []playbackFallbackResponse   `json:"fallbacks"`
	SessionID         string                       `json:"sessionId"`
	MasterManifestURL string                       `json:"masterManifestUrl"`
	StartPositionMS   int64                        `json:"startPositionMs"`
	// StartPositionSupported is absent on servers that honor a start for
	// video transcodes only.
	StartPositionSupported bool `json:"startPositionSupported"`
	// NetworkCap is absent when the plan has no network cap.
	NetworkCap *playbackNetworkCapResponse `json:"networkCap,omitempty"`
	// AudioStreams and AudioStreamIndex are absent when the rendition's audio
	// streams are not inspected.
	AudioStreams     []playbackAudioStreamResponse `json:"audioStreams,omitempty"`
	AudioStreamIndex *int64                        `json:"audioStreamIndex,omitempty"`
}

type playbackAudioStreamResponse struct {
	Index         int64  `json:"index"`
	Codec         string `json:"codec"`
	Language      string `json:"language,omitempty"`
	Channels      int64  `json:"channels"`
	ChannelLayout string `json:"channelLayout,omitempty"`
	Title         string `json:"title,omitempty"`
	Default       bool   `json:"default"`
}

type playbackPresentationResponse struct {
	ID            string                                `json:"id"`
	Kind          string                                `json:"kind"`
	Projection    string                                `json:"projection"`
	HorizontalFOV float64                               `json:"horizontalFov"`
	VerticalFOV   float64                               `json:"verticalFov"`
	StereoLayout  string                                `json:"stereoLayout"`
	EyeOrder      string                                `json:"eyeOrder"`
	LensProfile   string                                `json:"lensProfile"`
	Rendering     storage.PresentationRenderingMetadata `json:"rendering"`
	ViewMode      string                                `json:"viewMode"`
	FlatEyeMode   string                                `json:"flatEyeMode"`
}

type playbackRenditionResponse struct {
	ID            string `json:"id"`
	Label         string `json:"label"`
	Container     string `json:"container"`
	VideoCodec    string `json:"videoCodec"`
	AudioCodec    string `json:"audioCodec"`
	SubtitleCodec string `json:"subtitleCodec"`
	HDRFormat     string `json:"hdrFormat"`
	BitDepth      int64  `json:"bitDepth"`
	Width         int64  `json:"width"`
	Height        int64  `json:"height"`
	Bitrate       int64  `json:"bitrate"`
	DurationMS    int64  `json:"durationMs"`
}

type playbackReplicaResponse struct {
	LocationID string `json:"locationId"`
	SourceID   string `json:"sourceId"`
	SourceName string `json:"sourceName"`
	SourceKind string `json:"sourceKind"`
}

type playbackFallbackResponse struct {
	Rendition  playbackRenditionResponse  `json:"rendition"`
	Replica    playbackReplicaResponse    `json:"replica"`
	Intent     string                     `json:"intent"`
	Executor   playbackExecutorResponse   `json:"executorPlan"`
	StreamPlan playbackStreamPlanResponse `json:"streamPlan"`
}

type playbackStreamPlanResponse struct {
	Video              playbackStreamResponse `json:"video"`
	Audio              playbackStreamResponse `json:"audio"`
	Subtitle           playbackStreamResponse `json:"subtitle"`
	HDRFormat          string                 `json:"hdrFormat"`
	ToneMapHDR         bool                   `json:"toneMapHdr"`
	DeliveredHDRFormat string                 `json:"deliveredHdrFormat"`
	ColorWarning       bool                   `json:"colorWarning,omitempty"`
}

type playbackStreamResponse struct {
	Action      string `json:"action"`
	SourceCodec string `json:"sourceCodec"`
	OutputCodec string `json:"outputCodec"`
}

type playbackExecutorResponse struct {
	Preferred             string  `json:"preferred"`
	HardwareCapabilityKey *string `json:"hardwareCapabilityKey"`
	Fallback              string  `json:"fallback"`
}

type playbackSessionManifestResponse struct {
	SessionID         string                                `json:"sessionId"`
	Status            string                                `json:"status"`
	MasterManifestURL string                                `json:"masterManifestUrl"`
	TimedActions      []playbackTimedActionResourceResponse `json:"timedActions"`
	Activity          *playbackActivityResponse             `json:"activity,omitempty"`
	// FailureCode is why a failed session ended, when it ended with a code a
	// client acts on (playback_busy, playback_restart_required).
	FailureCode string `json:"failureCode,omitempty"`
}

type playbackActivityRequest struct {
	EventID      string  `json:"eventId"`
	Sequence     int64   `json:"sequence"`
	Kind         string  `json:"kind"`
	PositionMS   int64   `json:"positionMs"`
	DurationMS   int64   `json:"durationMs"`
	PlaybackRate float64 `json:"playbackRate"`
	LoopStartMS  *int64  `json:"loopStartMs"`
	LoopEndMS    *int64  `json:"loopEndMs"`
	Reason       string  `json:"reason"`
}

type playbackActivityResponse struct {
	EventID      string  `json:"eventId"`
	Sequence     int64   `json:"sequence"`
	Kind         string  `json:"kind"`
	PositionMS   int64   `json:"positionMs"`
	DurationMS   int64   `json:"durationMs"`
	PlaybackRate float64 `json:"playbackRate"`
	LoopStartMS  *int64  `json:"loopStartMs"`
	LoopEndMS    *int64  `json:"loopEndMs"`
	Reason       string  `json:"reason"`
	OccurredAt   *string `json:"occurredAt"`
}

type playbackTimedActionResourceResponse struct {
	AssetID         string `json:"assetId"`
	Axis            string `json:"axis"`
	URL             string `json:"url"`
	ContentType     string `json:"contentType"`
	ChecksumSHA256  string `json:"checksumSha256"`
	SizeBytes       int64  `json:"sizeBytes"`
	BindingOffsetMS int64  `json:"bindingOffsetMs"`
	ParserVersion   string `json:"parserVersion"`
	DetectedVersion string `json:"detectedVersion"`
	Variant         string `json:"variant"`
	Label           string `json:"label"`
	IsDefault       bool   `json:"isDefault"`
}

type playbackTimedActionMetadata struct {
	AssetID string `json:"assetId"`
	Axis    string `json:"axis"`
	Variant string `json:"variant"`
	Label   string `json:"label"`
	// Older sessions omit IsDefault and have one script per axis.
	IsDefault       *bool  `json:"isDefault"`
	BindingOffsetMS int64  `json:"bindingOffsetMs"`
	ParserVersion   string `json:"parserVersion"`
	DetectedVersion string `json:"detectedVersion"`
}

func (handler *Handler) resolvePlaybackPlan(response http.ResponseWriter, request *http.Request) {
	principal, authorized := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !authorized {
		return
	}
	var input playbackPlanRequest
	if err := decodeJSONBody(response, request, &input); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The playback capabilities are not valid.")
		return
	}
	plan, ok := handler.resolvePlaybackInput(response, request, principal, input, handler.playbackPlanner)
	if ok {
		result := toPlaybackPlanResponse(plan)
		if input.PreviewOnly {
			writeJSON(response, http.StatusOK, struct {
				playbackPlanResponse
				ExpectedWidth  int64 `json:"expectedWidth"`
				ExpectedHeight int64 `json:"expectedHeight"`
			}{result, plan.Streams.ExpectedWidth, plan.Streams.ExpectedHeight})
			return
		}
		handler.advertiseMediaLAN(response, request)
		handler.queueSceneOpenLookups(request, request.PathValue("sceneId"))
		writeJSON(response, http.StatusOK, result)
	}
}

func (handler *Handler) resolvePlaybackInput(response http.ResponseWriter, request *http.Request,
	principal Principal, input playbackPlanRequest, planner PlaybackPlanner) (playback.Plan, bool) {
	ownerDigest := PrincipalIdentityDigest(principal)
	if input.DeliveryMode == "" {
		input.DeliveryMode = "local"
	}
	if input.RenditionClass == "" {
		input.RenditionClass = "stream"
	}
	if input.XRMode == "" {
		input.XRMode = "theater"
	}
	if input.FlatEyeMode == "" {
		input.FlatEyeMode = string(playback.FlatEyeAuto)
	}
	libraryID := ""
	if graph, graphErr := handler.canonicalScenes.GetCanonicalSceneGraph(request.Context(), request.PathValue("sceneId")); graphErr == nil {
		libraryID = graph.Scene.LibraryID
	}
	deviceClass := normalizeDeviceClass(request.Header.Get(clientDeviceClassHeader))
	policy, policyErr := handler.resolveClientPolicy(request, principal, libraryID, deviceClass)
	if policyErr != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "The effective client policy is unavailable.")
		return playback.Plan{}, false
	}
	if !containsValue(policy.Rules.AllowedRenditionClasses, input.RenditionClass) ||
		(input.RenditionClass == "offline" && !policy.Rules.OfflineStorageAllowed) ||
		(input.DeliveryMode == "cast" && !policy.Rules.CastingAllowed) ||
		(input.DeliveryMode == "external" && !policy.Rules.ExternalPlaybackAllowed) ||
		!clientXRModeAllowed(input.XRMode, policy.Rules) ||
		(input.DeliveryMode != "local" && input.DeliveryMode != "cast" && input.DeliveryMode != "external") {
		writeAPIError(response, request, http.StatusForbidden, "playback_denied_by_policy", "The effective server policy does not allow this playback mode.")
		return playback.Plan{}, false
	}
	if input.Capabilities == nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The playback capabilities are not valid.")
		return playback.Plan{}, false
	}
	vrViewModes, xrCapabilitiesValid := constrainXRViewModes(input.XRMode, input.Capabilities.VRViewModes)
	if !xrCapabilitiesValid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The XR playback mode is not supported by this client.")
		return playback.Plan{}, false
	}
	input.Capabilities.VRViewModes = vrViewModes
	var directPlayFailed *playback.DirectPlayFailure
	if input.DirectPlayFailed != nil {
		directPlayFailed = &playback.DirectPlayFailure{Reason: input.DirectPlayFailed.Reason,
			RenditionID: canonicalPlaybackSelectorUUID(input.DirectPlayFailed.RenditionID)}
	}
	var network *playback.NetworkShift
	if input.Network != nil {
		shift, valid := handler.playbackNetworkShift(request, principal, *input.Network)
		if !valid {
			writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The network report is not valid.")
			return playback.Plan{}, false
		}
		network = &shift
	}
	deviceKey, deviceKeyValid := playbackDeviceKey(principal, ownerDigest, input.InstallationID)
	if !deviceKeyValid {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The playback capabilities are not valid.")
		return playback.Plan{}, false
	}
	// Auto is for real-time playback and leaves headset quality rungs to the protocol.
	if input.downloadLifetime > 0 || deviceClass == "protocol" {
		policy.Rules.MaxTranscodeHeight = max(0, policy.Rules.MaxTranscodeHeight)
		policy.Rules.MaxVRTranscodeWidth = max(0, policy.Rules.MaxVRTranscodeWidth)
		policy.Rules.AutoTranscodeHeight, policy.Rules.AutoVRTranscodeWidth = false, false
	}
	// Client limits and policy limits stay apart: a zero client limit is
	// unknown and means try direct, while the policy limit always applies.
	plan, err := planner.Resolve(request.Context(), request.PathValue("sceneId"), playback.Request{
		NetworkRoute: request.Header.Get("Velvet-Playback-Route"),
		DeviceKey:    deviceKey, DirectPlayFailed: directPlayFailed, Network: network,
		EditionID:          canonicalPlaybackSelectorUUID(input.EditionID),
		PresentationID:     canonicalPlaybackSelectorUUID(input.PresentationID),
		RenditionID:        canonicalPlaybackSelectorUUID(input.RenditionID),
		OwnerSubjectDigest: ownerDigest,
		Capabilities: playback.ClientCapabilities{Containers: input.Capabilities.Containers,
			VideoCodecs: input.Capabilities.VideoCodecs, AudioCodecs: input.Capabilities.AudioCodecs,
			SubtitleFormats: input.Capabilities.SubtitleFormats, HDRFormats: input.Capabilities.HDRFormats,
			HEVCHDR:  input.Capabilities.HEVCHDR,
			MaxWidth: input.Capabilities.MaxWidth, MaxHeight: input.Capabilities.MaxHeight,
			MaxBitrate: input.Capabilities.MaxBitrate, MaxFrameRate: input.Capabilities.MaxFrameRate,
			MaxH264Level:   input.Capabilities.MaxH264Level,
			MaxHEVCLevel:   input.Capabilities.MaxHEVCLevel,
			PolicyMaxWidth: policy.Rules.MaxPlaybackWidth, PolicyMaxHeight: policy.Rules.MaxPlaybackHeight,
			PolicyMaxBitrate: policy.Rules.MaxPlaybackBitrate, Projections: input.Capabilities.Projections,
			PolicyMaxTranscodeHeight: policy.Rules.MaxTranscodeHeight, PolicyTranscodeHeightAuto: policy.Rules.AutoTranscodeHeight,
			PolicyMaxVRTranscodeWidth: policy.Rules.MaxVRTranscodeWidth, PolicyVRTranscodeWidthAuto: policy.Rules.AutoVRTranscodeWidth,
			StereoLayouts: input.Capabilities.StereoLayouts, VRViewModes: input.Capabilities.VRViewModes,
			DevicePresentationClass: input.Capabilities.DevicePresentationClass,
			PreferredSourceIDs:      input.Capabilities.PreferredSourceIDs, AllowRemux: input.Capabilities.AllowRemux,
			AllowTranscode: input.Capabilities.AllowTranscode}, ClientXRMode: input.XRMode,
		FlatEyeMode:     playback.FlatEyeMode(input.FlatEyeMode),
		StartPositionMS: input.StartPositionMS, DownloadLifetime: input.downloadLifetime,
		AudioStreamIndex: input.AudioStreamIndex,
		PreviewOnly:      input.PreviewOnly,
	})
	if errors.Is(err, playback.ErrInvalidRequest) {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The playback capabilities are not valid.")
		return playback.Plan{}, false
	}
	if errors.Is(err, storage.ErrSceneNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "scene_not_found", "The scene was not found.")
		return playback.Plan{}, false
	}
	if errors.Is(err, playback.ErrNoPlayableRendition) {
		writeAPIError(response, request, http.StatusConflict, "no_playable_rendition", "No available rendition can satisfy these capabilities.")
		return playback.Plan{}, false
	}
	if errors.Is(err, playback.ErrBitrateBudget) {
		// Name whose limit was missed: the client's own cap or the policy.
		code := transcode.ReasonBitrateExceedsPolicy
		var budget *playback.BitrateBudgetError
		if errors.As(err, &budget) && budget.Reason != "" {
			code = budget.Reason
		}
		writeAPIError(response, request, http.StatusConflict, code,
			"No available rendition fits the bitrate limit with its audio track.")
		return playback.Plan{}, false
	}
	if errors.Is(err, playback.ErrDeliveryUnavailable) {
		writeAPIError(response, request, http.StatusServiceUnavailable, "playback_unavailable", "Playback delivery is unavailable.")
		return playback.Plan{}, false
	}
	if err != nil && request.Context().Err() != nil {
		// The client stopped waiting (a client read timeout, say). This is
		// not a server failure; a session created before it is failed.
		requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
		slog.Info("playback plan abandoned by its client", "request_id", requestID, "error", err)
		writeAPIError(response, request, statusClientClosedRequest, "client_closed_request",
			"The client closed the request before the playback plan was resolved.")
		return playback.Plan{}, false
	}
	if err != nil {
		requestID, _ := request.Context().Value(requestIDContextKey{}).(string)
		slog.Error("playback plan failed", "request_id", requestID, "error", err)
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "A playback plan could not be resolved.")
		return playback.Plan{}, false
	}
	return plan, true
}

// statusClientClosedRequest is the logged status of a request its client
// closed before the answer was ready.
const statusClientClosedRequest = 499

// clientClosedRequest reports that the client left. A check that failed then
// decided nothing: it serves nothing, but must not end a session or link.
// The next request is checked again.
func clientClosedRequest(request *http.Request) bool {
	return errors.Is(request.Context().Err(), context.Canceled)
}

func writeClientClosedRequest(response http.ResponseWriter, request *http.Request) {
	writeAPIError(response, request, statusClientClosedRequest, "client_closed_request", "The client closed the request.")
}

// playbackNetworkShift reads a network report against the caller's own current session of this scene.
func (handler *Handler) playbackNetworkShift(request *http.Request, principal Principal,
	input playbackNetworkRequest) (playback.NetworkShift, bool) {
	var measuredKbps int64
	if input.MeasuredKbps != nil {
		measuredKbps = *input.MeasuredKbps
		if measuredKbps <= 0 || measuredKbps > 100_000_000 {
			return playback.NetworkShift{}, false
		}
	}
	if (input.Action != playback.NetworkDown && input.Action != playback.NetworkUp) ||
		!isSceneUUID(input.FromSessionID) || handler.playbackSessions == nil {
		return playback.NetworkShift{}, false
	}
	session, ownerDigest, _, err := handler.visiblePlaybackSession(request.Context(), principal, strings.ToLower(input.FromSessionID))
	if err != nil || session.OwnerSubjectDigest != ownerDigest || !strings.EqualFold(session.SceneID, request.PathValue("sceneId")) {
		return playback.NetworkShift{}, false
	}
	return playback.NetworkShift{Action: input.Action, FromRenditionID: session.RenditionID, SessionBitrate: playback.SessionBitrate(session),
		MeasuredBitrate: measuredKbps * 1000, Immersive: playback.SessionImmersive(session)}, true
}

// UUID hex digits are case-insensitive. Preserve non-UUID identifiers exactly for
// compatibility with existing catalogs; this is not general string normalization.
func canonicalPlaybackSelectorUUID(id string) string {
	if len(id) != 36 || id[8] != '-' || id[13] != '-' || id[18] != '-' || id[23] != '-' {
		return id
	}
	if _, err := hex.DecodeString(id[:8] + id[9:13] + id[14:18] + id[19:23] + id[24:]); err != nil {
		return id
	}
	return strings.ToLower(id)
}

func toPlaybackPlanResponse(plan playback.Plan) playbackPlanResponse {
	var hardwareCapabilityKey *string
	if plan.Executor.HardwareCapabilityKey != "" {
		hardwareCapabilityKey = &plan.Executor.HardwareCapabilityKey
	}
	fallbacks := make([]playbackFallbackResponse, 0, len(plan.Fallbacks))
	for _, fallback := range plan.Fallbacks {
		var fallbackCapabilityKey *string
		if fallback.Executor.HardwareCapabilityKey != "" {
			fallbackCapabilityKey = &fallback.Executor.HardwareCapabilityKey
		}
		fallbacks = append(fallbacks, playbackFallbackResponse{Rendition: toPlaybackRenditionResponse(fallback.Rendition),
			Replica: toPlaybackReplicaResponse(fallback.Replica), Intent: string(fallback.Intent),
			StreamPlan: toPlaybackStreamPlanResponse(fallback.Streams),
			Executor: playbackExecutorResponse{Preferred: fallback.Executor.Preferred,
				HardwareCapabilityKey: fallbackCapabilityKey, Fallback: fallback.Executor.Fallback}})
	}
	result := playbackPlanResponse{SceneID: plan.SceneID, EditionID: plan.EditionID,
		Presentation: playbackPresentationResponse{ID: plan.Presentation.ID, Kind: plan.Presentation.Kind,
			Projection: plan.Presentation.Projection, HorizontalFOV: plan.Presentation.HorizontalFOV,
			VerticalFOV: plan.Presentation.VerticalFOV, StereoLayout: plan.Presentation.StereoLayout,
			EyeOrder: plan.Presentation.EyeOrder, LensProfile: plan.Presentation.LensProfile,
			Rendering: plan.Presentation.Rendering,
			ViewMode:  string(plan.Presentation.ViewMode), FlatEyeMode: string(plan.Presentation.FlatEyeMode)},
		Rendition: toPlaybackRenditionResponse(plan.Rendition), Replica: toPlaybackReplicaResponse(plan.Replica),
		Intent: string(plan.Intent), Executor: playbackExecutorResponse{Preferred: plan.Executor.Preferred,
			HardwareCapabilityKey: hardwareCapabilityKey, Fallback: plan.Executor.Fallback},
		StreamPlan:  toPlaybackStreamPlanResponse(plan.Streams),
		ReasonCodes: plan.ReasonCodes, Fallbacks: fallbacks, SessionID: plan.SessionID,
		MasterManifestURL: plan.MasterManifestURL, StartPositionMS: plan.StartPositionMS,
		StartPositionSupported: plan.StartPositionSupported}
	if plan.NetworkCap != nil {
		result.NetworkCap = &playbackNetworkCapResponse{Bitrate: plan.NetworkCap.Bitrate, CanStepUp: plan.NetworkCap.CanStepUp}
	}
	if len(plan.AudioStreams) > 0 {
		result.AudioStreams = make([]playbackAudioStreamResponse, 0, min(len(plan.AudioStreams), playback.MaxAudioStreamIndex+1))
		for index, stream := range plan.AudioStreams[:min(len(plan.AudioStreams), playback.MaxAudioStreamIndex+1)] {
			if stream.Codec == "" {
				// The planner never delivers a stream without a codec.
				continue
			}
			result.AudioStreams = append(result.AudioStreams, playbackAudioStreamResponse{Index: int64(index),
				Codec: stream.Codec, Language: stream.Language, Channels: max(stream.Channels, 0),
				ChannelLayout: stream.ChannelLayout, Title: truncateRunes(stream.Title, 200), Default: stream.Default})
		}
		index := plan.Streams.AudioStreamIndex
		result.AudioStreamIndex = &index
	}
	return result
}

func toPlaybackStreamPlanResponse(plan transcode.Plan) playbackStreamPlanResponse {
	convert := func(stream transcode.Stream) playbackStreamResponse {
		return playbackStreamResponse{Action: string(stream.Action), SourceCodec: stream.SourceCodec,
			OutputCodec: stream.OutputCodec}
	}
	return playbackStreamPlanResponse{Video: convert(plan.Video), Audio: convert(plan.Audio),
		Subtitle: convert(plan.Subtitle), HDRFormat: plan.HDRFormat, ToneMapHDR: plan.ToneMapHDR,
		DeliveredHDRFormat: transcode.DeliveredHDR(plan), ColorWarning: plan.ColorWarning}
}

func (handler *Handler) getPlaybackSessionManifest(response http.ResponseWriter, request *http.Request) {
	principal, authorized := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !authorized {
		return
	}
	session, ownerDigest, allowAnyOwner, err := handler.visiblePlaybackSession(request.Context(), principal, request.PathValue("sessionId"))
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback session was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback session could not be retrieved.")
		return
	}
	if !handler.requirePlaybackSessionPolicy(response, request, principal, session) {
		return
	}
	policy, policyErr := handler.resolveClientPolicy(request, principal, session.LibraryID, "")
	if policyErr != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "The effective client policy is unavailable.")
		return
	}
	result := playbackSessionManifestResponse{SessionID: session.ID, Status: session.Status,
		MasterManifestURL: "/api/v1/playback-sessions/" + session.ID + "/master.m3u8",
		TimedActions:      make([]playbackTimedActionResourceResponse, 0)}
	if session.Status == "failed" && clientFailureCode(session.FailureCode) {
		result.FailureCode = session.FailureCode
	}
	currentActivity, activityErr := handler.playbackSessions.GetPlaybackActivity(request.Context(), session.ID,
		ownerDigest, allowAnyOwner)
	if activityErr != nil && !errors.Is(activityErr, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Playback activity could not be retrieved.")
		return
	}
	if currentActivity.Sequence > 0 {
		activity := toPlaybackActivityResponse(currentActivity)
		result.Activity = &activity
	}
	if (session.Status == "ready" || session.Status == "running") && policy.Rules.InteractiveDevicesAllowed {
		resources, listErr := handler.playbackSessions.ListPlaybackResources(request.Context(), session.ID,
			ownerDigest, allowAnyOwner)
		if listErr != nil {
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Playback resources could not be retrieved.")
			return
		}
		for _, resource := range resources {
			if resource.Kind != "timed_action" {
				continue
			}
			var metadata playbackTimedActionMetadata
			if err := json.Unmarshal([]byte(resource.MetadataJSON), &metadata); err != nil ||
				metadata.AssetID == "" || !validTimedActionAxisResponse(metadata.Axis) {
				continue
			}
			result.TimedActions = append(result.TimedActions, playbackTimedActionResourceResponse{
				AssetID: metadata.AssetID, Axis: metadata.Axis, Variant: metadata.Variant, Label: metadata.Label,
				IsDefault:   metadata.IsDefault == nil || *metadata.IsDefault,
				URL:         "/api/v1/playback-sessions/" + session.ID + "/resources/" + resource.ID,
				ContentType: resource.ContentType, ChecksumSHA256: resource.ChecksumSHA256,
				SizeBytes: resource.SizeBytes, BindingOffsetMS: metadata.BindingOffsetMS,
				ParserVersion: metadata.ParserVersion, DetectedVersion: metadata.DetectedVersion,
			})
		}
	}
	writeJSON(response, http.StatusOK, result)
}

func (handler *Handler) recordPlaybackActivity(response http.ResponseWriter, request *http.Request) {
	principal, authorized := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !authorized {
		return
	}
	var input playbackActivityRequest
	if err := decodeJSONBody(response, request, &input); err != nil {
		writeAPIError(response, request, http.StatusBadRequest, "invalid_request", "The playback activity is not valid.")
		return
	}
	session, ownerDigest, allowAnyOwner, sessionErr := handler.visiblePlaybackSession(request.Context(), principal, request.PathValue("sessionId"))
	if errors.Is(sessionErr, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback session was not found.")
		return
	}
	if sessionErr != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback session could not be retrieved.")
		return
	}
	if !handler.requirePlaybackSessionPolicy(response, request, principal, session) {
		return
	}
	activity, err := handler.playbackSessions.RecordPlaybackActivity(request.Context(), request.PathValue("sessionId"),
		ownerDigest, allowAnyOwner, storage.PlaybackActivityInput{EventID: input.EventID, Sequence: input.Sequence,
			Kind: input.Kind, PositionMS: input.PositionMS, DurationMS: input.DurationMS,
			PlaybackRate: input.PlaybackRate, LoopStartMS: input.LoopStartMS, LoopEndMS: input.LoopEndMS,
			Reason: input.Reason})
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback session was not found.")
		return
	}
	if errors.Is(err, storage.ErrPlaybackSessionInvalid) {
		writeAPIError(response, request, http.StatusConflict, "activity_conflict", "The playback activity is out of sequence or invalid.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Playback activity could not be recorded.")
		return
	}
	if input.Kind == "started" && activity.EventID == input.EventID && sceneOpenPlayReason(input.Reason) {
		// A person started watching: the rendition being played gets its
		// preview, scrubber and cover, ahead of the backlog.
		handler.requestSceneOpenAssets(request, jobservice.SceneOpenAssetRequest{LibraryID: session.LibraryID,
			SceneID: session.SceneID, RenditionID: session.RenditionID, BlobID: session.BlobID})
	}
	if input.Kind == "started" && activity.EventID == input.EventID && handler.metadataInterest != nil {
		// Interest is a hint; playback never waits on or fails for it.
		ctx, cancel := context.WithTimeout(request.Context(), 250*time.Millisecond)
		defer cancel()
		_ = handler.metadataInterest.RecordSceneMetadataInterest(ctx, session.SceneID, time.Now().UTC())
	}
	writeJSON(response, http.StatusOK, toPlaybackActivityResponse(activity))
}

func toPlaybackActivityResponse(activity storage.PlaybackActivity) playbackActivityResponse {
	var occurredAt *string
	if activity.OccurredAt != nil {
		value := activity.OccurredAt.Format(time.RFC3339Nano)
		occurredAt = &value
	}
	return playbackActivityResponse{EventID: activity.EventID, Sequence: activity.Sequence, Kind: activity.Kind,
		PositionMS: activity.PositionMS, DurationMS: activity.DurationMS, PlaybackRate: activity.PlaybackRate,
		LoopStartMS: activity.LoopStartMS, LoopEndMS: activity.LoopEndMS, Reason: activity.Reason, OccurredAt: occurredAt}
}

func validTimedActionAxisResponse(value string) bool {
	switch value {
	case "stroke", "surge", "sway", "twist", "roll", "pitch", "vibrate", "valve", "suction", "lubricate":
		return true
	default:
		return false
	}
}

// The master contains the rendition and subtitle references. Read a bounded
// snapshot from one open file so readiness and delivery use the same bytes.
const maxPlaybackMasterBytes = 1 << 20

func (handler *Handler) readPlaybackMaster(key string) ([]byte, time.Time, error) {
	root, err := confinedfile.OpenRoot(handler.generatedAssetRoot)
	if err != nil {
		return nil, time.Time{}, err
	}
	defer root.Close()
	file, info, err := confinedfile.OpenRegular(root, filepath.FromSlash(key))
	if err != nil {
		return nil, time.Time{}, err
	}
	defer file.Close()
	body, err := io.ReadAll(io.LimitReader(file, maxPlaybackMasterBytes+1))
	if err == nil && (len(body) > maxPlaybackMasterBytes || len(body) == 0) {
		err = errInvalidPlaybackMaster
	}
	return body, info.ModTime(), err
}

var errInvalidPlaybackMaster = errors.New("invalid playback master size")

// Storage errors may contain file paths or database values. Log the operation
// and the underlying safe error code, never the request or raw error text.
func logPlaybackDeliveryFailure(request *http.Request, operation string, status int, err error) {
	cause := fmt.Sprintf("%T", err)
	var state interface{ SQLState() string }
	var errno syscall.Errno
	switch {
	case errors.Is(err, context.Canceled):
		cause = "context_canceled"
	case errors.Is(err, context.DeadlineExceeded):
		cause = "deadline_exceeded"
	case errors.Is(err, errInvalidPlaybackMaster):
		cause = "invalid_master_size"
	case errors.As(err, &state):
		cause = state.SQLState()
	case errors.As(err, &errno):
		cause = errno.Error()
	}
	slog.Error("playback delivery request failed", "method", request.Method,
		"operation", operation, "status", status, "error", cause)
}

// playbackMasterWait bounds a master request's wait=1 hold for the first
// publication.
var playbackMasterWait = 10 * time.Second

func (handler *Handler) servePlaybackMasterManifest(response http.ResponseWriter, request *http.Request) {
	principal, authorized := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !authorized {
		return
	}
	// wait=1 holds a request that would answer 425 until the session's first
	// publication, failure or end, at most playbackMasterWait, then answers.
	var ready <-chan struct{}
	if waiter, ok := handler.playbackCancellation.(PlaybackMasterWaiter); ok && request.URL.Query().Get("wait") == "1" {
		var release func()
		ready, release = waiter.WatchMaster(request.PathValue("sessionId"))
		defer release()
	}
	if !handler.writePlaybackMaster(response, request, principal, ready != nil) {
		return
	}
	timer := time.NewTimer(playbackMasterWait)
	defer timer.Stop()
	select {
	case <-ready:
	case <-timer.C:
	case <-request.Context().Done():
		// The client left: answer as before the hold, without reading again.
		writePlaybackPreparing(response, request)
		return
	}
	handler.writePlaybackMaster(response, request, principal, false)
}

func writePlaybackPreparing(response http.ResponseWriter, request *http.Request) {
	response.Header().Set("Retry-After", "1")
	response.Header().Set("Cache-Control", "no-store")
	writeAPIError(response, request, http.StatusTooEarly, "playback_preparing", "Playback is being prepared.")
}

// writePlaybackMaster answers a master request. With hold it answers nothing
// where it would answer 425 and reports true.
func (handler *Handler) writePlaybackMaster(response http.ResponseWriter, request *http.Request, principal Principal,
	hold bool) bool {
	ctx := request.Context()
	sessionID := request.PathValue("sessionId")
	session, ownerDigest, allowAnyOwner, err := handler.visiblePlaybackSession(ctx, principal, sessionID)
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
		return false
	}
	if err != nil {
		logPlaybackDeliveryFailure(request, "read session", http.StatusInternalServerError, err)
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback resource could not be resolved.")
		return false
	}
	if !handler.requirePlaybackSessionPolicy(response, request, principal, session) {
		return false
	}
	if writePlaybackRestartRequired(response, request, session) {
		return false
	}
	if session.Status != "pending" && session.Status != "ready" && session.Status != "running" {
		writeAPIError(response, request, http.StatusConflict, "playback_failed", "Playback could not be prepared.")
		return false
	}
	if session.Status != "pending" {
		resources, err := handler.playbackSessions.ListPlaybackResources(ctx, session.ID, ownerDigest, allowAnyOwner)
		if err != nil && !errors.Is(err, storage.ErrPlaybackSessionNotFound) {
			logPlaybackDeliveryFailure(request, "list resources", http.StatusInternalServerError, err)
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback resource could not be resolved.")
			return false
		}
		for _, resource := range resources {
			if resource.Kind != "master" {
				continue
			}
			body, modified, err := handler.readPlaybackMaster(resource.StorageKey)
			if errors.Is(err, os.ErrNotExist) {
				break
			}
			if err != nil {
				logPlaybackDeliveryFailure(request, "read master", http.StatusInternalServerError, err)
				writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback resource could not be read.")
				return false
			}
			response.Header().Set("Content-Type", resource.ContentType)
			response.Header().Set("ETag", `"`+resource.ChecksumSHA256+`"`)
			response.Header().Set("X-Content-Type-Options", "nosniff")
			response.Header().Set("Cache-Control", "private, no-cache")
			if etagMatches(request.Header.Get("If-None-Match"), response.Header().Get("ETag")) {
				response.WriteHeader(http.StatusNotModified)
				return false
			}
			// EVENT playlists number real segments from one. VOD numbers
			// from the beginning of the title, even for a resumed session.
			if request.Method == http.MethodGet && session.Intent == "transcode" {
				var hints struct {
					OpeningSequence int `json:"openingSequence"`
				}
				if json.Unmarshal([]byte(resource.MetadataJSON), &hints) != nil || hints.OpeningSequence < 1 {
					hints.OpeningSequence = 1
				} else {
					response.Header().Set("Velvet-Playback-Vod", "1")
				}
				for _, part := range resources {
					if part.SizeBytes <= 0 || part.SizeBytes > 16<<20 {
						continue
					}
					if part.Kind == "init" && part.SequenceNumber == 0 {
						response.Header().Set("Velvet-Playback-Init", part.ID)
					}
					if part.Kind == "segment" && part.SequenceNumber == hints.OpeningSequence {
						response.Header().Set("Velvet-Playback-Segment", part.ID)
					}
				}
			}
			handler.serveMedia(func() {
				clearDeliveryWriteDeadline(response, request)
				http.ServeContent(response, request, "master.m3u8", modified, bytes.NewReader(body))
			})
			return false
		}
		// The package can be retired between the session lookup and the
		// resource lookup or open. Return its current status in that case.
		current, _, _, err := handler.visiblePlaybackSession(ctx, principal, sessionID)
		if err == nil {
			session = current
			if writePlaybackRestartRequired(response, request, session) {
				return false
			}
			if session.Status == "failed" {
				writeAPIError(response, request, http.StatusConflict, "playback_failed", "Playback could not be prepared.")
				return false
			}
		} else if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
			writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
			return false
		} else {
			logPlaybackDeliveryFailure(request, "refresh session", http.StatusInternalServerError, err)
			writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback resource could not be resolved.")
			return false
		}
	}
	if playback.MasterPreparing(session.Status, false) {
		if !hold {
			writePlaybackPreparing(response, request)
		}
		return hold
	}
	writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
	return false
}

// clientFailureCode reports whether a failed session's code is one clients
// act on, the codes its master playlist answers with.
func clientFailureCode(code string) bool {
	return code == playback.RestartRequiredCode || code == playback.BusyCode
}

// playbackBusyRetryAfter is how long a client waits before asking for a new
// plan after its session found every encoder slot busy.
const playbackBusyRetryAfter = "30"

// writePlaybackRestartRequired answers a session that ended with a code the
// client acts on, and reports whether it answered: 409
// playback_restart_required when its GPU stalled after streaming began (or
// its software fallback failed), so the client starts a new session at its
// position, which the server plans around the paused GPU; 503 playback_busy
// when it found every encoder slot busy.
func writePlaybackRestartRequired(response http.ResponseWriter, request *http.Request, session storage.PlaybackSession) bool {
	if session.Status != "failed" {
		return false
	}
	switch session.FailureCode {
	case playback.RestartRequiredCode:
		writeAPIError(response, request, http.StatusConflict, playback.RestartRequiredCode,
			"Playback must restart in a new session at the current position.")
	case playback.BusyCode:
		response.Header().Set("Retry-After", playbackBusyRetryAfter)
		response.Header().Set("Cache-Control", "no-store")
		writeAPIError(response, request, http.StatusServiceUnavailable, playback.BusyCode,
			"The server is preparing too many other plays; try again shortly.")
	default:
		return false
	}
	return true
}

func (handler *Handler) servePlaybackResource(response http.ResponseWriter, request *http.Request) {
	if strings.TrimSpace(handler.generatedAssetRoot) == "" {
		writeAPIError(response, request, http.StatusServiceUnavailable, "playback_unavailable", "Playback delivery is unavailable.")
		return
	}
	principal, authorized := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !authorized {
		return
	}
	session, ownerDigest, allowAnyOwner, sessionErr := handler.visiblePlaybackSession(request.Context(), principal, request.PathValue("sessionId"))
	if errors.Is(sessionErr, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
		return
	}
	if sessionErr != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback resource could not be resolved.")
		return
	}
	if !handler.requirePlaybackSessionPolicy(response, request, principal, session) {
		return
	}
	if writePlaybackRestartRequired(response, request, session) {
		return
	}
	if request.PathValue("resourceId") == "gap" {
		// The placeholder before an offset stream's start: marked
		// EXT-X-GAP, never a resource, and its miss is never cached.
		response.Header().Set("Cache-Control", "no-store")
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
		return
	}
	resource, err := handler.playbackSessions.GetPlaybackResource(request.Context(), request.PathValue("sessionId"),
		request.PathValue("resourceId"), ownerDigest, allowAnyOwner)
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		ready, answered := handler.awaitPlaybackSegment(response, request, session.ID)
		if answered {
			return
		}
		if ready {
			resource, err = handler.playbackSessions.GetPlaybackResource(request.Context(), session.ID,
				request.PathValue("resourceId"), ownerDigest, allowAnyOwner)
		}
	}
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		// The session may have ended since it was read: a stall that lands
		// mid-request still tells the player to restart.
		if current, _, _, rereadErr := handler.visiblePlaybackSession(request.Context(), principal,
			request.PathValue("sessionId")); rereadErr == nil && writePlaybackRestartRequired(response, request, current) {
			return
		}
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback resource was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback resource could not be resolved.")
		return
	}
	if resource.Kind == "timed_action" {
		policy, policyErr := handler.resolveClientPolicy(request, principal, session.LibraryID, "")
		if policyErr != nil {
			writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "The effective client policy is unavailable.")
			return
		}
		if !policy.Rules.InteractiveDevicesAllowed {
			writeAPIError(response, request, http.StatusForbidden, "interactive_devices_disabled_by_policy", "The effective server policy does not allow interactive-device resources.")
			return
		}
	}
	handler.serveMedia(func() { handler.serveResolvedPlaybackResource(response, request, resource, "") })
	if resource.Kind == "segment" && request.Method == http.MethodGet {
		handler.performance.playbackStartup.FirstSegmentServed(session.ID)
		if handler.performance.playbackDemand != nil {
			handler.performance.playbackDemand.SegmentRequested(session.ID, resource.SequenceNumber)
		}
	}
	if resource.Kind == "media" && request.Method == http.MethodGet && handler.performance.playbackDemand != nil {
		// A player waiting at the live edge reloads its media playlist.
		handler.performance.playbackDemand.PlaylistRequested(session.ID)
	}
}

// awaitPlaybackSegment waits for an on-demand segment that is not encoded
// yet. ready reports that it is published now; answered that the response
// was written: 503 playback_segment_pending (ask again) or 409
// playback_restart_required (another viewer holds the encode).
func (handler *Handler) awaitPlaybackSegment(response http.ResponseWriter, request *http.Request,
	sessionID string) (ready, answered bool) {
	waiter, ok := handler.playbackCancellation.(PlaybackSegmentWaiter)
	if !ok {
		return false, false
	}
	err := waiter.AwaitSegment(request.Context(), sessionID, request.PathValue("resourceId"))
	switch {
	case err == nil:
		return true, false
	case errors.Is(err, playback.ErrSegmentPending):
		response.Header().Set("Retry-After", "1")
		response.Header().Set("Cache-Control", "no-store")
		writeAPIError(response, request, http.StatusServiceUnavailable, "playback_segment_pending",
			"The segment is still being prepared.")
		return false, true
	case errors.Is(err, playback.ErrSegmentBusy):
		writeAPIError(response, request, http.StatusConflict, playback.RestartRequiredCode,
			"Playback must restart in a new session at the current position.")
		return false, true
	}
	return false, false
}

// cacheControl overrides the default policy when set.
func (handler *Handler) serveResolvedPlaybackResource(response http.ResponseWriter, request *http.Request,
	resource storage.PlaybackResource, cacheControl string) {
	response.Header().Set("Content-Type", resource.ContentType)
	response.Header().Set("ETag", `"`+resource.ChecksumSHA256+`"`)
	response.Header().Set("X-Content-Type-Options", "nosniff")
	switch {
	case cacheControl != "":
		response.Header().Set("Cache-Control", cacheControl)
	case resource.Kind == "master" || resource.Kind == "media" || resource.Kind == "iframe_manifest":
		response.Header().Set("Cache-Control", "private, no-cache")
	default:
		response.Header().Set("Cache-Control", "private, max-age=3600, immutable")
	}
	if etagMatches(request.Header.Get("If-None-Match"), response.Header().Get("ETag")) {
		response.WriteHeader(http.StatusNotModified)
		return
	}
	handler.servePrivateRootFile(response, request, handler.generatedAssetRoot, resource.StorageKey)
}

func (handler *Handler) revokePlaybackSession(response http.ResponseWriter, request *http.Request) {
	principal, authorized := handler.requireAuthorization(response, request, CommandReadCatalog)
	if !authorized {
		return
	}
	err := handler.revokeOwnedPlaybackSession(request.Context(), principal, request.PathValue("sessionId"))
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "playback_not_found", "The playback session was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "The playback session could not be revoked.")
		return
	}
	handler.playbackCancellation.Cancel(request.PathValue("sessionId"))
	handler.timedActionLinks.revokeSession(request.PathValue("sessionId"))
	response.WriteHeader(http.StatusNoContent)
}

func playbackOwnerPolicy(principal Principal) (string, bool) {
	allowAnyOwner := isAccountSession(principal) && containsValue(principal.Roles, string(RoleAdmin))
	return PrincipalIdentityDigest(principal), allowAnyOwner
}

// visiblePlaybackSession uses only the qualified owner. Subject-only legacy
// sessions cannot identify their owner and must expire instead of being claimed.
func (handler *Handler) visiblePlaybackSession(ctx context.Context, principal Principal, sessionID string) (storage.PlaybackSession, string, bool, error) {
	digest, allowAnyOwner := playbackOwnerPolicy(principal)
	session, err := handler.playbackSessions.GetPlaybackSession(ctx, sessionID, digest, allowAnyOwner)
	if err == nil && session.Purpose == storage.PlaybackPurposeDownload {
		// A download's package is served only through its download link.
		return storage.PlaybackSession{}, digest, allowAnyOwner, storage.ErrPlaybackSessionNotFound
	}
	return session, digest, allowAnyOwner, err
}

func (handler *Handler) revokeOwnedPlaybackSession(ctx context.Context, principal Principal, sessionID string) error {
	digest, allowAnyOwner := playbackOwnerPolicy(principal)
	return handler.playbackSessions.RevokePlaybackSession(ctx, sessionID, digest, allowAnyOwner)
}

// playbackDeviceKey names the account device whose direct-play failures are
// remembered: the installation id the client keeps for this account, or the
// device credential of a user device. It is a digest bound to the owner, so a
// failure never follows the id to another account or device. Without either
// nothing is remembered. An installation id that is not a UUID is invalid.
func playbackDeviceKey(principal Principal, ownerDigest, installationID string) (string, bool) {
	installationID = strings.TrimSpace(installationID)
	device := ""
	switch {
	case installationID != "":
		if !isSceneUUID(installationID) {
			return "", false
		}
		device = "installation:" + strings.ToLower(installationID)
	case principal.Kind == PrincipalUserDevice && principal.CredentialID != "":
		device = "credential:" + principal.CredentialID
	default:
		return "", true
	}
	digest := sha256.Sum256([]byte("velvet-direct-play-device-v1\x00" + ownerDigest + "\x00" + device))
	return hex.EncodeToString(digest[:]), true
}

func clientXRModeAllowed(mode string, rules storage.ClientPolicyRules) bool {
	switch mode {
	case "", "theater":
		return true
	case "immersive":
		return rules.ImmersivePlaybackAllowed && rules.SpatialSensingAllowed
	case "passthrough":
		return rules.ImmersivePlaybackAllowed && rules.PassthroughAllowed && rules.SpatialSensingAllowed
	case "mixed_reality":
		return rules.ImmersivePlaybackAllowed && rules.PassthroughAllowed && rules.MixedRealityAllowed && rules.SpatialSensingAllowed
	default:
		return false
	}
}

func constrainXRViewModes(mode string, advertised []string) ([]string, bool) {
	switch mode {
	case "", "theater":
		if containsValue(advertised, "viewport_2d") {
			return []string{"viewport_2d"}, true
		}
		return []string{}, true
	case "immersive", "passthrough", "mixed_reality":
		if !containsValue(advertised, "immersive") {
			return nil, false
		}
		return []string{"immersive"}, true
	default:
		return nil, false
	}
}

func (handler *Handler) requirePlaybackSessionPolicy(response http.ResponseWriter, request *http.Request,
	principal Principal, session storage.PlaybackSession) bool {
	policy, err := handler.resolveClientPolicy(request, principal, session.LibraryID, "")
	width, height, bitrate := deliveredPlaybackEnvelope(session)
	if err == nil && containsValue(policy.Rules.AllowedRenditionClasses, "stream") &&
		clientXRModeAllowed(session.ClientXRMode, policy.Rules) &&
		bitrate <= policy.Rules.MaxPlaybackBitrate &&
		width <= policy.Rules.MaxPlaybackWidth &&
		height <= policy.Rules.MaxPlaybackHeight {
		return true
	}
	if err != nil && clientClosedRequest(request) {
		writeClientClosedRequest(response, request)
		return false
	}
	_ = handler.revokeOwnedPlaybackSession(context.WithoutCancel(request.Context()), principal, session.ID)
	handler.playbackCancellation.Cancel(session.ID)
	if err != nil {
		logPlaybackDeliveryFailure(request, "resolve policy", http.StatusServiceUnavailable, err)
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "The effective client policy is unavailable.")
		return false
	}
	writeAPIError(response, request, http.StatusForbidden, "playback_revoked_by_policy",
		"The playback session is no longer allowed by the effective server policy.")
	return false
}

// deliveredPlaybackEnvelope is the frame and total bitrate a session actually
// delivers: the source rendition when the video is copied, and the planned
// output when it is converted, so a conversion planned to fit the policy is
// not revoked for its source's size. A conversion's total is its video target
// plus the audio allowance; an unknown planned bitrate is the planned output's
// (no target, so nothing to compare), never the source's.
func deliveredPlaybackEnvelope(session storage.PlaybackSession) (int64, int64, int64) {
	var plan transcode.Plan
	if json.Unmarshal([]byte(session.StreamPlanJSON), &plan) == nil && plan.Video.Action == transcode.ActionTranscode &&
		plan.ExpectedWidth > 0 && plan.ExpectedHeight > 0 {
		total := int64(0)
		if plan.ExpectedBitrate > 0 {
			total = plan.ExpectedBitrate + max(plan.ExpectedAudioBitrate, 0)
		}
		return plan.ExpectedWidth, plan.ExpectedHeight, total
	}
	return session.RenditionWidth, session.RenditionHeight, session.Bitrate
}

func (handler *Handler) serveRenditionOriginal(response http.ResponseWriter, request *http.Request) {
	principal, authorized := handler.requireAuthorization(response, request, CommandDownloadOriginal)
	if !authorized {
		return
	}
	location, err := handler.playbackSessions.ResolveRenditionOriginal(request.Context(),
		request.PathValue("sceneId"), request.PathValue("renditionId"))
	if errors.Is(err, storage.ErrPlaybackSessionNotFound) {
		writeAPIError(response, request, http.StatusNotFound, "media_not_found", "Original media was not found.")
		return
	}
	if err != nil {
		writeAPIError(response, request, http.StatusInternalServerError, "internal_error", "Original media could not be resolved.")
		return
	}
	policy, policyErr := handler.resolveClientPolicy(request, principal, location.LibraryID, "")
	if policyErr != nil {
		writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "The effective client policy is unavailable.")
		return
	}
	if !policy.Rules.DownloadsAllowed || !policy.Rules.OriginalMediaAllowed ||
		!containsValue(policy.Rules.AllowedRenditionClasses, "original") {
		writeAPIError(response, request, http.StatusForbidden, "download_denied_by_policy", "The effective server policy does not allow this download.")
		return
	}
	if request.Method == http.MethodGet {
		if policyErr := handler.clientPolicies.AuthorizeClientDownload(request.Context(), handler.deployment.Mode,
			PrincipalIdentityDigest(principal), location.LibraryID, downloadReservationID(request.PathValue("renditionId"), location.SHA256), location.SizeBytes, policy); policyErr != nil {
			if errors.Is(policyErr, storage.ErrClientPolicyDenied) {
				writeAPIError(response, request, http.StatusForbidden, "download_denied_by_policy", "The effective server policy does not allow this download.")
				return
			}
			writeAPIError(response, request, http.StatusServiceUnavailable, "client_policy_unavailable", "Download policy enforcement is unavailable.")
			return
		}
	}
	response.Header().Set("Cache-Control", "private, no-store")
	response.Header().Set("Content-Disposition", "attachment")
	if digest, err := hex.DecodeString(location.SHA256); err == nil && len(digest) == sha256.Size {
		response.Header().Set("ETag", `"`+location.SHA256+`"`)
	}
	handler.serveMedia(func() {
		handler.servePrivateRootFile(response, request, location.SourceRoot, location.RelativePath)
	})
}

func toPlaybackRenditionResponse(value playback.Rendition) playbackRenditionResponse {
	return playbackRenditionResponse{ID: value.ID, Label: value.Label, Container: value.Container,
		VideoCodec: value.VideoCodec, AudioCodec: value.AudioCodec, SubtitleCodec: value.SubtitleCodec,
		HDRFormat: value.HDRFormat, BitDepth: value.BitDepth, Width: value.Width, Height: value.Height,
		Bitrate: value.Bitrate, DurationMS: value.DurationMS}
}

func toPlaybackReplicaResponse(value playback.Replica) playbackReplicaResponse {
	return playbackReplicaResponse{LocationID: value.LocationID, SourceID: value.SourceID,
		SourceName: value.SourceName, SourceKind: value.SourceKind}
}

// serveMedia sends one media response and marks it in the streaming monitor
// for as long as it runs. The mark ends even when serve panics, so a failed
// response can never leave the server counted as streaming.
func (handler *Handler) serveMedia(serve func()) {
	defer handler.streaming.Begin()()
	serve()
}

// sceneOpenPlayReason reports whether a "started" activity is a person
// pressing play: reason play, or protocol, which DeoVR and
// Jellyfin stamp. The web client also reports started for the first progress
// after a resume seek (seek), a rate change or a pause, none of which is a
// play.
func sceneOpenPlayReason(reason string) bool {
	return reason == "play" || reason == "protocol"
}

// truncateRunes is value cut to at most limit bytes on a rune boundary.
func truncateRunes(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	for limit > 0 && !utf8.RuneStart(value[limit]) {
		limit--
	}
	return value[:limit]
}

// Only advertise after a successful authorized plan, and only to opted-in native transports.
// Clients retain the original HTTPS authority, including its port and certificate checks.
func (handler *Handler) advertiseMediaLAN(w http.ResponseWriter, r *http.Request) {
	if handler.mediaLANIPv4 != "" && r.Header.Get("Velvet-LAN-Version") == "1" {
		w.Header().Set("Velvet-Playback-LAN", "v1 "+handler.mediaLANIPv4+" "+handler.mediaInstance)
		w.Header().Set("Cache-Control", "private, no-store")
	}
}
