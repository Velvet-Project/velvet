package transcode

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

type Intent string

const (
	IntentDirect    Intent = "direct"
	IntentRemux     Intent = "remux"
	IntentTranscode Intent = "transcode"
)

type Action string

const (
	ActionCopy      Action = "copy"
	ActionTranscode Action = "transcode"
	ActionOmit      Action = "omit"
)

// Reason codes say why a plan is not direct play. Every non-direct plan
// records at least one; a video transcode is chosen only for one of the video
// reasons.
const (
	ReasonVideoCodecUnsupported          = "video_codec_unsupported"
	ReasonVideoProfileOrLevelUnsupported = "video_profile_or_level_unsupported"
	ReasonResolutionExceedsClient        = "resolution_exceeds_client"
	ReasonResolutionExceedsPolicy        = "resolution_exceeds_policy"
	ReasonFrameRateExceedsClient         = "frame_rate_exceeds_client"
	ReasonBitrateExceedsClient           = "bitrate_exceeds_client"
	ReasonBitrateExceedsPolicy           = "bitrate_exceeds_policy"
	ReasonContainerUnsupported           = "container_unsupported"
	ReasonHDRUnsupported                 = "hdr_unsupported"
	ReasonProjectionConversion           = "projection_conversion"
	ReasonEyeConversion                  = "eye_conversion"
	ReasonClientRequested                = "client_requested"
	ReasonAudioConversionRequired        = "audio_conversion_required"
	ReasonSubtitleConversionRequired     = "subtitle_conversion_required"
	ReasonSubtitleOmitted                = "subtitle_omitted"
)

// DecisionReason reports whether code explains why a plan is not direct, as
// opposed to a code that only describes the chosen path.
func DecisionReason(code string) bool {
	switch code {
	case ReasonVideoCodecUnsupported, ReasonVideoProfileOrLevelUnsupported, ReasonResolutionExceedsClient,
		ReasonResolutionExceedsPolicy, ReasonFrameRateExceedsClient, ReasonBitrateExceedsClient,
		ReasonBitrateExceedsPolicy, ReasonContainerUnsupported, ReasonHDRUnsupported, ReasonProjectionConversion,
		ReasonEyeConversion, ReasonClientRequested, ReasonAudioConversionRequired,
		ReasonSubtitleConversionRequired, ReasonSubtitleOmitted:
		return true
	}
	return false
}

type Source struct {
	Container, VideoCodec, AudioCodec, SubtitleCodec, HDRFormat string
	Width, Height, Bitrate                                      int64
	// FrameRate is frames per second; zero is unknown.
	FrameRate float64
	// AudioBitrate is the first audio stream's bitrate; zero is unknown.
	AudioBitrate int64
	// DolbyVisionProfile is the inspected Dolby Vision profile; -1 or 0 when
	// the source is not Dolby Vision or the profile is unknown.
	DolbyVisionProfile int64
}

// DolbyVisionProfile7 is the HDR format a client lists when it plays
// dual-layer Dolby Vision profile 7 as it is; "dolby_vision" alone does not
// cover it.
const DolbyVisionProfile7 = "dolby_vision_7"

// hdrPlayable reports whether client plays the source's HDR as it is.
// Dual-layer profile 7 needs its own declaration: a client that plays only
// the base layer shows it wrongly, so the server tone-maps instead.
//
// An unknown Dolby Vision profile (never inspected, or a probe that failed)
// fails closed: it may be profile 7, so it is tone-mapped unless the client
// plays profile 7 too.
func hdrPlayable(source Source, client Client, format string) bool {
	if !contains(client.HDRFormats, format) {
		return false
	}
	if format != "dolby_vision" || contains(client.HDRFormats, DolbyVisionProfile7) {
		return true
	}
	return source.DolbyVisionProfile > 0 && source.DolbyVisionProfile != 7
}

// Client limits of zero are unknown, never a reason to transcode: unknown
// means try direct. Policy limits are the server's own and are kept
// apart so a plan can say which side set the limit.
type Client struct {
	Containers, VideoCodecs, AudioCodecs, SubtitleFormats, HDRFormats []string
	MaxWidth, MaxHeight, MaxBitrate                                   int64
	MaxFrameRate                                                      float64
	PolicyMaxWidth, PolicyMaxHeight, PolicyMaxBitrate                 int64
	// MaxH264Level is the highest H.264 level the client decodes, as
	// level_idc (52 is 5.2). Zero is unknown and means 5.2; only a declared
	// level above it allows a larger conversion.
	MaxH264Level               int64
	AllowRemux, AllowTranscode bool
	// ForceVideoTranscode is a presentation conversion (derived 2D). Its
	// output envelope is applied after the crop, so Resolve does not scale it.
	ForceVideoTranscode bool
	ForceVideoReason    string
	// RejectVideoCopy names why this client cannot use a copy of the source
	// video (a reported or remembered direct-play failure). The video is
	// converted inside the normal output envelope.
	RejectVideoCopy string
	IgnoreFrameSize bool
}

