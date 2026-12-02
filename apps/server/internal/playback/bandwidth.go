package playback

import (
	"math"

	"github.com/Velvet-Project/velvet-server/internal/storage"
	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A master's BANDWIDTH and AVERAGE-BANDWIDTH describe the delivered output,
// video and audio: players size their buffers and judge stalls by them, and
// AVFoundation reports a segment over BANDWIDTH (-12318). They come from the
// produced segments (bytes over EXTINF duration) and, while too little is
// produced to tell, from the output the plan expects. A player reads the
// master once, usually when only the first segments exist, so a growing
// package keeps headroom over the expected rate.

const (
	// bandwidthHeadroom is a growing package's peak over its expected
	// average: a live encode's 2 s segments measure up to about 1.15 times
	// their target (maxrate with a two second buffer).
	bandwidthHeadroom = 1.25
	// measuredBandwidthSeconds is the media a growing package's measured
	// average needs before it replaces the expected one.
	measuredBandwidthSeconds = 30
	// peakSegmentSeconds is the shortest segment the peak counts: a short
	// tail would overstate it.
	peakSegmentSeconds = 1
	// defaultBandwidth is used when nothing is known.
	defaultBandwidth = 1_000_000
)

// bandwidth is a master's BANDWIDTH (peak) and AVERAGE-BANDWIDTH.
type bandwidth struct{ peak, average int64 }

// expectedBandwidth is the average a session's output is expected to have:
// a converted video's target plus its audio, or the source's bitrate when the
// video is copied. Zero is unknown.
func expectedBandwidth(session storage.PlaybackSession) int64 {
	plan := playbackStreamPlan(session)
	if plan.Video.Action == transcode.ActionTranscode && plan.ExpectedBitrate > 0 {
		return plan.ExpectedBitrate + max(plan.ExpectedAudioBitrate, 0)
	}
	return max(session.Bitrate, 0)
}

// masterBandwidth is the master's rates for a package whose produced media
// segments are segments; complete when every segment is listed.
func masterBandwidth(expected int64, segments []hlsSegment, complete bool) bandwidth {
	bytes, seconds := totalHLSMedia(segments)
	var peak, shortPeak float64
	for _, segment := range segments {
		if segment.seconds <= 0 {
			continue
		}
		rate := float64(segment.bytes*8) / segment.seconds
		if segment.seconds >= peakSegmentSeconds {
			peak = max(peak, rate)
		} else {
			shortPeak = max(shortPeak, rate)
		}
	}
	if peak == 0 {
		// Only short segments: they are the peak.
		peak = shortPeak
	}
	average := float64(expected)
	if seconds > 0 && bytes > 0 && (complete || seconds >= measuredBandwidthSeconds || expected <= 0) {
		average = float64(bytes*8) / seconds
	}
	if average <= 0 {
		average = defaultBandwidth
	}
	if !complete {
		peak = max(peak, float64(max(expected, 0))*bandwidthHeadroom, average*bandwidthHeadroom)
	}
	result := bandwidth{average: int64(math.Ceil(average))}
	result.peak = max(int64(math.Ceil(peak)), result.average)
	return result
}
