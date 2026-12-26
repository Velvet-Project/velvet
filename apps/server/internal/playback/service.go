package playback

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"slices"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/generatedassets"
	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

var (
	ErrInvalidRequest      = errors.New("playback request is invalid")
	ErrNoPlayableRendition = errors.New("no playable rendition is available")
	// ErrBitrateBudget: every rendition was rejected only because no track
	// mix fits the bitrate limit (a known audio track too large to copy, and
	// no AAC to convert it to).
	ErrBitrateBudget       = errors.New("no rendition fits the bitrate limit")
	ErrDeliveryUnavailable = errors.New("playback delivery is unavailable")
)

type Catalog interface {
	GetCanonicalSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error)
}

// Playback-only reads avoid resolving display metadata for each new session.
// Catalog adapters without this projection can provide their full graph.
type playbackGraphReader interface {
	GetPlaybackSceneGraph(context.Context, string) (storage.CanonicalSceneGraph, error)
}

type CapabilitySource interface {
	GeneratedAssetCapabilities(context.Context) ([]generatedassets.Capability, error)
}

type SessionStore interface {
	CreatePlaybackSession(context.Context, storage.CreatePlaybackSessionParams) (storage.PlaybackSession, error)
	FailPlaybackSession(context.Context, string) error
}

type DeliveryStarter interface {
	Start(context.Context, string) error
}

// ReasonCompletePackageCached marks a plan for a later start that is served
// from a complete cached package from the beginning: it starts at 0 and has
// every position, so a client may reuse it for any start.
const ReasonCompletePackageCached = "complete_package_cached"

// completePackageCache is the optional delivery side of an offset start:
// whether a session created with these parameters would be served from a
// complete cached package.
type completePackageCache interface {
	ReserveCompletePackage(storage.CreatePlaybackSessionParams, string) (*PackageLease, bool)
}

type Service struct {
	catalog      Catalog
	capabilities CapabilitySource
	sessions     SessionStore
	delivery     DeliveryStarter
	startup      *StartupTracker
	directPlay   DirectPlayMemory
	plans        PlanRecorder
	networkCaps  NetworkCapMemory

	dolbyVision *dolbyVisionReads
	// stall is the process's hardware stall breaker: while it is open a new
	// transcode session chooses software.
	stall *hardwarestall.Breaker
	// cpuDecodeReady reports a device's proven CPU-decode GPU-encode graph;
	// nil means none.
	cpuDecodeReady func(executor, selector string) bool
	// hevcClass reports the HEVC size class each device proved for each playback graph.
	hevcClass func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass
	// hevcHDRClass reports the Main10 HDR size class each local device proved for each playback graph.
	hevcHDRClass func(executor, selector string, operation hwgraph.Operation) hwgraph.HEVCClass
	// main10 holds devices whose Main10 HDR encode failed (Main10Failed).
	main10 main10Failures
	// transcodeProven reports which GPUs passed their playback transcode probe.
	transcodeProven func(executor, selector string) bool
	// remoteSupports reports whether a device's runner has every feature; local devices always do.
	remoteSupports func(selector string, features []string) bool
	// softwareVRMaxWidth sets the software VR width for Auto.
	softwareVRMaxWidth int64
	// vod plans transcodes and copies for on-demand delivery (vod.go).
	vod bool
}

// SetVOD plans video transcodes for on-demand delivery: their copied audio
// is converted, as for a later start, so any segment can start a run.
// Copied video is on demand only when its audio converts anyway (vod.go).
func (service *Service) SetVOD(enabled bool) {
	service.vod = enabled
}

// SetHardwareStallBreaker shares the process's stall breaker with the
// planner. Without one, hardware is chosen from the capability list alone.
func (service *Service) SetHardwareStallBreaker(breaker *hardwarestall.Breaker) {
	service.stall = breaker
}

// SetRemoteSupports tells the planner which remote workers have a run's
// features; without it every device is taken to have them.
func (service *Service) SetRemoteSupports(supports func(selector string, features []string) bool) {
	service.remoteSupports = supports
}

// SetCPUDecodeReady lets a quarantined file keep a GPU encoder whose CPU-decode
// graph is proven.
func (service *Service) SetCPUDecodeReady(ready func(executor, selector string) bool) {
	service.cpuDecodeReady = ready
}

type ClientCapabilities struct {
	Containers, VideoCodecs, AudioCodecs, SubtitleFormats, HDRFormats []string
	Projections, StereoLayouts, VRViewModes                           []string
	PreferredSourceIDs                                                []string
	DevicePresentationClass                                           string
	// Zero client limits are unknown: the planner tries direct play.
	MaxWidth, MaxHeight, MaxBitrate int64
	MaxFrameRate                    float64
	// MaxH264Level is the highest H.264 level_idc the client decodes; zero
	// is unknown.
	MaxH264Level int64
	// MaxHEVCLevel is the highest HEVC level the client decodes, times 10; below 10 leaves copies unrestricted and defaults HEVC conversions to 5.1.
	MaxHEVCLevel int64
	// Policy limits come from the effective server policy, kept apart from
	// the client's own so a plan can say which side limited it.
	PolicyMaxWidth, PolicyMaxHeight, PolicyMaxBitrate int64
	// The Auto flags apply Auto alongside an explicit transcode limit.
	PolicyMaxTranscodeHeight, PolicyMaxVRTranscodeWidth   int64
	PolicyTranscodeHeightAuto, PolicyVRTranscodeWidthAuto bool
	transcodeWidth, transcodeHeight                       int64
	AllowRemux, AllowTranscode                            bool
	// HEVCHDR is the client's hevcHdr: it decodes HEVC Main10 and presents HDR10/HLG from it.
	HEVCHDR bool
	// hevcClass and hevcHDRClass are the selected GPU's HEVC and Main10 proof for a rendition.
	hevcClass, hevcHDRClass hwgraph.HEVCClass
	// hdrBlocked is the device's "colors look wrong" formats (renditionBlock).
	hdrBlocked []string
}

const (
	DevicePresentationTheaterOnly    = "theater_only"
	DevicePresentationStereoViewport = "stereo_viewport"
	DevicePresentationSpatialVR      = "spatial_vr"
)

type Intent string

const (
	IntentDirect    Intent = "direct"
	IntentRemux     Intent = "remux"
	IntentTranscode Intent = "transcode"
)

