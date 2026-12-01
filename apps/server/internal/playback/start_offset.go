package playback

import (
	"fmt"
	"strconv"

	"github.com/Velvet-Project/velvet-server/internal/transcode"
)

// A transcoded session can start at a position instead of 0: a
// resume, or the replacement of a session whose GPU stalled at 30:00, would
// otherwise re-encode everything before the viewer's position first.
//
// The stream stays on scene time. The encode seeks its input (-ss before
// -i, frame-accurate because it decodes) and keeps the source timestamps
// (-copyts), so segments carry scene time; the playlist then starts with
// #EXT-X-GAP placeholder segments covering 0 to the start (clients never
// load them) and #EXT-X-START at the start. A player's currentTime is scene
// time, so progress, resume writes, chapters, captions and seek thumbnails
// need no mapping. A viewer that seeks before the start asks for a new
// session there.

// segmentMS is the HLS segment length; starts are on its grid, where a
// package from 0 has its keyframes too.
const segmentMS = 2_000

// maxStartPositionMS bounds a requested start (24 hours): a scene of unknown
// duration has no other bound.
const maxStartPositionMS = 24 * 60 * 60 * 1000

// playbackStartPosition is where a session for request starts: the segment
// boundary at or before the requested position for a video transcode, never
// within the last two segments of a known duration; 0 otherwise (copied video
// starts on a keyframe instead: copyStartPosition).
func playbackStartPosition(requestMS int64, streams transcode.Plan, durationMS int64) int64 {
	if requestMS <= 0 || streams.Video.Action != transcode.ActionTranscode {
		return 0
	}
	if durationMS > 0 {
		requestMS = min(requestMS, durationMS-2*segmentMS)
	}
	if requestMS <= 0 {
		return 0
	}
	return requestMS / segmentMS * segmentMS
}

// startSeconds is a session start position as FFmpeg seconds.
func startSeconds(startMS int64) string {
	return strconv.FormatFloat(float64(startMS)/1000, 'f', 3, 64)
}

// gapSegmentURI is the URI of the placeholder segments before a session's
// start. It names no resource, so a client that loads one anyway gets 404.
func gapSegmentURI(sessionID string) string {
	return "/api/v1/playback-sessions/" + sessionID + "/resources/gap"
}

// gapSegments are the playlist lines covering 0 to startMS with
// placeholder segments of at most one segment length.
func gapSegments(sessionID string, startMS int64) []string {
	lines := make([]string, 0, 3*(startMS/segmentMS+1))
	for covered := int64(0); covered < startMS; covered += segmentMS {
		length := min(segmentMS, startMS-covered)
		lines = append(lines, fmt.Sprintf("#EXTINF:%.3f,", float64(length)/1000), "#EXT-X-GAP",
			gapSegmentURI(sessionID))
	}
	return lines
}

// startTag is the playlist's EXT-X-START: players begin at the session's
// start position.
func startTag(startMS int64) string {
	if startMS <= 0 {
		return "#EXT-X-START:TIME-OFFSET=0,PRECISE=YES"
	}
	return "#EXT-X-START:TIME-OFFSET=" + startSeconds(startMS) + ",PRECISE=YES"
}