type Stream struct {
	Action      Action `json:"action"`
	SourceCodec string `json:"sourceCodec"`
	OutputCodec string `json:"outputCodec"`
}

type Plan struct {
	Intent             Intent   `json:"intent"`
	Video              Stream   `json:"video"`
	Audio              Stream   `json:"audio"`
	Subtitle           Stream   `json:"subtitle"`
	HDRFormat          string   `json:"hdrFormat"`
	ToneMapHDR         bool     `json:"toneMapHdr"`
	ReasonCodes        []string `json:"reasonCodes"`
	ExpectedWidth      int64    `json:"expectedWidth,omitempty"`
	ExpectedHeight     int64    `json:"expectedHeight,omitempty"`
	ExpectedBitrate    int64    `json:"expectedBitrate,omitempty"`
	ExpectedDurationMS int64    `json:"expectedDurationMs,omitempty"`
	ExpectedFrameRate  float64  `json:"expectedFrameRate,omitempty"`
	// ExpectedAudioBitrate is the audio allowance inside the bitrate budget;
	// ExpectedBitrate is the video target, so the two sum to the delivered
	// total.
	ExpectedAudioBitrate int64 `json:"expectedAudioBitrate,omitempty"`
	// OutputLevel is the H.264 level a conversion fits and is encoded at;
	// LevelCeiling is the highest the client decodes, which the packaged
	// stream must not exceed.
	OutputLevel  string `json:"outputLevel,omitempty"`
	LevelCeiling string `json:"levelCeiling,omitempty"`
	// GPUDecodeUnsupported marks a source the planned GPU's decoder is not
	// trusted with (hwgraph.DecodesSource), so delivery decodes it on the CPU.
	GPUDecodeUnsupported bool `json:"gpuDecodeUnsupported,omitempty"`
	// BitrateBudget is the delivered total the conversion must stay within.
	BitrateBudget int64 `json:"bitrateBudget,omitempty"`
	// EncodeEnvelope names what an encoder's rate control is held to (output
	// codec, size and frame-rate classes, tone mapping, budget band), so an
	// encoder that overshoots it is remembered. Empty for an uninspected
	// source, which is never remembered.
	EncodeEnvelope string `json:"encodeEnvelope,omitempty"`
	SourceWidth    int64  `json:"sourceWidth,omitempty"`
	SourceHeight   int64  `json:"sourceHeight,omitempty"`
	// ExpectedAudioChannels and AudioChannelLayout (mono, stereo, 5.1 or 7.1)
	// are what converted audio is encoded as; zero and empty keep the
	// source's layout. ExpectedAudioBitrate above is also the AAC
	// bitrate of a conversion (the delivery meaning, also used here).
	ExpectedAudioChannels int64  `json:"expectedAudioChannels,omitempty"`
	AudioChannelLayout    string `json:"audioChannelLayout,omitempty"`
	// AudioSourceLayout names a source height layout (5.1.2, 5.1.4, 7.1.2,
	// 7.1.4) folded into AudioChannelLayout by an explicit matrix.
	AudioSourceLayout string `json:"audioSourceLayout,omitempty"`
	// EyeRegion is the eye a derived 2D picture keeps; nil
	// keeps the first half of a packed frame, as before.
	EyeRegion *EyeRegion `json:"eyeRegion,omitempty"`
}

type Presentation struct {
	Kind          string  `json:"kind"`
	Projection    string  `json:"projection"`
	StereoLayout  string  `json:"stereoLayout"`
	HorizontalFOV float64 `json:"horizontalFOV"`
	VerticalFOV   float64 `json:"verticalFOV"`
	// EyeRegion, when set, is the stored region of the eye to keep (see
	// derived_eye.go); otherwise a packed frame's first half is kept.
	EyeRegion *EyeRegion `json:"eyeRegion,omitempty"`
}

func RequiresDerived2D(presentation Presentation, client Client, projections, stereoLayouts,
	viewModes []string) (bool, bool) {
	supported := contains(projections, presentation.Projection) && contains(stereoLayouts, presentation.StereoLayout)
	isVR := ImmersivePresentation(presentation.Kind, presentation.Projection, presentation.StereoLayout)
	if supported && (!isVR || contains(viewModes, "immersive") || contains(viewModes, "viewport_2d")) {
		return false, true
	}
	return client.AllowTranscode, client.AllowTranscode
}

// Derived2DFilter is presentation's derived 2D conversion on memory frames
// (PlanDerived2DView); a zero size is unknown.
func Derived2DFilter(presentation Presentation, size Derived2DSize) (string, error) {
	view, err := PlanDerived2DView(presentation, size)
	if err != nil {
		return "", err
	}
	return view.CPUFilter()
}