type ViewMode string

const (
	ViewModeNative     ViewMode = "native"
	ViewModeImmersive  ViewMode = "immersive"
	ViewModeViewport2D ViewMode = "viewport_2d"
	ViewModeDerived2D  ViewMode = "derived_2d"
)

type FlatEyeMode string

const (
	FlatEyeAuto      FlatEyeMode = "auto"
	FlatEyeLeft      FlatEyeMode = "left"
	FlatEyeRight     FlatEyeMode = "right"
	FlatEyeFullFrame FlatEyeMode = "full_frame"
)

// MaxAudioStreamIndex is the highest audio stream a request may pick.
const MaxAudioStreamIndex = 63

type Request struct {
	EditionID, PresentationID, RenditionID string
	OwnerSubjectDigest                     string
	ClientXRMode                           string
	FlatEyeMode                            FlatEyeMode
	Capabilities                           ClientCapabilities
	PreviewOnly                            bool
	// DeviceKey names the account device (a digest, never a raw identifier)
	// whose direct-play failures are read and remembered. Empty remembers
	// nothing.
	DeviceKey string
	// Only bitrate memory uses this advisory route. Codec and HDR failures stay device-scoped.
	NetworkRoute     string
	DirectPlayFailed *DirectPlayFailure
	// Network is a buffering report or a step-up request about the current session.
	Network *NetworkShift
	// StartPositionMS asks a session to start there.
	StartPositionMS int64
	// AudioStreamIndex picks the source audio stream (FFmpeg's 0:a:n); 0 is
	// the first. A rendition without that stream plays its first.
	AudioStreamIndex int64
	// DownloadLifetime, when set, makes the session a device download's
	// package: it lives this long and is left out of streaming metrics.
	DownloadLifetime time.Duration
	hevc             hevcOutput
	limits           transcodeLimits
	networkLimits    transcodeLimits
}

type Presentation struct {
	ID, Kind, Projection, StereoLayout, EyeOrder, LensProfile string
	ViewMode                                                  ViewMode
	FlatEyeMode                                               FlatEyeMode
	HorizontalFOV, VerticalFOV                                float64
	Rendering                                                 storage.PresentationRenderingMetadata
}

type Rendition struct {
	ID, Label, Container, VideoCodec, AudioCodec, SubtitleCodec, HDRFormat string
	Width, Height, Bitrate, DurationMS, BitDepth                           int64
}

type Replica struct {
	LocationID, SourceID, SourceName, SourceKind string
}

type Fallback struct {
	Rendition Rendition
	Replica   Replica
	Intent    Intent
	Executor  ExecutorPlan
	Streams   transcode.Plan
}

type ExecutorPlan struct {
	Preferred, HardwareCapabilityKey, Fallback string
	runtimeSelector                            string
}

type Plan struct {
	SceneID, EditionID           string
	Presentation                 Presentation
	Rendition                    Rendition
	Replica                      Replica
	Intent                       Intent
	Executor                     ExecutorPlan
	Streams                      transcode.Plan
	ReasonCodes                  []string
	Fallbacks                    []Fallback
	SessionID, MasterManifestURL string
	// StartPositionMS is where the stream starts in scene time; before it,
	// the playlist has only gap segments.
	StartPositionMS int64
	// StartPositionSupported says a session planned like this one starts at
	// a requested later position.
	StartPositionSupported bool
	// NetworkCap is the network bitrate cap used for this plan, or nil if uncapped.
	NetworkCap *NetworkCap
	// AudioStreams are the rendition's inspected audio streams (nil when
	// unknown); Streams.AudioStreamIndex is the one delivered.
	AudioStreams []storage.AudioStream
}

func New(catalog Catalog, capabilities CapabilitySource) *Service {
	service := &Service{catalog: catalog, capabilities: capabilities}
	if sessions, ok := catalog.(SessionStore); ok {
		service.sessions = sessions
	}
	if memory, ok := catalog.(DirectPlayMemory); ok {
		service.directPlay = memory
	}
	if recorder, ok := catalog.(PlanRecorder); ok {
		service.plans = recorder
	}
	if memory, ok := catalog.(NetworkCapMemory); ok {
		service.networkCaps = memory
	}
	return service
}

func (service *Service) SetDelivery(delivery DeliveryStarter) {
	service.delivery = delivery
}

// SetStartupTracker records play-to-first-frame stage marks for new sessions.
func (service *Service) SetStartupTracker(tracker *StartupTracker) {
	service.startup = tracker
}

