/** The position has to stand this long before it counts, so a slow look or a short gap is none. */
export const STANDSTILL_AFTER_MS = 1_000;
/** A start, also after a pause or a seek, that has a picture but has not moved for this long. */
export const STUCK_START_AFTER_MS = 10_000;
export const STANDSTILL_LOOK_MS = 250;
/** Half a second after it stopped WebKit steps back to its last picture, about 0.1 s. In seconds. */
const STEP_BACK = 0.5;
/** Looks further apart than this: the device slept, or the browser held the timers back. */
const LOOK_GAP_MS = 2_000;
const HAVE_CURRENT_DATA = 2;
export const HAVE_ENOUGH_DATA = 4;

const INTERRUPTIONS = ['play', 'pause', 'seeking', 'seeked', 'emptied'];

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
  /**
   * It has a picture but does not begin to move, or to move again after a pause, a seek or a hidden
   * page. Told again each time that long.
   */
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
    // A small step back is no movement, and what comes next counts from there. A short jump by the
    // person or a loop is a seek, and starts over with its events.
    const back = position - video.currentTime;
    if (back > 0 && back < STEP_BACK) position = video.currentTime;
    // Any other position is movement, also the jump back at the end of a loop.
    if (video.currentTime !== position) {
      position = video.currentTime;
      changedAt = now;
      moved = true;
      standing = false;
      onMove?.();
      return;
    }
    // With enough data to play on, the decoder is slow, not the line.
    if (video.readyState === HAVE_ENOUGH_DATA) {
      if (!standing) changedAt = now;
      return;
    }
    if (moved) {
      if (standing || now - changedAt < STANDSTILL_AFTER_MS) return;
      standing = true;
      onStand?.(changedAt);
      // Before the first segment the server may still be preparing it.
    } else if (video.readyState < HAVE_CURRENT_DATA) {
      changedAt = now;
    } else if (now - changedAt >= STUCK_START_AFTER_MS) {
      changedAt = now;
      onStuckStart?.();
    }
  };
  // Another speed takes the player a moment.
  const onRateChange = () => {
    if (!standing) changedAt = Date.now();
  };
  const timer = setInterval(look, STANDSTILL_LOOK_MS);
  for (const name of INTERRUPTIONS) video.addEventListener(name, onInterruption);
  // What it still moved before this is no movement after it. After sleep the timer has to look first:
  // it sees the gap.
  const onWaiting = () => {
    if (Date.now() - lookedAt <= LOOK_GAP_MS) look();
  };
  video.addEventListener('waiting', onWaiting);
  video.addEventListener('ratechange', onRateChange);
  return () => {
    clearInterval(timer);
    for (const name of INTERRUPTIONS) video.removeEventListener(name, onInterruption);
    video.removeEventListener('waiting', onWaiting);
    video.removeEventListener('ratechange', onRateChange);
  };
}
