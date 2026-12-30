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

    it('reports a line that is free again by its newer piece', () => {
      const { media, onDown } = playing();
      timing.piece('s', { mbit: 5, ms: 8_400, ago: 6_500 });
      timing.piece('s', { mbit: 73 });
      standStill(media);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(73_000);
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
      const slowPieces = (seconds: number) => {
        for (let second = 0; second < seconds; second += 1) {
          timing.piece('s', { mbit: 5, ms: 900 });
          vi.advanceTimersByTime(1_000);
        }
      };
      slowPieces(22);
      media.state.seeking = false;
      media.fire('seeked');
      media.fire('playing');
      slowPieces(30);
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
      ['its pieces arrive fast: the server still converts', { mbit: 50, ms: 1_000 }],
      ['the browser does not tell how they arrive', undefined],
    ])('does not blame the line when %s', (_name, piece) => {
      const { media, onDown } = lowered();
      nextSource(media, 'a', piece);
      vi.advanceTimersByTime(120_000);
      expect(onDown).toHaveBeenCalledTimes(1);
    });

    it('does not take a lowered stream that did play for one that cannot begin', () => {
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
      vi.advanceTimersByTime(60_000);
      expect(onDown).toHaveBeenCalledTimes(1);
    });

    it('leaves every other start alone, also a later one once the lowered stream played well', () => {
      const first = fakeMediaElement();
      const { onDown } = run(first.video, { immersive: true, converted: true });
      first.state.paused = false;
      first.fire('play');
      nextSource(first, 'a', { mbit: 5, ms: 10_000 });
      vi.advanceTimersByTime(60_000);
      expect(onDown).not.toHaveBeenCalled();

      const later = lowered();
      nextSource(later.media, 'a', { mbit: 5, ms: 10_000 });
      later.media.state.readyState = 4;
      later.media.fire('playing');
      later.media.play(5_000);
      nextSource(later.media, 'b', { mbit: 5, ms: 10_000 });
      vi.advanceTimersByTime(60_000);
      expect(later.onDown).toHaveBeenCalledTimes(1);
    });

    it('remembers the step down for the player of the next session', () => {
      const stepUp = { current: { locked: false } };
      const before = playing(stepUp);
      standStill(before.media);
      expect(before.onDown).toHaveBeenCalledTimes(1);
      cleanup();

      const next = fakeMediaElement();
      const { onDown } = run(next.video, { immersive: true, converted: true, stepUp });
      next.state.paused = false;
      nextSource(next, 'a', { mbit: 5, ms: 10_000 });
      vi.advanceTimersByTime(10_250);
      expect(onDown).toHaveBeenCalledExactlyOnceWith(5_000);
    });
  });
});
