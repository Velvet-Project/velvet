package transcode

import (
	"math"
	"slices"
	"strconv"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/hwgraph"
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
	ReasonHEVCLevelExceedsClient         = "hevc_level_exceeds_client"
	ReasonResolutionExceedsClient        = "resolution_exceeds_client"
	ReasonResolutionExceedsPolicy        = "resolution_exceeds_policy"
	ReasonTranscodeResolutionLimited     = "transcode_resolution_limited"
	ReasonFrameRateExceedsClient         = "frame_rate_exceeds_client"
	ReasonBitrateExceedsClient           = "bitrate_exceeds_client"
	ReasonBitrateExceedsPolicy           = "bitrate_exceeds_policy"
	ReasonContainerUnsupported           = "container_unsupported"
	ReasonHDRUnsupported                 = "hdr_unsupported"
	ReasonDolbyVisionUnsupported         = "dolby_vision_unsupported"
	// ReasonDolbyVisionBaseLayer notes that the Dolby Vision layer is dropped and the base layer plays.
	ReasonDolbyVisionBaseLayer       = "dolby_vision_base_layer"
	ReasonProjectionConversion       = "projection_conversion"
	ReasonEyeConversion              = "eye_conversion"
	ReasonClientRequested            = "client_requested"
	ReasonAudioConversionRequired    = "audio_conversion_required"
	ReasonSubtitleConversionRequired = "subtitle_conversion_required"
	ReasonSubtitleOmitted            = "subtitle_omitted"
	// ReasonAudioStreamSelected: the client picked an audio stream other than the file's first.
	ReasonAudioStreamSelected = "audio_stream_selected"
)

// The output codecs a video conversion encodes; software encodes H.264 only.
const (
	CodecH264 = "h264"
	CodecHEVC = "hevc"
)

// ProbeHEVCHDR keys a device's Main10 HDR capability probe; it is never an output codec.
const ProbeHEVCHDR = "hevc_hdr"

// DecisionReason reports whether code explains why a plan is not direct, as
// opposed to a code that only describes the chosen path.
func DecisionReason(code string) bool {
	switch code {
	case ReasonVideoCodecUnsupported, ReasonVideoProfileOrLevelUnsupported, ReasonHEVCLevelExceedsClient, ReasonResolutionExceedsClient,
		ReasonResolutionExceedsPolicy, ReasonTranscodeResolutionLimited, ReasonFrameRateExceedsClient, ReasonBitrateExceedsClient,
		ReasonBitrateExceedsPolicy, ReasonContainerUnsupported, ReasonHDRUnsupported, ReasonDolbyVisionUnsupported, ReasonProjectionConversion,
		ReasonEyeConversion, ReasonClientRequested, ReasonAudioConversionRequired,
		ReasonSubtitleConversionRequired, ReasonSubtitleOmitted, ReasonAudioStreamSelected:
		return true
	}
	return false
}

type Source struct {
	Container, VideoCodec, AudioCodec, SubtitleCodec, HDRFormat string
	Width, Height, Bitrate                                      int64
	// FrameRate is frames per second; zero is unknown.
	FrameRate float64
	// NominalFrameRate is the rate a variable frame rate file reaches; zero is unknown.
	NominalFrameRate float64
	// AudioBitrate is the first audio stream's bitrate; zero is unknown.
	AudioBitrate int64
	// DolbyVisionProfile is the inspected Dolby Vision profile; -1 or 0 when
	// the source is not Dolby Vision or the profile is unknown.
	DolbyVisionProfile int64
	// DolbyVisionCompatibility is the base layer's signal id (1 and 6 HDR10, 2 SDR, 4 HLG); -1 or 0 is none or unknown.
	DolbyVisionCompatibility int64
	// Transfer is the inspected transfer characteristic (smpte2084, arib-std-b67, bt709); empty is unknown.
	Transfer string
	// AudioStreamSelected: AudioCodec and AudioBitrate are a picked stream other
	// than the first, which a player of the file would not play: no direct play.
	AudioStreamSelected bool
}

// The Dolby Vision values a client lists in HDRFormats; a bare DolbyVision covers only safe base layers.
const (
	DolbyVision          = "dolby_vision"
	DolbyVisionProfile5  = "dolby_vision_5"
	DolbyVisionProfile7  = "dolby_vision_7"
	DolbyVisionProfile8  = "dolby_vision_8"
	DolbyVisionProfile10 = "dolby_vision_10"
)

