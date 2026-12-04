package playback

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"math"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/Velvet-Project/velvet-server/internal/hardwarestall"
	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A client reports why direct play of a source did not work. Only a
// decode error and a proven decoder stall (data buffered, no frame decoded)
// are remembered for the device. A slow first frame may be the network, and
// probe verdicts are asked again next time, so those change only the session
// being planned.
const (
	DirectPlayFailedDecodeError  = "decode_error"
	DirectPlayFailedNoFirstFrame = "no_first_frame"
	DirectPlayFailedStalled      = "stalled"
	DirectPlayFailedNotSmooth    = "not_smooth"
	DirectPlayFailedUnsupported  = "unsupported"
	// DirectPlayFailedStalledUnverified is a stall seen only on the clock
	// (no frame counters to prove the decoder froze): this session only.
	DirectPlayFailedStalledUnverified = "stalled_unverified"
	// DirectPlayFailedHDRDisplay is the viewer's "colors look wrong": the
	// device shows this HDR format badly, so it is tone-mapped on the server
	// for this device from now on.
	DirectPlayFailedHDRDisplay = "hdr_display"
)

// hdrDisplayKey is how a device's "colors look wrong" for one HDR format is
// remembered: by format, whatever the codec or size.
func hdrDisplayKey(format string) storage.DirectPlayFailureKey {
	return storage.DirectPlayFailureKey{VideoCodec: DirectPlayFailedHDRDisplay,
		ProfileLevel: strings.ToLower(strings.TrimSpace(format)), SizeBucket: "any"}
}

func hdrFormatOf(rendition storage.Rendition) string {
	format := strings.ToLower(strings.TrimSpace(rendition.HDRFormat))
	if format == "sdr" {
		return ""
	}
	return format
}

// Plan reason codes that say a direct-play failure changed the plan.
const (
	ReasonDirectPlayFailedReported    = "direct_play_failed_reported"
	ReasonDirectPlayFailureRemembered = "direct_play_failure_remembered"
)

// DirectPlayFailure is a client's report that it could not direct-play a
// rendition. RenditionID defaults to the request's rendition.
type DirectPlayFailure struct {
	Reason, RenditionID string
}

// DirectPlayMemory remembers, per account device, the source shapes the
// device could not direct-play.
type DirectPlayMemory interface {
	ActiveDirectPlayFailures(context.Context, string, time.Time) ([]storage.DirectPlayFailureKey, error)
	RecordDirectPlayFailure(context.Context, string, string, storage.DirectPlayFailureKey, string, time.Time) error
}

// PlanRecorder keeps each plan's delivery class for the admin share.
type PlanRecorder interface {
	RecordPlaybackPlan(context.Context, storage.PlaybackPlanRecord) error
}

// The database is the memory and the recorder New finds by assertion; a
// signature drift must fail the build, not quietly disable them.
var (
	_ DirectPlayMemory = (*storage.Database)(nil)
	_ PlanRecorder     = (*storage.Database)(nil)
)

func validDirectPlayFailureReason(reason string) bool {
	switch reason {
	case DirectPlayFailedDecodeError, DirectPlayFailedNoFirstFrame, DirectPlayFailedStalled,
		DirectPlayFailedNotSmooth, DirectPlayFailedUnsupported, DirectPlayFailedHDRDisplay,
		DirectPlayFailedStalledUnverified:
		return true
	}
	return false
}

// rememberedDirectPlayFailure reports whether reason is an observed failure
// rather than a prediction.
func rememberedDirectPlayFailure(reason string) bool {
	return reason == DirectPlayFailedDecodeError || reason == DirectPlayFailedStalled ||
		reason == DirectPlayFailedHDRDisplay
}

// inspectedForMemory reports whether a rendition's shape is known well
// enough to remember a failure by: an empty profile or level would make one
// failure match every uninspected file of that codec and size.
func inspectedForMemory(rendition storage.Rendition) bool {
	return strings.TrimSpace(rendition.VideoProfile) != "" && strings.TrimSpace(rendition.VideoLevel) != "" &&
		strings.TrimSpace(rendition.VideoCodec) != ""
}

// ReasonExecutorOvershoot is the remembered failure of a hardware encoder
// whose output overshot its bitrate budget for a conversion envelope.
const ReasonExecutorOvershoot = "bitrate_overshoot"

