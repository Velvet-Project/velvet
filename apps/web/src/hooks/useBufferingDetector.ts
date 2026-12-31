import { useEffect, useRef } from 'react';

import {
  BUFFERING_TOTAL_MS,
  BUFFERING_TOTAL_WINDOW_MS,
  BUFFERING_WAIT_COUNT,
  BUFFERING_WAIT_WINDOW_MS,
  VR_BUFFERING_TOTAL_MS,
  VR_BUFFERING_WAIT_COUNT,
  VR_BUFFERING_WINDOW_MS,
} from '../modules/playback/networkShift';
import { HAVE_ENOUGH_DATA, playsNativeHls, watchStandstill } from '../modules/playback/standstill';
import { hasVRBuffer } from '../utils/vrFrameBudget';

const TICK_MS = 250;
/** How much longer a wait may last in which the server, not the line, was late with a piece. */
const LATE_SERVER_MS = 10_000;
const HAVE_FUTURE_DATA = 3;
// Each ends a stretch of play: startup or a resume, a pause, a seek, a new source.
const INTERRUPTIONS = ['play', 'pause', 'seeking', 'emptied'] as const;

interface BufferingDetectorOptions {
  /** Watch only while a planned stream plays. */
  enabled: boolean;
  immersive?: boolean;
  /**
   * Count a position that stands still in WebKit's own HLS player as a wait, whatever its events
   * say. Only for a converted stream: a copied one that stands still is the watchdog's.
   */
  standstill?: boolean;
  /** Buffering reached a threshold and counting starts again. */
  onBuffering: () => void;
  /** With `standstill`: whether the server was late with a piece that arrived within the last `ms`. */
  isServerLate?: (ms: number) => boolean;
  /** A counted mid-play wait began. */
  onWait?: () => void;
  /** With `standstill`: the source has its first picture but has not begun to play. */
  onStuckStart?: () => void;
  /** With `standstill`: the position moved. */
  onMove?: () => void;
}

interface Wait {
  start: number;
  end?: number;
  /** The server's fault, so it counts only when it lasts. */
  late?: boolean;
}

