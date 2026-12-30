import { useEffect, useRef } from 'react';

import type { DirectPlayFailureReason } from '../platform/velvet/browserPlayback';

/** How long a direct-play source may go without a decoded frame. */
export const DIRECT_PLAY_FIRST_FRAME_MS = 8000;

const TICK_MS = 500;
/** Canvas samples are taken every few ticks: one small draw and read. */
const CANVAS_SAMPLE_TICKS = 3;
const CANVAS_WIDTH = 32;
const CANVAS_HEIGHT = 18;
const HAVE_METADATA = 1;
const HAVE_CURRENT_DATA = 2;
const HAVE_FUTURE_DATA = 3;
const MEDIA_ERR_DECODE = 3;
const MEDIA_ERR_SRC_NOT_SUPPORTED = 4;

/**
 * Whether the element's error is a decoder failure: a decode error, or a source it rejected after
 * it had received data (with nothing received it may be the network or the manifest).
 */
export function decoderRejected(element: HTMLVideoElement): boolean {
  const code = element.error?.code;
  if (code === MEDIA_ERR_DECODE) return true;
  if (code !== MEDIA_ERR_SRC_NOT_SUPPORTED) return false;
  return element.readyState >= HAVE_METADATA || (element.buffered?.length ?? 0) > 0;
}

interface DirectPlayWatchdogOptions {
  /** Watch only while the plan copies the source video (direct play). */
  enabled: boolean;
  /** `decoderFailed`: the decoder failed on the frame, which the reason alone does not say. */
  onFailure: (reason: DirectPlayFailureReason, decoderFailed?: boolean) => void;
  /**
   * Called once when playback runs for the whole window with no frame
   * signal at all, so a stall cannot be judged: the player then shows its
   * manual "Play converted".
   */
  onNoFrameSignal?: () => void;
  timeoutMs?: number;
}

type FrameMetadata = { presentedFrames?: number };
type FrameVideo = HTMLVideoElement & {
  requestVideoFrameCallback?: (callback: (now: number, metadata: FrameMetadata) => void) => number;
  cancelVideoFrameCallback?: (handle: number) => void;
};

/**
 * Samples a small region of the picture through a canvas. Returns a hash of
 * the pixels, or null when the picture cannot be read (no 2D context, a
 * cross-origin source that taints the canvas, or no frame yet); after a
 * failed read the sampler is unavailable for good.
 */
function canvasSampler(element: HTMLVideoElement): {
  sample: () => number | null;
  available: () => boolean;
} {
  let context: CanvasRenderingContext2D | null = null;
  let usable = true;
  try {
    const canvas = document.createElement('canvas');
    canvas.width = CANVAS_WIDTH;
    canvas.height = CANVAS_HEIGHT;
    context = canvas.getContext('2d', { willReadFrequently: true });
  } catch {
    context = null;
  }
  if (!context) usable = false;
  return {
    available: () => usable,
    sample: () => {
      if (!usable || !context || element.readyState < HAVE_CURRENT_DATA) return null;
      try {
        context.drawImage(element, 0, 0, CANVAS_WIDTH, CANVAS_HEIGHT);
        const pixels = context.getImageData(0, 0, CANVAS_WIDTH, CANVAS_HEIGHT).data;
        // FNV-1a over the pixels: any change in the region changes the hash.
        let hash = 0x811c9dc5;
        for (let index = 0; index < pixels.length; index += 1) {
          hash = Math.imul(hash ^ pixels[index], 0x01000193);
        }
        return hash >>> 0;
      } catch {
        // A tainted canvas (cross-origin media) or an unreadable frame.
        usable = false;
        return null;
      }
    },
  };
}

/**
 * Whether the page composites the video, so its frame callbacks fire: in the
 * document, rendered (not display:none, visibility:hidden or opacity 0, its
 * own or an ancestor's) and at least partly in the viewport. The VR viewer
 * keeps its texture video in the page at opacity 0; it is not composited.
 */
function composited(element: HTMLVideoElement): boolean {
  if (!element.isConnected) return false;
  try {
    const visible = (
      element as HTMLVideoElement & {
        checkVisibility?: (options: Record<string, boolean>) => boolean;
      }
    ).checkVisibility;
    if (
      typeof visible === 'function' &&
      !visible.call(element, { checkOpacity: true, checkVisibilityCSS: true })
    ) {
      return false;
    }
    const style = window.getComputedStyle(element);
    if (style.display === 'none' || style.visibility === 'hidden' || Number(style.opacity) === 0) {
      return false;
    }
    const rect = element.getBoundingClientRect();
    return (
      rect.width > 0 &&
      rect.height > 0 &&
      rect.bottom > 0 &&
      rect.right > 0 &&
      rect.top < window.innerHeight &&
      rect.left < window.innerWidth
    );
  } catch {
    return false;
  }
}

