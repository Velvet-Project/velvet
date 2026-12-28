import type Hls from 'hls.js';
import type { ErrorData, Events } from 'hls.js';

/**
 * Why hls.js cannot play a source: the browser refused its video codec (`video_refused`); it
 * refused the audio codec, or which one is unclear (`codec_refused`); or a media error came back
 * after every try (`lasting`).
 */
export type HlsMediaFailure = 'video_refused' | 'codec_refused' | 'lasting';

/** When each try to recover from a fatal media error starts. The first cures the usual hiccup. */
export const MEDIA_RETRY_DELAYS_MS: readonly number[] = [0, 1000, 3000];
/** Playing this long after an error ends its episode; a seek or a reload is no progress. */
export const MEDIA_PROGRESS_SECONDS = 5;

// Trying again cannot make a browser take a codec.
const REFUSED_CODEC = new Set<string>([
  'bufferAddCodecError',
  'bufferIncompatibleCodecsError',
  'manifestIncompatibleCodecsError',
]);

const VIDEO_CODEC = /^(?:avc|hvc|hev|dvh|dva|dav|av01|vp0?[89]|mp4v)/i;

// One buffer can hold both, as in `video/mp4;codecs=mp4a.40.2,mp4v`, so each codec is asked about.
const refusal = (mimeType: string | undefined): HlsMediaFailure => {
  const [container, codecs] = (mimeType ?? '').split(/;\s*codecs=/i);
  const refused = (codecs ?? '')
    .replaceAll('"', '')
    .split(',')
    .map((codec) => codec.trim())
    .filter((codec) => {
      try {
        return codec && !MediaSource.isTypeSupported(`${container};codecs="${codec}"`);
      } catch {
        return false;
      }
    });
  return refused.some((codec) => VIDEO_CODEC.test(codec)) ? 'video_refused' : 'codec_refused';
};

export interface HlsMediaRecovery {
  /** The media is being attached again, or the last try failed: its own position says nothing. */
  recovering: () => boolean;
  /**
   * Where the viewer is while `recovering`. Undefined when they were nowhere yet: the error came
   * before the scene was at its start or saved place, and 0 must not be taken for theirs.
   */
  heldPosition: () => number | undefined;
  /** Drops a waiting try: the viewer asked for the source again. */
  cancel: () => void;
}

/**
 * Takes over recovery from fatal media errors on this hls.js instance. Vidstack answers each one
 * with recoverMediaError() at once, without end and without telling anyone, and hls.js calls it for
 * a closed media source. So that call does nothing here, and the error handler below decides. Each
 * source gets its own tries.
 */
export function limitMediaRecovery(
  hls: Hls,
  /** Where the player knows the viewer to be. Undefined before the scene was at its place. */
  knownPlace: () => number | undefined,
  onFailure: (failure: HlsMediaFailure) => void
): HlsMediaRecovery {
  const recover = hls.recoverMediaError.bind(hls);
  hls.recoverMediaError = () => {};

  let media: HTMLMediaElement | null = null;
  let tries = 0;
  let timer: ReturnType<typeof setTimeout> | undefined;
  let failed = false;
  let restoring = false;
  let wantsPlay = false;
  let position: number | undefined;
  let played = 0;
  let lastTime: number | undefined;

  const cancel = () => {
    clearTimeout(timer);
    timer = undefined;
  };
  // The element's own time is 0 while an earlier try or the next source is still loading. It is
  // newer than the known place only during a jump.
  const hold = () => {
    if (media && !restoring) {
      const known = knownPlace();
      const jumping = known !== undefined && media.seeking && media.readyState >= 1;
      position = jumping ? media.currentTime : known;
    }
    restoring = true;
  };
  const fail = (failure: HlsMediaFailure) => {
    cancel();
    hold();
    failed = true;
    hls.stopLoad();
    onFailure(failure);
  };
  const attachAgain = () => {
    timer = undefined;
    if (!media) return;
    hold();
    // Attaching pauses the element without an event. Autoplay would start one the viewer paused.
    const playing = wantsPlay;
    if (!playing) media.autoplay = false;
    recover();
    if (playing) void media.play()?.catch(() => {});
  };
  // A jump does not wait, and its place counts: the waiting try starts there now.
  const onSeeking = () => {
    if (!media) return;
    if (restoring && media.readyState >= 1 && (position !== undefined || media.currentTime > 0))
      position = media.currentTime;
    if (timer === undefined) return;
    cancel();
    attachAgain();
  };
  const onTime = () => {
    if (!media) return;
    if (restoring && !media.seeking && media.readyState >= 2) restoring = false;
    const time = media.seeking || media.paused || restoring ? undefined : media.currentTime;
    const step = time !== undefined && lastTime !== undefined ? time - lastTime : 0;
    lastTime = time;
    // A larger step is a jump, not play.
    if (step > 0 && step <= 2) played += step;
    if (played >= MEDIA_PROGRESS_SECONDS) tries = 0;
  };
  let playedAfterError: MediaError | null = null;
  const onPlay = () => {
    wantsPlay = true;
    playedAfterError = media?.error ?? null;
  };
  // The browser itself pauses an element whose decoder failed; that is not the viewer's pause.
  // After a play on the failed element, the next one is.
  const onPause = () => {
    if (!media?.error || playedAfterError === media.error) wantsPlay = false;
  };
  const watch = (next: HTMLMediaElement | null) => {
    media?.removeEventListener('timeupdate', onTime);
    media?.removeEventListener('seeking', onSeeking);
    media?.removeEventListener('play', onPlay);
    media?.removeEventListener('pause', onPause);
    media = next;
    lastTime = undefined;
    media?.addEventListener('timeupdate', onTime);
    media?.addEventListener('seeking', onSeeking);
    media?.addEventListener('play', onPlay);
    media?.addEventListener('pause', onPause);
    wantsPlay = media !== null && !media.paused;
  };

  hls.on('hlsMediaAttached' as Events.MEDIA_ATTACHED, (_event, data) => {
    if (data.media !== media) watch(data.media);
    // hls.js has just started where the stream was first asked for; the viewer's place counts.
    if (restoring && !failed) hls.startLoad(position || hls.config.startPosition);
  });
  hls.on('hlsManifestLoading' as Events.MANIFEST_LOADING, () => {
    cancel();
    restoring = false;
    failed = false;
    tries = 0;
    played = 0;
    lastTime = undefined;
  });
  hls.on('hlsDestroying' as Events.DESTROYING, () => {
    cancel();
    restoring = false;
    failed = true;
    watch(null);
  });
  hls.on('hlsError' as Events.ERROR, (_event, data: ErrorData) => {
    // One answer an episode: errors while a try waits belong to it.
    // hls.js asks for a reset with an error it does not call fatal, and calls recoverMediaError()
    // for it itself.
    const reset = data.details === 'mediaSourceRequiresReset';
    if (failed || timer !== undefined || data.type !== 'mediaError') return;
    if (!data.fatal && !reset) return;
    if (REFUSED_CODEC.has(data.details)) return fail(refusal(data.mimeType));
    const delay = MEDIA_RETRY_DELAYS_MS[tries];
    if (delay === undefined) return fail('lasting');
    tries += 1;
    played = 0;
    hls.stopLoad();
    if (delay === 0) attachAgain();
    else timer = setTimeout(attachAgain, delay);
  });

  return {
    recovering: () => restoring,
    heldPosition: () => (restoring ? position : undefined),
    cancel,
  };
}
