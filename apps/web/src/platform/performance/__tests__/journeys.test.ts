import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  completeJourney,
  createJourneyTracker,
  sanitizeBuildLabel,
  setJourneySampleSink,
  startJourney,
  trackBrowseNavigation,
  type JourneySample,
} from '../journeys';

const createFakePerformance = () => {
  let now = 0;
  const marks = new Map<string, number>();
  const perf = {
    now: () => now,
    mark: vi.fn((name: string) => {
      marks.set(name, now);
    }),
    measure: vi.fn((name: string, start?: string, end?: string) => {
      const startTime = start ? (marks.get(start) ?? 0) : 0;
      const endTime = end ? (marks.get(end) ?? now) : now;
      return { name, duration: endTime - startTime } as PerformanceMeasure;
    }),
    clearMarks: vi.fn((name?: string) => {
      if (name) marks.delete(name);
    }),
    clearMeasures: vi.fn(),
  };
  return {
    perf,
    advance: (ms: number) => {
      now += ms;
    },
  };
};

describe('journey tracker', () => {
  let samples: JourneySample[];
  let fake: ReturnType<typeof createFakePerformance>;
  let tracker: ReturnType<typeof createJourneyTracker>;

  beforeEach(() => {
    samples = [];
    fake = createFakePerformance();
    tracker = createJourneyTracker({
      performance: fake.perf,
      build: '2026.09.20.1615',
      onSample: (sample) => samples.push(sample),
    });
  });

  it('turns a start mark and an end mark into a numbers-only sample via performance.measure', () => {
    fake.advance(100);
    tracker.start('browse_page');
    fake.advance(240);
    tracker.complete('browse_page');

    expect(fake.perf.mark).toHaveBeenCalledWith('velvet:journey:browse_page:start');
    expect(fake.perf.mark).toHaveBeenCalledWith('velvet:journey:browse_page:end');
    expect(fake.perf.measure).toHaveBeenCalledWith(
      'velvet:journey:browse_page',
      'velvet:journey:browse_page:start',
      'velvet:journey:browse_page:end'
    );
    expect(samples).toEqual([
      { journey: 'browse_page', platform: 'web', build: '2026.09.20.1615', durationMs: 240 },
    ]);
    expect(Object.keys(samples[0]).sort()).toEqual(['build', 'durationMs', 'journey', 'platform']);
  });

  it('ignores completions without a pending start and completes a journey only once', () => {
    tracker.complete('scene_open');
    tracker.start('scene_open');
    fake.advance(50);
    tracker.complete('scene_open');
    tracker.complete('scene_open');
    expect(samples.map((sample) => sample.durationMs)).toEqual([50]);
  });

  it('restarts on a newer intent but keeps the first intent with startIfIdle', () => {
    tracker.start('search_results');
    fake.advance(100);
    tracker.start('search_results');
    fake.advance(30);
    tracker.startIfIdle('search_results');
    fake.advance(20);
    tracker.complete('search_results');
    expect(samples[0].durationMs).toBe(50);
  });

  it('measures app_ready from navigation start once per document', () => {
    fake.advance(1234);
    tracker.completeAppReady();
    fake.advance(10);
    tracker.completeAppReady();
    expect(samples).toEqual([
      { journey: 'app_ready', platform: 'web', build: '2026.09.20.1615', durationMs: 1234 },
    ]);
  });

  it('drops journeys that were pending while the page was hidden', () => {
    tracker.start('play_first_frame');
    tracker.cancelAll();
    fake.advance(10);
    tracker.complete('play_first_frame');
    tracker.markHidden();
    tracker.completeAppReady();
    expect(samples).toEqual([]);
  });

  it('drops durations outside the accepted 0..600000 ms range', () => {
    tracker.start('browse_page');
    fake.advance(600_001);
    tracker.complete('browse_page');
    expect(samples).toEqual([]);
  });

  it('falls back to performance.now when User Timing is unavailable', () => {
    const { perf, advance } = createFakePerformance();
    const minimal = { now: perf.now };
    const fallback = createJourneyTracker({
      performance: minimal,
      build: 'x',
      onSample: (sample) => samples.push(sample),
    });
    fallback.start('scene_open');
    advance(75);
    fallback.complete('scene_open');
    expect(samples[0].durationMs).toBe(75);
  });

  it('completes play_first_frame on the first playing or loadeddata event of the real video', () => {
    const video = document.createElement('video');
    tracker.start('play_first_frame');
    const stop = tracker.observeFirstFrame(video);
    fake.advance(420);
    video.dispatchEvent(new Event('loadeddata'));
    fake.advance(10);
    video.dispatchEvent(new Event('playing'));
    stop();
    expect(samples.map((sample) => [sample.journey, sample.durationMs])).toEqual([
      ['play_first_frame', 420],
    ]);
  });

  it('waits for a presented frame and keeps the delivery class local', () => {
    const video = document.createElement('video');
    let present!: VideoFrameRequestCallback;
    video.requestVideoFrameCallback = (callback) => {
      present = callback;
      return 7;
    };
    video.cancelVideoFrameCallback = vi.fn();
    tracker.start('play_first_frame');
    const cancel = tracker.observeFirstFrame(video, 'remux');
    cancel();
    expect(video.cancelVideoFrameCallback).toHaveBeenCalledWith(7);
    present(0, {} as VideoFrameCallbackMetadata);
    tracker.observeFirstFrame(video, 'remux');
    video.dispatchEvent(new Event('loadeddata'));
    expect(samples).toHaveLength(0);
    fake.advance(250);
    present(250, {} as VideoFrameCallbackMetadata);
    expect(fake.perf.measure).toHaveBeenCalledWith(
      'velvet:journey:play_first_frame:remux',
      'velvet:journey:play_first_frame:start'
    );
    expect(samples).toHaveLength(1);
    expect(samples[0].durationMs).toBe(250);
    expect(samples[0]).not.toHaveProperty('delivery');
  });

  it('gives up a frame that never comes, without a sample, and keeps one that comes in time', () => {
    vi.useFakeTimers();
    try {
      const video = document.createElement('video');
      let present!: VideoFrameRequestCallback;
      video.requestVideoFrameCallback = (callback) => {
        present = callback;
        return 7;
      };
      video.cancelVideoFrameCallback = vi.fn();
      tracker.start('play_first_frame');
      tracker.observeFirstFrame(video);
      vi.advanceTimersByTime(60_000);
      expect(video.cancelVideoFrameCallback).not.toHaveBeenCalled();
      video.dispatchEvent(new Event('playing'));
      vi.advanceTimersByTime(1_999);
      expect(video.cancelVideoFrameCallback).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1);
      expect(video.cancelVideoFrameCallback).toHaveBeenCalledExactlyOnceWith(7);
      expect(samples).toHaveLength(0);

      // Its start does not count for the next video.
      tracker.observeFirstFrame(video);
      present(0, {} as VideoFrameCallbackMetadata);
      expect(samples).toHaveLength(0);

      tracker.start('play_first_frame');
      tracker.observeFirstFrame(video);
      video.dispatchEvent(new Event('playing'));
      vi.advanceTimersByTime(1_000);
      present(0, {} as VideoFrameCallbackMetadata);
      expect(samples).toHaveLength(1);
      vi.advanceTimersByTime(5_000);
      expect(video.cancelVideoFrameCallback).toHaveBeenCalledTimes(1);
    } finally {
      vi.useRealTimers();
    }
  });

  it('separates estimated display time from a late callback without shortening the journey', () => {
    const video = document.createElement('video');
    let present!: VideoFrameRequestCallback;
    video.requestVideoFrameCallback = (callback) => {
      present = callback;
      return 7;
    };
    tracker.start('play_first_frame');
    tracker.observeFirstFrame(video);
    fake.advance(100);
    video.dispatchEvent(new Event('loadeddata'));
    fake.advance(2100);
    present(2200, { expectedDisplayTime: 116 } as VideoFrameCallbackMetadata);
    expect(fake.perf.measure).toHaveBeenCalledWith('velvet:playback:decoded-to-display', {
      start: 100,
      end: 116,
    });
    expect(fake.perf.measure).toHaveBeenCalledWith('velvet:playback:display-to-callback', {
      start: 116,
      end: 2200,
    });
    expect(samples.map((sample) => sample.durationMs)).toEqual([2200]);
  });

  it('omits impossible display intervals when loadeddata arrives out of order', () => {
    const video = document.createElement('video');
    let present!: VideoFrameRequestCallback;
    video.requestVideoFrameCallback = (callback) => {
      present = callback;
      return 9;
    };
    tracker.start('play_first_frame');
    tracker.observeFirstFrame(video);
    fake.advance(120);
    video.dispatchEvent(new Event('loadeddata'));
    fake.advance(10);
    present(130, { expectedDisplayTime: 115 } as VideoFrameCallbackMetadata);
    expect(fake.perf.measure).not.toHaveBeenCalledWith(
      'velvet:playback:decoded-to-display',
      expect.anything()
    );
    expect(fake.perf.measure).toHaveBeenCalledWith('velvet:playback:display-to-callback', {
      start: 115,
      end: 130,
    });
    expect(samples[0].durationMs).toBe(130);
  });

  it('completes play_first_frame immediately when the observed video already has a frame', () => {
    const video = document.createElement('video');
    Object.defineProperty(video, 'readyState', { value: 2 });
    tracker.start('play_first_frame');
    fake.advance(90);
    tracker.observeFirstFrame(video);
    expect(samples.map((sample) => sample.durationMs)).toEqual([90]);
  });
});

