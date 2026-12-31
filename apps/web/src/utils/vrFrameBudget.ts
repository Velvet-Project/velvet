// Only a continuous range containing the playhead counts. A later range
// after a seek or a gap cannot keep this picture moving.
export function hasVRBuffer(video: HTMLVideoElement): boolean {
  const ranges = video.buffered;
  const time = video.currentTime;
  for (let i = 0; i < ranges.length; i++) {
    if (ranges.start(i) > time) break;
    if (ranges.end(i) - time >= 2 * Math.max(1, video.playbackRate)) return true;
  }
  return false;
}

// Some implementations expose the method without providing counters.
export function videoFrameQuality(video: HTMLVideoElement) {
  try {
    return video.getVideoPlaybackQuality?.();
  } catch {
    return undefined;
  }
}

// Reduce only the projection's backing pixels when a well-fed player drops
// frames. Keep the stream, headset controls, CSS size and field of view.
export function createVRFrameBudget(video: HTMLVideoElement) {
  let scale = 1;
  let last: VideoPlaybackQuality | undefined;
  let sampledAt = -Infinity;
  let smooth = 0;
  const reset = () => {
    sampledAt = -Infinity;
    last = undefined;
    smooth = 0;
  };
  return {
    reset,
    sample(now: number) {
      const elapsed = now - sampledAt;
      if (elapsed < 1000 || !video.getVideoPlaybackQuality) return scale;
      sampledAt = now;
      const previous = last;
      last = videoFrameQuality(video);
      if (!previous || !last || elapsed > 2000 || !hasVRBuffer(video)) {
        smooth = 0;
        return scale;
      }
      const total = last.totalVideoFrames - previous.totalVideoFrames;
      const dropped = last.droppedVideoFrames - previous.droppedVideoFrames;
      if (total < 12 || dropped < 0 || dropped > total) {
        smooth = 0;
        return scale;
      }
      const loss = dropped / total;
      smooth = loss <= 0.02 ? smooth + elapsed : 0;
      if (loss >= 0.4) scale = 0.5;
      else if (loss >= 0.15) scale = Math.max(0.5, scale - 0.25);
      else if (smooth >= 10_000) {
        scale = Math.min(1, scale + 0.25);
        smooth = 0;
      }
      return scale;
    },
  };
}
