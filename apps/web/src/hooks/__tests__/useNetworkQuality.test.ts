import { cleanup, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { STEP_UP_AFTER_MS, STEP_UP_LOCKOUT_MS } from '../../modules/playback/networkShift';
import { fakeMediaElement } from '../../test/fakeMediaElement';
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
});