// Client limits of zero are unknown, never a reason to transcode: unknown
// means try direct. Policy limits are the server's own and are kept
// apart so a plan can say which side set the limit.
type Client struct {
	Containers, VideoCodecs, AudioCodecs, SubtitleFormats, HDRFormats []string
	MaxWidth, MaxHeight, MaxBitrate                                   int64
	MaxFrameRate                                                      float64
	PolicyMaxWidth, PolicyMaxHeight, PolicyMaxBitrate                 int64
	// MaxTranscodeWidth and MaxTranscodeHeight bound a video conversion only (client policy); zero is no limit.
	MaxTranscodeWidth, MaxTranscodeHeight int64
	// NetworkTranscodeWidth and NetworkTranscodeHeight bound conversions independently of policy.
	NetworkTranscodeWidth, NetworkTranscodeHeight int64
	// MaxH264Level is the highest H.264 level the client decodes, as
	// level_idc (52 is 5.2). Zero is unknown and means 5.2; only a declared
	// level above it allows a larger conversion.
	MaxH264Level int64
	// MaxHEVCLevel bounds HEVC copies and conversions to the client's Main-tier level times 10; below 10 leaves copies unrestricted and defaults conversions to 5.1.
	MaxHEVCLevel int64
	// HEVCClass limits HEVC output to the GPU's proven size class.
	HEVCClass hwgraph.HEVCClass
	// HEVCHDR is the client's hevcHdr: it decodes HEVC Main10 and presents HDR10/HLG from it.
	HEVCHDR bool
	// HEVCHDRClass is the largest frame the selected local GPU proved it encodes as HEVC Main10 in real time.
	HEVCHDRClass               hwgraph.HEVCClass
	AllowRemux, AllowTranscode bool
	// HDRBlocked lists formats this device reported as "colors look wrong"; they are never delivered.
	HDRBlocked []string
	// ForceVideoTranscode is a presentation conversion (derived 2D). Its
	// output envelope is applied after the crop, so Resolve does not scale it.
	ForceVideoTranscode bool
	ForceVideoReason    string
	// RejectVideoCopy names why this client cannot use a copy of the source
	// video (a reported or remembered direct-play failure). The video is
	// converted inside the normal output envelope.
	RejectVideoCopy string
	// IgnoreFrameSize bypasses the client's display and policy dimensions for copying video.
	IgnoreFrameSize bool
}

type Stream struct {
	Action      Action `json:"action"`
	SourceCodec string `json:"sourceCodec"`
	OutputCodec string `json:"outputCodec"`
}

type Plan struct {
	Intent     Intent `json:"intent"`
	Video      Stream `json:"video"`
	Audio      Stream `json:"audio"`
	Subtitle   Stream `json:"subtitle"`
	HDRFormat  string `json:"hdrFormat"`
	ToneMapHDR bool   `json:"toneMapHdr"`
	// DeliveredHDRFormat is what reaches the client: hdr10, hlg, dolby_vision or sdr.
	DeliveredHDRFormat string `json:"deliveredHdrFormat,omitempty"`
	// OutputHDR is the Main10 HDR format a re-encode keeps (hdr10 or hlg); empty for SDR output.
	OutputHDR string `json:"outputHdr,omitempty"`
	// ColorWarning means the delivered picture's colors are known to be wrong (Dolby Vision without a base layer).
	ColorWarning bool `json:"colorWarning,omitempty"`
	// AudioStreamIndex is the source audio stream delivered (FFmpeg's 0:a:n).
	AudioStreamIndex int64 `json:"audioStreamIndex,omitempty"`
	// StripDolbyVision copies the video without its Dolby Vision layer, so the base layer plays.
	StripDolbyVision bool `json:"stripDolbyVision,omitempty"`
	// DolbyVisionProfile and DolbyVisionCompatibility pick the copy's filters and sample entry.
	DolbyVisionProfile       int64    `json:"dolbyVisionProfile,omitempty"`
	DolbyVisionCompatibility int64    `json:"dolbyVisionCompatibility,omitempty"`
	ReasonCodes              []string `json:"reasonCodes"`
	ExpectedWidth            int64    `json:"expectedWidth,omitempty"`
	ExpectedHeight           int64    `json:"expectedHeight,omitempty"`
	ExpectedBitrate          int64    `json:"expectedBitrate,omitempty"`
	ExpectedDurationMS       int64    `json:"expectedDurationMs,omitempty"`
	ExpectedFrameRate        float64  `json:"expectedFrameRate,omitempty"`
	// SourceFrameRate keeps the HEVC probe check possible after the plan is stored for delivery.
	SourceFrameRate float64 `json:"sourceFrameRate,omitempty"`
	// ExpectedAudioBitrate is the audio allowance inside the bitrate budget;
	// ExpectedBitrate is the video target, so the two sum to the delivered
	// total.
	ExpectedAudioBitrate int64 `json:"expectedAudioBitrate,omitempty"`
	// OutputLevel is the output codec's level a conversion fits and is encoded at;
	// LevelCeiling is the highest the client decodes.
	OutputLevel  string `json:"outputLevel,omitempty"`
	LevelCeiling string `json:"levelCeiling,omitempty"`
	// H264FallbackLevel preserves the client's H.264 limit in a stored HEVC conversion.
	H264FallbackLevel int64 `json:"h264FallbackLevel,omitempty"`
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
	// uncappedDerivedWidth and uncappedDerivedHeight describe the codec-fitted canvas before transcode policy limits.
	uncappedDerivedWidth, uncappedDerivedHeight int64
	derivedHeightLimit                          int64
	derivedNetworkHeightLimit                   int64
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
	plan.ExpectedWidth, plan.ExpectedHeight = Derived2DOutputSize(width, height,
		plan.ExpectedWidth, MinLimit(plan.ExpectedHeight, plan.derivedHeightLimit))
	if plan.ExpectedWidth < 1 || plan.ExpectedHeight < 1 {
		return false
	}
	if plan.uncappedDerivedWidth > 0 && plan.uncappedDerivedHeight > 0 {
		fullWidth, fullHeight := Derived2DOutputSize(width, height, plan.uncappedDerivedWidth,
			MinLimit(plan.uncappedDerivedHeight, plan.derivedNetworkHeightLimit))
		plan.recordTranscodeResolutionLimit(fullWidth, fullHeight)
		plan.uncappedDerivedWidth, plan.uncappedDerivedHeight = 0, 0
		plan.derivedHeightLimit = 0
		plan.derivedNetworkHeightLimit = 0
	}
	return true
}