func ApplyDerived2DEnvelope(plan *Plan, presentation Presentation) bool {
	if plan == nil || plan.SourceWidth < 1 || plan.SourceHeight < 1 || plan.ExpectedWidth < 1 || plan.ExpectedHeight < 1 {
		return false
	}
	// The expected picture is the derived frame (Derived2DFrameSize) fitted
	// into the plan's box by FFmpeg's aspect-keeping scale, as a size the
	// scale reproduces when it is given that size (Derived2DOutputSize). The
	// delivery renders exactly that size and checks its output against it.
	width, height, ok := Derived2DFrameSize(plan.SourceWidth, plan.SourceHeight, presentation)
	if !ok || width < 1 || height < 1 {
		return false
	}
	plan.ExpectedWidth, plan.ExpectedHeight = Derived2DOutputSize(width, height, plan.ExpectedWidth, plan.ExpectedHeight)
	return plan.ExpectedWidth > 0 && plan.ExpectedHeight > 0
}

func evenDimension(value int64) int64 {
	if value%2 != 0 {
		value--
	}
	return value
}

func Resolve(source Source, client Client) (Plan, bool) {
	if !validClient(client) || strings.TrimSpace(source.VideoCodec) == "" || source.Width < 0 || source.Height < 0 ||
		source.Bitrate < 0 {
		return Plan{}, false
	}
	maxWidth := minLimit(client.MaxWidth, client.PolicyMaxWidth)
	maxHeight := minLimit(client.MaxHeight, client.PolicyMaxHeight)
	maxBitrate := minLimit(client.MaxBitrate, client.PolicyMaxBitrate)
	plan := Plan{
		Video:         Stream{Action: ActionCopy, SourceCodec: normalize(source.VideoCodec), OutputCodec: normalize(source.VideoCodec)},
		Audio:         Stream{Action: ActionOmit, SourceCodec: normalize(source.AudioCodec)},
		Subtitle:      Stream{Action: ActionOmit, SourceCodec: normalize(source.SubtitleCodec)},
		HDRFormat:     normalize(source.HDRFormat),
		ExpectedWidth: minPositive(source.Width, maxWidth), ExpectedHeight: minPositive(source.Height, maxHeight),
		ExpectedBitrate: minPositive(source.Bitrate, maxBitrate),
		SourceWidth:     source.Width, SourceHeight: source.Height,
	}
	if plan.Audio.SourceCodec != "" {
		plan.Audio.Action, plan.Audio.OutputCodec = ActionCopy, plan.Audio.SourceCodec
	}
	if plan.Subtitle.SourceCodec != "" {
		plan.Subtitle.Action, plan.Subtitle.OutputCodec = ActionCopy, plan.Subtitle.SourceCodec
	}

	videoReasons := videoConversionReasons(source, client)
	if plan.HDRFormat != "" && plan.HDRFormat != "sdr" && !hdrPlayable(source, client, plan.HDRFormat) {
		plan.ToneMapHDR = true
		videoReasons = append(videoReasons, ReasonHDRUnsupported, "hdr_tone_map_required")
	}
	videoCompatible := len(videoReasons) == 0
	audioCompatible := plan.Audio.SourceCodec == "" || contains(client.AudioCodecs, plan.Audio.SourceCodec)
	// An audio-only conversion stays within the budget: the AAC gets what the
	// copied video leaves. Copied video that leaves less than the smallest
	// useful AAC bitrate is converted too, for the budget.
	if videoCompatible && !audioCompatible && maxBitrate > 0 &&
		maxBitrate-copiedVideoBitrate(source) < minimumAudioBitrate {
		videoReasons = append(videoReasons, budgetReason(client))
		videoCompatible = false
	}
	subtitleCompatible := plan.Subtitle.SourceCodec == "" || contains(client.SubtitleFormats, plan.Subtitle.SourceCodec)
	containerCompatible := containsAliases(client.Containers, source.Container)

	if videoCompatible && audioCompatible && subtitleCompatible {
		if containerCompatible {
			plan.Intent = IntentDirect
			plan.ReasonCodes = append(plan.ReasonCodes, "all_streams_compatible")
			retainCopiedFrame(&plan, source)
			return plan, true
		}
		if client.AllowRemux && len(client.Containers) > 0 {
			plan.Intent = IntentRemux
			plan.ReasonCodes = append(plan.ReasonCodes, ReasonContainerUnsupported, "container_requires_remux")
			retainCopiedFrame(&plan, source)
			return plan, true
		}
		if !client.AllowTranscode {
			return Plan{}, false
		}
		// Packaging rewrites the container anyway; nothing is re-encoded.
		plan.Intent = IntentTranscode
		plan.ReasonCodes = append(plan.ReasonCodes, ReasonContainerUnsupported)
		retainCopiedFrame(&plan, source)
		return plan, true
	}
	if !client.AllowTranscode {
		return Plan{}, false
	}
	plan.Intent = IntentTranscode
	if !videoCompatible {
		outputCodec := preferredVideoCodec(client.VideoCodecs)
		if outputCodec == "" {
			return Plan{}, false
		}
		plan.Video.Action, plan.Video.OutputCodec = ActionTranscode, outputCodec
		plan.ReasonCodes = append(plan.ReasonCodes, videoReasons...)
		if contains(videoReasons, ReasonFrameRateExceedsClient) {
			plan.ExpectedFrameRate = client.MaxFrameRate
		}
	}
	if !audioCompatible {
		if !contains(client.AudioCodecs, "aac") {
			return Plan{}, false
		}
		plan.Audio.Action, plan.Audio.OutputCodec = ActionTranscode, "aac"
		plan.ReasonCodes = append(plan.ReasonCodes, ReasonAudioConversionRequired)
		if plan.Video.Action == ActionCopy && maxBitrate > 0 {
			plan.BitrateBudget = maxBitrate
			plan.ExpectedAudioBitrate = min(audioBitrateAllowance, maxBitrate-copiedVideoBitrate(source))
		}
	}
	if !subtitleCompatible {
		if contains(client.SubtitleFormats, "webvtt") {
			plan.Subtitle.Action, plan.Subtitle.OutputCodec = ActionTranscode, "webvtt"
			plan.ReasonCodes = append(plan.ReasonCodes, ReasonSubtitleConversionRequired)
		} else {
			plan.Subtitle.Action, plan.Subtitle.OutputCodec = ActionOmit, ""
			plan.ReasonCodes = append(plan.ReasonCodes, ReasonSubtitleOmitted)
		}
	}
	if plan.Video.Action == ActionTranscode {
		// Projection conversion fits its post-crop frame inside this box in
		// ApplyDerived2DEnvelope; ordinary conversion scales the whole canvas
		// without stretching it.
		boxWidth, boxHeight := maxWidth, maxHeight
		if boxWidth < 1 {
			boxWidth = math.MaxInt32
		}
		if boxHeight < 1 {
			boxHeight = math.MaxInt32
		}
		if client.ForceVideoTranscode {
			plan.ExpectedWidth, plan.ExpectedHeight = minPositive(source.Width, boxWidth), minPositive(source.Height, boxHeight)
		} else if source.Width > 0 && source.Height > 0 {
			scale := math.Min(1, math.Min(float64(boxWidth)/float64(source.Width), float64(boxHeight)/float64(source.Height)))
			plan.ExpectedWidth = evenDimension(int64(math.Floor(float64(source.Width) * scale)))
			plan.ExpectedHeight = evenDimension(int64(math.Floor(float64(source.Height) * scale)))
		}
		// The budget is the delivered total: the video gets what the audio
		// leaves. The original audio track is kept whenever the client lists
		// its codec; only a known bitrate that leaves the video less than its
		// minimum converts it to AAC. An unknown bitrate is copied with a
		// reservation, and the package check measures the real total.
		audioBitrate := plannedAudioBitrate(plan.Audio, source.AudioBitrate, maxBitrate)
		if maxBitrate > 0 && plan.Audio.Action == ActionCopy && source.AudioBitrate > 0 &&
			source.AudioBitrate+minimumVideoBitrate(maxBitrate) > maxBitrate {
			if !contains(client.AudioCodecs, "aac") {
				// No plan fits: never one that is revoked at once.
				return Plan{ReasonCodes: []string{budgetReason(client)}}, false
			}
			plan.Audio.Action, plan.Audio.OutputCodec = ActionTranscode, "aac"
			plan.ReasonCodes = append(plan.ReasonCodes, ReasonAudioConversionRequired, budgetReason(client))
			audioBitrate = plannedAudioBitrate(plan.Audio, 0, maxBitrate)
		}
		plan.ExpectedAudioBitrate = audioBitrate
		if maxBitrate > 0 {
			plan.BitrateBudget = maxBitrate
			videoBudget := max(maxBitrate-audioBitrate, minimumVideoBitrate(maxBitrate))
			plan.ExpectedBitrate = minPositive(source.Bitrate, videoBudget)
			if plan.ExpectedBitrate <= 0 {
				plan.ExpectedBitrate = videoBudget
			}
		}
		if plan.Video.OutputCodec == "h264" {
			ceiling := h264CeilingFor(client.MaxH264Level)
			fitH264(&plan, ceiling, outputFrameRate(plan, source.FrameRate))
			plan.LevelCeiling = h264Levels[ceiling].name
		}
		if source.Width > 0 && source.Height > 0 && (plan.ExpectedWidth < 2 || plan.ExpectedHeight < 2) {
			return Plan{}, false
		}
	}
	retainCopiedFrame(&plan, source)
	return plan, true
}