// executorDeviceKey names one encoder device in that memory, by its stable
// key (hardwarestall.DeviceKey), so a renumbered GPU keeps its record.
func executorDeviceKey(backend, device string) string {
	stable := hardwarestall.DeviceKey(backend, device)
	digest := sha256.Sum256([]byte("velvet-executor-v2\x00" + strings.ToLower(strings.TrimSpace(backend)) + "\x00" + stable))
	return hex.EncodeToString(digest[:])
}

// encodeEnvelope is what a hardware encoder's overshoot is remembered for:
// the conversion it was asked for and the input traits its rate control
// depends on. Its key is the output codec with the source codec; the source
// bit depth, HDR format and chroma, the output frame-rate class, tone
// mapping and the budget's quarter-octave band (from 250 kbit/s), and a
// Main10 encode's output HDR format; and the output size class. One
// unusually tight budget, or one kind of input, so never benches a
// different conversion on that encoder.
func encodeEnvelope(streams transcode.Plan, source storage.Rendition) string {
	fps := streams.ExpectedFrameRate
	if fps <= 0 {
		fps = parseFrameRate(source.FrameRate)
	}
	fpsClass := "unknown"
	switch {
	case fps <= 0:
	case fps <= 25.5:
		fpsClass = "24"
	case fps <= 30.5:
		fpsClass = "30"
	case fps <= 60.5:
		fpsClass = "60"
	default:
		fpsClass = "over60"
	}
	toneMap := 0
	if streams.ToneMapHDR {
		toneMap = 1
	}
	// Quarter-octave budget bands: neighbors differ by about 19%.
	band := "none"
	if budget := transcode.DeliveredBitrateLimit(streams); budget > 0 {
		band = strconv.Itoa(int(math.Floor(4 * math.Log2(float64(budget)/250_000))))
	}
	traits := fmt.Sprintf("d%s|%s|c%s|fps%s|tm%d|q%s", bitDepthClass(source.BitDepth), hdrClass(source.HDRFormat),
		chromaClass(source.ChromaSubsampling), fpsClass, toneMap, band)
	if streams.OutputHDR != "" {
		// A Main10 encode has its own memory; 8-bit keys stay as stored.
		traits += "|o" + strings.ToLower(streams.OutputHDR)
	}
	return strings.Join([]string{
		strings.ToLower(streams.Video.OutputCodec) + "<" + strings.ToLower(strings.TrimSpace(source.VideoCodec)),
		traits,
		sizeBucket(streams.ExpectedWidth, streams.ExpectedHeight)}, ";")
}

// bitDepthClass, hdrClass and chromaClass name the input traits an encode's
// rate control depends on: 8/10/12-bit, the HDR format, the chroma layout.
func bitDepthClass(depth int64) string {
	switch {
	case depth <= 0:
		return "u"
	case depth <= 8:
		return "8"
	case depth <= 10:
		return "10"
	}
	return "12"
}

func hdrClass(format string) string {
	format = strings.ToLower(strings.TrimSpace(format))
	switch {
	case format == "dolby_vision":
		return "dv"
	case format == "hlg":
		return "hlg"
	case strings.HasPrefix(format, "hdr10"):
		return "hdr10"
	}
	return "sdr"
}

func chromaClass(chroma string) string {
	switch chroma = strings.TrimSpace(chroma); chroma {
	case "420", "422", "444":
		return chroma
	}
	return "u"
}

// overshootMemorable reports whether an overshoot of this conversion may be
// blamed on the encoder: the source was inspected, and no copied audio of
// unknown bitrate shares the measured total (a PCM track the plan could not
// count can carry an on-budget video over the tolerance; the package is
// still never cached).
func overshootMemorable(selected candidate) bool {
	audio := selected.streams.Audio
	copiedUnknown := audio.Action == transcode.ActionCopy && audio.SourceCodec != "" && selected.rendition.AudioBitrate <= 0
	return inspectedForMemory(selected.rendition) && !copiedUnknown
}

// parseEncodeEnvelope reads an envelope as an encoder-memory key.
func parseEncodeEnvelope(value string) (storage.DirectPlayFailureKey, bool) {
	parts := strings.SplitN(value, ";", 3)
	if len(parts) != 3 || parts[0] == "" || parts[1] == "" || parts[2] == "" {
		return storage.DirectPlayFailureKey{}, false
	}
	return storage.DirectPlayFailureKey{VideoCodec: parts[0], ProfileLevel: parts[1], SizeBucket: parts[2]}, true
}

