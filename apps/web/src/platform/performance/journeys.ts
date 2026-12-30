import { recordFrameTiming } from './playbackTiming';
import { appVersion } from '../../config/build';
// Client journey timing: marks a journey when the user acts and measures it when the result has
// rendered, using User Timing (performance.mark/measure) so journeys also show up in DevTools.
// Samples are numbers only: journey, platform, build and duration. Never ids, URLs or titles.

export type JourneyName =
  'app_ready' | 'browse_page' | 'search_results' | 'scene_open' | 'play_first_frame';

export interface JourneySample {
  journey: JourneyName;
  platform: 'web';
  build: string;
  durationMs: number;
  serverMs?: number;
}

type UserTiming = Pick<Performance, 'now'> &
  Partial<Pick<Performance, 'mark' | 'measure' | 'clearMarks' | 'clearMeasures'>>;

interface JourneyTrackerOptions {
  performance: UserTiming;
  build: string;
  onSample: (sample: JourneySample) => void;
}

export type PlaybackDelivery = 'direct' | 'remux' | 'audio_only' | 'video_transcode';

export interface JourneyTracker {
  start: (journey: Exclude<JourneyName, 'app_ready'>) => void;
  startIfIdle: (journey: Exclude<JourneyName, 'app_ready'>) => void;
  complete: (journey: Exclude<JourneyName, 'app_ready'>) => void;
  completeAppReady: () => void;
  cancelBrowse: () => void;
  cancelAll: () => void;
  markHidden: () => void;
  observeFirstFrame: (video: HTMLVideoElement, delivery?: PlaybackDelivery) => () => void;
}

/** How long after it plays the first frame may still come. */
const LOST_FRAME_MS = 2_000;
const MAX_DURATION_MS = 600_000;
const PREFIX = 'velvet:journey:';

export const sanitizeBuildLabel = (value: string | undefined): string => {
  const cleaned = (value ?? '').replace(/[^A-Za-z0-9._+-]+/g, '-').slice(0, 64);
  return cleaned || 'unknown';
};

export const createJourneyTracker = ({
  performance: perf,
  build,
  onSample,
}: JourneyTrackerOptions): JourneyTracker => {
  const pending = new Map<JourneyName, number>();
  let appReadyDone = false;
  let documentWasHidden = false;

  const safely = (action: () => void) => {
    try {
      action();
    } catch {
      // User Timing is diagnostic; a failing mark must never affect the app.
    }
  };

  const measure = (journey: JourneyName, startTime: number, startMark?: string): number => {
    const endTime = perf.now();
    const name = `${PREFIX}${journey}`;
    let duration = endTime - startTime;
    if (perf.mark && perf.measure) {
      safely(() => {
        perf.mark!(`${name}:end`);
        const entry = startMark
          ? perf.measure!(name, startMark, `${name}:end`)
          : perf.measure!(name, undefined, `${name}:end`);
        if (entry && Number.isFinite(entry.duration)) duration = entry.duration;
      });
      safely(() => {
        if (startMark) perf.clearMarks?.(startMark);
        perf.clearMarks?.(`${name}:end`);
        perf.clearMeasures?.(name);
      });
    }
    return duration;
  };

  const emit = (journey: JourneyName, durationMs: number) => {
    if (!Number.isFinite(durationMs) || durationMs < 0 || durationMs > MAX_DURATION_MS) return;
    onSample({ journey, platform: 'web', build, durationMs: Math.round(durationMs) });
  };

  const start: JourneyTracker['start'] = (journey) => {
    pending.set(journey, perf.now());
    if (perf.mark) safely(() => perf.mark!(`${PREFIX}${journey}:start`));
  };

  const complete: JourneyTracker['complete'] = (journey) => {
    const startTime = pending.get(journey);
    if (startTime === undefined) return;
    pending.delete(journey);
    emit(journey, measure(journey, startTime, `${PREFIX}${journey}:start`));
  };

  return {
    start,
    startIfIdle: (journey) => {
      if (!pending.has(journey)) start(journey);
    },
    complete,
    completeAppReady: () => {
      if (appReadyDone) return;
      appReadyDone = true;
      // A load that spent time in a background tab does not describe app startup.
      if (documentWasHidden) return;
      emit('app_ready', measure('app_ready', 0));
    },
    cancelBrowse: () => pending.delete('browse_page'),
    cancelAll: () => pending.clear(),
    markHidden: () => {
      documentWasHidden = true;
      pending.clear();
    },
    observeFirstFrame: (video, delivery) => {
      let frame: number | undefined;
      let decodedAt: number | undefined;
      // loadeddata means a decoded frame is available. The compositor can
      // still take time to present it. Do not infer a duration on fallback.
      const decoded = () => {
        decodedAt = perf.now();
      };
      let stopped = false;
      let lost: ReturnType<typeof setTimeout> | undefined;
      // A frame that never comes gives no sample. Its request must not stay open: WebKit then
      // answers no one else's either.
      const giveUpLater = () => {
        lost ??= setTimeout(() => {
          pending.delete('play_first_frame');
          stop();
        }, LOST_FRAME_MS);
      };
      const stop = () => {
        stopped = true;
        clearTimeout(lost);
        video.removeEventListener('playing', giveUpLater);
        video.removeEventListener('loadeddata', decoded);
        video.removeEventListener('loadeddata', onFirstFrame);
        video.removeEventListener('playing', onFirstFrame);
        if (frame !== undefined) video.cancelVideoFrameCallback(frame);
      };
      const onFirstFrame = () => {
        if (stopped) return;
        frame = undefined;
        // Local User Timing only. The uploaded journey keeps its existing schema.
        if (delivery && pending.has('play_first_frame') && perf.measure) {
          const name = `${PREFIX}play_first_frame:${delivery}`;
          safely(() => {
            perf.measure!(name, `${PREFIX}play_first_frame:start`);
            perf.clearMeasures?.(name);
          });
        }
        complete('play_first_frame');
        stop();
      };
      if (video.readyState >= 2) {
        onFirstFrame();
      } else if (typeof video.requestVideoFrameCallback === 'function') {
        video.addEventListener('loadeddata', decoded, { once: true });
        video.addEventListener('playing', giveUpLater);
        frame = video.requestVideoFrameCallback((_, metadata) => {
          if (stopped) return;
          const start = pending.get('play_first_frame');
          if (start !== undefined) {
            // A busy main thread can deliver a callback long after display.
            // Keep the original end-to-end sample and split only local timing.
            const callbackAt = perf.now();
            const display = metadata.expectedDisplayTime;
            const displayAt = display >= start && display <= callbackAt ? display : undefined;
            recordFrameTiming(perf, decodedAt, displayAt, callbackAt);
          }
          onFirstFrame();
        });
      } else {
        video.addEventListener('loadeddata', onFirstFrame);
        video.addEventListener('playing', onFirstFrame);
      }
      return stop;
    },
  };
};

