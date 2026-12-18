import { normalizeResumeTime } from './playbackTrust';

// Where hls.js starts loading a Velvet playback stream, in seconds of scene time.
//
// A transcode that starts later lists gap segments from 0 to its start. hls.js honors the
// playlist's EXT-X-START only with startPosition -1, and starting at 0 walks the gaps (about one
// second per two-second gap), so the start is passed explicitly. A stream from the beginning
// starts at 0: its playlist is EVENT while it encodes, and -1 would start at the live edge.
// A confirmed finite playlist can start loading at the actual resume point.
// Keep the stream boundary separate so seeking back still works.
export function hlsStartPosition(
  streamStart: number | undefined,
  vodPosition?: number,
  duration?: number,
  preserve = false
): number {
  const start = streamStart && Number.isFinite(streamStart) && streamStart > 0 ? streamStart : 0;
  if (!vodPosition || !Number.isFinite(vodPosition) || vodPosition <= start) return start;
  if (duration && vodPosition >= duration) return start;
  return preserve || start > 0 ? vodPosition : normalizeResumeTime(vodPosition, duration);
}