// avoidOvershootingExecutor encodes in software when this hardware encoder
// overshot the budget for the same conversion envelope recently
// (storage.EncoderMemoryLifetime).
func (service *Service) avoidOvershootingExecutor(ctx context.Context, executor ExecutorPlan,
	selected *candidate) ExecutorPlan {
	if service.directPlay == nil || executor.Preferred == "none" || executor.Preferred == "software" {
		return executor
	}
	envelope, ok := parseEncodeEnvelope(encodeEnvelope(selected.streams, selected.rendition))
	if !ok {
		return executor
	}
	keys, err := service.directPlay.ActiveDirectPlayFailures(ctx, executorDeviceKey(executor.Preferred,
		executor.runtimeSelector), time.Now())
	if err != nil {
		return executor
	}
	for _, key := range keys {
		if key == envelope {
			selected.reasons = append(selected.reasons, ReasonExecutorOvershoot)
			return ExecutorPlan{Preferred: "software", Fallback: "software"}
		}
	}
	return executor
}

// BitrateBudgetError is ErrBitrateBudget with whose limit was missed:
// transcode.ReasonBitrateExceedsClient or ReasonBitrateExceedsPolicy.
type BitrateBudgetError struct{ Reason string }

func (err *BitrateBudgetError) Error() string { return ErrBitrateBudget.Error() + ": " + err.Reason }

func (err *BitrateBudgetError) Is(target error) bool { return target == ErrBitrateBudget }

// budgetTally counts why renditions were rejected, so the bitrate budget is
// named only when it is the reason for every rejection; any other rejection
// leaves the general answer.
type budgetTally struct {
	reason string
	other  bool
}

func (tally *budgetTally) reject(plan transcode.Plan) {
	reason := transcode.BudgetReason(plan)
	if reason == "" {
		tally.other = true
		return
	}
	// The client's own cap is the more specific answer when both apply.
	if tally.reason == "" || reason == transcode.ReasonBitrateExceedsClient {
		tally.reason = reason
	}
}

func (tally *budgetTally) otherRejection() { tally.other = true }

func (tally budgetTally) onlyReason() string {
	if tally.other {
		return ""
	}
	return tally.reason
}

// pendingFailure is a reported failure to remember once its plan resolved.
type pendingFailure struct {
	key    storage.DirectPlayFailureKey
	reason string
}

// DirectPlayKey is the source shape a direct-play failure is remembered by:
// the codec, its profile and level with bit depth, and the size bucket.
func DirectPlayKey(rendition storage.Rendition) storage.DirectPlayFailureKey {
	profile := strings.ToLower(strings.TrimSpace(rendition.VideoProfile))
	level := strings.ToLower(strings.TrimSpace(rendition.VideoLevel))
	return storage.DirectPlayFailureKey{
		VideoCodec:   strings.ToLower(strings.TrimSpace(rendition.VideoCodec)),
		ProfileLevel: fmt.Sprintf("%s|%s|%d", profile, level, max(rendition.BitDepth, 0)),
		SizeBucket:   sizeBucket(rendition.Width, rendition.Height),
	}
}

// sizeBucket groups frames by decoder load: pixel count classes that match
// how decoders advertise their limits (1080p, 1440p, 4K, 6K, 8K).
func sizeBucket(width, height int64) string {
	pixels := max(width, 0) * max(height, 0)
	switch {
	case pixels == 0:
		return "unknown"
	case pixels <= 1920*1088:
		return "1080p"
	case pixels <= 2560*1600:
		return "1440p"
	case pixels <= 4096*2304:
		return "4k"
	case pixels <= 6144*3456:
		return "6k"
	case pixels <= 8192*4352:
		return "8k"
	default:
		return "over_8k"
	}
}

// blockedCopy is why this device cannot use a copy of a source's video.
type blockedCopy struct {
	conversionReason string
	planReason       string
	// extraReasons explain a conversion the block caused without rejecting
	// the copy itself (an HDR format tone-mapped for this device).
	extraReasons []string
}

// renditionBlock is what the device's blocks mean for one rendition: a rejected copy, or formats not to deliver.
func renditionBlock(blocks map[storage.DirectPlayFailureKey]blockedCopy, rendition storage.Rendition,
	capabilities ClientCapabilities) (blockedCopy, bool, ClientCapabilities) {
	copyBlock, copyBlocked := blocks[DirectPlayKey(rendition)]
	hdrBlock, hdrBlocked, adjusted := hdrDisplayBlock(blocks, rendition, capabilities, copyBlock.conversionReason)
	if copyBlocked {
		return copyBlock, true, adjusted
	}
	return hdrBlock, hdrBlocked, adjusted
}

