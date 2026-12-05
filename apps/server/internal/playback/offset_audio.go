package playback

import (
	"context"
	"fmt"
	"strings"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// The audio of a transcode that starts later.
//
// Copied audio keeps the source's packets from before the seek (up to a
// whole GOP) and their timestamps, and hls.js takes its time base from
// whichever track starts first: captions would show late by up to a GOP. So
// an offset session converts copied audio to AAC, which FFmpeg trims to the
// start (only the encoder's one-frame priming remains, applied to picture and
// captions alike). That decision is made while planning: the plan the client
// receives, the stored stream plan (which delivery's arguments, validation and
// package identity read) and the package all say AAC, with an explicit layout
// and bitrate. Without AAC in the client's list, or without an inspected
// audio layout to plan from, the session starts at 0 instead and the client
// seeks.

const (
	// ReasonOffsetAudioConversion: an offset session converts audio a session
	// from 0 would copy.
	ReasonOffsetAudioConversion = "offset_audio_conversion"
	// ReasonOffsetRequiresAAC: the client lists no AAC, so the session starts
	// at 0 and the client seeks.
	ReasonOffsetRequiresAAC = "offset_start_requires_aac"
	// ReasonOffsetAudioUnknown: the source's audio layout is not inspected,
	// so the session starts at 0 and the client seeks.
	ReasonOffsetAudioUnknown = "offset_start_audio_unknown"
	// ReasonOffsetAudioLayout: the source's audio layout has no verified
	// conversion, so the session starts at 0 and the client seeks.
	ReasonOffsetAudioLayout = "offset_start_audio_layout"
)

// maxConvertedAudioBitrate caps an AAC conversion, as the delivery budget does.
const maxConvertedAudioBitrate int64 = 640_000

// offsetAudioPolicy is how an offset session encodes its AAC. SourceLayout
// names a height layout folded into the bed by an explicit matrix
// (heightFolds); empty when the layout is converted as it is.
type offsetAudioPolicy struct {
	Layout       string
	Channels     int64
	Bitrate      int64
	SourceLayout string
}

// heightFold folds a height layout into its bed: each output channel keeps
// its bed channel at unity, and the height channel above it (if any) is added
// at -3 dB. The bed's level and balance stay those of the same program
// without heights; a channel-linked peak limiter after the fold catches the
// rare peaks where a bed and its height add up past full scale.
type heightFold struct {
	output  string
	bed     []int       // source channel for each output channel, in output order
	heights map[int]int // output channel -> the source height channel folded into it
}

// heightGain is a folded height's level in its bed channel (-3 dB).
const heightGain = 0.7071

// heightFoldLimiter limits the folded peaks just under full scale. alimiter
// takes one gain for all channels from the loudest (channel-linked), adds no
// make-up gain (level=disabled), and with latency compensated keeps the audio
// on time.
const heightFoldLimiter = "alimiter=limit=0.98:attack=5:release=50:level=disabled:latency=1"

// heightFolds are the verified height downmixes, by FFmpeg layout name.
// Source orders: 5.1.2 FL FR FC LFE SL SR TFL TFR; 5.1.2(back) FL FR FC LFE BL
// BR TFL TFR; 5.1.4 FL FR FC LFE SL SR TFL TFR TBL TBR; 7.1.2 FL FR FC LFE BL BR
// SL SR TFL TFR; 7.1.4 FL FR FC LFE BL BR SL SR TFL TFR TBL TBR. Outputs: 5.1
// FL FR FC LFE BL BR; 7.1 FL FR FC LFE BL BR SL SR. Front heights fold into
// FL/FR; rear heights into the back pair (5.1.x sides become the 5.1 back
// pair).
var heightFolds = map[string]heightFold{
	"5.1.2":       {output: "5.1", bed: []int{0, 1, 2, 3, 4, 5}, heights: map[int]int{0: 6, 1: 7}},
	"5.1.2(back)": {output: "5.1", bed: []int{0, 1, 2, 3, 4, 5}, heights: map[int]int{0: 6, 1: 7}},
	"5.1.4":       {output: "5.1", bed: []int{0, 1, 2, 3, 4, 5}, heights: map[int]int{0: 6, 1: 7, 4: 8, 5: 9}},
	"7.1.2":       {output: "7.1", bed: []int{0, 1, 2, 3, 4, 5, 6, 7}, heights: map[int]int{0: 8, 1: 9}},
	"7.1.4": {output: "7.1", bed: []int{0, 1, 2, 3, 4, 5, 6, 7},
		heights: map[int]int{0: 8, 1: 9, 4: 10, 5: 11}},
}

// heightFoldFilter is the pan filter of a height layout's fold.
func heightFoldFilter(sourceLayout string) string {
	fold, ok := heightFolds[sourceLayout]
	if !ok {
		return ""
	}
	terms := make([]string, len(fold.bed))
	for output, source := range fold.bed {
		term := fmt.Sprintf("c%d=c%d", output, source)
		if height, ok := fold.heights[output]; ok {
			term += fmt.Sprintf("+%.4f*c%d", heightGain, height)
		}
		terms[output] = term
	}
	// The fold works in floating point: an integer source (PCM, or a decoder's
	// s16/s32 output) would clip at the pan before the limiter could act.
	return "aformat=sample_fmts=dbl,pan=" + fold.output + "|" + strings.Join(terms, "|") + "," + heightFoldLimiter
}

// unspecifiedLayout reports a layout FFmpeg could not name.
func unspecifiedLayout(layout string) bool {
	return layout == "" || layout == "unknown" || strings.HasSuffix(layout, " channels")
}

// offsetAudio picks an AAC layout and bitrate for a source audio stream, or
// none (ok false) for a layout without a verified conversion: mono, stereo,
// quad, 7.1 and 7.1(wide) stay; 5.1, 5.1(side) and an unspecified six
// channels become 5.1; 6.1 becomes 6.1(back) (its sides become the back
// pair, as for 5.1(side)); the height layouts in heightFolds fold into 5.1 or
// 7.1. The bitrate is at most a quarter of the effective bitrate limit.
//
// Known limitation: an unspecified eight-channel layout is taken as 7.1 (an
// unlabeled 7.1 PCM in Matroska is far more common than an unlabeled 5.1.2,
// whose heights would then play from the side speakers).
func offsetAudio(stream storage.AudioStream, maxBitrate int64) (offsetAudioPolicy, bool) {
	layout := strings.ToLower(strings.TrimSpace(stream.ChannelLayout))
	unspecified := unspecifiedLayout(layout)
	var policy offsetAudioPolicy
	switch {
	case stream.Channels == 1 && (unspecified || layout == "mono"):
		policy = offsetAudioPolicy{Layout: "mono", Channels: 1, Bitrate: 96_000}
	case stream.Channels == 2 && (unspecified || layout == "stereo"):
		policy = offsetAudioPolicy{Layout: "stereo", Channels: 2, Bitrate: 160_000}
	case stream.Channels == 4 && layout == "quad":
		policy = offsetAudioPolicy{Layout: "quad", Channels: 4, Bitrate: 256_000}
	case stream.Channels == 6 && (unspecified || layout == "5.1" || layout == "5.1(side)"):
		policy = offsetAudioPolicy{Layout: "5.1", Channels: 6, Bitrate: 384_000}
	case stream.Channels == 7 && layout == "6.1":
		policy = offsetAudioPolicy{Layout: "6.1(back)", Channels: 7, Bitrate: 448_000}
	case stream.Channels == 8 && (unspecified || layout == "7.1"):
		policy = offsetAudioPolicy{Layout: "7.1", Channels: 8, Bitrate: 512_000}
	case stream.Channels == 8 && layout == "7.1(wide)":
		policy = offsetAudioPolicy{Layout: "7.1(wide)", Channels: 8, Bitrate: 512_000}
	default:
		fold, ok := heightFolds[layout]
		if !ok || int64(len(fold.bed)+len(fold.heights)) != stream.Channels {
			return offsetAudioPolicy{}, false
		}
		policy = offsetAudioPolicy{Layout: fold.output, Channels: int64(len(fold.bed)), SourceLayout: layout,
			Bitrate: 384_000}
		if fold.output == "7.1" {
			policy.Bitrate = 512_000
		}
	}
	policy.Bitrate = min(policy.Bitrate, maxConvertedAudioBitrate)
	if maxBitrate > 0 {
		policy.Bitrate = min(policy.Bitrate, maxBitrate/4)
	}
	return policy, true
}

// effectiveBitrateLimit is the most a session may deliver, audio and video
// together: the conversion's bitrate budget, which is already the lower
// of the client's limit and the policy's. A plan without one falls back to
// the lower positive of those two limits.
func effectiveBitrateLimit(capabilities ClientCapabilities, streams transcode.Plan) int64 {
	if streams.BitrateBudget > 0 {
		return streams.BitrateBudget
	}
	limit := capabilities.MaxBitrate
	if policy := capabilities.PolicyMaxBitrate; policy > 0 && (limit <= 0 || policy < limit) {
		limit = policy
	}
	return limit
}

// audioInspector is the optional catalog side of offset audio planning.
type audioInspector interface {
	BlobAudioStreams(context.Context, string) ([]storage.AudioStream, bool, error)
}

// offsetStreamPlan is the effective stream plan of a transcode that starts
// later. ok is false when the session must start at 0 instead; reason says
// why, or names the conversion.
func (service *Service) offsetStreamPlan(ctx context.Context, streams transcode.Plan, blobID string,
	capabilities ClientCapabilities) (effective transcode.Plan, ok bool, reason string) {
	if streams.Audio.Action == transcode.ActionOmit {
		return streams, true, ""
	}
	if !containsFold(capabilities.AudioCodecs, "aac") {
		return streams, false, ReasonOffsetRequiresAAC
	}
	inspector, inspectable := service.catalog.(audioInspector)
	if !inspectable {
		return streams, false, ReasonOffsetAudioUnknown
	}
	audio, known, err := inspector.BlobAudioStreams(ctx, blobID)
	index := streams.AudioStreamIndex
	if err != nil || !known || index < 0 || index >= int64(len(audio)) || audio[index].Channels < 1 {
		return streams, false, ReasonOffsetAudioUnknown
	}
	limit := effectiveBitrateLimit(capabilities, streams)
	policy, supported := offsetAudio(audio[index], limit)
	if !supported {
		return streams, false, ReasonOffsetAudioLayout
	}
	if streams.Audio.Action == transcode.ActionCopy {
		reason = ReasonOffsetAudioConversion
	}
	streams.Audio.Action, streams.Audio.OutputCodec = transcode.ActionTranscode, "aac"
	streams.ExpectedAudioBitrate, streams.ExpectedAudioChannels = policy.Bitrate, policy.Channels
	streams.AudioChannelLayout, streams.AudioSourceLayout = policy.Layout, policy.SourceLayout
	// The audio comes out of the effective limit: the video gets the rest.
	if limit > 0 && streams.ExpectedBitrate > 0 && streams.ExpectedBitrate+policy.Bitrate > limit {
		streams.ExpectedBitrate = limit - policy.Bitrate
	}
	return streams, true, reason
}

func containsFold(values []string, wanted string) bool {
	for _, value := range values {
		if strings.EqualFold(strings.TrimSpace(value), wanted) {
			return true
		}
	}
	return false
}