// videoConversionReasons lists why the source video cannot be copied for
// client, in a fixed order. It is empty when a copy is playable.
func videoConversionReasons(source Source, client Client) []string {
	var reasons []string
	if client.ForceVideoTranscode {
		reason := client.ForceVideoReason
		if reason == "" {
			reason = ReasonProjectionConversion
		}
		reasons = append(reasons, reason)
	}
	if client.RejectVideoCopy != "" {
		reasons = append(reasons, client.RejectVideoCopy)
	}
	if !contains(client.VideoCodecs, source.VideoCodec) {
		reasons = append(reasons, ReasonVideoCodecUnsupported)
	}
	if !client.IgnoreFrameSize {
		if !within(source.Width, client.MaxWidth) || !within(source.Height, client.MaxHeight) {
			reasons = append(reasons, ReasonResolutionExceedsClient)
		} else if !within(source.Width, client.PolicyMaxWidth) || !within(source.Height, client.PolicyMaxHeight) {
			reasons = append(reasons, ReasonResolutionExceedsPolicy)
		}
	}
	// A 59.94 source plays on a 60 Hz limit; only a clear excess counts.
	if client.MaxFrameRate > 0 && source.FrameRate > client.MaxFrameRate+0.5 {
		reasons = append(reasons, ReasonFrameRateExceedsClient)
	}
	if !within(source.Bitrate, client.MaxBitrate) {
		reasons = append(reasons, ReasonBitrateExceedsClient)
	} else if !within(source.Bitrate, client.PolicyMaxBitrate) {
		reasons = append(reasons, ReasonBitrateExceedsPolicy)
	}
	return reasons
}