// hdrDisplayBlock applies reports that change what rendition is delivered as, re-encoding it when rejectCopy is set.
func hdrDisplayBlock(blocks map[storage.DirectPlayFailureKey]blockedCopy, rendition storage.Rendition,
	capabilities ClientCapabilities, rejectCopy string) (blockedCopy, bool, ClientCapabilities) {
	if hdrFormatOf(rendition) == "" {
		return blockedCopy{}, false, capabilities
	}
	var stored []string
	for key := range blocks {
		if key.VideoCodec == DirectPlayFailedHDRDisplay {
			stored = append(stored, key.ProfileLevel)
		}
	}
	if len(stored) == 0 {
		return blockedCopy{}, false, capabilities
	}
	slices.Sort(stored)
	source := transcodeSource(rendition)
	// Keys follow the real plan, so a Main10 re-encode is keyed by the HDR it keeps.
	client := transcodeClient(capabilities)
	client.HDRBlocked, client.RejectVideoCopy = nil, rejectCopy
	unblocked := transcode.HDRDisplayKey(source, client)
	client.HDRBlocked = stored
	if unblocked == "" || transcode.HDRDisplayKey(source, client) == unblocked {
		return blockedCopy{}, false, capabilities
	}
	reason := ReasonDirectPlayFailureRemembered
	if block, ok := blocks[hdrDisplayKey(unblocked)]; ok {
		reason = block.planReason
	}
	adjusted := capabilities
	adjusted.hdrBlocked = stored
	return blockedCopy{planReason: reason, extraReasons: []string{transcode.ReasonClientRequested}}, true, adjusted
}

// fitHardwareLevel keeps a hardware H.264 conversion within level 5.2 and at
// a level the encoder can be told (transcode.FitHardwareLevel). When the
// encoder cannot produce the plan within the client's ceiling, the session is
// encoded in software instead.
func fitHardwareLevel(executor ExecutorPlan, selected *candidate, declaredCeiling int64) ExecutorPlan {
	if executor.Preferred == "none" || executor.Preferred == "software" {
		return executor
	}
	if transcode.FitHardwareLevel(&selected.streams, executor.Preferred, declaredCeiling,
		parseFrameRate(selected.rendition.FrameRate)) {
		return executor
	}
	return ExecutorPlan{Preferred: "software", Fallback: "software"}
}

// directPlayBlocks resolves which source shapes cannot be copied for this
// request: the device's remembered failures plus the one reported now. An
// observed failure is remembered before planning. Without a device key
// nothing is read or remembered, so one device's failure never changes
// another's plan.
func (service *Service) directPlayBlocks(ctx context.Context, graph storage.CanonicalSceneGraph,
	request Request) (map[storage.DirectPlayFailureKey]blockedCopy, *pendingFailure, error) {
	blocks := map[storage.DirectPlayFailureKey]blockedCopy{}
	now := time.Now()
	if service.directPlay != nil && request.DeviceKey != "" {
		// Memory is a hint; a failed read plans as if nothing was remembered.
		if keys, err := service.directPlay.ActiveDirectPlayFailures(ctx, request.DeviceKey, now); err == nil {
			for _, key := range keys {
				blocks[key] = blockedCopy{conversionReason: transcode.ReasonClientRequested,
					planReason: ReasonDirectPlayFailureRemembered}
			}
			// An "hdr_display" key is not a source shape; renditionBlock reads it.
		}
	}
	if request.DirectPlayFailed == nil {
		return blocks, nil, nil
	}
	failed := request.DirectPlayFailed
	renditionID := failed.RenditionID
	if renditionID == "" {
		renditionID = request.RenditionID
	}
	rendition, found := findRendition(graph, renditionID)
	if !found {
		return nil, nil, ErrInvalidRequest
	}
	if failed.Reason == DirectPlayFailedHDRDisplay {
		// What this device was sent, with its HEVC proof and the reports it already made applied.
		block, _, current := renditionBlock(blocks, rendition, request.hevc.withClasses(request.Capabilities, rendition))
		client := transcodeClient(current)
		// A blocked copy is re-encoded; an HDR-only block has no conversion reason.
		client.RejectVideoCopy = block.conversionReason
		format := transcode.HDRDisplayKey(transcodeSource(rendition), client)
		if format == "" {
			// Delivered as SDR: convert this session only; never stored as a failure of the source's video.
			blocks[DirectPlayKey(rendition)] = blockedCopy{conversionReason: transcode.ReasonClientRequested,
				planReason: ReasonDirectPlayFailedReported}
			return blocks, &pendingFailure{reason: failed.Reason}, nil
		}
		key := hdrDisplayKey(format)
		blocks[key] = blockedCopy{planReason: ReasonDirectPlayFailedReported}
		return blocks, &pendingFailure{key: key, reason: failed.Reason}, nil
	}
	key := DirectPlayKey(rendition)
	conversion := transcode.ReasonClientRequested
	if failed.Reason == DirectPlayFailedUnsupported {
		conversion = transcode.ReasonVideoProfileOrLevelUnsupported
	}
	blocks[key] = blockedCopy{conversionReason: conversion, planReason: ReasonDirectPlayFailedReported}
	pending := &pendingFailure{reason: failed.Reason}
	if rememberedDirectPlayFailure(failed.Reason) && inspectedForMemory(rendition) {
		pending.key = key
	}
	return blocks, pending, nil
}