func (service *Service) Resolve(ctx context.Context, sceneID string, request Request) (Plan, error) {
	if err := validateRequest(sceneID, request); err != nil {
		return Plan{}, err
	}
	// The executor whose limits shape the plan can run it: a picked audio stream passes over workers that cannot map it.
	need := requestFeatures(request)
	conversion := sync.OnceValue(func() executorSelection { return service.conversionExecutor(ctx, need...) })
	request.hevc = service.hevcOutputFor(ctx, request.Capabilities, conversion)
	request.limits = service.transcodeLimitsFor(request.Capabilities, conversion)
	var graph storage.CanonicalSceneGraph
	var err error
	if reader, ok := service.catalog.(playbackGraphReader); ok {
		graph, err = reader.GetPlaybackSceneGraph(ctx, sceneID)
	} else {
		graph, err = service.catalog.GetCanonicalSceneGraph(ctx, sceneID)
	}
	if err != nil {
		return Plan{}, fmt.Errorf("load canonical scene for playback: %w", err)
	}
	blocks, pending, err := service.directPlayBlocks(ctx, graph, request)
	if err != nil {
		return Plan{}, err
	}
	fallback := pending != nil
	uncappedRequest := request
	network := service.networkPlanFor(ctx, graph, request, blocks)
	request = network.apply(request)
	candidates, budget := collectCandidates(graph, request, blocks)
	if service.readDolbyVisionProfiles(ctx, sceneID, &graph, request, blocks, candidates) {
		candidates, budget = collectCandidates(graph, request, blocks)
		if network.bitrate > 0 {
			network.compareUncapped(graph, uncappedRequest, blocks)
		}
	}
	if len(candidates) == 0 && budget.onlyReason() != "" {
		return Plan{}, &BitrateBudgetError{Reason: budget.onlyReason()}
	}
	if len(candidates) == 0 {
		return Plan{}, ErrNoPlayableRendition
	}
	sortCandidates(candidates)
	selected := candidates[0]
	if network.bitrate >= NetworkFloorVR && network.preferredVRRenditionID != "" {
		for _, option := range candidates {
			if option.rendition.ID == network.preferredVRRenditionID && immersiveOutput(option.presentation, option.viewMode) {
				selected = option
				break
			}
		}
	}
	if selected.rendition.ID == candidates[0].rendition.ID &&
		selected.streams.Video.Action == transcode.ActionTranscode && request.limits != (transcodeLimits{}) &&
		!containsReason(selected.reasons, transcode.ReasonTranscodeResolutionLimited) && len(selected.reasons) < 20 &&
		limitPickedAnotherVersion(graph, request, blocks, selected) {
		selected.reasons = append(selected.reasons, transcode.ReasonTranscodeResolutionLimited)
	}
	executor := ExecutorPlan{Preferred: "none", Fallback: "software"}
	var proof hevcOutput
	if selected.intent == IntentTranscode && selected.streams.Video.Action == transcode.ActionTranscode {
		selection := conversion()
		// Bind HEVC to the exact encoder whose proof shaped the selected rendition.
		if transcode.HEVCOutput(selected.streams) && request.hevc.executor.Preferred != "" {
			selection.executor = request.hevc.executor
		}
		if selection.err == nil && selection.executor.Preferred != "software" &&
			service.devicePaused(selection.executor.Preferred, selection.executor.runtimeSelector) {
			// A device paused since the limits were read is chosen again before the plan names it.
			selection = service.conversionExecutor(ctx, need...)
		}
		executor = selection.executor
		quarantined := service.stall.FileExcluded(selected.rendition.BlobID)

		var cpuReady bool
		if executor.Preferred != "software" && (quarantined || transcode.HEVCOutput(selected.streams)) {
			cpuReady = deviceCPUDecodeReady(service.cpuDecodeReady, executor.Preferred, executor.runtimeSelector)
		}
		if quarantined && !cpuReady {
			executor = ExecutorPlan{Preferred: "software", Fallback: "software"}
		}
		if executor.Preferred != "software" && transcode.HEVCOutput(selected.streams) {
			proof = service.hevcOutputOn(executor, cpuReady)
			if err := holdHEVCProof(graph, request, blocks, &selected, proof, quarantined); err != nil {
				return Plan{}, err
			}
		}

		switch {
		case quarantined && !cpuReady:
			if !service.fitSoftwareTranscode(graph, request, blocks, &selected) {
				return Plan{}, ErrNoPlayableRendition
			}
			selected.reasons = append(selected.reasons, ReasonFileGPUQuarantined)
			if fitQuarantinedSoftwareRung(&selected) {
				selected.reasons = append(selected.reasons, ReasonQuarantinedSoftwareRung)
			}
		case selection.err != nil:
			selected.reasons = append(selected.reasons, "accelerator_capabilities_unavailable")
		default:
			if quarantined {
				selected.reasons = append(selected.reasons, ReasonFileGPUQuarantined, ReasonQuarantinedCPUDecoding)
			}
			if selection.paused {
				selected.reasons = append(selected.reasons, "hardware_stall_breaker_open")
			}
			executor = fitHardwareLevel(executor, &selected, request.Capabilities.MaxH264Level)
			executor = service.avoidOvershootingExecutor(ctx, executor, &selected)
			if executor.Preferred == "software" && !service.fitSoftwareTranscode(graph, request, blocks, &selected) {
				return Plan{}, ErrNoPlayableRendition
			}
			if overshootMemorable(selected) {
				selected.streams.EncodeEnvelope = encodeEnvelope(selected.streams, selected.rendition)
			}
			if executor.HardwareCapabilityKey != "" {
				executor.HardwareCapabilityKey = liveCapabilityKey(executor.HardwareCapabilityKey, selected)
			}
			if executor.Preferred == "software" {
				selected.reasons = append(selected.reasons, "eligible_hardware_unavailable")
			} else {
				selected.reasons = append(selected.reasons, "eligible_hardware_selected")
				if transcode.HEVCOutput(selected.streams) {
					selected.reasons = append(selected.reasons, ReasonHEVCOutput)
				}
				selected.streams.GPUDecodeUnsupported = gpuDecodeUnsupported(executor.Preferred, selected.rendition)
			}
		}
	}
	if network.bitrate > 0 && len(selected.reasons) < 20 &&
		(network.uncapped == 0 || network.bitrate < network.uncapped || network.uncappedRenditionID != selected.rendition.ID) {
		selected.reasons = append(selected.reasons, ReasonNetworkDownshift)
	}
	fallbacks := playbackFallbacks(graph, request, blocks, candidates, selected, proof)
	// A transcode that starts later has one effective stream plan (its audio is
	// AAC); the plan, the stored session and the package all use it. Without
	// it the session starts at 0.
	step := int64(segmentMS)
	immersive := immersiveOutput(selected.presentation, selected.viewMode)
	if delivery, ok := service.delivery.(*DeliveryService); ok && service.vod && request.DownloadLifetime == 0 &&
		request.StartPositionMS > 0 && shortGridOutput(selected.streams, immersive) &&
		!vodUnseekable["."+strings.ToLower(selected.rendition.Container)] {
		step = delivery.transcodeStep(selected.streams, executor.Preferred, immersive)
	}
	startMS := playbackStartPosition(request.StartPositionMS, selected.streams, selected.rendition.DurationMS, step)
	fromStartStreams, streams := selected.streams, selected.streams
	// An on-demand stream may restart at any segment, so it needs the audio
	// of a later start from 0 too; without it the stream keeps EVENT. Copied
	// video keeps audio the client plays: direct stream before on demand.
	vodAudio := service.vod && request.DownloadLifetime == 0 && selected.streams.Audio.Action == transcode.ActionCopy &&
		selected.streams.Video.Action == transcode.ActionTranscode
	startSupported := false
	if startMS > 0 || vodAudio {
		effective, ok, reason := service.offsetStreamPlan(ctx, selected.streams, selected.rendition.BlobID,
			request.Capabilities)
		startSupported = ok
		if ok {
			streams = effective
			if vodAudio {
				fromStartStreams = effective
			}
		} else {
			startMS = 0
		}
		if reason != "" && len(selected.reasons) < 20 {
			selected.reasons = append(selected.reasons, reason)
		}
	} else if selected.streams.Video.Action == transcode.ActionTranscode && request.DownloadLifetime == 0 {
		_, startSupported, _ = service.offsetStreamPlan(ctx, selected.streams, selected.rendition.BlobID,
			request.Capabilities)
	}
	copyResume := copiesVideo(selected.streams) && request.DownloadLifetime == 0
	if copyResume {
		startSupported = copyStartSeekable(selected.rendition.Container)
		copyResume = request.StartPositionMS > 0
	}
	plan := Plan{
		SceneID: graph.Scene.ID, EditionID: selected.edition.ID,
		Presentation: Presentation{ID: selected.presentation.ID, Kind: selected.presentation.Kind,
			Projection: selected.presentation.Projection, StereoLayout: selected.presentation.StereoLayout,
			EyeOrder: selected.presentation.EyeOrder, LensProfile: selected.presentation.LensProfile,
			HorizontalFOV: selected.presentation.HorizontalFOV, VerticalFOV: selected.presentation.VerticalFOV,
			Rendering: storage.NormalizePresentationRendering(selected.presentation),
			ViewMode:  selected.viewMode, FlatEyeMode: selected.flatEyeMode},
		Rendition: toRendition(selected.rendition), Replica: toReplica(selected.location),
		Intent: selected.intent, Executor: executor, Streams: streams, ReasonCodes: selected.reasons, Fallbacks: fallbacks,
		StartPositionMS: startMS, StartPositionSupported: startSupported,
		AudioStreams: selected.rendition.AudioStreams,
	}
	if network.bitrate > 0 {
		plan.NetworkCap = &NetworkCap{Bitrate: network.bitrate, CanStepUp: network.uncapped > network.bitrate}
	}
	// A complete package already covers the requested time. Only open the
	// original for a keyframe probe on a miss, or for a plan without a session.
	resolveCopyStart := func() {
		position, reason := service.copyStartPosition(ctx, graph.Scene.LibraryID, selected, request.StartPositionMS)
		plan.StartPositionMS = position
		if reason == ReasonOffsetCopyUnseekable {
			plan.StartPositionSupported = false
		}
		if reason != "" && len(plan.ReasonCodes) < 20 {
			plan.ReasonCodes = append(slices.Clip(plan.ReasonCodes), reason)
		}
	}
	if copyResume && (request.PreviewOnly || service.sessions == nil) {
		resolveCopyStart()
	}
	if request.PreviewOnly {
		return plan, nil
	}
	if service.sessions != nil {
		if service.delivery == nil {
			return Plan{}, ErrDeliveryUnavailable
		}
		streamPlanJSON, err := json.Marshal(streams)
		if err != nil {
			return Plan{}, fmt.Errorf("encode playback stream plan: %w", err)
		}
		params := storage.CreatePlaybackSessionParams{
			LibraryID: graph.Scene.LibraryID, SceneID: graph.Scene.ID, EditionID: selected.edition.ID,
			PresentationID: selected.presentation.ID, RenditionID: selected.rendition.ID,
			BlobID: selected.rendition.BlobID, Intent: string(selected.intent), Bitrate: selected.rendition.Bitrate,
			RenditionWidth: selected.rendition.Width, RenditionHeight: selected.rendition.Height,
			SelectedLocationID: selected.location.ID,
			ViewMode:           string(selected.viewMode), Projection: selected.presentation.Projection,
			StereoLayout: selected.presentation.StereoLayout, HorizontalFOV: selected.presentation.HorizontalFOV,
			VerticalFOV: selected.presentation.VerticalFOV,
			Executor:    executor.Preferred, CapabilityKey: executor.HardwareCapabilityKey,
			ExecutorDevice:     executor.runtimeSelector,
			StreamPlanJSON:     string(streamPlanJSON),
			OwnerSubjectDigest: request.OwnerSubjectDigest,
			ClientXRMode:       request.ClientXRMode,
			StartPositionMS:    plan.StartPositionMS,
			Lifetime:           6 * time.Hour,
		}
		download := request.DownloadLifetime > 0
		if download {
			params.Purpose, params.Lifetime = storage.PlaybackPurposeDownload, request.DownloadLifetime
		}
		var lease *PackageLease
		if params.StartPositionMS > 0 || copyResume {
			// A complete package from the beginning covers any start: it is
			// served instead of a new encode, and the plan and the session say
			// the stream starts at 0, so the client seeks on that timeline.
			// A session from 0 has the stream plan without the offset's changes.
			fromStartJSON, err := json.Marshal(fromStartStreams)
			if err != nil {
				return Plan{}, fmt.Errorf("encode playback stream plan: %w", err)
			}
			fromStart := params
			fromStart.StartPositionMS, fromStart.StreamPlanJSON = 0, string(fromStartJSON)
			if cache, ok := service.delivery.(completePackageCache); ok {
				lease, _ = cache.ReserveCompletePackage(fromStart, selected.blobSHA256)
			}
			if lease != nil {
				params, plan.StartPositionMS, plan.Streams = fromStart, 0, fromStartStreams
				if !vodAudio {
					plan.ReasonCodes = slices.DeleteFunc(slices.Clone(plan.ReasonCodes),
						func(reason string) bool { return reason == ReasonOffsetAudioConversion })
				}
				// It has every position from 0: clients reuse it for any start.
				if len(plan.ReasonCodes) < 20 {
					plan.ReasonCodes = append(slices.Clip(plan.ReasonCodes), ReasonCompletePackageCached)
				}
			}
		}
		if copyResume && lease == nil {
			resolveCopyStart()
			params.StartPositionMS = plan.StartPositionMS
		}
		session, err := service.sessions.CreatePlaybackSession(ctx, params)
		if err != nil {
			if lease != nil {
				lease.Release()
			}
			return Plan{}, fmt.Errorf("create opaque playback session: %w", err)
		}
		if lease != nil {
			// The lease keeps the package until this session's delivery takes it.
			lease.ResumeAt(request.StartPositionMS)
			lease.Bind(session.ID)
		}
		if !download {
			service.startup.sessionCreated(session.ID, deliveryClass(plan.Intent, plan.Streams))
		}
		plan.SessionID = session.ID
		plan.MasterManifestURL = "/api/v1/playback-sessions/" + session.ID + "/master.m3u8"
		if err := service.delivery.Start(ctx, session.ID); err != nil {
			if lease != nil {
				// No delivery will take the package for this session.
				lease.Release()
			}
			failureCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			_ = service.sessions.FailPlaybackSession(failureCtx, session.ID)
			return Plan{}, fmt.Errorf("start opaque playback delivery: %w", err)
		}
		if !download {
			service.recordPlan(ctx, plan, fallback)
		}
	}
	service.rememberFailure(ctx, request, pending)
	service.rememberNetworkCap(ctx, request, network)
	return plan, nil
}