// audioBitrateAllowance is the budget for audio converted to AAC, and
// minimumAudioBitrate the least an AAC conversion is given.
const (
	audioBitrateAllowance int64 = 640_000
	minimumAudioBitrate   int64 = 64_000
)

// copiedVideoBitrate is the bitrate a copied video adds: the container
// bitrate less the inspected audio, or all of it when the audio's is unknown
// (the larger, safe reading); a quarter of nothing is unknown.
func copiedVideoBitrate(source Source) int64 {
	if source.Bitrate <= 0 {
		return 0
	}
	if source.AudioBitrate > 0 && source.AudioBitrate < source.Bitrate {
		return source.Bitrate - source.AudioBitrate
	}
	return source.Bitrate
}

// copiedAudioBitrate is a conservative bitrate for copied audio whose
// inspection has none: each codec's practical maximum.
func copiedAudioBitrate(codec string) int64 {
	switch normalize(codec) {
	case "truehd", "mlp":
		return 18_000_000
	case "dts":
		return 24_500_000
	case "eac3":
		return 6_144_000
	case "ac3":
		return 640_000
	case "flac", "alac":
		return 9_216_000
	case "aac", "opus", "vorbis":
		return 640_000
	case "mp3", "mp2":
		return 384_000
	default:
		if strings.HasPrefix(normalize(codec), "pcm") {
			return 9_216_000
		}
		return 1_536_000
	}
}

// plannedAudioBitrate is what a plan's audio adds to the delivered total: a
// copied track's known bitrate, else a reservation (the codec's practical
// maximum, at most a quarter of the budget); a conversion's allowance.
func plannedAudioBitrate(audio Stream, sourceBitrate, budget int64) int64 {
	limit := func(value int64) int64 {
		if budget > 0 {
			return min(value, budget/4)
		}
		return value
	}
	switch audio.Action {
	case ActionCopy:
		if sourceBitrate > 0 {
			return sourceBitrate
		}
		return limit(copiedAudioBitrate(audio.SourceCodec))
	case ActionTranscode:
		return limit(audioBitrateAllowance)
	default:
		return 0
	}
}

// minimumVideoBitrate is the least a conversion's video may get: 1 Mbps, or
// half of a smaller budget.
func minimumVideoBitrate(budget int64) int64 {
	return min(int64(1_000_000), budget/2)
}

// budgetReason names whose bitrate limit a plan could not fit.
func budgetReason(client Client) string {
	if client.PolicyMaxBitrate > 0 && (client.MaxBitrate <= 0 || client.PolicyMaxBitrate <= client.MaxBitrate) {
		return ReasonBitrateExceedsPolicy
	}
	return ReasonBitrateExceedsClient
}

// BudgetExceeded reports whether a rejected plan failed only because no
// track mix fits the bitrate limit.
func BudgetExceeded(plan Plan) bool {
	return contains(plan.ReasonCodes, ReasonBitrateExceedsPolicy) ||
		contains(plan.ReasonCodes, ReasonBitrateExceedsClient)
}

// DeliveredBitrateLimit is the most a packaged conversion's measured total
// may be: the budget (video and audio, real copied audio included), else the
// planned video and audio. Zero is no limit. Packages get 25% headroom.
func DeliveredBitrateLimit(plan Plan) int64 {
	if plan.BitrateBudget > 0 {
		return plan.BitrateBudget
	}
	if plan.ExpectedBitrate > 0 {
		return plan.ExpectedBitrate + max(plan.ExpectedAudioBitrate, 0)
	}
	return 0
}