// rememberFailure keeps a reported failure for the device once the request
// planned successfully, so a malformed or unplayable request stores nothing.
func (service *Service) rememberFailure(ctx context.Context, request Request, pending *pendingFailure) {
	if pending == nil || pending.key.VideoCodec == "" || service.directPlay == nil || request.DeviceKey == "" ||
		len(request.OwnerSubjectDigest) != 64 {
		return
	}
	rememberCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	// Remembering is best-effort; this session already has its fallback.
	_ = service.directPlay.RecordDirectPlayFailure(rememberCtx, request.OwnerSubjectDigest, request.DeviceKey,
		pending.key, pending.reason, time.Now())
}

func findRendition(graph storage.CanonicalSceneGraph, renditionID string) (storage.Rendition, bool) {
	if renditionID == "" {
		return storage.Rendition{}, false
	}
	for _, edition := range graph.Editions {
		for _, presentation := range edition.Presentations {
			for _, rendition := range presentation.Renditions {
				if rendition.Rendition.ID == renditionID {
					return rendition.Rendition, true
				}
			}
		}
	}
	return storage.Rendition{}, false
}

// deliveryClass names how a plan delivers its video: copied as is (direct
// or remux), copied with only audio or subtitles converted, or converted.
func deliveryClass(intent Intent, streams transcode.Plan) string {
	switch {
	case intent == IntentDirect:
		return storage.PlaybackDeliveryDirect
	case streams.Video.Action == transcode.ActionTranscode:
		return storage.PlaybackDeliveryVideoTranscode
	case streams.Audio.Action == transcode.ActionTranscode || streams.Subtitle.Action == transcode.ActionTranscode:
		return storage.PlaybackDeliveryAudioOnly
	default:
		return storage.PlaybackDeliveryRemux
	}
}

func (service *Service) recordPlan(ctx context.Context, plan Plan, fallback bool) {
	if service.plans == nil {
		return
	}
	reasons := make([]string, 0, len(plan.ReasonCodes))
	for _, code := range plan.ReasonCodes {
		if transcode.DecisionReason(code) || code == ReasonDirectPlayFailedReported ||
			code == ReasonDirectPlayFailureRemembered || code == ReasonNetworkDownshift {
			reasons = append(reasons, code)
		}
	}
	record := storage.PlaybackPlanRecord{
		DeliveryClass: deliveryClass(plan.Intent, plan.Streams),
		Immersive: transcode.ImmersivePresentation(plan.Presentation.Kind, plan.Presentation.Projection,
			plan.Presentation.StereoLayout),
		DirectPlayFallback: fallback || containsReason(plan.ReasonCodes, ReasonDirectPlayFailureRemembered),
		ReasonCodes:        reasons, CreatedAt: time.Now(),
	}
	recordCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 2*time.Second)
	defer cancel()
	// The share is for administrators; a failed record never fails playback.
	_ = service.plans.RecordPlaybackPlan(recordCtx, record)
}

func containsReason(values []string, wanted string) bool {
	for _, value := range values {
		if value == wanted {
			return true
		}
	}
	return false
}

// parseFrameRate reads FFprobe's rational frame rate ("60000/1001").
func parseFrameRate(value string) float64 {
	value = strings.TrimSpace(value)
	if value == "" {
		return 0
	}
	var numerator, denominator float64
	if count, _ := fmt.Sscanf(value, "%g/%g", &numerator, &denominator); count == 2 && denominator > 0 {
		return numerator / denominator
	}
	var rate float64
	if _, err := fmt.Sscanf(value, "%g", &rate); err == nil && rate > 0 {
		return rate
	}
	return 0
}