/**
 * Reports a direct-play source the browser cannot play, at most once per
 * video, for as long as it plays:
 * - `stalled`: frame counters that had been moving (decoded minus dropped,
 *   from getVideoPlaybackQuality) stopped for about 8 s of play time while
 *   data was buffered: a frozen decoder, remembered.
 * - `stalled_unverified`: the picture stopped for that long by a weaker
 *   frame signal (frame callbacks, or a canvas sample of the picture) even
 *   if the playback clock kept moving; this session only.
 * - `decode_error`: the element rejected data it had received, at any time
 *   (`stalled_unverified` when hls.js feeds it: see onError).
 * - `no_first_frame`: nothing played within about 8 s of play time;
 *   not remembered.
 * Video progress comes from an independent frame signal, in this order:
 * requestVideoFrameCallback (while the page composites the video, checked
 * every tick; one it does not, such as the VR viewer's opacity-0 texture
 * video, may get no callbacks, so their absence is not judged there), frame counters once they have moved,
 * then a canvas sample of a small region every 1.5 s (media is same-origin,
 * through the gateway) once the sampled picture has changed at least once,
 * so a static title card at the start is never read as a frozen picture.
 * With a frame signal, a moving clock alone is not progress, so a frozen
 * picture behind a moving audio clock is caught. With no signal at all the
 * stall is not judged automatically (the player's "Play converted" stays the
 * way out). A picture that stays still for the whole window after it moved
 * (a long still shot) can still read as stalled_unverified: session only. Paused or hidden time never counts (a background tab
 * throttles timers and stops rendering); showing the tab again restarts the
 * window. Waiting for data mid-stream is not a stall.
 */