// outputFrameRate is the frame rate a conversion is encoded at: a client
// limit, else the source's, else 60 when unknown.
func outputFrameRate(plan Plan, sourceFrameRate float64) float64 {
	if plan.ExpectedFrameRate > 0 {
		return plan.ExpectedFrameRate
	}
	if sourceFrameRate > 0 {
		return sourceFrameRate
	}
	return 60
}

// h264Level is one H.264 level's limits (ITU-T H.264 Table A-1, High
// profile bitrate) plus the largest side decoders of that class accept.
type h264Level struct {
	name               string
	maxFrameBlocks     int64
	maxBlocksPerSecond int64
	maxBitrate         int64
	maxSide            int64
}

var h264Levels = map[int64]h264Level{
	10: {"1.0", 99, 1_485, 80_000, 448},
	11: {"1.1", 396, 3_000, 240_000, 896},
	12: {"1.2", 396, 6_000, 480_000, 896},
	13: {"1.3", 396, 11_880, 960_000, 896},
	20: {"2.0", 396, 11_880, 2_500_000, 896},
	21: {"2.1", 792, 19_800, 5_000_000, 1264},
	22: {"2.2", 1_620, 20_250, 5_000_000, 1808},
	30: {"3.0", 1_620, 40_500, 12_500_000, 1808},
	31: {"3.1", 3_600, 108_000, 17_500_000, 2704},
	32: {"3.2", 5_120, 216_000, 25_000_000, 3232},
	40: {"4.0", 8192, 245_760, 25_000_000, 4096},
	41: {"4.1", 8192, 245_760, 62_500_000, 4096},
	42: {"4.2", 8704, 522_240, 62_500_000, 4096},
	50: {"5.0", 22_080, 589_824, 168_750_000, 4096},
	51: {"5.1", 36_864, 983_040, 300_000_000, 4096},
	52: {"5.2", 36_864, 2_073_600, 300_000_000, 4096},
	60: {"6.0", 139_264, 4_177_920, 300_000_000, 8192},
	61: {"6.1", 139_264, 8_355_840, 600_000_000, 8192},
	62: {"6.2", 139_264, 16_711_680, 1_000_000_000, 8192},
}

func levelKey(name string) int64 {
	for key, level := range h264Levels {
		if level.name == name {
			return key
		}
	}
	return 0
}

// h264LevelKeys are the table's levels, lowest first.
var h264LevelKeys = func() []int64 {
	keys := make([]int64, 0, len(h264Levels))
	for key := range h264Levels {
		keys = append(keys, key)
	}
	sort.Slice(keys, func(left, right int) bool { return keys[left] < keys[right] })
	return keys
}()

// h264CeilingFor is the highest level a conversion may use: the declared
// level (the table level at or below it, never rounded up), else 5.2, which
// every H.264 hardware decoder Velvet targets plays. Nothing infers more. A
// value below 10 is no level_idc (those start at 1.0 = 10) and counts as
// undeclared.
func h264CeilingFor(declared int64) int64 {
	if declared < 10 {
		return 52
	}
	ceiling := h264LevelKeys[0]
	for _, key := range h264LevelKeys {
		if key <= declared {
			ceiling = key
		}
	}
	return ceiling
}

func (level h264Level) fits(width, height int64, frameRate float64) bool {
	blocks := ((width + 15) / 16) * ((height + 15) / 16)
	return max(width, height) <= level.maxSide && blocks <= level.maxFrameBlocks &&
		float64(blocks)*frameRate <= float64(level.maxBlocksPerSecond)
}

// fitH264 scales a conversion into the ceiling level and encodes it at the
// lowest level that holds its frame, frame rate and bitrate, so a small
// conversion is never tagged with a level a strict decoder refuses.
func fitH264(plan *Plan, ceiling int64, frameRate float64) {
	level := h264Levels[ceiling]
	plan.ExpectedWidth, plan.ExpectedHeight = level.envelope(plan.ExpectedWidth, plan.ExpectedHeight, frameRate)
	if plan.ExpectedBitrate > level.maxBitrate {
		plan.ExpectedBitrate = level.maxBitrate
	}
	plan.OutputLevel = level.name
	for _, key := range h264LevelKeys {
		candidate := h264Levels[key]
		if key > ceiling {
			break
		}
		if candidate.fits(plan.ExpectedWidth, plan.ExpectedHeight, frameRate) &&
			plan.ExpectedBitrate <= candidate.maxBitrate {
			plan.OutputLevel = candidate.name
			return
		}
	}
}