func toRendition(value storage.Rendition) Rendition {
	return Rendition{ID: value.ID, Label: value.Label, Container: value.Container, VideoCodec: value.VideoCodec,
		AudioCodec: value.AudioCodec, SubtitleCodec: value.SubtitleCodec, HDRFormat: value.HDRFormat,
		BitDepth: value.BitDepth, Width: value.Width, Height: value.Height, Bitrate: value.Bitrate,
		DurationMS: value.DurationMS}
}

func toReplica(value storage.AvailableLocation) Replica {
	return Replica{LocationID: value.ID, SourceID: value.SourceID, SourceName: value.SourceName,
		SourceKind: string(value.SourceKind)}
}

type candidate struct {
	edition      storage.Edition
	presentation storage.Presentation
	rendition    storage.Rendition
	location     storage.AvailableLocation
	intent       Intent
	streams      transcode.Plan
	viewMode     ViewMode
	flatEyeMode  FlatEyeMode
	reasons      []string
	score        int64
	sizeOrder    int64
	blobSHA256   string
}

func sortCandidates(candidates []candidate) {
	sort.SliceStable(candidates, func(left, right int) bool {
		if candidates[left].score != candidates[right].score {
			return candidates[left].score > candidates[right].score
		}
		if candidates[left].sizeOrder != candidates[right].sizeOrder {
			return candidates[left].sizeOrder > candidates[right].sizeOrder
		}
		return candidates[left].rendition.ID < candidates[right].rendition.ID
	})
}