export function useDirectPlayWatchdog(
  video: HTMLVideoElement | null,
  {
    enabled,
    onFailure,
    onNoFrameSignal,
    timeoutMs = DIRECT_PLAY_FIRST_FRAME_MS,
  }: DirectPlayWatchdogOptions
): void {
  const onFailureRef = useRef(onFailure);
  const onNoFrameSignalRef = useRef(onNoFrameSignal);
  useEffect(() => {
    onFailureRef.current = onFailure;
    onNoFrameSignalRef.current = onNoFrameSignal;
  }, [onFailure, onNoFrameSignal]);

  useEffect(() => {
    if (!enabled || !video) return;
    const element = video as FrameVideo;
    let reported = false;
    let started = false;
    let readySignal = false;
    let presented = 0;
    let callbackHandle: number | undefined;
    const frameCallbacks = typeof element.requestVideoFrameCallback === 'function';
    let request = 0;
    let requestAtTick = 0;
    const askForFrame = () => {
      const own = ++request;
      callbackHandle = element.requestVideoFrameCallback?.((_now, metadata) => {
        // A cancelled one may still come.
        if (own !== request) return;
        presented = Math.max(presented + 1, metadata?.presentedFrames ?? 0);
        askForFrame();
      });
    };
    if (frameCallbacks) askForFrame();
    // WebKit can lose a request, and answers the next only when none was open, no matter whose. So
    // while the page does not show the video, as behind the VR view or scrolled out of view, one
    // without an answer for a tick is cancelled, and the next comes a tick later. A video the page
    // shows keeps its request: there a missing answer counts against it. If it is shown again just
    // as none is open, the next still comes.
    const letGoOfLostRequest = (clockMoved: boolean) => {
      if (callbackHandle === undefined) askForFrame();
      else if (!clockMoved || composited(element)) return;
      else if (request === requestAtTick) {
        element.cancelVideoFrameCallback?.(callbackHandle);
        callbackHandle = undefined;
        request += 1;
      }
      requestAtTick = request;
    };
    const decodedFrames = () => {
      if (typeof element.getVideoPlaybackQuality !== 'function') return 0;
      try {
        const quality = element.getVideoPlaybackQuality();
        // Frames dropped before decoding are not progress.
        return Math.max(0, quality.totalVideoFrames - quality.droppedVideoFrames);
      } catch {
        return 0;
      }
    };
    // Counters are a signal only after they have moved at least once.
    const initialFrames = decodedFrames();
    let countersMoved = false;
    // Missing frame callbacks count only while the page composites the video
    // (checked every tick: the VR viewer hides its video at opacity 0 after
    // callbacks fired); callbacks that do fire are always progress.
    const callbackSignal = () => frameCallbacks && composited(element);
    let canvas: ReturnType<typeof canvasSampler> | null = null;
    let canvasHash: number | null = null;
    let canvasSampled = false;
    let canvasMoved = false;
    let ticksSinceSample = 0;
    // The canvas is a signal only after the sampled picture has changed.
    const canvasSignal = () => canvasMoved && (canvas?.available() ?? false);
    const frameSignal = () => countersMoved || callbackSignal() || canvasSignal();
    const hidden = () => typeof document !== 'undefined' && document.visibilityState === 'hidden';
    const hasData = () => {
      if (element.readyState >= HAVE_FUTURE_DATA) return true;
      const ranges = element.buffered;
      for (let index = 0; index < (ranges?.length ?? 0); index += 1) {
        if (
          ranges.start(index) <= element.currentTime + 0.1 &&
          ranges.end(index) - element.currentTime >= 0.5
        ) {
          return true;
        }
      }
      return false;
    };
    let lastFrames = decodedFrames();
    let lastPresented = presented;
    let lastTime = element.currentTime;
    let waitedMs = 0;
    let withDataMs = 0;
    let unsignaledMs = 0;
    let unsignaledNoticed = false;
    const rebase = () => {
      lastFrames = decodedFrames();
      lastPresented = presented;
      lastTime = element.currentTime;
      waitedMs = 0;
      withDataMs = 0;
    };
    const fail = (reason: DirectPlayFailureReason, ...decoderFailed: [true?]) => {
      if (reported) return;
      reported = true;
      onFailureRef.current(reason, ...decoderFailed);
    };
    // Only when no stronger signal exists: one small canvas read.
    const canvasChanged = () => {
      if (countersMoved || callbackSignal()) return false;
      ticksSinceSample += 1;
      if (canvasSampled && ticksSinceSample < CANVAS_SAMPLE_TICKS) return false;
      ticksSinceSample = 0;
      canvas ??= canvasSampler(element);
      const hash = canvas.sample();
      if (hash === null) return false;
      const changed = canvasSampled && hash !== canvasHash;
      canvasSampled = true;
      canvasHash = hash;
      if (changed) canvasMoved = true;
      return changed;
    };
    const tick = () => {
      if (reported || element.paused || element.ended || hidden()) return;
      const frames = decodedFrames();
      if (frames > initialFrames) countersMoved = true;
      const time = element.currentTime;
      if (frameCallbacks) letGoOfLostRequest(time > lastTime);
      const firstFrameReady = !started && readySignal && element.readyState >= HAVE_CURRENT_DATA;
      const timeProgress = time > lastTime + 0.05 || firstFrameReady;
      const frameProgress = frames > lastFrames || presented > lastPresented || canvasChanged();
      lastTime = time;
      if (frameSignal()) unsignaledMs = 0;
      else if (started && !unsignaledNoticed && (unsignaledMs += TICK_MS) >= timeoutMs) {
        unsignaledNoticed = true;
        onNoFrameSignalRef.current?.();
      }
      if (frameProgress || (timeProgress && !frameSignal())) {
        started = true;
        lastFrames = frames;
        lastPresented = presented;
        waitedMs = 0;
        withDataMs = 0;
        return;
      }
      // A moving clock with a frame signal that does not move: the clock is
      // not progress, but playback did start.
      if (timeProgress) started = true;
      waitedMs += TICK_MS;
      if (hasData()) withDataMs += TICK_MS;
      if (withDataMs >= timeoutMs && frameSignal()) {
        // Only counters that had moved prove a frozen decoder; callbacks or
        // a canvas sample are reported for this session.
        fail(countersMoved ? 'stalled' : 'stalled_unverified');
      } else if (!started && waitedMs >= timeoutMs) {
        fail('no_first_frame');
      }
    };
    const onReady = () => {
      readySignal = true;
    };
    const onError = () => {
      // hls.js (a blob: source) reports a refused codec itself. Data that fails after the codec was
      // accepted may be this file's alone, so it must not be remembered for the device.
      const fedByHls = element.currentSrc?.startsWith('blob:');
      if (decoderRejected(element)) {
        if (fedByHls) fail('stalled_unverified', true);
        else fail('decode_error');
      } else if (element.error?.code === MEDIA_ERR_SRC_NOT_SUPPORTED) fail('no_first_frame');
    };
    const onVisibility = () => {
      if (!hidden()) rebase();
    };
    const timer = setInterval(tick, TICK_MS);
    document.addEventListener('visibilitychange', onVisibility);
    // Play and seeks start a new window; paused time never counts.
    element.addEventListener('play', rebase);
    element.addEventListener('seeking', rebase);
    element.addEventListener('seeked', rebase);
    element.addEventListener('loadeddata', onReady);
    element.addEventListener('error', onError);
    return () => {
      clearInterval(timer);
      document.removeEventListener('visibilitychange', onVisibility);
      if (callbackHandle !== undefined) element.cancelVideoFrameCallback?.(callbackHandle);
      element.removeEventListener('play', rebase);
      element.removeEventListener('seeking', rebase);
      element.removeEventListener('seeked', rebase);
      element.removeEventListener('loadeddata', onReady);
      element.removeEventListener('error', onError);
    };
  }, [enabled, timeoutMs, video]);
}