describe('app-wide journey sink', () => {
  it('reports each catalog switch once and abandons interrupted switches', () => {
    const sink = vi.fn();
    setJourneySampleSink(sink);
    try {
      const paths = [
        '/',
        '/scenes',
        '/films',
        '/performers',
        '/studios',
        '/categories',
        '/galleries',
        '/collection',
        '/releases',
      ];
      for (const path of paths) {
        trackBrowseNavigation(path);
        completeJourney('browse_page');
        completeJourney('browse_page');
      }
      trackBrowseNavigation('/films');
      trackBrowseNavigation('/settings');
      completeJourney('browse_page');
      expect(sink).toHaveBeenCalledTimes(paths.length);
    } finally {
      setJourneySampleSink(null);
    }
  });

  it('delivers samples completed before the reporter attached', () => {
    startJourney('scene_open');
    completeJourney('scene_open');
    const received: JourneySample[] = [];
    setJourneySampleSink((sample) => received.push(sample));
    expect(received.map((sample) => sample.journey)).toEqual(['scene_open']);
    expect(received[0].platform).toBe('web');
    setJourneySampleSink(null);
  });
});

describe('sanitizeBuildLabel', () => {
  it('keeps valid build labels and repairs invalid ones', () => {
    expect(sanitizeBuildLabel('2026.09.20.1615')).toBe('2026.09.20.1615');
    expect(sanitizeBuildLabel('1.0 beta/2')).toBe('1.0-beta-2');
    expect(sanitizeBuildLabel('')).toBe('unknown');
    expect(sanitizeBuildLabel(undefined)).toBe('unknown');
    expect(sanitizeBuildLabel('a'.repeat(80))).toHaveLength(64);
  });
});