// FitH264Level keeps an H.264 conversion at or below maxLevel (level_idc),
// scaling it into that level's envelope. A hardware encoder takes levels
// only up to 5.2, so its conversions are fitted there rather than tagged
// with a level it cannot name.
func FitH264Level(plan *Plan, maxLevel int64, sourceFrameRate float64) {
	if plan == nil || plan.Video.Action != ActionTranscode || normalize(plan.Video.OutputCodec) != "h264" ||
		levelKey(plan.OutputLevel) <= maxLevel {
		return
	}
	fitH264(plan, h264CeilingFor(maxLevel), outputFrameRate(*plan, sourceFrameRate))
}

// envelope fits a frame inside the level at frameRate without stretching it.
func (level h264Level) envelope(width, height int64, frameRate float64) (int64, int64) {
	if width < 1 || height < 1 {
		return width, height
	}
	fits := func(w, h int64) bool { return level.fits(w, h, frameRate) }
	if fits(width, height) {
		return width, height
	}
	blocks := float64((width+15)/16) * float64((height+15)/16)
	scale := math.Min(float64(level.maxSide)/float64(max(width, height)),
		math.Min(math.Sqrt(float64(level.maxFrameBlocks)/blocks),
			math.Sqrt(float64(level.maxBlocksPerSecond)/(blocks*frameRate))))
	for range 200 {
		w := evenDimension(int64(math.Floor(float64(width) * scale)))
		h := evenDimension(int64(math.Floor(float64(height) * scale)))
		if fits(w, h) {
			return w, h
		}
		scale *= 0.995
	}
	return 0, 0
}

// LiveOutputLimits is what a live conversion adds to its FFmpeg command for
// the plan's frame-rate limit, H.264 profile and level. Frames in system
// memory take an fps filter; a VAAPI graph keeps its frames on the device,
// so it takes the output rate (-r) instead. Each encoder takes the level in
// its own form (H264LevelArgument); a level it cannot take is never sent
// (FitHardwareLevel moves such a plan first).
func LiveOutputLimits(plan Plan, backend string) (string, []string) {
	return LiveOutputLimitsFor(plan, backend, normalize(backend) == "vaapi")
}

// LiveOutputLimitsFor is LiveOutputLimits for a graph whose frames reach the
// encoder on the GPU (gpuFrames): the fps filter cannot take them, so the
// output rate (-r) bounds the frame rate instead, on every vendor.
func LiveOutputLimitsFor(plan Plan, backend string, gpuFrames bool) (string, []string) {
	if plan.Video.Action != ActionTranscode {
		return "", nil
	}
	filter := ""
	var arguments []string
	if plan.ExpectedFrameRate > 0 {
		rate := strconv.FormatFloat(plan.ExpectedFrameRate, 'f', -1, 64)
		if gpuFrames {
			arguments = append(arguments, "-r", rate)
		} else {
			filter = "fps=" + rate
		}
	}
	key := levelKey(plan.OutputLevel)
	if normalize(plan.Video.OutputCodec) != "h264" || key == 0 {
		return filter, arguments
	}
	// High profile: the bitrate is bounded by High-profile limits, and
	// VideoToolbox would otherwise choose Main or Baseline. Software output
	// is 8-bit 4:2:0, which High covers.
	arguments = append(arguments, "-profile:v", "high")
	if isSoftwareBackend(backend) {
		arguments = append(arguments, "-pix_fmt", "yuv420p")
	}
	if level, ok := H264LevelArgument(backend, key); ok {
		arguments = append(arguments, "-level:v", level)
	}
	return filter, arguments
}

func isSoftwareBackend(backend string) bool {
	switch normalize(backend) {
	case "", "software", "libx264":
		return true
	}
	return false
}

// videoToolboxLevels are the levels h264_videotoolbox names (1.3 is
// Baseline-only, so it is not used with High).
var videoToolboxLevels = map[int64]string{30: "3.0", 31: "3.1", 32: "3.2", 40: "4.0", 41: "4.1", 42: "4.2",
	50: "5.0", 51: "5.1", 52: "5.2"}

// H264LevelArgument is level_idc key in the form backend's encoder parses
// (FFmpeg sources): libx264 and NVENC take the name ("5.2"), QSV the
// integer level_idc ("52"), as does v4l2m2m (avctx->level), AMF the name
// ("5.2"), VAAPI its named constants ("4" for 4.0, "5.1"),
// VideoToolbox its names for 3.0 to 5.2. False means the encoder has no
// value for that level.
func H264LevelArgument(backend string, key int64) (string, bool) {
	level, ok := h264Levels[key]
	if !ok {
		return "", false
	}
	switch normalize(backend) {
	case "", "software", "libx264":
		return level.name, true
	case "nvidia", "cuda", "nvenc":
		return level.name, true
	case "qsv", "v4l2m2m":
		return strconv.FormatInt(key, 10), true
	case "amf", "d3d11va":
		return level.name, true
	case "vaapi":
		return strings.TrimSuffix(level.name, ".0"), true
	case "videotoolbox":
		name, supported := videoToolboxLevels[key]
		return name, supported
	default:
		return "", false
	}
}

