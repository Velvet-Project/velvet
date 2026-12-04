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

const TICK_MS = 250;
const HAVE_FUTURE_DATA = 3;
// Each ends a stretch of play: startup or a resume, a pause, a seek, a new source.
const INTERRUPTIONS = ['play', 'pause', 'seeking', 'emptied'] as const;

interface BufferingDetectorOptions {
  /** Watch only while a planned stream plays. */
  enabled: boolean;
  immersive?: boolean;
  /** Buffering reached a threshold and counting starts again. */
  onBuffering: () => void;
  /** A counted mid-play wait began. */
  onWait?: () => void;
}

interface Wait {
  start: number;
  end?: number;
}

/** Reports mid-play waits for data after playback starts or resumes. */
export function useBufferingDetector(
  video: HTMLVideoElement | null,
  { enabled, immersive = false, onBuffering, onWait }: BufferingDetectorOptions
): void {
  const callbacks = useRef({ onBuffering, onWait });
  useEffect(() => {
    callbacks.current = { onBuffering, onWait };
  }, [onBuffering, onWait]);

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
      waits = [];
      current = undefined;
      callbacks.current.onBuffering();
    };
    const onWaiting = () => {
      if (!flowing || video.paused || video.seeking) return;
      flowing = false;
      current = { start: Date.now() };
      waits.push(current);
      callbacks.current.onWait?.();
      check();
    };
    const endWait = (isFlowing: boolean) => {
      flowing = isFlowing;
      if (!current) return;
      current.end = Date.now();
      current = undefined;
      check();
    };
    const resume = () => endWait(isPlaybackReady());
    const interrupt = () => endWait(false);
    const timer = setInterval(() => {
      if (current) check();
    }, TICK_MS);
    video.addEventListener('waiting', onWaiting);
    video.addEventListener('playing', resume);
    video.addEventListener('seeked', resume);
    for (const name of INTERRUPTIONS) video.addEventListener(name, interrupt);
    return () => {
      clearInterval(timer);
      video.removeEventListener('waiting', onWaiting);
      video.removeEventListener('playing', resume);
      video.removeEventListener('seeked', resume);
      for (const name of INTERRUPTIONS) video.removeEventListener(name, interrupt);
    };
  }, [enabled, immersive, video]);
}
