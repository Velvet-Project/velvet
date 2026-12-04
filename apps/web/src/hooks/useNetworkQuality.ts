import { useEffect, useRef, type RefObject } from 'react';

import {
  STEP_UP_AFTER_MS,
  STEP_UP_LOCKOUT_MS,
  type NetworkShiftAction,
} from '../modules/playback/networkShift';
import {
  bufferedEndAt,
  bufferedGrowthKbps,
  hlsThroughputKbps,
  type BufferedSample,
} from '../platform/velvet/networkThroughput';
import { useBufferingDetector } from './useBufferingDetector';

/** When the last step up was asked for, and whether buffering soon after it ended step-ups. */
export interface NetworkStepUp {
  at?: number;
  locked: boolean;
}

/** The session a player's network shifts go to, as useCanonicalPlaybackSource returns it. */
export interface NetworkShiftSource {
  plan: { rendition?: { bitrate?: number }; networkCap?: { bitrate: number } } | null;
  canStepUp: boolean;
  /** Asks for a new session at the position in seconds. */
  shiftNetwork: (action: NetworkShiftAction, position: number, measuredKbps?: number) => unknown;
  /** Step-up state that outlives the player, which remounts for each session. */
  stepUp?: RefObject<NetworkStepUp>;
}

const SAMPLE_MS = 1_000;
const SAMPLE_WINDOW_MS = 10_000;

interface NetworkQualityOptions {
  /** Watch only while a planned stream plays. */
  enabled: boolean;
  immersive?: boolean;
  /** Whether the current plan's network cap can step up. */
  canStepUp: boolean;
  /** What the stream sends, in bits/s. */
  bitrate: number;
  /** hls.js's current bandwidth estimate in bits/s, supplied only for hls.js playback. */
  hlsBandwidth?: () => number | undefined;
  /** Step-up state that outlives this hook, as through a player remount; else its own. */
  stepUp?: RefObject<NetworkStepUp>;
  onDown: (measuredKbps?: number) => void;
  onUp: () => void;
}

/** Reports buffering with a throughput estimate and asks for more quality after smooth playback. */
export function useNetworkQuality(
  video: HTMLVideoElement | null,
  options: NetworkQualityOptions
): void {
  const { enabled, canStepUp, bitrate } = options;
  const latest = useRef(options);
  useEffect(() => {
    latest.current = options;
  }, [options]);

  // Keep the lockout through source and media element changes within this playback.
  const ownStepUp = useRef<NetworkStepUp>({ locked: false });
  const stepUp = options.stepUp ?? ownStepUp;
  const detectorCallbacks = useRef<{ onWait: () => void; onBuffering: () => void } | null>(null);

  useEffect(() => {
    if (!enabled || !video) return;
    let samples: BufferedSample[] = [];
    let smoothMs = 0;
    let playingSince: number | undefined;
    let stepUpTimer: ReturnType<typeof setTimeout> | undefined;
    let downReportedForWait = false;

    const isPlaybackReady = () =>
      !video.paused && !video.seeking && video.readyState >= video.HAVE_FUTURE_DATA;
    const stopTracking = () => {
      if (playingSince === undefined) return;
      smoothMs += Date.now() - playingSince;
      playingSince = undefined;
      clearTimeout(stepUpTimer);
    };
    const resumeTracking = () => {
      if (!canStepUp || stepUp.current.locked || playingSince !== undefined || !isPlaybackReady())
        return;
      playingSince = Date.now();
      stepUpTimer = setTimeout(() => {
        stopTracking();
        smoothMs = 0;
        if (!isPlaybackReady()) return;
        stepUp.current.at = Date.now();
        resumeTracking();
        latest.current.onUp();
      }, STEP_UP_AFTER_MS - smoothMs);
    };
    const reportDown = () => {
      const { hlsBandwidth, onDown } = latest.current;
      onDown(hlsThroughputKbps(hlsBandwidth?.()) ?? bufferedGrowthKbps(samples, bitrate));
    };
    detectorCallbacks.current = {
      onBuffering: () => {
        if (!downReportedForWait) reportDown();
      },
      onWait: () => {
        stopTracking();
        smoothMs = 0;
        downReportedForWait = false;
        const lastStepUpAt = stepUp.current.at;
        if (lastStepUpAt === undefined || Date.now() - lastStepUpAt >= STEP_UP_LOCKOUT_MS) return;
        stepUp.current = { locked: true };
        downReportedForWait = true;
        reportDown();
      },
    };

    const onSeeking = () => {
      stopTracking();
      samples = [];
    };
    const onEmptied = () => {
      onSeeking();
      smoothMs = 0;
    };
    const listeners = [
      ['playing', resumeTracking],
      ['seeked', resumeTracking],
      ['play', stopTracking],
      ['pause', stopTracking],
      ['waiting', stopTracking],
      ['ended', stopTracking],
      ['seeking', onSeeking],
      ['emptied', onEmptied],
    ] as const;
    for (const [name, listener] of listeners) video.addEventListener(name, listener);
    resumeTracking();

    const sampleTimer = setInterval(() => {
      const at = Date.now();
      const bufferedEnd = bufferedEndAt(video);
      const previous = samples.at(-1);
      if (previous && bufferedEnd < previous.bufferedEnd) samples = [];
      samples = samples.filter((entry) => entry.at > at - SAMPLE_WINDOW_MS);
      samples.push({ at, bufferedEnd });
    }, SAMPLE_MS);

    return () => {
      clearInterval(sampleTimer);
      clearTimeout(stepUpTimer);
      for (const [name, listener] of listeners) video.removeEventListener(name, listener);
      detectorCallbacks.current = null;
    };
  }, [bitrate, canStepUp, enabled, stepUp, video]);

  useBufferingDetector(video, {
    enabled,
    immersive: options.immersive,
    onBuffering: () => detectorCallbacks.current?.onBuffering(),
    onWait: () => detectorCallbacks.current?.onWait(),
  });
}