func collectCandidates(graph storage.CanonicalSceneGraph, request Request,
	blocks map[storage.DirectPlayFailureKey]blockedCopy) ([]candidate, budgetTally) {
	var budget budgetTally
	var result []candidate
	limits := request.limits.within(request.networkLimits.flatHeight, request.networkLimits.vrWidth)
	for _, editionGraph := range graph.Editions {
		if request.EditionID != "" && editionGraph.Edition.ID != request.EditionID {
			continue
		}
		for _, presentationGraph := range editionGraph.Presentations {
			presentation := presentationGraph.Presentation
			if request.PresentationID != "" && presentation.ID != request.PresentationID {
				continue
			}
			viewMode, flatEyeMode, viewTranscode, viewReason, ok := resolveViewMode(presentation, request.ClientXRMode, request.FlatEyeMode, request.Capabilities)
			if !ok {
				budget.otherRejection()
				continue
			}
			immersive := immersiveOutput(presentation, viewMode)
			width, height := limits.box(immersive)
			networkWidth, networkHeight := request.networkLimits.box(immersive)
			for _, renditionGraph := range presentationGraph.Renditions {
				if request.RenditionID != "" && renditionGraph.Rendition.ID != request.RenditionID {
					continue
				}
				rendition := renditionGraph.Rendition
				// Classes and size limits come first, so "colors look wrong" keys follow the real plan.
				renditionCapabilities := request.hevc.withClasses(request.Capabilities, rendition)
				renditionCapabilities.transcodeWidth, renditionCapabilities.transcodeHeight = width, height
				block, blocked, renditionCapabilities := renditionBlock(blocks, rendition, renditionCapabilities)
				intent, streams, ok := resolveIntent(rendition, request.AudioStreamIndex, renditionCapabilities, viewTranscode,
					derivedConversionReason(presentation), block.conversionReason, networkWidth, networkHeight)
				if !ok {
					budget.reject(streams)
					continue
				}
				if viewMode == ViewModeDerived2D {
					streams.EyeRegion = derivedEyeRegion(presentation, request.FlatEyeMode)
					if !transcode.ApplyDerived2DEnvelope(&streams, transcode.Presentation{
						Kind: presentation.Kind, Projection: presentation.Projection, StereoLayout: presentation.StereoLayout,
						HorizontalFOV: presentation.HorizontalFOV, VerticalFOV: presentation.VerticalFOV,
						EyeRegion: streams.EyeRegion,
					}) {
						budget.otherRejection()
						continue
					}
				}
				reasons := slices.Clone(streams.ReasonCodes)
				var sizeOrder int64
				if streams.Video.Action == transcode.ActionTranscode {
					_, sizeOrder = transcodeSizeOrder(rendition, renditionCapabilities, immersive)
					reasons = append(reasons, "software_fallback_available")
				}
				if blocked && (streams.Video.Action == transcode.ActionTranscode || streams.StripDolbyVision) {
					reasons = append(reasons, block.extraReasons...)
					reasons = append(reasons, block.planReason)
				}
				for _, location := range renditionGraph.Availability.AvailableLocations {
					if !location.Available || !location.SourceEnabled ||
						location.SourceKind != storage.LibrarySourceKindFilesystem {
						continue
					}
					preferred := contains(request.Capabilities.PreferredSourceIDs, location.SourceID)
					locationReasons := append([]string{viewReason}, reasons...)
					if preferred {
						locationReasons = append(locationReasons, "preferred_source_selected")
					} else if location.SourceKind == storage.LibrarySourceKindFilesystem {
						locationReasons = append(locationReasons, "local_replica_selected")
					} else {
						locationReasons = append(locationReasons, "available_replica_selected")
					}
					result = append(result, candidate{edition: editionGraph.Edition, presentation: presentation,
						rendition: renditionGraph.Rendition, location: location, intent: intent, viewMode: viewMode, flatEyeMode: flatEyeMode,
						blobSHA256: renditionGraph.Availability.SHA256, sizeOrder: sizeOrder,
						streams: streams, reasons: locationReasons,
						score: candidateScore(intent, streams, viewMode, preferred, location, rendition, renditionCapabilities, immersive)})
				}
			}
		}
	}
	return result, budget
}

