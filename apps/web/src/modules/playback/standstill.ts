/** The position has to stand this long before it counts, so a slow look or a short gap is none. */
export const STANDSTILL_AFTER_MS = 1_000;
/** A start whose first segment is there, but that has not moved for this long. */
export const STUCK_START_AFTER_MS = 10_000;
export const STANDSTILL_LOOK_MS = 250;
/** Looks further apart than this: the device slept, or the browser held the timers back. */
const LOOK_GAP_MS = 2_000;
const HAVE_CURRENT_DATA = 2;
const HAVE_ENOUGH_DATA = 4;

type WebKitVideo = HTMLVideoElement & { webkitCurrentPlaybackTargetIsWireless?: boolean };

/** WebKit's own HLS player reads the list itself; hls.js feeds the element from a blob: address. */
export const playsNativeHls = (video: HTMLVideoElement): boolean =>
  /\.m3u8(?:[?#]|$)/i.test(video.currentSrc);

interface StandstillCallbacks {
  /** The position stopped, at this time, although the video should be playing. */
  onStand?: (since: number) => void;
  /** It moved since the last look. Also ends a standstill. */
  onMove?: () => void;
  /**
   * Nothing to watch from this time on, so no standstill either: a pause, a seek, a new source, a
   * hidden page, sleep. Told at each look while it lasts.
   */
  onRelease?: (at: number) => void;
  /** It has data for its first picture but does not begin to move. Again each time that long. */
  onStuckStart?: () => void;
}

/**
 * Watches whether the position moves while WebKit's own HLS player should be playing. When data
 * runs out it can say `waiting`, `playing` at once after it, and then stand still with a readyState
 * of HAVE_FUTURE_DATA, so neither its events nor its state tell.
 *
 * Only a position that moved since the last start, seek or source can stand still, and not while
 * the player has enough data: a slow decoder is none. Paused, ended, seeking, failed, hidden and
 * cast videos are not watched.
 */
export function watchStandstill(
  element: HTMLVideoElement,
  { onStand, onMove, onRelease, onStuckStart }: StandstillCallbacks
): () => void {
  const video = element as WebKitVideo;
  let position = video.currentTime;
  let changedAt = Date.now();
  let lookedAt = changedAt;
  let moved = false;
  let standing = false;
  let begun = false;

  const shouldMove = () =>
    playsNativeHls(video) &&
    !video.paused &&
    !video.ended &&
    !video.seeking &&
    !video.error &&
    video.playbackRate !== 0 &&
    document.visibilityState !== 'hidden' &&
    !video.webkitCurrentPlaybackTargetIsWireless;
  const startOver = (at = Date.now()) => {
    position = video.currentTime;
    changedAt = Date.now();
    moved = false;
    standing = false;
    onRelease?.(at);
  };
  const onInterruption = () => startOver();
  const look = () => {
    const now = Date.now();
    const before = lookedAt;
    const slept = now - before > LOOK_GAP_MS;
    lookedAt = now;
    if (slept || !shouldMove()) {
      startOver(slept ? before : now);
      return;
    }
    // Any other position is movement, also the jump back at the end of a loop.
    if (video.currentTime !== position) {
      position = video.currentTime;
      changedAt = now;
      moved = true;
      begun = true;
      standing = false;
      onMove?.();
      return;
    }
    if (moved) {
      if (standing || video.readyState === HAVE_ENOUGH_DATA) return;
      if (now - changedAt < STANDSTILL_AFTER_MS) return;
      standing = true;
      onStand?.(changedAt);
    } else if (!begun) {
      // Before the first segment the server may still be preparing it. With enough data to play on,
      // the decoder is slow, not the line.
      if (video.readyState < HAVE_CURRENT_DATA || video.readyState === HAVE_ENOUGH_DATA)
        changedAt = now;
      else if (now - changedAt >= STUCK_START_AFTER_MS) {
        changedAt = now;
        onStuckStart?.();
      }
    }
  };
  const onNewSource = () => {
    begun = false;
    startOver();
  };
  // Another speed takes the player a moment.
  const onRateChange = () => {
    if (!standing) changedAt = Date.now();
  };
  const timer = setInterval(look, STANDSTILL_LOOK_MS);
  for (const name of ['play', 'pause', 'seeking', 'seeked'])
    video.addEventListener(name, onInterruption);
  video.addEventListener('emptied', onNewSource);
  video.addEventListener('ratechange', onRateChange);
  return () => {
    clearInterval(timer);
    for (const name of ['play', 'pause', 'seeking', 'seeked'])
      video.removeEventListener(name, onInterruption);
    video.removeEventListener('emptied', onNewSource);
    video.removeEventListener('ratechange', onRateChange);
  };
}