// conversionFrame fits the source canvas in a box, or bounds the box for a later derived 2D crop.
func conversionFrame(source Source, boxWidth, boxHeight int64, forced bool) (int64, int64, bool) {
	if boxWidth < 1 {
		boxWidth = math.MaxInt32
	}
	if boxHeight < 1 {
		boxHeight = math.MaxInt32
	}
	if forced {
		return minPositive(source.Width, boxWidth), minPositive(source.Height, boxHeight), true
	}
	if source.Width <= 0 || source.Height <= 0 {
		return 0, 0, false
	}
	scale := math.Min(1, math.Min(float64(boxWidth)/float64(source.Width), float64(boxHeight)/float64(source.Height)))
	return evenDimension(int64(math.Floor(float64(source.Width) * scale))),
		evenDimension(int64(math.Floor(float64(source.Height) * scale))), true
}

func evenDimension(value int64) int64 {
	if value%2 != 0 {
		value--
	}
	return value
}

// CanExtractWebVTT reports whether FFmpeg can decode a subtitle stream as
// text. Bitmap subtitles such as PGS would require OCR. Treat new, unknown
// formats as optional rather than making playback depend on a conversion.
func CanExtractWebVTT(codec string) bool {
	switch normalize(codec) {
	case "webvtt", "subrip", "srt", "ass", "ssa", "mov_text", "text", "microdvd",
		"sami", "realtext", "subviewer", "subviewer1", "mpl2", "jacosub", "pjs",
		"vplayer", "stl", "ttml", "eia_608", "hdmv_text_subtitle":
		return true
	}
	return false
}