func liveCapabilityKey(base string, selected candidate) string {
	payload, _ := json.Marshal(struct {
		BlobSHA256   string               `json:"blobSha256"`
		Rendition    storage.Rendition    `json:"rendition"`
		Presentation storage.Presentation `json:"presentation"`
		ViewMode     ViewMode             `json:"viewMode"`
		Streams      transcode.Plan       `json:"streams"`
	}{selected.blobSHA256, selected.rendition, selected.presentation, selected.viewMode, selected.streams})
	digest := sha256.Sum256(payload)
	return base + ":live-hls:" + hex.EncodeToString(digest[:])
}

func validateRequest(sceneID string, request Request) error {
	capabilities := request.Capabilities
	if strings.TrimSpace(sceneID) == "" || request.StartPositionMS < 0 || request.StartPositionMS > maxStartPositionMS ||
		request.AudioStreamIndex < 0 || request.AudioStreamIndex > MaxAudioStreamIndex ||
		capabilities.MaxWidth < 0 || capabilities.MaxHeight < 0 ||
		capabilities.MaxWidth > 32768 || capabilities.MaxHeight > 32768 || capabilities.MaxBitrate < 0 ||
		capabilities.MaxBitrate > 1_000_000_000_000 || capabilities.MaxFrameRate < 0 ||
		capabilities.MaxFrameRate > 1000 || math.IsNaN(capabilities.MaxFrameRate) ||
		capabilities.MaxH264Level < 0 || capabilities.MaxH264Level > 62 ||
		capabilities.MaxHEVCLevel < 0 || capabilities.MaxHEVCLevel > 62 || capabilities.PolicyMaxWidth < 0 || capabilities.PolicyMaxHeight < 0 || capabilities.PolicyMaxBitrate < 0 ||
		capabilities.PolicyMaxTranscodeHeight < storage.TranscodeLimitAuto || capabilities.PolicyMaxVRTranscodeWidth < storage.TranscodeLimitAuto ||
		!validDistinctValues(capabilities.Containers, 64, 160, nil) ||
		!validDistinctValues(capabilities.VideoCodecs, 64, 80, nil) ||
		!validDistinctValues(capabilities.AudioCodecs, 64, 80, nil) ||
		!validDistinctValues(capabilities.SubtitleFormats, 64, 80, nil) ||
		!validDistinctValues(capabilities.HDRFormats, 32, 80, nil) ||
		!validDistinctValues(capabilities.Projections, 64, 80, nil) ||
		!validDistinctValues(capabilities.StereoLayouts, 64, 64, nil) ||
		!validDistinctValues(capabilities.VRViewModes, 2, 16, map[string]struct{}{"immersive": {}, "viewport_2d": {}}) ||
		!validDistinctValues(capabilities.PreferredSourceIDs, 100, 100, nil) {
		return ErrInvalidRequest
	}
	if !contains([]string{"", DevicePresentationTheaterOnly, DevicePresentationStereoViewport, DevicePresentationSpatialVR}, capabilities.DevicePresentationClass) ||
		!contains([]string{"", string(FlatEyeAuto), string(FlatEyeLeft), string(FlatEyeRight), string(FlatEyeFullFrame)}, string(request.FlatEyeMode)) {
		return ErrInvalidRequest
	}
	if request.DirectPlayFailed != nil && (!validDirectPlayFailureReason(request.DirectPlayFailed.Reason) ||
		(request.DirectPlayFailed.RenditionID == "" && request.RenditionID == "")) {
		return ErrInvalidRequest
	}
	if shift := request.Network; shift != nil && ((shift.Action != NetworkDown && shift.Action != NetworkUp) ||
		shift.SessionBitrate < 0 || shift.SessionBitrate > 1_000_000_000_000 ||
		shift.MeasuredBitrate < 0 || shift.MeasuredBitrate > 1_000_000_000_000) {
		return ErrInvalidRequest
	}
	return nil
}

func validDistinctValues(values []string, maximumItems, maximumLength int, allowed map[string]struct{}) bool {
	if len(values) > maximumItems {
		return false
	}
	seen := make(map[string]struct{}, len(values))
	for _, value := range values {
		normalized := strings.ToLower(strings.TrimSpace(value))
		if normalized == "" || len(normalized) > maximumLength {
			return false
		}
		if allowed != nil {
			if _, ok := allowed[normalized]; !ok {
				return false
			}
		}
		if _, duplicate := seen[normalized]; duplicate {
			return false
		}
		seen[normalized] = struct{}{}
	}
	return true
}

func resolveViewMode(presentation storage.Presentation, clientXRMode string, requestedEye FlatEyeMode, capabilities ClientCapabilities) (ViewMode, FlatEyeMode, bool, string, bool) {
	devicePresentationClass := capabilities.DevicePresentationClass
	if devicePresentationClass == "" {
		devicePresentationClass = DevicePresentationTheaterOnly
	}
	if requestedEye == "" {
		requestedEye = FlatEyeAuto
	}
	isVR := transcode.ImmersivePresentation(presentation.Kind, presentation.Projection, presentation.StereoLayout)
	projectionSupported := contains(capabilities.Projections, presentation.Projection)
	stereoSupported := contains(capabilities.StereoLayouts, presentation.StereoLayout)
	if !isVR {
		if projectionSupported && stereoSupported {
			return ViewModeNative, FlatEyeFullFrame, false, "native_presentation_supported", true
		}
		if capabilities.AllowTranscode {
			return ViewModeDerived2D, FlatEyeFullFrame, true, "presentation_requires_conversion", true
		}
		return "", "", false, "", false
	}
	if clientXRMode != "theater" && devicePresentationClass == DevicePresentationSpatialVR &&
		contains(capabilities.VRViewModes, "immersive") && projectionSupported && stereoSupported {
		return ViewModeImmersive, FlatEyeFullFrame, false, "immersive_projection_supported", true
	}
	if clientXRMode == "theater" && contains(capabilities.VRViewModes, "viewport_2d") && stereoSupported &&
		(projectionSupported || transcode.EquirectangularProjection(presentation.Projection)) {
		return ViewModeViewport2D, resolvedFlatEye(presentation.StereoLayout, requestedEye), false, "client_viewport_projection_selected", true
	}
	if capabilities.AllowTranscode {
		return ViewModeDerived2D, FlatEyeFullFrame, true, "server_derived_2d_required", true
	}
	return "", "", false, "", false
}