/** Reports mid-play waits for data after playback starts or resumes. */
export function useBufferingDetector(
  video: HTMLVideoElement | null,
  {
    enabled,
    immersive = false,
    standstill = false,
    onBuffering,
    isServerLate,
    onWait,
    onStuckStart,
    onMove,
  }: BufferingDetectorOptions
): void {
  const callbacks = useRef({ onBuffering, isServerLate, onWait, onStuckStart, onMove });
  useEffect(() => {
    callbacks.current = { onBuffering, isServerLate, onWait, onStuckStart, onMove };
  }, [onBuffering, isServerLate, onWait, onStuckStart, onMove]);

  useEffect(() => {
    if (!enabled || !video) return;
    const waitCount = immersive ? VR_BUFFERING_WAIT_COUNT : BUFFERING_WAIT_COUNT;
    const waitWindowMs = immersive ? VR_BUFFERING_WINDOW_MS : BUFFERING_WAIT_WINDOW_MS;
    const totalMs = immersive ? VR_BUFFERING_TOTAL_MS : BUFFERING_TOTAL_MS;
    const totalWindowMs = immersive ? VR_BUFFERING_WINDOW_MS : BUFFERING_TOTAL_WINDOW_MS;
    const isPlaybackReady = () =>
      !video.paused && !video.seeking && video.readyState >= HAVE_FUTURE_DATA;
    let flowing = isPlaybackReady();
    let waits: Wait[] = [];
    let current: Wait | undefined;
    let bufferedWaitAt: number | undefined;
    // In WebKit's own player only a moving position ends a wait, not `playing`. This is when it
    // last said `playing` during one.
    let held = false;
    let saidPlaying: number | undefined;
    // When it was paused during a wait nobody was told of. Pause and play does not free a standstill,
    // and the player then says no more than that it plays. After a long pause it is a new start.
    let pausedInWait: number | undefined;
    const holdsWaits = () => standstill && playsNativeHls(video);
    const check = () => {
      const now = Date.now();
      waits = waits.filter((wait) => (wait.end ?? now) > now - waitWindowMs);
      const recent = waits.filter((wait) => wait.start > now - waitWindowMs).length;
      const windowStart = now - totalWindowMs;
      const waited = waits.reduce(
        (total, wait) => total + Math.max(0, (wait.end ?? now) - Math.max(wait.start, windowStart)),
        0
      );
      if (recent < waitCount && waited < totalMs) return;
      const lasted = current ? now - current.start : Infinity;
      if (
        current &&
        lasted < totalMs + LATE_SERVER_MS &&
        callbacks.current.isServerLate?.(lasted)
      ) {
        current.late = true;
        return;
      }
      waits = [];
      current = undefined;
      pausedInWait = undefined;
      callbacks.current.onBuffering();
    };
    const beginWait = (start: number) => {
      flowing = false;
      held = holdsWaits();
      saidPlaying = undefined;
      current = { start };
      waits.push(current);
      callbacks.current.onWait?.();
      check();
    };
    const onWaiting = () => {
      if (!flowing || video.paused || video.seeking) return;
      // On converted VR a busy compositor can emit brief waits despite
      // healthy MSE ranges. Avoid replacing the stream (and its decoder)
      // twice for a local rendering hitch. A sustained wait still counts.
      if (immersive && standstill && !holdsWaits() && hasVRBuffer(video)) {
        bufferedWaitAt ??= Date.now();
        return;
      }
      const start = bufferedWaitAt ?? Date.now();
      bufferedWaitAt = undefined;
      beginWait(start);
    };
    const checkBufferedWait = () => {
      if (bufferedWaitAt === undefined) return;
      if (Date.now() - bufferedWaitAt < totalMs && hasVRBuffer(video)) return;
      const start = bufferedWaitAt;
      bufferedWaitAt = undefined;
      beginWait(start);
    };
    const endWait = (isFlowing: boolean, end = Date.now()) => {
      bufferedWaitAt = undefined;
      flowing = isFlowing;
      held = false;
      if (!current) return;
      if (current.late) waits.pop();
      current.end = end;
      current = undefined;
      check();
    };
    const resume = () => {
      checkBufferedWait();
      if (held) saidPlaying = Date.now();
      else endWait(isPlaybackReady());
    };
    const interrupt = () => endWait(false);
    const forgetPause = () => {
      pausedInWait = undefined;
    };
    // It looks before the count does, so that sleep is no wait.
    const stopWatching = standstill
      ? watchStandstill(video, {
          onStand: (since) => {
            // After a report the position has to move first.
            if (!current && !held) beginWait(since);
          },
          onMove: () => {
            forgetPause();
            if (!flowing) {
              // It moved as soon as it said so, a look ago at most.
              const now = Date.now();
              const atOnce = saidPlaying !== undefined && now - saidPlaying <= 2 * TICK_MS;
              endWait(isPlaybackReady(), atOnce ? saidPlaying : now);
            }
            callbacks.current.onMove?.();
          },
          // A hidden page or a sleeping device does not wait for the line.
          onRelease: (at) => {
            if (!held) return;
            endWait(false, Math.max(at, current?.start ?? at));
            // A report, also one from ending it, leaves no waits.
            pausedInWait = video.paused && waits.length > 0 ? at : undefined;
          },
          onStuckStart: () => {
            if (Date.now() - (pausedInWait ?? -Infinity) > BUFFERING_WAIT_WINDOW_MS) {
              callbacks.current.onStuckStart?.();
              return;
            }
            // It goes on standing where it stood before the pause.
            pausedInWait = undefined;
            waits = [];
            callbacks.current.onBuffering();
          },
        })
      : undefined;
    const timer = setInterval(() => {
      checkBufferedWait();
      // It says it plays, with enough data: if it stands now, the decoder is slow, not the line.
      if (held && saidPlaying !== undefined && video.readyState === HAVE_ENOUGH_DATA)
        endWait(isPlaybackReady());
      if (current) check();
    }, TICK_MS);
    video.addEventListener('waiting', onWaiting);
    video.addEventListener('playing', resume);
    video.addEventListener('seeked', resume);
    for (const name of INTERRUPTIONS) video.addEventListener(name, interrupt);
    video.addEventListener('seeking', forgetPause);
    video.addEventListener('emptied', forgetPause);
    return () => {
      clearInterval(timer);
      stopWatching?.();
      video.removeEventListener('waiting', onWaiting);
      video.removeEventListener('playing', resume);
      video.removeEventListener('seeked', resume);
      for (const name of INTERRUPTIONS) video.removeEventListener(name, interrupt);
      video.removeEventListener('seeking', forgetPause);
      video.removeEventListener('emptied', forgetPause);
    };
  }, [enabled, immersive, standstill, video]);
}