func Resolve(source Source, client Client) (Plan, bool) {
	if !validClient(client) || strings.TrimSpace(source.VideoCodec) == "" || source.Width < 0 || source.Height < 0 ||
		source.Bitrate < 0 {
		return Plan{}, false
	}
	maxWidth := MinLimit(client.MaxWidth, client.PolicyMaxWidth)
	maxHeight := MinLimit(client.MaxHeight, client.PolicyMaxHeight)
	maxBitrate := MinLimit(client.MaxBitrate, client.PolicyMaxBitrate)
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
	hdr := resolveHDR(source, client)
	plan.DeliveredHDRFormat = hdr.delivered
	if normalize(source.HDRFormat) == DolbyVision {
		plan.DolbyVisionProfile, plan.DolbyVisionCompatibility = source.DolbyVisionProfile, source.DolbyVisionCompatibility
	}
	if hdr.toneMap {
		plan.ToneMapHDR = true
		videoReasons = append(videoReasons, ReasonHDRUnsupported, "hdr_tone_map_required")
	}
	videoCompatible := len(videoReasons) == 0
	audioCompatible := plan.Audio.SourceCodec == "" || contains(client.AudioCodecs, plan.Audio.SourceCodec)
	// A transport or program stream's AAC has a header on every packet, which MP4 segments cannot hold. Without it
	// HE-AAC loses its high tones on Apple devices, so the sound is converted. That holds for a generated MP4 file too,
	// where the copy worked.
	if container := normalize(source.Container); videoCompatible && plan.Audio.SourceCodec == "aac" &&
		(container == "mpegts" || container == "mpeg") {
		audioCompatible = false
	}
	// An audio-only conversion stays within the budget: the AAC gets what the
	// copied video leaves. Copied video that leaves less than the smallest
	// useful AAC bitrate is converted too, for the budget.
	if videoCompatible && !audioCompatible && maxBitrate > 0 &&
		maxBitrate-copiedVideoBitrate(source) < minimumAudioBitrate {
		videoReasons = append(videoReasons, budgetReason(client))
		videoCompatible = false
	}
	keepHDR := ""
	if !videoCompatible && !hdr.toneMap && hdr.delivered != "sdr" {
		// A re-encode keeps HDR only as Main10 on a proven GPU, else it tone-maps; never 8-bit with HDR tags.
		keepHDR = reencodeHDR(source, client, hdr)
		switch {
		case normalize(source.HDRFormat) == DolbyVision && baseLayerFormat(source) == "sdr":
			// An SDR base layer is re-encoded as SDR whatever the client lists; tone-mapping it would distort it.
			hdr = hdrRung{delivered: "sdr"}
		case keepHDR == "" || client.HEVCHDRClass == hwgraph.HEVCNone || !contains(client.VideoCodecs, CodecHEVC):
			keepHDR = ""
			hdr = hdrRung{delivered: "sdr", toneMap: true}
			plan.ToneMapHDR = true
			videoReasons = append(videoReasons, ReasonHDRUnsupported, "hdr_tone_map_required")
		default:
			hdr = hdrRung{delivered: keepHDR}
		}
		plan.DeliveredHDRFormat = hdr.delivered
	}
	if hdr.toneMap && noBaseLayer(source) {
		plan.ColorWarning = true
	}
	if hdr.strip && videoCompatible {
		// Copied video drops its Dolby Vision layer on every path, even when only audio converts.
		plan.StripDolbyVision = true
		plan.ReasonCodes = append(plan.ReasonCodes, ReasonDolbyVisionUnsupported, ReasonDolbyVisionBaseLayer)
	}
	subtitleCompatible := plan.Subtitle.SourceCodec == "" || contains(client.SubtitleFormats, plan.Subtitle.SourceCodec)
	containerCompatible := containsAliases(client.Containers, source.Container)

	direct := videoCompatible && audioCompatible && containerCompatible && !plan.StripDolbyVision && !source.AudioStreamSelected
	// Only native direct play can retain a supported bitmap stream. Packaged
	// captions are always WebVTT, even when video and audio can be copied.
	if plan.Subtitle.SourceCodec != "" && (!direct || !subtitleCompatible) && !CanExtractWebVTT(plan.Subtitle.SourceCodec) {
		plan.Subtitle.Action, plan.Subtitle.OutputCodec = ActionOmit, ""
		plan.ReasonCodes = append(plan.ReasonCodes, ReasonSubtitleOmitted)
		subtitleCompatible = true
	}

	if videoCompatible && audioCompatible && subtitleCompatible {
		if direct {
			plan.Intent = IntentDirect
			if len(plan.ReasonCodes) == 0 {
				plan.ReasonCodes = append(plan.ReasonCodes, "all_streams_compatible")
			}
			retainCopiedFrame(&plan, source)
			return plan, true
		}
		if client.AllowRemux && len(client.Containers) > 0 {
			plan.Intent = IntentRemux
			if !containerCompatible {
				plan.ReasonCodes = append(plan.ReasonCodes, ReasonContainerUnsupported, "container_requires_remux")
			} else if source.AudioStreamSelected {
				plan.ReasonCodes = append(plan.ReasonCodes, ReasonAudioStreamSelected)
			}
			retainCopiedFrame(&plan, source)
			return plan, true
		}
		if !client.AllowTranscode {
			return Plan{}, false
		}
		// Packaging rewrites the container anyway; nothing is re-encoded.
		plan.Intent = IntentTranscode
		if !containerCompatible {
			plan.ReasonCodes = append(plan.ReasonCodes, ReasonContainerUnsupported)
		} else if source.AudioStreamSelected {
			plan.ReasonCodes = append(plan.ReasonCodes, ReasonAudioStreamSelected)
		}
		retainCopiedFrame(&plan, source)
		return plan, true
	}
	if !client.AllowTranscode {
		return Plan{}, false
	}
	plan.Intent = IntentTranscode
	if !videoCompatible {
		outputCodec := preferredVideoCodec(client.VideoCodecs)
		if client.HEVCClass != hwgraph.HEVCNone && contains(client.VideoCodecs, CodecHEVC) {
			outputCodec = CodecHEVC
		}
		if keepHDR != "" {
			outputCodec = CodecHEVC
			plan.OutputHDR = keepHDR
		}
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
		fitVideoConversion(&plan, source, client, maxWidth, maxHeight)
		if source.Width > 0 && source.Height > 0 && (plan.ExpectedWidth < 2 || plan.ExpectedHeight < 2) {
			return Plan{}, false
		}
	}
	retainCopiedFrame(&plan, source)
	return plan, true
}