func resolvedFlatEye(stereoLayout string, requested FlatEyeMode) FlatEyeMode {
	if stereoLayout == "mono" || requested == FlatEyeFullFrame {
		return FlatEyeFullFrame
	}
	if requested == FlatEyeRight {
		return FlatEyeRight
	}
	return FlatEyeLeft
}

// transcodeSource is a rendition as the planner reads it.
func transcodeSource(rendition storage.Rendition) transcode.Source {
	return transcode.Source{Container: rendition.Container, VideoCodec: rendition.VideoCodec,
		AudioCodec: rendition.AudioCodec, SubtitleCodec: rendition.SubtitleCodec, HDRFormat: rendition.HDRFormat,
		Width: rendition.Width, Height: rendition.Height, Bitrate: rendition.Bitrate,
		FrameRate: parseFrameRate(rendition.FrameRate), NominalFrameRate: parseFrameRate(rendition.NominalFrameRate),
		AudioBitrate:       rendition.AudioBitrate,
		DolbyVisionProfile: rendition.DolbyVisionProfile, DolbyVisionCompatibility: rendition.DolbyVisionCompatibility,
		Transfer: rendition.Colour.Transfer}
}

// transcodeClient is the planner's client from capabilities alone.
func transcodeClient(capabilities ClientCapabilities) transcode.Client {
	return transcode.Client{Containers: capabilities.Containers, VideoCodecs: capabilities.VideoCodecs,
		AudioCodecs: capabilities.AudioCodecs, SubtitleFormats: capabilities.SubtitleFormats,
		HDRFormats: capabilities.HDRFormats, MaxWidth: capabilities.MaxWidth, MaxHeight: capabilities.MaxHeight,
		MaxBitrate: capabilities.MaxBitrate, MaxFrameRate: capabilities.MaxFrameRate,
		MaxH264Level: capabilities.MaxH264Level, HDRBlocked: capabilities.hdrBlocked,
		MaxHEVCLevel: capabilities.MaxHEVCLevel, HEVCClass: capabilities.hevcClass,
		HEVCHDR: capabilities.HEVCHDR, HEVCHDRClass: capabilities.hevcHDRClass,
		PolicyMaxWidth: capabilities.PolicyMaxWidth, PolicyMaxHeight: capabilities.PolicyMaxHeight,
		PolicyMaxBitrate: capabilities.PolicyMaxBitrate, AllowRemux: capabilities.AllowRemux,
		MaxTranscodeWidth: capabilities.transcodeWidth, MaxTranscodeHeight: capabilities.transcodeHeight,
		AllowTranscode: capabilities.AllowTranscode}
}

func resolveIntent(rendition storage.Rendition, audioStreamIndex int64, capabilities ClientCapabilities,
	forceTranscode bool, forceReason, rejectCopy string, networkWidth, networkHeight int64) (Intent, transcode.Plan, bool) {
	client := transcodeClient(capabilities)
	client.NetworkTranscodeWidth, client.NetworkTranscodeHeight = networkWidth, networkHeight
	client.ForceVideoTranscode, client.ForceVideoReason, client.RejectVideoCopy = forceTranscode, forceReason, rejectCopy
	source := transcodeSource(rendition)
	audioStreamIndex = deliveredAudioStream(rendition, audioStreamIndex)
	if audioStreamIndex > 0 {
		stream := rendition.AudioStreams[audioStreamIndex]
		picked := source
		picked.AudioCodec, picked.AudioBitrate, picked.AudioStreamSelected = stream.Codec, stream.Bitrate, true
		if streams, ok := transcode.Resolve(picked, client); ok {
			streams.ExpectedDurationMS, streams.AudioStreamIndex = rendition.DurationMS, audioStreamIndex
			return Intent(streams.Intent), streams, true
		}
		// A version the picked stream makes unplayable plays its first.
		audioStreamIndex = 0
	}
	streams, ok := transcode.Resolve(source, client)
	if !ok {
		// A rejection keeps its reasons, so a budget failure can be named.
		return "", streams, false
	}
	streams.ExpectedDurationMS, streams.AudioStreamIndex = rendition.DurationMS, audioStreamIndex
	return Intent(streams.Intent), streams, true
}

// deliveredAudioStream is the audio stream a request for wanted plays from
// rendition: wanted when the rendition has it, else the first.
func deliveredAudioStream(rendition storage.Rendition, wanted int64) int64 {
	if wanted > 0 && wanted < int64(len(rendition.AudioStreams)) && rendition.AudioStreams[wanted].Codec != "" {
		return wanted
	}
	return 0
}

// derivedConversionReason names a server-derived 2D view: a projection
// conversion, or only an eye crop for rectilinear stereo.
func derivedConversionReason(presentation storage.Presentation) string {
	projection := strings.ToLower(strings.TrimSpace(presentation.Projection))
	if (projection == "" || projection == "rectilinear") && transcode.PackedStereo(presentation.StereoLayout) {
		return transcode.ReasonEyeConversion
	}
	return transcode.ReasonProjectionConversion
}

// candidateScore orders playback by intent, view mode, replica, and size.
func candidateScore(intent Intent, streams transcode.Plan, viewMode ViewMode, preferred bool,
	location storage.AvailableLocation, rendition storage.Rendition, capabilities ClientCapabilities, immersive bool) int64 {
	var score int64
	switch {
	case intent == IntentDirect:
		score = 4_000_000
	case streams.Video.Action == transcode.ActionTranscode:
		score = 1_000_000
	case streams.Audio.Action == transcode.ActionTranscode || streams.Subtitle.Action == transcode.ActionTranscode:
		score = 2_000_000
	default:
		score = 3_000_000
	}
	if streams.ColorWarning {
		score -= 5_000_000 // a version whose colors are known to be wrong ranks below every other
	}
	if viewMode == ViewModeNative || viewMode == ViewModeImmersive {
		score += 200_000
	} else if viewMode == ViewModeViewport2D {
		score += 100_000
	}
	if preferred {
		score += 50_000
	} else if location.SourceKind == storage.LibrarySourceKindFilesystem {
		score += 25_000
	} else if location.SourceKind == storage.LibrarySourceKindNetwork {
		score += 10_000
	}
	if streams.Video.Action == transcode.ActionTranscode {
		return score + transcodeSizeRank(rendition, capabilities, immersive)
	}
	return score + rendition.Height*10 + min(rendition.Bitrate/1_000_000, 999)
}

