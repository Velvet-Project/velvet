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
import { playsNativeHls } from '../modules/playback/standstill';
import { firstPieceSeconds, watchNativePieces } from '../platform/velvet/nativePieces';
import { useBufferingDetector } from './useBufferingDetector';

/** When the last step up was asked for, and whether buffering soon after it ended step-ups. */
export interface NetworkStepUp {
  at?: number;
  locked: boolean;
  /** Buffering was reported, and no source has played well since. */
  lowered?: boolean;
}

/** The session a player's network shifts go to, as useCanonicalPlaybackSource returns it. */
export interface NetworkShiftSource {
  plan: {
    rendition?: { bitrate?: number };
    networkCap?: { bitrate: number };
    streamPlan?: { video?: { action?: string } };
  } | null;
  canStepUp: boolean;
  /** Asks for a new session at the position in seconds. */
  shiftNetwork: (action: NetworkShiftAction, position: number, measuredKbps?: number) => unknown;
  /** Step-up state that outlives the player, which remounts for each session. */
  stepUp?: RefObject<NetworkStepUp>;
}

const SAMPLE_MS = 1_000;
const SAMPLE_WINDOW_MS = 10_000;
/** A piece that arrived this long before a report still tells about the line. */
const RECENT_PIECE_MS = 8_000;
/** Without one, the last piece still does for this long: on a very slow line each takes long. */
const LAST_PIECE_MS = 30_000;
/** This many looks at a moving position in a row: about three seconds of play. */
const SETTLED_MOVES = 12;

interface NetworkQualityOptions {
  /** Watch only while a planned stream plays. */
  enabled: boolean;
  immersive?: boolean;
  /** The server converts the video, so a standstill is not a copied file the browser can't play. */
  converted?: boolean;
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
  const { enabled, canStepUp, bitrate, converted } = options;
  const latest = useRef(options);
  useEffect(() => {
    latest.current = options;
  }, [options]);

  // Keep the lockout through source and media element changes within this playback.
  const ownStepUp = useRef<NetworkStepUp>({ locked: false });
  const stepUp = options.stepUp ?? ownStepUp;
  const detectorCallbacks = useRef<{
    onWait: () => void;
    onBuffering: () => void;
    isServerLate: (ms: number) => boolean;
    onStuckStart: () => void;
    onMove: () => void;
  } | null>(null);

  useEffect(() => {
    if (!enabled || !video) return;
    let samples: BufferedSample[] = [];
    let smoothMs = 0;
    let playingSince: number | undefined;
    let stepUpTimer: ReturnType<typeof setTimeout> | undefined;
    let downReportedForWait = false;
    // The source that plays on while its replacement is prepared says nothing about the new one.
    let afterDown = Boolean(stepUp.current.lowered);
    let moves = 0;
    let startReported = false;
    const pieces = converted ? watchNativePieces() : undefined;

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
      stepUp.current.lowered = true;
      if (pieces && playsNativeHls(video)) {
        // Its buffered end stands still while pieces arrive, so growth is no speed there.
        onDown(
          pieces.fastest(video.currentSrc, startReported ? undefined : RECENT_PIECE_MS) ??
            pieces.newest(video.currentSrc, LAST_PIECE_MS)
        );
        return;
      }
      onDown(hlsThroughputKbps(hlsBandwidth?.()) ?? bufferedGrowthKbps(samples, bitrate));
    };
    detectorCallbacks.current = {
      isServerLate: (ms) =>
        playsNativeHls(video) && Boolean(pieces?.serverLate(video.currentSrc, ms)),
      onBuffering: () => {
        if (!downReportedForWait) reportDown();
      },
      onWait: () => {
        stopTracking();
        smoothMs = 0;
        downReportedForWait = false;
        const lastStepUpAt = stepUp.current.at;
        if (lastStepUpAt === undefined || Date.now() - lastStepUpAt >= STEP_UP_LOCKOUT_MS) return;
        stepUp.current = { ...stepUp.current, at: undefined, locked: true };
        downReportedForWait = true;
        reportDown();
      },
      onStuckStart: () => {
        // Only a stream that was just lowered: if it can't begin either, the line is slower yet.
        // Not when its pieces come fast enough: then the server is still busy converting. And not
        // once it moved: then it is no start, and its first piece may be gone in part.
        if (!afterDown || moves || startReported) return;
        if (!pieces?.tooSlow(video.currentSrc, firstPieceSeconds(video))) return;
        startReported = true;
        reportDown();
      },
      onMove: () => {
        if (!afterDown || ++moves < SETTLED_MOVES) return;
        afterDown = false;
        stepUp.current.lowered = false;
      },
    };

    const onSeeking = () => {
      stopTracking();
      samples = [];
    };
    const onEmptied = () => {
      onSeeking();
      smoothMs = 0;
      afterDown = Boolean(stepUp.current.lowered);
      moves = 0;
      startReported = false;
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
      pieces?.stop();
      clearInterval(sampleTimer);
      clearTimeout(stepUpTimer);
      for (const [name, listener] of listeners) video.removeEventListener(name, listener);
      detectorCallbacks.current = null;
    };
  }, [bitrate, canStepUp, converted, enabled, stepUp, video]);

  useBufferingDetector(video, {
    enabled,
    immersive: options.immersive,
    standstill: options.converted,
    onBuffering: () => detectorCallbacks.current?.onBuffering(),
    isServerLate: (ms) => detectorCallbacks.current?.isServerLate(ms) ?? false,
    onWait: () => detectorCallbacks.current?.onWait(),
    onStuckStart: () => detectorCallbacks.current?.onStuckStart(),
    onMove: () => detectorCallbacks.current?.onMove(),
  });
}
