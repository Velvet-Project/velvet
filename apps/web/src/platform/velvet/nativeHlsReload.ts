import type { HlsMediaRecovery } from './hlsMediaRecovery';

const CHECK_MS = 500;
/** While Core still writes the list, look again only this much later. */
const UNFINISHED_WAIT_MS = 5_000;
const LIST_TIMEOUT_MS = 10_000;
/** How long after the metadata the place is set again while WebKit does not take it. */
const PLACE_WAIT_MS = 15_000;
/** Playback trust asks for play again for about a second. */
const REFUSED_PLAY_MS = 1_500;
/** The reloaded list is complete, so once is enough. The second is a reserve, not a retry. */
export const MAX_NATIVE_RELOADS = 2;

interface Loading {
  /** Where the viewer is, or wants to be. */
  place: number;
  /** It played before, so it should play on. */
  resume: boolean;
  /** When the metadata came. */
  since?: number;
}
// Per element and source: the player attaches anew to the same video now and then, also while it
// loads again. The count and the place go along.
const states = new WeakMap<
  HTMLVideoElement,
  { source: string; reloads: number; loading?: Loading }
>();

type WebKitVideo = HTMLVideoElement & { webkitCurrentPlaybackTargetIsWireless?: boolean };

export interface NativeHlsReload extends HlsMediaRecovery {
  /** A viewer's jump. True when it was taken: WebKit would ignore it, or the source is loading. */
  seek: (target: number) => boolean;
  /** The player lets go of the video. */
  detach: () => void;
}

/** Whether the media playlist behind a session's master has its end mark. */
async function listFinished(master: string): Promise<boolean> {
  const limit = new AbortController();
  const timer = setTimeout(() => limit.abort(), LIST_TIMEOUT_MS);
  const read = async (url: string) => {
    const response = await fetch(url, {
      credentials: 'same-origin',
      cache: 'no-store',
      signal: limit.signal,
    });
    return response.ok ? response.text() : '';
  };
  try {
    const media = (await read(master)).split('\n').find((line) => line && !line.startsWith('#'));
    if (!media) return false;
    const url = new URL(media.trim(), new URL(master, document.baseURI));
    return (await read(url.href)).includes('#EXT-X-ENDLIST');
  } catch {
    return false;
  } finally {
    clearTimeout(timer);
  }
}

/**
 * WebKit's own HLS player loses its seekable range some time after a list that grew has ended. It
 * then ignores every jump and asks for no more segments, so the picture stops where the loaded part
 * ends, without an error. The duration falls to that end too, so nothing tells how much is missing.
 * Loading the source again gives it the complete list, which it keeps.
 */
export function reloadLostRange(element: HTMLVideoElement, source: string): NativeHlsReload {
  const video = element as WebKitVideo;
  const stopped = new AbortController();
  const known = states.get(element);
  const state = known?.source === source ? known : { source, reloads: 0 };
  states.set(element, state);
  let played = !video.paused && video.readyState >= 3;
  let waitUntil = 0;
  let checking = false;
  let refused: ReturnType<typeof setTimeout> | undefined;
  /** A jump that waits for the look at the list. */
  let wanted: number | undefined;

  const lost = () =>
    played &&
    !state.loading &&
    state.reloads < MAX_NATIVE_RELOADS &&
    video.readyState >= 2 &&
    video.seekable.length === 0 &&
    !video.error &&
    !video.ended &&
    !video.webkitCurrentPlaybackTargetIsWireless;

  const settle = () => {
    const { loading } = state;
    if (!loading || video.seeking || video.readyState < 2) return;
    if (Math.abs(video.currentTime - loading.place) > 2) {
      // The range was not there yet with the metadata, so the place was ignored. It stays held,
      // or a lower one would be saved over it.
      if (video.seekable.length && Date.now() - (loading.since ?? 0) < PLACE_WAIT_MS)
        video.currentTime = loading.place;
      return;
    }
    state.loading = undefined;
    // The browser may refuse to play on without a click. The player would go on showing a playing
    // video: tell it, and it offers Play.
    refused = setTimeout(() => {
      if (loading.resume && video.paused && !state.loading && !stopped.signal.aborted)
        video.dispatchEvent(new Event('pause'));
    }, REFUSED_PLAY_MS);
  };
  const putBack = () => {
    const { loading } = state;
    if (!loading) return;
    loading.since = Date.now();
    video.currentTime = loading.place;
  };
  const reload = () => {
    const { paused } = video;
    state.reloads += 1;
    state.loading = { place: wanted ?? video.currentTime, resume: !paused };
    // load() keeps volume and mute, takes this speed, and pauses without an event. Autoplay would
    // start a video the viewer paused.
    video.defaultPlaybackRate = video.playbackRate;
    if (paused) video.autoplay = false;
    video.load();
    video.defaultPlaybackRate = 1;
    // Playing while it loads, so that a pause by the viewer is one.
    if (!paused) void video.play()?.catch(() => {});
  };
  const check = async (asked = false) => {
    if (checking || (!asked && Date.now() < waitUntil)) return;
    checking = true;
    const finished = await listFinished(source);
    checking = false;
    if (stopped.signal.aborted) return;
    // Look again: the range may have been empty for a moment only.
    if (finished && lost()) reload();
    else waitUntil = Date.now() + UNFINISHED_WAIT_MS;
    // Carried out or not: a later reload must not land at this target.
    wanted = undefined;
  };

  const timer = setInterval(() => {
    // A paused video waits for play or a jump.
    if (lost() && !video.paused) void check();
  }, CHECK_MS);
  const options = { signal: stopped.signal };
  video.addEventListener('playing', () => void (played = true), options);
  video.addEventListener(
    'pause',
    () => {
      clearTimeout(refused);
      if (state.loading) state.loading.resume = false;
    },
    options
  );
  video.addEventListener('loadedmetadata', putBack, options);
  if (video.readyState >= 1) putBack();
  for (const type of ['seeked', 'canplay', 'timeupdate', 'playing'])
    video.addEventListener(type, settle, options);

  return {
    recovering: () => state.loading !== undefined,
    heldPosition: () => state.loading?.place,
    // Nothing waits here, and the place is still the viewer's while the player asks anew.
    cancel: () => {},
    detach: () => {
      clearInterval(timer);
      stopped.abort();
    },
    seek: (target) => {
      if (state.loading) {
        state.loading.place = target;
        // Before the metadata there is nothing to jump in: it is placed with it.
        if (video.readyState >= 1) putBack();
      } else if (lost()) {
        wanted = target;
        void check(true);
      } else return false;
      return true;
    },
  };
}