// ---------------------------------------------------------------------------------------------
// App-wide tracker. Samples go to whatever reporter is attached (see journeyReporting.ts); until
// one is attached they are discarded, which keeps tests and non-browser contexts inert.

let sampleSink: ((sample: JourneySample) => void) | null = null;
// Route content can commit (and finish app_ready) before the reporter attaches in App's effect.
const EARLY_SAMPLE_LIMIT = 50;
const earlySamples: JourneySample[] = [];

const appTracker = createJourneyTracker({
  performance: typeof performance !== 'undefined' ? performance : { now: () => Date.now() },
  build: sanitizeBuildLabel(appVersion),
  onSample: (sample) => {
    // Keep the resource and heap snapshot local. The reporting API receives only the journey.
    if (sample.journey === 'app_ready') {
      try {
        const resources = performance.getEntriesByType('resource') as PerformanceResourceTiming[];
        performance.mark('velvet:startup', {
          detail: {
            requests: resources.length,
            transferredBytes: resources.reduce((sum, entry) => sum + entry.transferSize, 0),
            heapBytes: (performance as Performance & { memory?: { usedJSHeapSize: number } }).memory
              ?.usedJSHeapSize,
          },
        });
      } catch {
        // User Timing is optional.
      }
    }
    if (sampleSink) sampleSink(sample);
    else if (earlySamples.length < EARLY_SAMPLE_LIMIT) earlySamples.push(sample);
  },
});

export const setJourneySampleSink = (sink: ((sample: JourneySample) => void) | null): void => {
  sampleSink = sink;
  if (sink) earlySamples.splice(0).forEach(sink);
};

const browsePaths = new Set([
  '/',
  '/scenes',
  '/films',
  '/performers',
  '/studios',
  '/categories',
  '/galleries',
  '/collection',
  '/releases',
]);

export function trackBrowseNavigation(path: string) {
  appTracker.cancelBrowse();
  if (browsePaths.has(path)) appTracker.start('browse_page');
}

export const startJourney = appTracker.start;
export const startJourneyIfIdle = appTracker.startIfIdle;
export const completeJourney = appTracker.complete;
export const completeAppReady = appTracker.completeAppReady;
export const cancelPendingJourneys = appTracker.cancelAll;
export const markDocumentHidden = appTracker.markHidden;
export const observeFirstFrame = appTracker.observeFirstFrame;