func fitVideoConversion(plan *Plan, source Source, client Client, maxWidth, maxHeight int64) {
	maxWidth = MinLimit(maxWidth, client.NetworkTranscodeWidth)
	if !client.ForceVideoTranscode {
		maxHeight = MinLimit(maxHeight, client.NetworkTranscodeHeight)
	}
	boxWidth := MinLimit(maxWidth, client.MaxTranscodeWidth)
	boxHeight := maxHeight
	if !client.ForceVideoTranscode {
		boxHeight = MinLimit(maxHeight, client.MaxTranscodeHeight)
	}
	width, height, sized := conversionFrame(source, boxWidth, boxHeight, client.ForceVideoTranscode)
	if sized {
		plan.ExpectedWidth, plan.ExpectedHeight = width, height
	}
	fitConversionCodec(plan, client, source.FrameRate)
	if !sized {
		return
	}
	uncapped := *plan
	if boxWidth != maxWidth || boxHeight != maxHeight {
		fullWidth, fullHeight, _ := conversionFrame(source, maxWidth, maxHeight, client.ForceVideoTranscode)
		if width != fullWidth || height != fullHeight {
			uncapped.ExpectedWidth, uncapped.ExpectedHeight = fullWidth, fullHeight
			fitConversionCodec(&uncapped, client, source.FrameRate)
		}
	}
	if client.ForceVideoTranscode {
		plan.uncappedDerivedWidth, plan.uncappedDerivedHeight = uncapped.ExpectedWidth, uncapped.ExpectedHeight
		plan.derivedHeightLimit = MinLimit(client.MaxTranscodeHeight, client.NetworkTranscodeHeight)
		plan.derivedNetworkHeightLimit = client.NetworkTranscodeHeight
		return
	}
	plan.recordTranscodeResolutionLimit(uncapped.ExpectedWidth, uncapped.ExpectedHeight)
}

func fitConversionCodec(plan *Plan, client Client, frameRate float64) {
	switch plan.Video.OutputCodec {
	case CodecH264:
		ceiling := h264Table.ceilingFor(client.MaxH264Level)
		h264Table.fit(plan, ceiling, outputFrameRate(*plan, frameRate))
		plan.LevelCeiling = h264Table.levels[ceiling].name
	case CodecHEVC:
		if client.MaxH264Level >= 10 {
			plan.H264FallbackLevel = h264Table.ceilingFor(client.MaxH264Level)
		}
		if frameRate > 0 {
			plan.SourceFrameRate = frameRate
		}
		class := client.HEVCClass
		if plan.OutputHDR != "" {
			class = client.HEVCHDRClass
		}
		fitHEVCClass(plan, class)
		ceiling := hevcTable.ceilingFor(client.MaxHEVCLevel)
		hevcTable.fit(plan, ceiling, outputFrameRate(*plan, frameRate))
		plan.LevelCeiling = hevcTable.levels[ceiling].name
	}
}