// FitHardwareLevel prepares a plan for a hardware encoder: within level
// 5.2 (scaled into it), and at a level the encoder can be told, using the
// next level it names that is still within the client's ceiling. False
// means this encoder cannot produce the plan; encode it in software.
func FitHardwareLevel(plan *Plan, backend string, declaredCeiling int64, sourceFrameRate float64) bool {
	if plan == nil || plan.Video.Action != ActionTranscode || normalize(plan.Video.OutputCodec) != "h264" {
		return true
	}
	FitH264Level(plan, 52, sourceFrameRate)
	key := levelKey(plan.OutputLevel)
	if _, ok := H264LevelArgument(backend, key); ok {
		return true
	}
	ceiling := h264CeilingFor(declaredCeiling)
	for _, candidate := range h264LevelKeys {
		if candidate < key || candidate > ceiling || candidate > 52 {
			continue
		}
		if _, ok := H264LevelArgument(backend, candidate); ok {
			// A stream that fits a level fits every higher one.
			plan.OutputLevel = h264Levels[candidate].name
			return true
		}
	}
	return false
}

// OutputLevelWithin reports whether a packaged H.264 conversion's measured
// level_idc stays within the client's ceiling. A copy passes.
//
// When a ceiling applies, a stream whose level could not be measured fails
// too: an unproven level is not a pass.
func OutputLevelWithin(plan Plan, measured int64) bool {
	if plan.Video.Action != ActionTranscode || normalize(plan.Video.OutputCodec) != "h264" {
		return true
	}
	ceiling := levelKey(plan.LevelCeiling)
	if ceiling == 0 {
		ceiling = levelKey(plan.OutputLevel)
	}
	return ceiling == 0 || measured > 0 && measured <= ceiling
}

// BudgetReason is the reason a plan rejected only for its bitrate limit
// names (bitrate_exceeds_client or bitrate_exceeds_policy); empty otherwise.
func BudgetReason(plan Plan) string {
	for _, reason := range plan.ReasonCodes {
		if reason == ReasonBitrateExceedsClient || reason == ReasonBitrateExceedsPolicy {
			return reason
		}
	}
	return ""
}

// minLimit is the tighter of two optional limits; zero is no limit.
func minLimit(left, right int64) int64 {
	if left < 1 {
		return max(right, 0)
	}
	if right < 1 || left <= right {
		return left
	}
	return right
}

// Copy does not scale. A smaller client display cap must not become the
// expected output size, or the packaged source frame fails validation.
func retainCopiedFrame(plan *Plan, source Source) {
	if plan.Video.Action != ActionCopy {
		return
	}
	if source.Width > 0 {
		plan.ExpectedWidth = source.Width
	}
	if source.Height > 0 {
		plan.ExpectedHeight = source.Height
	}
}

func minPositive(value, limit int64) int64 {
	if value <= 0 || limit <= 0 || value <= limit {
		return value
	}
	return limit
}

func validClient(client Client) bool {
	if client.MaxWidth < 0 || client.MaxWidth > 32768 || client.MaxHeight < 0 || client.MaxHeight > 32768 ||
		client.MaxBitrate < 0 || client.MaxBitrate > 1_000_000_000_000 || client.MaxFrameRate < 0 ||
		client.MaxFrameRate > 1000 || math.IsNaN(client.MaxFrameRate) || client.PolicyMaxWidth < 0 ||
		client.PolicyMaxHeight < 0 || client.PolicyMaxBitrate < 0 || client.MaxH264Level < 0 ||
		client.MaxH264Level > 62 || len(client.Containers) > 64 ||
		len(client.VideoCodecs) > 64 || len(client.AudioCodecs) > 64 || len(client.SubtitleFormats) > 64 ||
		len(client.HDRFormats) > 32 {
		return false
	}
	for _, values := range [][]string{client.Containers, client.VideoCodecs, client.AudioCodecs,
		client.SubtitleFormats, client.HDRFormats} {
		seen := make(map[string]struct{}, len(values))
		for _, value := range values {
			value = normalize(value)
			if value == "" || len(value) > 160 {
				return false
			}
			if _, duplicate := seen[value]; duplicate {
				return false
			}
			seen[value] = struct{}{}
		}
	}
	return true
}

func preferredVideoCodec(codecs []string) string {
	if contains(codecs, "h264") {
		return "h264"
	}
	return ""
}

func contains(values []string, wanted string) bool {
	wanted = normalize(wanted)
	for _, value := range values {
		if normalize(value) == wanted {
			return true
		}
	}
	return false
}

func containsAliases(values []string, aliases string) bool {
	for _, alias := range strings.Split(aliases, ",") {
		if contains(values, alias) {
			return true
		}
	}
	return false
}

func within(value, maximum int64) bool {
	return value <= 0 || maximum <= 0 || value <= maximum
}

func normalize(value string) string { return strings.ToLower(strings.TrimSpace(value)) }