// devicePaused reports whether backend's device is paused after a stall.
func (service *Service) devicePaused(backend, selector string) bool {
	return service.stall.Open(hardwarestall.DeviceKey(backend, selector))
}

// executorPlan picks the first healthy hardware transcode capability whose
// device paused (when set) does not report paused, whatever its vendor
// (NVIDIA, AMD AMF, Intel QSV/VAAPI, AMD VAAPI, Apple VideoToolbox, ARM
// v4l2m2m), else software. The sensed encoders come strongest first
// (hwgraph.PlaybackOrder), so this prefers the strongest healthy encoder.
// skipped reports that a capability was passed over as paused.
func executorPlan(videoTranscode bool, capabilities []generatedassets.Capability,
	paused func(backend, selector string) bool) (plan ExecutorPlan, skipped bool) {
	if !videoTranscode {
		return ExecutorPlan{Preferred: "none", Fallback: "software"}, false
	}
	for _, capability := range capabilities {
		if capability.Operation == "transcode" && capability.Packaged && capability.Visible && capability.Usable &&
			capability.Healthy && capability.Eligible && capability.Backend != "software" &&
			playbackHardwareBackendSupported(capability.Backend) &&
			(capability.RuntimeSelector != "" || capability.Backend == "videotoolbox" || capability.Backend == "v4l2m2m") {
			if paused != nil && paused(capability.Backend, capability.RuntimeSelector) {
				skipped = true
				continue
			}
			return ExecutorPlan{Preferred: capability.Backend, HardwareCapabilityKey: capability.Key,
				Fallback: "software", runtimeSelector: capability.RuntimeSelector}, skipped
		}
	}
	return ExecutorPlan{Preferred: "software", Fallback: "software"}, skipped
}

func playbackHardwareBackendSupported(backend string) bool {
	switch backend {
	case "nvidia", "amf", "qsv", "vaapi", "videotoolbox", "v4l2m2m":
		return true
	default:
		return false
	}
}

// sensedPlaybackEncoders is every hardware encoder the source senses, one
// per device, in its preference order, ready for executorPlan: a sensed
// encoder is usable by definition. A source that senses only one encoder
// gives a list of one.
func sensedPlaybackEncoders(ctx context.Context, source CapabilitySource) []generatedassets.Capability {
	var sensed []generatedassets.Capability
	if sensor, ok := source.(interface {
		SensedPlaybackEncoders(context.Context) ([]generatedassets.Capability, error)
	}); ok {
		encoders, err := sensor.SensedPlaybackEncoders(ctx)
		if err != nil {
			return nil
		}
		sensed = encoders
	} else if sensor, ok := source.(interface {
		SensedPlaybackEncoder(context.Context) (generatedassets.Capability, bool, error)
	}); ok {
		encoder, found, err := sensor.SensedPlaybackEncoder(ctx)
		if err != nil || !found {
			return nil
		}
		sensed = []generatedassets.Capability{encoder}
	}
	for index := range sensed {
		capability := &sensed[index]
		capability.Operation = "transcode"
		capability.Packaged, capability.Visible, capability.Usable = true, true, true
		capability.Healthy, capability.Eligible = true, true
	}
	return sensed
}

func contains(values []string, wanted string) bool {
	wanted = strings.ToLower(strings.TrimSpace(wanted))
	for _, value := range values {
		if strings.ToLower(strings.TrimSpace(value)) == wanted {
			return true
		}
	}
	return false
}

func containerCompatible(clientContainers []string, inspectedContainer string) bool {
	for _, alias := range strings.Split(inspectedContainer, ",") {
		if contains(clientContainers, alias) {
			return true
		}
	}
	return false
}

// Plan reasons of a file on the GPU quarantine list.
const (
	// ReasonFileGPUQuarantined is a conversion that runs in software because
	// a GPU stalled on its file.
	ReasonFileGPUQuarantined = "file_gpu_quarantined"
	// ReasonQuarantinedSoftwareRung is that conversion scaled down to
	// quarantinedSoftwareLevel, so software can keep up with it.
	ReasonQuarantinedSoftwareRung = "quarantined_software_rung"
	// ReasonQuarantinedCPUDecoding is that conversion kept on a GPU encoder
	// whose CPU-decode graph is proven: the CPU decodes, at full size.
	ReasonQuarantinedCPUDecoding = "quarantined_cpu_decoding"
)

// gpuDecodeUnsupported reports a source backend's GPU decoder is not trusted
// with. An unknown codec or profile keeps the GPU decode.
func gpuDecodeUnsupported(backend string, rendition storage.Rendition) bool {
	codec := strings.ToLower(strings.TrimSpace(rendition.VideoCodec))
	profile := strings.TrimSpace(rendition.VideoProfile)
	if codec == "" || profile == "" {
		return false
	}
	return !hwgraph.DecodesSource(hwgraph.ForHWAccel(backend), codec, profile, int(rendition.Width),
		int(rendition.Height))
}

// quarantinedSoftwareLevel is the H.264 level a quarantined file's software
// conversion fits: 5.1, at most 4096x2304 at 30 fps and fewer pixels at 60
// (2896x1448 for 2:1 VR), a rung below the 8K a GPU would have encoded.
const quarantinedSoftwareLevel = 51

// fitQuarantinedSoftwareRung scales a quarantined file's H.264 conversion
// into quarantinedSoftwareLevel and reports whether it lowered the rung.
func fitQuarantinedSoftwareRung(selected *candidate) bool {
	if selected.streams.Video.Action != transcode.ActionTranscode {
		return false
	}
	width, height := selected.streams.ExpectedWidth, selected.streams.ExpectedHeight
	transcode.FitH264Level(&selected.streams, quarantinedSoftwareLevel, parseFrameRate(selected.rendition.FrameRate))
	return selected.streams.ExpectedWidth != width || selected.streams.ExpectedHeight != height
}