func (plan *Plan) recordTranscodeResolutionLimit(fullWidth, fullHeight int64) {
	if plan.ExpectedWidth < fullWidth || plan.ExpectedHeight < fullHeight {
		plan.ReasonCodes = append(plan.ReasonCodes, ReasonTranscodeResolutionLimited)
	}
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
	if normalize(source.VideoCodec) == CodecHEVC && client.MaxHEVCLevel >= 10 {
		level := hevcTable.levels[hevcTable.ceilingFor(client.MaxHEVCLevel)]
		if !hevcTable.fits(level, source.Width, source.Height, levelFrameRate(source)) {
			reasons = append(reasons, ReasonHEVCLevelExceedsClient)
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

// levelFrameRate is the higher of the average and nominal rates that is a frame rate; zero checks size only.
func levelFrameRate(source Source) float64 {
	rate := 0.0
	for _, candidate := range []float64{source.FrameRate, source.NominalFrameRate} {
		// Above 240 is a stream timebase, not a frame rate.
		if candidate > 0 && candidate <= 240 {
			rate = max(rate, candidate)
		}
	}
	return rate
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

// codecLevel bounds frame size, blocks per second, bitrate, and the longest side.
type codecLevel struct {
	name               string
	maxFrameBlocks     int64
	maxBlocksPerSecond int64
	maxBitrate         int64
	maxSide            int64
}

// levelTable is one output codec's levels, counted in block x block squares.
type levelTable struct {
	block    int64
	levels   map[int64]codecLevel
	keys     []int64 // lowest first
	fallback int64   // the ceiling of a client that declares no level
}

func newLevelTable(block, fallback int64, levels map[int64]codecLevel) levelTable {
	keys := make([]int64, 0, len(levels))
	for key := range levels {
		keys = append(keys, key)
	}
	slices.Sort(keys)
	return levelTable{block: block, levels: levels, keys: keys, fallback: fallback}
}

// h264Table uses ITU-T H.264 Table A-1 High profile limits with 5.2 as the decoder default.
var h264Table = newLevelTable(16, 52, map[int64]codecLevel{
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
})

// hevcTable uses ITU-T H.265 Tables A.8/A.9 Main tier limits in 8x8 blocks and bits per second.
var hevcTable = newLevelTable(8, 51, map[int64]codecLevel{
	10: {"1.0", 576, 8_640, 128_000, 543},
	20: {"2.0", 1_920, 57_600, 1_500_000, 991},
	21: {"2.1", 3_840, 115_200, 3_000_000, 1402},
	30: {"3.0", 8_640, 259_200, 6_000_000, 2103},
	31: {"3.1", 15_360, 518_400, 10_000_000, 2804},
	40: {"4.0", 34_816, 1_044_480, 12_000_000, 4096},
	41: {"4.1", 34_816, 2_088_960, 20_000_000, 4096},
	50: {"5.0", 139_264, 4_177_920, 25_000_000, 4096},
	51: {"5.1", 139_264, 8_355_840, 40_000_000, 4096},
	52: {"5.2", 139_264, 16_711_680, 60_000_000, 4096},
	60: {"6.0", 557_056, 16_711_680, 60_000_000, 8192},
	61: {"6.1", 557_056, 33_423_360, 120_000_000, 8192},
	62: {"6.2", 557_056, 66_846_720, 240_000_000, 8192},
})

func levelTableFor(codec string) (levelTable, bool) {
	switch normalize(codec) {
	case CodecH264:
		return h264Table, true
	case CodecHEVC:
		return hevcTable, true
	}
	return levelTable{}, false
}

func (table levelTable) key(name string) int64 {
	for key, level := range table.levels {
		if level.name == name {
			return key
		}
	}
	return 0
}

// ceilingFor floors the declared level to a table entry and uses the fallback for values below 10.
func (table levelTable) ceilingFor(declared int64) int64 {
	if declared < 10 {
		return table.fallback
	}
	ceiling := table.keys[0]
	for _, key := range table.keys {
		if key <= declared {
			ceiling = key
		}
	}
	return ceiling
}

func (table levelTable) blocks(width, height int64) int64 {
	return ((width + table.block - 1) / table.block) * ((height + table.block - 1) / table.block)
}

func (table levelTable) fits(level codecLevel, width, height int64, frameRate float64) bool {
	blocks := table.blocks(width, height)
	return max(width, height) <= level.maxSide && blocks <= level.maxFrameBlocks &&
		float64(blocks)*frameRate <= float64(level.maxBlocksPerSecond)
}

// fit scales to the ceiling and picks the lowest level that holds the output for strict decoders.
func (table levelTable) fit(plan *Plan, ceiling int64, frameRate float64) {
	level := table.levels[ceiling]
	plan.ExpectedWidth, plan.ExpectedHeight = table.envelope(level, plan.ExpectedWidth, plan.ExpectedHeight, frameRate)
	if plan.ExpectedBitrate > level.maxBitrate {
		plan.ExpectedBitrate = level.maxBitrate
	}
	plan.OutputLevel = level.name
	for _, key := range table.keys {
		if key > ceiling {
			break
		}
		candidate := table.levels[key]
		if table.fits(candidate, plan.ExpectedWidth, plan.ExpectedHeight, frameRate) &&
			plan.ExpectedBitrate <= candidate.maxBitrate {
			plan.OutputLevel = candidate.name
			return
		}
	}
}

// envelope fits a frame inside the level at frameRate without stretching it.
func (table levelTable) envelope(level codecLevel, width, height int64, frameRate float64) (int64, int64) {
	if width < 1 || height < 1 {
		return width, height
	}
	fits := func(w, h int64) bool { return table.fits(level, w, h, frameRate) }
	if fits(width, height) {
		return width, height
	}
	blocks := float64(table.blocks(width, height))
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

// FitH264Level scales an H.264 conversion to maxLevel (level_idc) so the encoder can name it.
func FitH264Level(plan *Plan, maxLevel int64, sourceFrameRate float64) {
	if plan == nil || plan.Video.Action != ActionTranscode || normalize(plan.Video.OutputCodec) != CodecH264 ||
		h264Table.key(plan.OutputLevel) <= maxLevel {
		return
	}
	h264Table.fit(plan, h264Table.ceilingFor(maxLevel), outputFrameRate(*plan, sourceFrameRate))
}

// HEVCOutput reports whether plan converts its video to HEVC.
func HEVCOutput(plan Plan) bool {
	return plan.Video.Action == ActionTranscode && normalize(plan.Video.OutputCodec) == CodecHEVC
}

// ToneMapInstead turns a Main10 HDR conversion into an 8-bit tone map of the same size and codec.
func ToneMapInstead(plan *Plan) {
	if plan == nil || plan.OutputHDR == "" {
		return
	}
	plan.OutputHDR, plan.ToneMapHDR, plan.DeliveredHDRFormat = "", true, "sdr"
	for _, reason := range []string{ReasonHDRUnsupported, "hdr_tone_map_required"} {
		if !contains(plan.ReasonCodes, reason) {
			plan.ReasonCodes = append(plan.ReasonCodes, reason)
		}
	}
}

// PlanAsH264 fits the fallback conversion within the H.264 maxLevel (level_idc).
func PlanAsH264(plan *Plan, maxLevel int64, sourceFrameRate float64) {
	if plan == nil || !HEVCOutput(*plan) {
		return
	}
	// H.264 cannot carry this HDR: the fallback tone-maps.
	ToneMapInstead(plan)
	ceiling := h264Table.ceilingFor(maxLevel)
	plan.Video.OutputCodec = CodecH264
	plan.SourceFrameRate = 0
	plan.H264FallbackLevel = 0
	h264Table.fit(plan, ceiling, outputFrameRate(*plan, sourceFrameRate))
	plan.LevelCeiling = h264Table.levels[ceiling].name
}

// HEVCFrameRate returns the rate used to check the GPU's probe class, or zero if unknown.
func (plan Plan) HEVCFrameRate() float64 {
	if plan.ExpectedFrameRate > 0 {
		return plan.ExpectedFrameRate
	}
	return plan.SourceFrameRate
}

// fitHEVCClass scales a conversion into the GPU's proven HEVC size class.
func fitHEVCClass(plan *Plan, class hwgraph.HEVCClass) {
	width, height := plan.ExpectedWidth, plan.ExpectedHeight
	frameRate := plan.HEVCFrameRate()
	if width < 1 || height < 1 || class.Holds(width, height, frameRate) {
		return
	}
	classWidth, _ := class.Frame()
	scale := math.Min(float64(classWidth)/float64(max(width, height)),
		math.Sqrt(class.PixelBudget(frameRate)/(float64(width)*float64(height))))
	for range 200 {
		w := evenDimension(int64(math.Floor(float64(width) * scale)))
		h := evenDimension(int64(math.Floor(float64(height) * scale)))
		if class.Holds(w, h, frameRate) {
			plan.ExpectedWidth, plan.ExpectedHeight = w, h
			return
		}
		scale *= 0.995
	}
	plan.ExpectedWidth, plan.ExpectedHeight = 0, 0
}

// LiveOutputLimits builds FFmpeg options for the plan's frame-rate limit, profile and level (H.264 or HEVC).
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
	if HEVCOutput(plan) {
		key := hevcTable.key(plan.OutputLevel)
		if plan.OutputHDR != "" {
			return filter, append(arguments, HEVCHDROutputArgs(backend, key, plan.OutputHDR)...)
		}
		return filter, append(arguments, HEVCOutputArgs(backend, key)...)
	}
	key := h264Table.key(plan.OutputLevel)
	if normalize(plan.Video.OutputCodec) != CodecH264 || key == 0 {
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
	level, ok := h264Table.levels[key]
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

// HEVCLevelArgument maps a level key to the encoder's FFmpeg 8 argument, or an empty argument for automatic selection.
func HEVCLevelArgument(backend string, key int64) (string, bool) {
	level, ok := hevcTable.levels[key]
	if !ok {
		return "", false
	}
	switch normalize(backend) {
	case "nvidia", "cuda", "nvenc", "amf", "d3d11va":
		return level.name, true
	case "qsv":
		return strconv.FormatInt(key, 10), true
	case "vaapi":
		return strings.TrimSuffix(level.name, ".0"), true
	case "videotoolbox", "v4l2m2m":
		return "", true
	}
	return "", false
}

// HEVCOutputArgs sets Main profile, level and tier where supported and the hvc1 sample entry Apple players need.
func HEVCOutputArgs(backend string, key int64) []string {
	backend = normalize(backend)
	var arguments []string
	if backend != "v4l2m2m" {
		arguments = append(arguments, "-profile:v", "main")
	}
	if level, ok := HEVCLevelArgument(backend, key); ok && level != "" {
		arguments = append(arguments, "-level:v", level)
	}
	if backend == "qsv" {
		arguments = append(arguments, "-tier:v", "main")
	}
	return append(arguments, "-tag:v", "hvc1")
}

// HEVCHDROutputArgs are HEVCOutputArgs for a Main10 HDR10 or HLG encode.
func HEVCHDROutputArgs(backend string, key int64, format string) []string {
	backend = normalize(backend)
	arguments := []string{"-profile:v", "main10"}
	if level, ok := HEVCLevelArgument(backend, key); ok && level != "" {
		arguments = append(arguments, "-level:v", level)
	}
	if backend == "qsv" {
		arguments = append(arguments, "-tier:v", "main")
	}
	arguments = append(arguments, "-color_primaries", "bt2020", "-color_trc", hdrTransfer(format), "-colorspace", "bt2020nc", "-tag:v", "hvc1")
	// No encoder may add a Dolby Vision layer (hevc_videotoolbox does for HLG).
	return append(arguments, "-bsf:v", "dovi_rpu=strip=1")
}

// FitHardwareLevel fits H.264 to the hardware encoder and checks level support for HEVC.
func FitHardwareLevel(plan *Plan, backend string, declaredCeiling int64, sourceFrameRate float64) bool {
	if plan != nil && HEVCOutput(*plan) {
		// Every hardware HEVC encoder names every level; the size class already bounds the frame.
		_, ok := HEVCLevelArgument(backend, hevcTable.key(plan.OutputLevel))
		return ok
	}
	if plan == nil || plan.Video.Action != ActionTranscode || normalize(plan.Video.OutputCodec) != CodecH264 {
		return true
	}
	FitH264Level(plan, 52, sourceFrameRate)
	key := h264Table.key(plan.OutputLevel)
	if _, ok := H264LevelArgument(backend, key); ok {
		return true
	}
	ceiling := h264Table.ceilingFor(declaredCeiling)
	for _, candidate := range h264Table.keys {
		if candidate < key || candidate > ceiling || candidate > 52 {
			continue
		}
		if _, ok := H264LevelArgument(backend, candidate); ok {
			// A stream that fits a level fits every higher one.
			plan.OutputLevel = h264Table.levels[candidate].name
			return true
		}
	}
	return false
}

// OutputLevelWithin checks the client ceiling using FFprobe's level (HEVC general_level_idc is 30 times the level).
func OutputLevelWithin(plan Plan, measured int64) bool {
	if plan.Video.Action != ActionTranscode {
		return true
	}
	table, ok := levelTableFor(plan.Video.OutputCodec)
	if !ok {
		return true
	}
	if normalize(plan.Video.OutputCodec) == CodecHEVC {
		if measured%3 != 0 {
			measured = 0
		}
		measured /= 3
	}
	ceiling := table.key(plan.LevelCeiling)
	if ceiling == 0 {
		ceiling = table.key(plan.OutputLevel)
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

// MinLimit is the tighter of two optional limits; zero is no limit.
func MinLimit(left, right int64) int64 {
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
		client.MaxTranscodeWidth < 0 || client.MaxTranscodeWidth > 32768 || client.MaxTranscodeHeight < 0 || client.MaxTranscodeHeight > 32768 ||
		client.MaxBitrate < 0 || client.MaxBitrate > 1_000_000_000_000 || client.MaxFrameRate < 0 ||
		client.MaxFrameRate > 1000 || math.IsNaN(client.MaxFrameRate) || client.PolicyMaxWidth < 0 ||
		client.PolicyMaxHeight < 0 || client.PolicyMaxBitrate < 0 || client.MaxH264Level < 0 ||
		client.MaxH264Level > 62 || client.MaxHEVCLevel < 0 || client.MaxHEVCLevel > 62 ||
		len(client.Containers) > 64 ||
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
		return CodecH264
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
