import { cleanup, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { STEP_UP_AFTER_MS, STEP_UP_LOCKOUT_MS } from '../../modules/playback/networkShift';
import { fakeMediaElement, NATIVE_HLS } from '../../test/fakeMediaElement';
import { fakeResourceTiming } from '../../test/fakeResourceTiming';
import { useNetworkQuality } from '../useNetworkQuality';

const run = (
  video: HTMLVideoElement,
  overrides: Partial<Parameters<typeof useNetworkQuality>[1]> = {}
) => {
  const onDown = vi.fn();
  const onUp = vi.fn();
  const options = {
    enabled: true,
    canStepUp: true,
    bitrate: 8_000_000,
    onDown,
    onUp,
    ...overrides,
  };
  const hook = renderHook(
    ({ video, enabled }) => useNetworkQuality(video, { ...options, enabled }),
    { initialProps: { video, enabled: options.enabled } }
  );
  return { onDown, onUp, rerender: hook.rerender };
};

describe('useNetworkQuality', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(0);
  });

  afterEach(() => {
    cleanup();
    vi.useRealTimers();
  });

  it('asks to step up after ten minutes of play without buffering', () => {
    const media = fakeMediaElement();
    media.start();
    const { onUp } = run(media.video);
    vi.advanceTimersByTime(STEP_UP_AFTER_MS - 1_000);
    expect(onUp).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1_000);
    expect(onUp).toHaveBeenCalledTimes(1);
  });

  it('starts the ten minutes again after any counted wait', () => {
    const media = fakeMediaElement();
    media.start();
    const { onDown, onUp } = run(media.video);
    vi.advanceTimersByTime(9 * 60_000);
    media.wait(500);
    vi.advanceTimersByTime(STEP_UP_AFTER_MS - 1);
    expect(onUp).not.toHaveBeenCalled();
    expect(onDown).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onUp).toHaveBeenCalledTimes(1);
  });

  it('keeps prior smooth time across a pause and counts only playing time', () => {
    const media = fakeMediaElement();
    media.start();
    const { onUp } = run(media.video);
    const playedMs = 9 * 60_000 + 500;
    vi.advanceTimersByTime(playedMs);
    media.state.paused = true;
    media.fire('pause');
    vi.advanceTimersByTime(STEP_UP_AFTER_MS);
    expect(onUp).not.toHaveBeenCalled();
    media.start();
    vi.advanceTimersByTime(STEP_UP_AFTER_MS - playedMs - 1);
    expect(onUp).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onUp).toHaveBeenCalledTimes(1);
  });

  it('does not add time spent waiting for data', () => {
    const media = fakeMediaElement();
    media.start();
    const { onUp } = run(media.video);
    media.wait(12_000);
    vi.advanceTimersByTime(STEP_UP_AFTER_MS - 1);
    expect(onUp).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onUp).toHaveBeenCalledTimes(1);
  });

  it('never steps up when the plan has nothing more to give', () => {
    const media = fakeMediaElement();
    media.start();
    const { onUp } = run(media.video, { canStepUp: false });
    vi.advanceTimersByTime(2 * STEP_UP_AFTER_MS);
    expect(onUp).not.toHaveBeenCalled();
  });

  it.each([
    { mode: 'full-frame VR', immersive: true, reports: 1 },
    { mode: 'flat video', immersive: false, reports: 0 },
  ])('handles a 2.5-second mid-play stall in $mode', ({ immersive, reports }) => {
    const media = fakeMediaElement();
    media.start();
    const { onDown } = run(media.video, { immersive });
    media.state.readyState = 2;
    media.fire('waiting');
    vi.advanceTimersByTime(2_499);
    expect(onDown).not.toHaveBeenCalled();
    vi.advanceTimersByTime(1);
    expect(onDown).toHaveBeenCalledTimes(reports);
  });

  it('reacts to two nearby VR stalls while letting isolated short waits pass', () => {
    const media = fakeMediaElement();
    media.start();
    const { onDown } = run(media.video, { immersive: true });
    media.wait(100);
    vi.advanceTimersByTime(31_000);
    media.wait(100);
    expect(onDown).not.toHaveBeenCalled();
    media.wait(100);
    expect(onDown).toHaveBeenCalledTimes(1);
  });

  it('keeps a buffered VR stream on brief MSE waits, even just after stepping up', () => {
    const media = fakeMediaElement();
    media.state.currentSrc = 'blob:vr';
    media.state.bufferedEnd = 10;
    media.start();
    const stepUp = { current: { at: Date.now(), locked: false } };
    const { onDown } = run(media.video, { immersive: true, converted: true, stepUp });
    media.wait(300);
    media.wait(400);
    expect(onDown).not.toHaveBeenCalled();
    expect(stepUp.current.locked).toBe(false);
    media.wait(2500);
    expect(onDown).toHaveBeenCalledTimes(1);
  });

  it('counts a buffer eviction during a VR wait and ignores buffered data beyond a gap', () => {
    const media = fakeMediaElement();
    media.state.currentSrc = 'blob:vr';
    media.state.bufferedEnd = 10;
    media.start();
    const { onDown } = run(media.video, { immersive: true, converted: true });
    media.state.readyState = 2;
    media.fire('waiting');
    vi.advanceTimersByTime(250);
    media.state.bufferedStart = 1;
    vi.advanceTimersByTime(250);
    media.state.readyState = 4;
    media.fire('playing');
    expect(onDown).not.toHaveBeenCalled();
    media.wait(100);
    expect(onDown).toHaveBeenCalledTimes(1);
  });

  it.each([
    { stream: 'HLS', hlsBandwidth: () => 6_000_000, expectedKbps: 6000 },
    { stream: 'progressive direct play', hlsBandwidth: undefined, expectedKbps: 4000 },
  ])('reports buffering with measured throughput for $stream', ({ hlsBandwidth, expectedKbps }) => {
    const media = fakeMediaElement();
    media.start();
    const { onDown } = run(media.video, { hlsBandwidth });
    for (let second = 1; second <= 10; second += 1) {
      media.state.bufferedEnd = second * 0.5;
      vi.advanceTimersByTime(1_000);
    }
    media.wait(100);
    media.wait(100);
    media.wait(100);
    expect(onDown).toHaveBeenCalledExactlyOnceWith(expectedKbps);
  });

  it('steps down on the first wait within two minutes and locks out further step-ups', () => {
    const media = fakeMediaElement();
    media.start();
    const { onDown, onUp, rerender } = run(media.video);
    vi.advanceTimersByTime(STEP_UP_AFTER_MS);
    expect(onUp).toHaveBeenCalledTimes(1);

    const replacement = fakeMediaElement();
    rerender({ video: media.video, enabled: false });
    rerender({ video: replacement.video, enabled: true });
    replacement.start();
    vi.advanceTimersByTime(STEP_UP_LOCKOUT_MS - 1);
    replacement.state.readyState = 2;
    replacement.fire('waiting');
    expect(onDown).toHaveBeenCalledTimes(1);
    // The wait starts between detector ticks, so let the next tick cross eight seconds.
    vi.advanceTimersByTime(8_250);
    expect(onDown).toHaveBeenCalledTimes(1);

    replacement.start();
    vi.advanceTimersByTime(2 * STEP_UP_AFTER_MS);
    expect(onUp).toHaveBeenCalledTimes(1);
  });

  it('uses normal buffering thresholds once the two-minute window has elapsed', () => {
    const media = fakeMediaElement();
    media.start();
    const { onDown, onUp } = run(media.video);
    vi.advanceTimersByTime(STEP_UP_AFTER_MS + STEP_UP_LOCKOUT_MS);
    expect(onUp).toHaveBeenCalledTimes(1);
    media.wait(100);
    expect(onDown).not.toHaveBeenCalled();
    vi.advanceTimersByTime(STEP_UP_AFTER_MS);
    expect(onUp).toHaveBeenCalledTimes(2);
  });

  // Chromium and Firefox. Everything runs that runs there for a converted video: the count of the
  // waits, the watcher and the pieces, which are listed there too.
  describe('in hls.js, with a converted video', () => {
    const onError = vi.fn();
    beforeEach(() => {
      fakeResourceTiming().piece('s', { mbit: 5, ms: 1_000, wait: 1_200 });
      window.addEventListener('error', onError);
    });
    afterEach(() => {
      window.removeEventListener('error', onError);
      expect(onError).not.toHaveBeenCalled();
      vi.unstubAllGlobals();
    });
    const playing = (immersive: boolean) => {
      const media = fakeMediaElement();
      media.state.currentSrc = 'blob:https://velvet.test/1';
      const { onDown } = run(media.video, {
        immersive,
        converted: true,
        hlsBandwidth: () => 5_000_000,
      });
      media.start();
      media.play(20_000);
      return { media, onDown };
    };

    it.each([
      ['VR', true, 2_500],
      ['flat', false, 8_000],
    ])('lowers the quality once in one long wait: %s', (_name, immersive, limit) => {
      const { media, onDown } = playing(immersive);
      media.state.readyState = 2;
      media.fire('waiting');
      vi.advanceTimersByTime(limit - 250);
      expect(onDown).not.toHaveBeenCalled();
      vi.advanceTimersByTime(250);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(5_000);
      vi.advanceTimersByTime(60_000);
      expect(onDown).toHaveBeenCalledTimes(1);
    });

    it.each([
      ['VR', true, 2],
      ['flat', false, 3],
    ])('lowers the quality once in several short waits: %s', (_name, immersive, count) => {
      const { media, onDown } = playing(immersive);
      for (let wait = 1; wait < count; wait += 1) {
        media.wait(500);
        media.play(5_000);
      }
      expect(onDown).not.toHaveBeenCalled();
      media.wait(500);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(5_000);
      media.play(5_000);
      expect(onDown).toHaveBeenCalledTimes(1);
    });
  });

  describe("in WebKit's own player", () => {
    let timing: ReturnType<typeof fakeResourceTiming>;
    beforeEach(() => (timing = fakeResourceTiming()));
    afterEach(() => vi.unstubAllGlobals());
    type Media = ReturnType<typeof fakeMediaElement>;

    const playing = (stepUp?: Parameters<typeof useNetworkQuality>[1]['stepUp']) => {
      const media = fakeMediaElement();
      media.state.currentSrc = NATIVE_HLS;
      const watched = run(media.video, { immersive: true, converted: true, stepUp });
      media.start();
      media.play(20_000);
      return { media, ...watched };
    };
    const standStill = (media: Media, ms = 3_000) => {
      media.state.readyState = 3;
      vi.advanceTimersByTime(ms);
    };
    const lowered = () => {
      const watched = playing();
      standStill(watched.media);
      expect(watched.onDown).toHaveBeenCalledTimes(1);
      return watched;
    };
    /** The next source: its first piece, 48 to 50 s, is there, and it should play from 49.923, as seen. */
    const nextSource = (media: Media, session: string, piece?: { mbit: number; ms: number }) => {
      media.state.currentSrc = NATIVE_HLS.replace('/s/', `/${session}/`);
      media.state.readyState = 0;
      media.state.currentTime = 49.923;
      media.state.bufferedStart = 48;
      media.state.bufferedEnd = 50;
      media.fire('emptied');
      vi.advanceTimersByTime(3_000);
      if (piece) timing.piece(session, piece);
      media.state.readyState = 2;
    };

    it('reports a standstill with the speed at which pieces still arrive', () => {
      const { media, onDown } = playing();
      timing.piece('s', { mbit: 4.9, ms: 400 });
      standStill(media);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(4_900);
    });

    it('reports it without a speed when no piece arrived lately', () => {
      const { media, onDown } = playing();
      media.play(20_000);
      timing.piece('s', { mbit: 5, ago: 28_000 });
      standStill(media);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(undefined);
    });

    it.each([
      // As seen: begun on a line of 80, ended on one of 5. The server lowers more than by half.
      ['the speed of a slow one', [{ mbit: 12, ms: 8_400, ago: 6_500 }], 12_000],
      [
        'the last one, not a faster one from before the line became slow',
        [
          { mbit: 73, ago: 15_000 },
          { mbit: 12, ms: 8_400, ago: 6_500 },
        ],
        12_000,
      ],
      // Then the server halves, as it does without a speed.
      ['that of a fast one', [{ mbit: 73, ago: 6_500 }], 73_000],
    ])('reports it with the last piece when the next takes long: %s', (_name, told, speed) => {
      const { media, onDown } = playing();
      for (const piece of told) timing.piece('s', piece);
      standStill(media);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(speed);
    });

    it.each([
      ['no piece since', [{ mbit: 73, ago: 9_000 }], undefined, 73_000],
      ['a fast one a second before', [{ mbit: 73, ago: 1_000 }], undefined, 73_000],
      ['one from before it that ends in the standstill', [], { mbit: 12, ms: 8_400 }, 12_000],
      ['a fast one in the standstill', [], { mbit: 42 }, 42_000],
    ])('never waits longer for it, from the standstill to the last step: %s', (...told) => {
      const [, before, during, speed] = told;
      const { media, onDown } = playing();
      for (const piece of before) timing.piece('s', piece);
      const stopped = Date.now();
      const steps: unknown[] = [];
      onDown.mockImplementation((kbps) => steps.push([Date.now() - stopped, kbps]));
      standStill(media, 1_000);
      if (during) timing.piece('s', during);
      vi.advanceTimersByTime(1_500);
      expect(steps).toEqual([[2_500, speed]]);
      // Three seconds to the first piece of the next stream, and ten in which it cannot begin.
      nextSource(media, 'a', { mbit: 5, ms: 3_000 });
      vi.advanceTimersByTime(60_000);
      expect(steps).toEqual([
        [2_500, speed],
        [15_500, 5_000],
      ]);
    });

    describe('when the server is late, not the line', () => {
      const latePiece = { mbit: 42, ms: 1_100, wait: 1_200 };
      const late = () => {
        const watched = playing();
        const stopped = Date.now();
        const steps: number[] = [];
        watched.onDown.mockImplementation(() => steps.push(Date.now() - stopped));
        standStill(watched.media, 1_000);
        timing.piece('s', latePiece);
        return { ...watched, steps };
      };

      it('keeps the quality when the video goes on, and does not count that wait later', () => {
        const { media, steps } = late();
        vi.advanceTimersByTime(10_000);
        media.play(5_000);
        standStill(media, 2_000);
        media.play(60_000);
        expect(steps).toEqual([]);
      });

      it('lowers it once, ten seconds after the limit, when the video goes on standing', () => {
        const { steps } = late();
        for (let second = 0; second < 60; second += 2) {
          vi.advanceTimersByTime(2_000);
          timing.piece('s', latePiece);
        }
        expect(steps).toEqual([12_500]);
      });

      it('lowers it at the limit when the server was late only before the standstill', () => {
        const { media, onDown } = playing();
        timing.piece('s', { ...latePiece, ago: 250 });
        standStill(media, 2_250);
        expect(onDown).not.toHaveBeenCalled();
        vi.advanceTimersByTime(250);
        expect(onDown).toHaveBeenCalledTimes(1);
      });

      it.each([
        ['ends in the standstill', { mbit: 41, ms: 2_400, wait: 1_200 }, undefined],
        ['waited behind another one', { mbit: 5, ms: 6_000, wait: 4_000 }, undefined],
        ['waited, with a pause after four seconds', { mbit: 5, ms: 6_000, wait: 4_000 }, 4_000],
      ])('lowers it at the limit when a piece on a slow line %s', (_name, piece, pause) => {
        const { media, onDown } = playing();
        const stopped = Date.now();
        const steps: number[] = [];
        onDown.mockImplementation(() => steps.push(Date.now() - stopped));
        standStill(media, 500);
        timing.piece('s', piece);
        vi.advanceTimersByTime((pause ?? 4_000) - 500);
        if (pause) {
          media.state.paused = true;
          media.fire('pause');
          vi.advanceTimersByTime(1_000);
          media.state.paused = false;
          media.fire('play');
          media.fire('playing');
        }
        vi.advanceTimersByTime(120_000);
        expect(steps).toEqual([2_500]);
      });

      it.each([
        ['a pause', 'pause', { paused: true }, { paused: false }, ['play', 'playing']],
        ['a seek', 'seeking', { seeking: true }, { seeking: false }, ['seeked', 'playing']],
        ['a new source', 'emptied', { readyState: 0 }, { readyState: 3 }, ['playing']],
      ])('lowers nothing because of %s meanwhile', (_name, begin, during, after, end) => {
        const { media, steps } = late();
        vi.advanceTimersByTime(4_000);
        Object.assign(media.state, during);
        media.fire(begin);
        vi.advanceTimersByTime(1_000);
        Object.assign(media.state, after);
        for (const name of end) media.fire(name);
        vi.advanceTimersByTime(5_000);
        media.play(10_000);
        expect(steps).toEqual([]);
      });
    });

    it('reports a line that is free again by its newer piece', () => {
      const { media, onDown } = playing();
      timing.piece('s', { mbit: 5, ms: 8_400, ago: 6_500 });
      timing.piece('s', { mbit: 73 });
      standStill(media);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(73_000);
    });

    // As seen: the position steps back half a second after it stopped, and then `playing` comes.
    it.each([
      [undefined, 2_500],
      [300, 12_000],
      [600, 12_250],
      [800, 12_500],
      [1_400, 13_000],
    ])('reports it although the position steps back, with a pause after %s ms', (pause, at) => {
      const { media, onDown } = playing();
      const stopped = Date.now();
      const steps: number[] = [];
      onDown.mockImplementation(() => steps.push(Date.now() - stopped));
      media.state.readyState = 2;
      media.fire('waiting');
      const acts = new Map([
        [500, () => (media.state.currentTime -= 0.07)],
        [
          540,
          () => {
            media.state.readyState = 3;
            media.fire('canplay');
            if (!media.state.paused) media.fire('playing');
          },
        ],
      ]);
      if (pause) {
        acts.set(pause, () => {
          media.state.paused = true;
          media.fire('pause');
        });
        acts.set(pause + 1_500, () => {
          media.state.paused = false;
          media.fire('play');
          media.fire('playing');
        });
      }
      for (let ms = 0; ms < 60_000; ms += 20) {
        acts.get(ms)?.();
        vi.advanceTimersByTime(20);
      }
      expect(steps).toEqual([at]);
    });

    // The times are those of the browser. It moves on after a look, then stops; 0.4 s later it steps
    // back and says that it plays, or the pause comes first and it moves a little in it.
    describe.each([0, 60, 120, 180, 240])('as recorded, stopping %s ms after a look', (offset) => {
      type Act = [number, (media: Media) => void];
      const pause: Act[1] = (media) => {
        media.state.paused = true;
        media.fire('pause');
      };
      const play: Act[1] = (media) => {
        media.state.paused = false;
        media.fire('play');
        media.fire('playing');
      };
      const move =
        (seconds: number): Act[1] =>
        (media) =>
          (media.state.currentTime += seconds);
      const canPlay: Act[1] = (media) => {
        media.state.readyState = 3;
        media.fire('canplay');
        if (!media.state.paused) media.fire('playing');
      };
      it.each<[string, number, Act[]]>([
        [
          'without a pause',
          2_500,
          [
            [375, move(-0.046)],
            [380, canPlay],
          ],
        ],
        [
          'paused after 1.29 s',
          12_320,
          [
            [375, move(-0.046)],
            [380, canPlay],
            [1_290, pause],
            [2_320, play],
          ],
        ],
        [
          'paused after 0.34 s, for five seconds',
          15_350,
          [
            [340, pause],
            [410, move(0.003)],
            [1_130, canPlay],
            [5_340, move(-0.055)],
            [5_350, play],
          ],
        ],
        [
          'paused after 0.5 s, back in the pause',
          12_300,
          [
            [500, pause],
            [510, move(0.022)],
            [900, canPlay],
            [1_400, move(-0.07)],
            [2_300, play],
          ],
        ],
        [
          'paused after 0.5 s, back once it plays',
          12_300,
          [
            [500, pause],
            [510, move(0.022)],
            [900, canPlay],
            [2_300, play],
            [2_330, move(-0.07)],
          ],
        ],
      ])('reports it once: %s', (_name, limit, acts) => {
        const { media, onDown } = playing();
        vi.advanceTimersByTime(offset);
        media.state.currentTime += 0.105;
        const stopped = Date.now();
        const steps: number[] = [];
        onDown.mockImplementation(() => steps.push(Date.now() - stopped));
        media.state.readyState = 2;
        media.fire('waiting');
        for (const [at, act] of acts) {
          vi.advanceTimersByTime(stopped + at - Date.now());
          act(media);
        }
        vi.advanceTimersByTime(60_000);
        expect(steps).toHaveLength(1);
        expect(steps[0]).toBeGreaterThanOrEqual(limit);
        // At the next look.
        expect(steps[0]).toBeLessThanOrEqual(limit + 250);
      });
    });

    it('reports it with the speed also when the person paused before it was reported', () => {
      const { media, onDown } = playing();
      standStill(media, 1_500);
      media.state.paused = true;
      media.fire('pause');
      media.state.paused = false;
      media.fire('play');
      media.fire('playing');
      vi.advanceTimersByTime(5_000);
      timing.piece('s', { mbit: 4.9, ms: 400 });
      // Many pieces lie around the position.
      media.state.bufferedStart = 0;
      media.state.bufferedEnd = 48;
      vi.advanceTimersByTime(60_000);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(4_900);
    });

    it.each([
      ['after it played', true],
      ['before it began', false],
    ])('asks for nothing when a seek hangs without any data, %s', (_name, played) => {
      const { media, onDown } = playing();
      if (!played) media.fire('emptied');
      standStill(media, 1_500);
      media.state.seeking = true;
      media.state.currentTime += 1;
      media.fire('seeking');
      media.fire('waiting');
      media.fire('canplay');
      media.state.bufferedEnd = 0;
      const pieces = (count: number, ms: number) => {
        for (let piece = 0; piece < count; piece += 1) {
          timing.piece('s', { mbit: 5, ms });
          vi.advanceTimersByTime(ms);
        }
      };
      // Too slow, but it is a seek.
      pieces(9, 2_400);
      expect(onDown).not.toHaveBeenCalled();
      media.state.seeking = false;
      media.fire('seeked');
      media.fire('playing');
      pieces(30, 900);
      expect(onDown).not.toHaveBeenCalled();
    });

    it('takes a short dip on a good line for no slow line', () => {
      const { media, onDown } = playing();
      timing.piece('s', { mbit: 76, ago: 1_000 });
      timing.piece('s', { mbit: 3, ms: 1_000 });
      standStill(media);
      // At this speed the server only halves, as it does without one.
      expect(onDown).toHaveBeenCalledExactlyOnceWith(76_000);
      nextSource(media, 'a', { mbit: 76, ms: 700 });
      vi.advanceTimersByTime(60_000);
      expect(onDown).toHaveBeenCalledTimes(1);
    });

    it('lowers a stream again that was just lowered and cannot begin, once, with its speed', () => {
      const { media, onDown } = lowered();
      for (const [step, session] of ['a', 'b', 'c'].entries()) {
        nextSource(media, session, { mbit: 5, ms: 10_000 });
        vi.advanceTimersByTime(9_750);
        expect(onDown).toHaveBeenCalledTimes(step + 1);
        vi.advanceTimersByTime(500);
        expect(onDown).toHaveBeenCalledTimes(step + 2);
        expect(onDown).toHaveBeenLastCalledWith(5_000);
        vi.advanceTimersByTime(60_000);
        expect(onDown).toHaveBeenCalledTimes(step + 2);
      }
    });

    it('lowers it again also when the player claims to have a little more than its picture', () => {
      const { media, onDown } = lowered();
      nextSource(media, 'a', { mbit: 5, ms: 10_000 });
      media.state.readyState = 3;
      media.fire('canplay');
      media.fire('playing');
      vi.advanceTimersByTime(10_250);
      expect(onDown).toHaveBeenCalledTimes(2);
    });

    it.each([
      ['no range at all', 0, 0],
      ['a range a second ahead', 51, 53],
    ])('lowers it again also when the player names %s', (_name, start, end) => {
      const { media, onDown } = lowered();
      nextSource(media, 'a', { mbit: 42, ms: 2_400 });
      Object.assign(media.state, { bufferedStart: start, bufferedEnd: end });
      vi.advanceTimersByTime(9_750);
      expect(onDown).toHaveBeenCalledTimes(1);
      vi.advanceTimersByTime(500);
      expect(onDown).toHaveBeenCalledTimes(2);
      expect(onDown).toHaveBeenLastCalledWith(42_000);
      vi.advanceTimersByTime(47_000);
      expect(onDown).toHaveBeenCalledTimes(2);
    });

    it.each([
      ['its pieces arrive fast: the server still converts', { mbit: 50, ms: 1_000 }],
      ['the browser does not tell how they arrive', undefined],
    ])('does not blame the line when %s', (_name, piece) => {
      const { media, onDown } = lowered();
      nextSource(media, 'a', piece);
      vi.advanceTimersByTime(120_000);
      expect(onDown).toHaveBeenCalledTimes(1);
    });

    it('does not take a stream that did play for one that cannot begin', () => {
      const { media, onDown } = lowered();
      nextSource(media, 'a', { mbit: 5, ms: 10_000 });
      media.state.readyState = 3;
      media.play(500);
      media.state.paused = true;
      media.fire('pause');
      // The player let go of what it played: 0.4 s are left around the position.
      media.state.bufferedStart = 50.2;
      media.state.bufferedEnd = 50.6;
      media.state.paused = false;
      media.fire('play');
      vi.advanceTimersByTime(9_000);
      // Fast enough, but it took longer than what is left of the first piece.
      timing.piece('a', { mbit: 50, ms: 1_000 });
      vi.advanceTimersByTime(60_000);
      expect(onDown).toHaveBeenCalledTimes(1);
    });

    describe('at any start', () => {
      // Measured: 44.8 Mbit/s are too few for this stream, 70 are enough.
      const tooFew = { mbit: 41, ms: 2_430 };
      const enough = { mbit: 67, ms: 1_480 };
      const starting = (options: Partial<Parameters<typeof useNetworkQuality>[1]> = {}) => {
        const media = fakeMediaElement();
        const watched = run(media.video, { immersive: true, converted: true, ...options });
        media.state.paused = false;
        media.fire('play');
        return { media, ...watched };
      };
      const wait = (ms = 60_000) => vi.advanceTimersByTime(ms);

      it('lowers a stream the line cannot carry, once, also in the middle of a scene', () => {
        const { media, onDown } = starting();
        nextSource(media, 'a', tooFew);
        wait(9_750);
        expect(onDown).not.toHaveBeenCalled();
        wait(500);
        expect(onDown).toHaveBeenCalledExactlyOnceWith(41_000);
        for (let piece = 0; piece < 20; piece += 1) {
          timing.piece('a', tooFew);
          wait(2_500);
        }
        expect(onDown).toHaveBeenCalledTimes(1);
      });

      it.each([
        ['on a line too slow, once', { mbit: 42, ms: 2_360 }, [10_000, 42_000]],
        ['not on a line that is enough', enough, undefined],
        // The server holds each piece back, which then comes fast.
        ['not for a slow server', { mbit: 70, ms: 1_400, wait: 8_000 }, undefined],
      ])('lowers a start for which the player names no range %s', (_name, piece, step) => {
        const { media, onDown } = starting();
        nextSource(media, 'a', piece);
        media.state.bufferedStart = 0;
        media.state.bufferedEnd = 0;
        const began = Date.now();
        const steps: number[][] = [];
        onDown.mockImplementation((kbps) => steps.push([Date.now() - began, kbps]));
        while (Date.now() - began < 57_000) {
          wait((piece.wait ?? 0) + piece.ms);
          timing.piece('a', piece);
        }
        expect(steps).toEqual(step ? [step] : []);
      });

      it('leaves a line that is enough alone, whatever the list says the stream needs', () => {
        const { media, onDown } = starting({ bitrate: 71_100_000 });
        nextSource(media, 'a', enough);
        wait();
        expect(onDown).not.toHaveBeenCalled();
      });

      it('does not blame the line for a server that converts slowly', () => {
        const { media, onDown } = starting();
        media.state.currentSrc = NATIVE_HLS;
        // Nothing converted yet, for long.
        media.state.readyState = 1;
        wait();
        nextSource(media, 'a', { mbit: 76, ms: 1_300 });
        wait();
        expect(onDown).not.toHaveBeenCalled();
      });

      it('counts its ten seconds from the first piece', () => {
        const { media, onDown } = starting();
        media.state.currentSrc = NATIVE_HLS;
        media.state.readyState = 1;
        wait();
        nextSource(media, 'a', tooFew);
        wait(9_750);
        expect(onDown).not.toHaveBeenCalled();
        wait(500);
        expect(onDown).toHaveBeenCalledTimes(1);
      });

      it('lets a line that became free in time begin', () => {
        const { media, onDown } = starting();
        nextSource(media, 'a', tooFew);
        wait(8_000);
        timing.piece('a', { mbit: 76, ms: 1_300 });
        wait(3_000);
        expect(onDown).not.toHaveBeenCalled();
      });

      it('does not judge by a piece from before a long absence', () => {
        const { media, onDown } = starting();
        nextSource(media, 'a', tooFew);
        const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
        wait();
        visibility.mockRestore();
        wait();
        expect(onDown).not.toHaveBeenCalled();
      });

      it.each([
        ['a slow decoder', { readyState: 4 }],
        ['a start the browser blocked', { paused: true }],
        ['a seek', { seeking: true }],
      ])('does not blame the line for %s', (_name, state) => {
        const { media, onDown } = starting();
        nextSource(media, 'a', tooFew);
        Object.assign(media.state, state);
        wait();
        expect(onDown).not.toHaveBeenCalled();
      });

      it('does not count while the page is hidden', () => {
        const { media, onDown } = starting();
        const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
        nextSource(media, 'a', tooFew);
        for (let piece = 0; piece < 20; piece += 1) {
          timing.piece('a', tooFew);
          wait(2_500);
        }
        expect(onDown).not.toHaveBeenCalled();
        visibility.mockRestore();
      });

      it('leaves a copied video alone', () => {
        const { media, onDown } = starting({ converted: false });
        nextSource(media, 'a', tooFew);
        wait();
        expect(onDown).not.toHaveBeenCalled();
      });

      it('lowers nothing without a speed', () => {
        const { media, onDown } = starting();
        nextSource(media, 'a');
        wait();
        expect(onDown).not.toHaveBeenCalled();
      });
    });
  });
});
