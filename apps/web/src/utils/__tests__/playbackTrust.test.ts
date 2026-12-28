import { observeOfflineAccount } from '../../modules/user-data/accountState';
import { describe, expect, it, vi } from 'vitest';

import {
  createPlaybackTrustRuntime,
  createPlaybackTrustState,
  normalizeResumeTime,
  reducePlaybackTrust,
  seekToChosenPosition,
  skipChosenPosition,
} from '../playbackTrust';
import { playbackProgressStore } from '../../modules/playback/playbackProgressReporting';
import { queryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';

describe('playbackTrust', () => {
  it('reports started once after playback crosses the started threshold', () => {
    let state = createPlaybackTrustState({ startedThresholdSeconds: 2 });

    let result = reducePlaybackTrust(state, {
      type: 'play',
      time: 1,
      duration: 100,
      nowMs: 0,
    });
    expect(result.effects).toEqual([]);

    result = reducePlaybackTrust(result.state, {
      type: 'timeupdate',
      time: 2.5,
      duration: 100,
      nowMs: 500,
    });
    expect(result.effects).toEqual([{ type: 'report-started', time: 2.5 }]);

    state = result.state;
    result = reducePlaybackTrust(state, {
      type: 'play',
      time: 3,
      duration: 100,
      nowMs: 1000,
    });
    expect(result.effects).toEqual([]);
  });

  it('reports progress at the configured interval while playing', () => {
    let result = reducePlaybackTrust(createPlaybackTrustState({ progressIntervalMs: 15000 }), {
      type: 'play',
      time: 2,
      duration: 100,
      nowMs: 0,
    });

    result = reducePlaybackTrust(result.state, {
      type: 'progress-tick',
      time: 8,
      duration: 100,
      nowMs: 14000,
    });
    expect(result.effects.filter((effect) => effect.type === 'report-progress')).toEqual([]);

    result = reducePlaybackTrust(result.state, {
      type: 'progress-tick',
      time: 16,
      duration: 100,
      nowMs: 15000,
    });
    expect(result.effects).toContainEqual({ type: 'report-progress', time: 16 });
  });

  it('emits immediate shared timeline facts for seek and playback-rate changes', () => {
    const seek = reducePlaybackTrust(createPlaybackTrustState(), {
      type: 'seek',
      time: 45,
      duration: 100,
      nowMs: 1,
    });
    expect(seek.effects).toEqual([{ type: 'report-progress', time: 45 }]);
    const rate = reducePlaybackTrust(seek.state, {
      type: 'ratechange',
      time: 45,
      duration: 100,
      nowMs: 2,
    });
    expect(rate.effects).toEqual([{ type: 'report-progress', time: 45 }]);
  });

  it('reports stopped with the latest trusted position', () => {
    const result = reducePlaybackTrust(createPlaybackTrustState(), {
      type: 'pause',
      time: 42,
      duration: 100,
      nowMs: 20000,
    });

    expect(result.effects).toEqual([
      { type: 'report-progress', time: 42 },
      { type: 'report-stopped', time: 42 },
    ]);
  });

  it('resets near-tail resume positions to the beginning', () => {
    expect(normalizeResumeTime(94, 100)).toBe(94);
    expect(normalizeResumeTime(95, 100)).toBe(0);
    expect(normalizeResumeTime(99, 100)).toBe(0);
  });

  it('resets a tail before emitting a new lifecycle start', () => {
    const setCurrentTime = vi.fn();
    const reportStarted = vi.fn();
    const runtime = createPlaybackTrustRuntime({
      reporters: {
        saveProgress: vi.fn(),
        reportStarted,
        reportStopped: vi.fn(),
      },
    });

    expect(
      runtime.dispatch(
        { type: 'play', time: 99, duration: 100, nowMs: 0 },
        { sceneId: 'scene-1', duration: 100, setCurrentTime }
      )
    ).toEqual([{ type: 'reset-tail-position', time: 0 }]);
    expect(setCurrentTime).toHaveBeenCalledWith(0);
    expect(reportStarted).not.toHaveBeenCalled();

    runtime.dispatch(
      { type: 'timeupdate', time: 2.5, duration: 100, nowMs: 500 },
      { sceneId: 'scene-1', duration: 100, setCurrentTime }
    );
    expect(reportStarted).toHaveBeenCalledWith('scene-1', 2.5, 100, expect.any(Object));
  });

  it('produces the same reporting decisions for Vidstack and native adapters', () => {
    const vidstack = reducePlaybackTrust(createPlaybackTrustState(), {
      type: 'play',
      time: 10,
      duration: 100,
      nowMs: 0,
      source: 'vidstack',
    }).effects;
    const native = reducePlaybackTrust(createPlaybackTrustState(), {
      type: 'play',
      time: 10,
      duration: 100,
      nowMs: 0,
      source: 'native',
    }).effects;

    expect(vidstack).toEqual(native);
  });

  it('owns progress persistence gating for player adapters', () => {
    const saveProgress = vi.fn();
    const onProgressUpdate = vi.fn();
    const runtime = createPlaybackTrustRuntime({
      options: { progressDeltaSeconds: 1 },
      reporters: {
        saveProgress,
        reportStarted: vi.fn(),
        reportStopped: vi.fn(),
      },
    });

    runtime.reportProgress(4, 100, {
      sceneId: '42',
      onProgressUpdate,
    });
    runtime.reportProgress(4.5, 100, {
      sceneId: '42',
      onProgressUpdate,
    });
    runtime.reportProgress(5.2, 100, {
      sceneId: '42',
      onProgressUpdate,
    });

    expect(onProgressUpdate).toHaveBeenCalledTimes(3);
    expect(saveProgress).toHaveBeenCalledTimes(2);
    expect(saveProgress).toHaveBeenLastCalledWith('42', 5.2, 100, expect.any(Object));
  });

  it('applies reporting effects through the runtime Interface', () => {
    const reportStarted = vi.fn();
    const saveProgress = vi.fn();
    const reportStopped = vi.fn();
    const runtime = createPlaybackTrustRuntime({
      options: { progressIntervalMs: 1000 },
      reporters: {
        saveProgress,
        reportStarted,
        reportStopped,
      },
    });

    runtime.dispatch(
      { type: 'play', time: 3, duration: 100, nowMs: 0, source: 'vidstack' },
      { sceneId: '42', duration: 100 }
    );
    runtime.dispatch(
      { type: 'pause', time: 12, duration: 100, nowMs: 2000, source: 'vidstack' },
      { sceneId: '42', duration: 100 }
    );

    expect(reportStarted).toHaveBeenCalledWith('42', 3, 100, expect.any(Object));
    expect(saveProgress).toHaveBeenCalledWith('42', 12, 100, expect.any(Object));
    expect(reportStopped).toHaveBeenCalledWith('42', 12, 100, expect.any(Object));
  });

  it('selects core reporting for player facts without reporter injection', async () => {
    const fetchMock = vi
      .fn()
      .mockImplementation(async () => Response.json({ authenticated: false, user: null }));
    vi.stubGlobal('fetch', fetchMock);
    // Reporting may verify the signed-out browser bucket, but must not send private
    // playback facts to Core or a legacy upstream service.
    queryClient.setQueryData(queryKeys.session(), null);
    observeOfflineAccount(null);
    const runtime = createPlaybackTrustRuntime({
      options: { progressIntervalMs: 1000 },
    });

    runtime.dispatch(
      { type: 'play', time: 3, duration: 100, nowMs: 0, source: 'native' },
      { sceneId: '42', duration: 100 }
    );
    runtime.dispatch(
      { type: 'pause', time: 12, duration: 100, nowMs: 2000, source: 'native' },
      { sceneId: '42', duration: 100 }
    );

    await vi.waitFor(() => expect(fetchMock).toHaveBeenCalled());

    expect(new Set(fetchMock.mock.calls.map(([url]) => url))).toEqual(new Set(['/auth/user']));
    expect(playbackProgressStore.getSceneProgress('42')).toMatchObject({
      positionSeconds: 12,
      durationSeconds: 100,
    });
    vi.unstubAllGlobals();
  });

  it('applies recovery intents through the runtime Interface', () => {
    const recoverStream = vi.fn();
    const runtime = createPlaybackTrustRuntime({
      reporters: {
        saveProgress: vi.fn(),
        reportStarted: vi.fn(),
        reportStopped: vi.fn(),
      },
    });

    expect(
      runtime.dispatch(
        { type: 'error', time: 12, duration: 100 },
        {
          recoverStream,
        }
      )
    ).toEqual([{ type: 'recover-stream' }]);
    expect(recoverStream).toHaveBeenCalledOnce();
  });

  it('waits for a finite duration and positions only once when later readiness repeats', () => {
    const runtime = createPlaybackTrustRuntime({});
    const media = document.createElement('video');
    let duration = Number.NaN;
    Object.defineProperty(media, 'duration', { get: () => duration });
    const detach = runtime.attachMedia(media, {
      source: '/video.mp4',
      initialPosition: 92,
      autoPlay: false,
      requestPlay: vi.fn(),
      reload: vi.fn(),
      onRecoveryChange: vi.fn(),
    });
    try {
      media.dispatchEvent(new Event('loadedmetadata'));
      expect(media.currentTime).toBe(0);

      duration = 600;
      media.dispatchEvent(new Event('durationchange'));
      expect(media.currentTime).toBe(92);

      media.currentTime = 120;
      media.dispatchEvent(new Event('loadedmetadata'));
      media.dispatchEvent(new Event('canplay'));
      expect(media.currentTime).toBe(120);
    } finally {
      detach();
    }
  });

  it('places a new source on the same element once its own resource loads', () => {
    const runtime = createPlaybackTrustRuntime({});
    const media = document.createElement('video');
    let readyState = 4;
    Object.defineProperty(media, 'readyState', { get: () => readyState });
    Object.defineProperty(media, 'duration', { get: () => 600 });
    const options = {
      autoPlay: true,
      preserveInitialPosition: true,
      requestPlay: vi.fn(),
      reload: vi.fn(),
      onRecoveryChange: vi.fn(),
    };
    let detach = runtime.attachMedia(media, { ...options, source: '/first.m3u8' });
    media.currentTime = 250;
    media.dispatchEvent(new Event('playing'));
    detach();
    // The replacement attaches while the element still holds the first stream.
    detach = runtime.attachMedia(media, {
      ...options,
      source: '/second.m3u8',
      initialPosition: 254,
    });
    try {
      expect(media.currentTime).toBe(254);
      // Then the element loads the second stream, from its start.
      readyState = 0;
      media.currentTime = 0;
      media.dispatchEvent(new Event('emptied'));
      readyState = 1;
      media.dispatchEvent(new Event('loadedmetadata'));
      expect(media.currentTime).toBe(254);

      // Once it has played, a reload of the same source keeps its place.
      media.dispatchEvent(new Event('playing'));
      media.currentTime = 300;
      media.dispatchEvent(new Event('emptied'));
      media.dispatchEvent(new Event('loadedmetadata'));
      expect(media.currentTime).toBe(300);
    } finally {
      detach();
    }
  });

  it('keeps the viewer’s play or pause across a new source on the same element', () => {
    const runtime = createPlaybackTrustRuntime({});
    const media = document.createElement('video');
    Object.defineProperty(media, 'readyState', { get: () => 4 });
    Object.defineProperty(media, 'duration', { get: () => 600 });
    let paused = false;
    Object.defineProperty(media, 'paused', { get: () => paused });
    const requestPlay = vi.fn();
    const options = { reload: vi.fn(), onRecoveryChange: vi.fn(), requestPlay };
    let detach = runtime.attachMedia(media, { ...options, source: '/a.m3u8', autoPlay: true });
    media.dispatchEvent(new Event('playing'));
    paused = true;
    media.dispatchEvent(new Event('pause'));
    detach();
    requestPlay.mockClear();
    // Paused, then another version: it stays paused though the player autoplays.
    detach = runtime.attachMedia(media, { ...options, source: '/b.m3u8', autoPlay: true });
    media.dispatchEvent(new Event('loadedmetadata'));
    media.dispatchEvent(new Event('canplay'));
    expect(requestPlay).not.toHaveBeenCalled();
    detach();
    // Its autoplay choice changing later does not start it either.
    detach = runtime.attachMedia(media, { ...options, source: '/b.m3u8', autoPlay: false });
    detach();
    detach = runtime.attachMedia(media, { ...options, source: '/b.m3u8', autoPlay: true });
    media.dispatchEvent(new Event('canplay'));
    expect(requestPlay).not.toHaveBeenCalled();
    detach();
  });

  it('plays on in the next source when the browser, not the viewer, paused a failed one', () => {
    const runtime = createPlaybackTrustRuntime({});
    const media = document.createElement('video');
    let error: object | null = null;
    Object.defineProperties(media, {
      readyState: { get: () => 4 },
      duration: { get: () => 600 },
      paused: { get: () => true },
      error: { get: () => error },
    });
    const requestPlay = vi.fn();
    const options = { reload: vi.fn(), onRecoveryChange: vi.fn(), requestPlay, autoPlay: false };
    let detach = runtime.attachMedia(media, { ...options, source: '/a.m3u8' });
    media.dispatchEvent(new Event('play'));
    media.dispatchEvent(new Event('playing'));
    error = { code: 3 };
    media.dispatchEvent(new Event('pause'));
    detach();
    error = null;
    requestPlay.mockClear();
    detach = runtime.attachMedia(media, { ...options, source: '/b.m3u8' });
    expect(requestPlay).toHaveBeenCalled();
    detach();
  });

  it('places a reloaded source where the viewer last was before it first played', () => {
    const runtime = createPlaybackTrustRuntime({});
    const media = document.createElement('video');
    let readyState = 4;
    Object.defineProperty(media, 'readyState', { get: () => readyState });
    Object.defineProperty(media, 'duration', { get: () => 600 });
    const detach = runtime.attachMedia(media, {
      source: '/a.m3u8',
      initialPosition: 100,
      preserveInitialPosition: true,
      autoPlay: false,
      requestPlay: vi.fn(),
      reload: vi.fn(),
      onRecoveryChange: vi.fn(),
    });
    try {
      expect(media.currentTime).toBe(100);
      // Paused before it ever played, the viewer seeks; then the engine reloads the stream.
      media.currentTime = 300;
      expect(runtime.getTrustedPosition()).toBe(300);
      readyState = 0;
      media.currentTime = 0;
      media.dispatchEvent(new Event('emptied'));
      readyState = 1;
      media.dispatchEvent(new Event('loadedmetadata'));
      expect(media.currentTime).toBe(300);
    } finally {
      detach();
    }
  });

  describe('a position chosen before the duration is known', () => {
    let sources = 0;
    const runtime = createPlaybackTrustRuntime({});
    const attach = (onReady?: (media: HTMLVideoElement) => void) => {
      const media = document.createElement('video');
      let duration = Number.NaN;
      Object.defineProperty(media, 'duration', { get: () => duration });
      sources += 1;
      const detach = runtime.attachMedia(media, {
        source: `/video-${sources}.m3u8`,
        initialPosition: 92,
        autoPlay: false,
        duration: 0,
        requestPlay: vi.fn(),
        reload: vi.fn(),
        onReady: () => onReady?.(media),
        onRecoveryChange: vi.fn(),
      });
      return {
        media,
        detach,
        learnDuration: () => {
          duration = 600;
          media.dispatchEvent(new Event('durationchange'));
        },
      };
    };

    it('keeps a jump the page applies while the player gets ready (its onReady)', () => {
      const ready = attach((media) => seekToChosenPosition(media, 400));
      try {
        ready.media.dispatchEvent(new Event('loadedmetadata'));
        expect(ready.media.currentTime).toBe(400);
        ready.learnDuration();
        expect(ready.media.currentTime).toBe(400);
      } finally {
        ready.detach();
      }
    });

    it('keeps a jump chosen after the player got ready, before the duration arrives', () => {
      const later = attach();
      try {
        later.media.dispatchEvent(new Event('loadedmetadata'));
        seekToChosenPosition(later.media, 400);
        later.media.dispatchEvent(new Event('seeking'));
        later.learnDuration();
        expect(later.media.currentTime).toBe(400);
      } finally {
        later.detach();
      }
    });

    it('keeps a choice when a second runtime attached to the same media', () => {
      const media = document.createElement('video');
      let duration = Number.NaN;
      Object.defineProperty(media, 'duration', { get: () => duration });
      const options = {
        source: '/shared.m3u8',
        initialPosition: 92,
        autoPlay: false,
        requestPlay: vi.fn(),
        reload: vi.fn(),
        onRecoveryChange: vi.fn(),
      };
      const first = createPlaybackTrustRuntime({}).attachMedia(media, options);
      const second = createPlaybackTrustRuntime({}).attachMedia(media, options);
      try {
        media.dispatchEvent(new Event('loadedmetadata'));
        seekToChosenPosition(media, 400);
        duration = 600;
        media.dispatchEvent(new Event('durationchange'));
        expect(media.currentTime).toBe(400);
      } finally {
        second();
        first();
      }
    });

    it('skips by a step, clamped to the duration only once it is known', () => {
      const media = document.createElement('video');
      let duration = Number.NaN;
      Object.defineProperty(media, 'duration', { get: () => duration });
      media.currentTime = 50;
      skipChosenPosition(media, 10);
      expect(media.currentTime).toBe(60);
      duration = Number.POSITIVE_INFINITY;
      skipChosenPosition(media, 10);
      expect(media.currentTime).toBe(70);
      duration = 75;
      skipChosenPosition(media, 10);
      expect(media.currentTime).toBe(75);
      media.currentTime = 4;
      skipChosenPosition(media, -10);
      expect(media.currentTime).toBe(0);
    });

    // A replacement session (after a restart) whose stream starts at 300 s, resuming at 400 s: past
    // its first segment, so with no duration yet playback is held until the target can be placed.
    const attachRestart = ({
      autoPlay = true,
      requestPlay = vi.fn(),
      media = document.createElement('video'),
    }: {
      autoPlay?: boolean;
      requestPlay?: ReturnType<typeof vi.fn>;
      media?: HTMLVideoElement;
    } = {}) => {
      let duration = Number.NaN;
      Object.defineProperty(media, 'duration', { get: () => duration });
      sources += 1;
      const detach = runtime.attachMedia(media, {
        source: `/restart-${sources}.m3u8`,
        initialPosition: 400,
        streamStart: 300,
        autoPlay,
        requestPlay,
        reload: vi.fn(),
        onRecoveryChange: vi.fn(),
      });
      media.dispatchEvent(new Event('loadedmetadata'));
      return {
        media,
        requestPlay,
        detach,
        learnDuration: () => {
          duration = 600;
          media.dispatchEvent(new Event('durationchange'));
        },
      };
    };

    it("does not treat a restart's own reposition as a choice: the resume target still applies", () => {
      const restart = attachRestart();
      try {
        expect(restart.requestPlay).not.toHaveBeenCalled();
        // The engine moves to where the replacement stream starts: automatic, not chosen.
        restart.media.currentTime = 300;
        restart.media.dispatchEvent(new Event('seeking'));
        restart.learnDuration();
        expect(restart.media.currentTime).toBe(400);
        expect(restart.requestPlay).toHaveBeenCalled();
      } finally {
        restart.detach();
      }
    });

    it('lets a choice made while a restart waits for its target play from there at once', () => {
      const restart = attachRestart();
      try {
        expect(restart.requestPlay).not.toHaveBeenCalled();
        seekToChosenPosition(restart.media, 350);
        // The hold was for the resume target, which the choice replaces.
        expect(restart.requestPlay).toHaveBeenCalledTimes(1);
        restart.learnDuration();
        expect(restart.media.currentTime).toBe(350);
      } finally {
        restart.detach();
      }
    });

    it('only drops a superseded session’s resume while it waits, without playing it', () => {
      // Readiness schedules play on an animation frame and retries on a timer: run them.
      vi.useFakeTimers({
        toFake: ['setTimeout', 'clearTimeout', 'requestAnimationFrame', 'cancelAnimationFrame'],
      });
      const restart = attachRestart();
      const media = restart.media;
      const takeover = createPlaybackTrustRuntime({}).attachMedia(media, {
        source: '/takeover.m3u8',
        initialPosition: 450,
        streamStart: 300,
        autoPlay: false,
        requestPlay: vi.fn(),
        reload: vi.fn(),
        onRecoveryChange: vi.fn(),
      });
      try {
        expect(restart.requestPlay).not.toHaveBeenCalled();
        // The old session's listeners are still attached: its readiness and duration events
        // neither play it nor place its old resume target.
        restart.learnDuration();
        media.dispatchEvent(new Event('canplay'));
        media.dispatchEvent(new Event('playing'));
        vi.advanceTimersByTime(5000);
        expect(restart.requestPlay).not.toHaveBeenCalled();
        // The replacement's own target (450 s) is where playback is, not the old one (400 s).
        expect(media.currentTime).toBe(450);
      } finally {
        takeover();
        restart.detach();
        vi.useRealTimers();
      }
    });

    it('asks nothing more of a session that is not holding for a target', () => {
      const media = document.createElement('video');
      Object.defineProperty(media, 'duration', { get: () => 600 });
      const requestPlay = vi.fn();
      sources += 1;
      const detach = runtime.attachMedia(media, {
        source: `/positioned-${sources}.m3u8`,
        autoPlay: true,
        requestPlay,
        reload: vi.fn(),
        onRecoveryChange: vi.fn(),
      });
      try {
        media.dispatchEvent(new Event('loadedmetadata'));
        const asked = requestPlay.mock.calls.length;
        // The page plays a jump itself; settling a session already placed adds no request.
        seekToChosenPosition(media, 120);
        expect(media.currentTime).toBe(120);
        expect(requestPlay).toHaveBeenCalledTimes(asked);
      } finally {
        detach();
      }
    });

    it('places a chosen position before it asks to play', () => {
      const order: string[] = [];
      const media = document.createElement('video');
      let time = 0;
      Object.defineProperty(media, 'currentTime', {
        get: () => time,
        set: (value: number) => {
          time = value;
          order.push(`time ${value}`);
        },
      });
      const restart = attachRestart({
        media,
        requestPlay: vi.fn(() => {
          order.push('play');
        }),
      });
      try {
        order.length = 0;
        seekToChosenPosition(media, 350);
        expect(order).toEqual(['time 350', 'play']);
      } finally {
        restart.detach();
      }
    });

    it('does not play a chosen position when playback is not wanted', () => {
      const off = attachRestart({ autoPlay: false });
      try {
        seekToChosenPosition(off.media, 350);
        expect(off.requestPlay).not.toHaveBeenCalled();
      } finally {
        off.detach();
      }
      const paused = attachRestart();
      try {
        // The viewer paused while the restart waited for its target.
        paused.media.dispatchEvent(new Event('pause'));
        seekToChosenPosition(paused.media, 350);
        expect(paused.requestPlay).not.toHaveBeenCalled();
      } finally {
        paused.detach();
      }
    });

    it('asks to play a chosen position once, not again when the duration arrives', () => {
      const restart = attachRestart();
      try {
        seekToChosenPosition(restart.media, 350);
        expect(restart.requestPlay).toHaveBeenCalledTimes(1);
        restart.learnDuration();
        expect(restart.requestPlay).toHaveBeenCalledTimes(1);
        expect(restart.media.currentTime).toBe(350);
      } finally {
        restart.detach();
      }
    });

    it('retries a refused play of a chosen position within its bounded budget', () => {
      vi.useFakeTimers({
        toFake: ['setTimeout', 'clearTimeout', 'requestAnimationFrame', 'cancelAnimationFrame'],
      });
      // The browser's autoplay policy refuses every attempt.
      const requestPlay = vi.fn(() =>
        Promise.reject(new DOMException('Autoplay blocked', 'NotAllowedError'))
      );
      const restart = attachRestart({ requestPlay });
      try {
        seekToChosenPosition(restart.media, 350);
        expect(requestPlay).toHaveBeenCalledTimes(1);
        vi.advanceTimersByTime(5000);
        expect(requestPlay).toHaveBeenCalledTimes(4);
        vi.advanceTimersByTime(5000);
        expect(requestPlay).toHaveBeenCalledTimes(4);
      } finally {
        restart.detach();
        vi.useRealTimers();
      }
    });

    it('still applies the resume point over an automatic seek in the same window', () => {
      // An engine or browser seek: a plain assignment, no chosen position.
      const automatic = attach((media) => {
        media.currentTime = 0.05;
      });
      try {
        automatic.media.dispatchEvent(new Event('loadedmetadata'));
        automatic.media.currentTime = 0.05;
        automatic.media.dispatchEvent(new Event('seeking'));
        automatic.media.dispatchEvent(new Event('seeked'));
        automatic.learnDuration();
        expect(automatic.media.currentTime).toBe(92);
      } finally {
        automatic.detach();
      }
    });
  });

  it('retains the recovery budget and explicit pause across media reattachment', async () => {
    vi.useFakeTimers();
    const runtime = createPlaybackTrustRuntime({});
    const media = document.createElement('video');
    const requestPlay = vi.fn();
    const reload = vi.fn();
    const onRecoveryChange = vi.fn();
    const config = {
      source: '/video.mp4',
      autoPlay: true,
      requestPlay,
      reload,
      onRecoveryChange,
    };
    let detach = runtime.attachMedia(media, config);
    try {
      media.dispatchEvent(new Event('error'));
      expect(reload).toHaveBeenCalledTimes(1);
      // A browser play event announces intent, even when the recovered stream never
      // reaches canplay/playing. It must not replenish the automatic reload budget.
      media.dispatchEvent(new Event('play'));
      detach();
      detach = runtime.attachMedia(media, config);
      media.dispatchEvent(new Event('error'));
      expect(reload).toHaveBeenCalledTimes(1);
      expect(onRecoveryChange).toHaveBeenLastCalledWith('failed');
      detach();
      detach = runtime.attachMedia(media, config);
      expect(onRecoveryChange).toHaveBeenLastCalledWith('failed');

      // Actual readiness replenishes recovery, rather than a React effect reattachment.
      media.dispatchEvent(new Event('canplay'));
      media.dispatchEvent(new Event('error'));
      expect(reload).toHaveBeenCalledTimes(2);

      media.dispatchEvent(new Event('pause'));
      detach();
      detach = runtime.attachMedia(media, config);
      const callsAfterPause = requestPlay.mock.calls.length;
      media.dispatchEvent(new Event('waiting'));
      media.dispatchEvent(new Event('canplay'));
      runtime.retryMedia();
      await vi.advanceTimersByTimeAsync(2_000);
      expect(requestPlay).toHaveBeenCalledTimes(callsAfterPause);
      expect(reload).toHaveBeenCalledTimes(3);

      // Detached elements cannot reintroduce intent or enqueue media commands.
      detach();
      media.dispatchEvent(new Event('play'));
      media.dispatchEvent(new Event('error'));
      await vi.advanceTimersByTimeAsync(2_000);
      expect(reload).toHaveBeenCalledTimes(3);
    } finally {
      detach();
      vi.useRealTimers();
    }
  });

  it('owns progress ticker lifecycle inside the runtime', () => {
    vi.useFakeTimers();

    const saveProgress = vi.fn();
    const runtime = createPlaybackTrustRuntime({
      options: { progressIntervalMs: 1000, progressDeltaSeconds: 1 },
      reporters: {
        saveProgress,
        reportStarted: vi.fn(),
        reportStopped: vi.fn(),
      },
    });

    let currentTime = 3;
    runtime.dispatch(
      { type: 'play', time: currentTime, duration: 100, nowMs: 0, source: 'vidstack' },
      {
        sceneId: '42',
        duration: 100,
        getCurrentTime: () => currentTime,
      }
    );

    currentTime = 8;
    vi.advanceTimersByTime(1000);
    expect(saveProgress).toHaveBeenCalledWith('42', 8, 100, expect.any(Object));

    runtime.dispatch(
      { type: 'pause', time: currentTime, duration: 100, nowMs: 2000, source: 'vidstack' },
      {
        sceneId: '42',
        duration: 100,
        getCurrentTime: () => currentTime,
      }
    );

    const callsAfterPause = saveProgress.mock.calls.length;
    currentTime = 14;
    vi.advanceTimersByTime(2000);
    expect(saveProgress.mock.calls.length).toBe(callsAfterPause);

    vi.useRealTimers();
  });
});

it('measures active viewing without crediting seeks or paused time', () => {
  vi.useFakeTimers({ toFake: ['Date'] });
  vi.setSystemTime(10000);
  const stopped = vi.fn();
  const runtime = createPlaybackTrustRuntime({
    reporters: { saveProgress: vi.fn(), reportStarted: vi.fn(), reportStopped: stopped },
  });
  const media = document.createElement('video');
  let paused = false;
  let seeking = false;
  Object.defineProperties(media, {
    paused: { get: () => paused },
    seeking: { get: () => seeking },
    readyState: { get: () => 4 },
    duration: { get: () => 200 },
  });
  const detach = runtime.attachMedia(media, {
    source: '/watch.mp4',
    autoPlay: false,
    requestPlay: vi.fn(),
    reload: vi.fn(),
    onRecoveryChange: vi.fn(),
  });
  const context = { sceneId: 'scene', duration: 200 };
  try {
    runtime.dispatch({ type: 'play', time: 0, duration: 200 }, context);
    vi.setSystemTime(12000);
    media.currentTime = 2;
    runtime.dispatch({ type: 'timeupdate', time: 2, duration: 200 }, context);
    seeking = true;
    media.dispatchEvent(new Event('seeking'));
    media.currentTime = 190;
    runtime.dispatch({ type: 'seek', time: 190, duration: 200 }, context);
    seeking = false;
    media.dispatchEvent(new Event('seeked'));
    paused = true;
    vi.setSystemTime(17000);
    runtime.dispatch({ type: 'pause', time: 190, duration: 200 }, context);
    expect(stopped.mock.calls.at(-1)?.[3]).toMatchObject({ activeWatchSeconds: 2 });
  } finally {
    detach();
    runtime.reset();
    vi.useRealTimers();
  }
});
