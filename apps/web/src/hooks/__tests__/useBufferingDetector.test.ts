import { renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useBufferingDetector } from '../useBufferingDetector';
import { fakeMediaElement } from '../../test/fakeMediaElement';

const watch = (video: HTMLVideoElement, enabled = true) => {
  const onBuffering = vi.fn();
  const onWait = vi.fn();
  renderHook(() => useBufferingDetector(video, { enabled, onBuffering, onWait }));
  return { onBuffering, onWait };
};

describe('useBufferingDetector', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    vi.setSystemTime(0);
  });
  afterEach(() => vi.useRealTimers());

  it('reports three mid-play waits within two minutes', () => {
    const media = fakeMediaElement();
    const { onBuffering, onWait } = watch(media.video);
    media.start();
    media.wait(500);
    vi.advanceTimersByTime(30_000);
    media.wait(500);
    vi.advanceTimersByTime(30_000);
    expect(onBuffering).not.toHaveBeenCalled();
    media.wait(500);
    expect(onBuffering).toHaveBeenCalledTimes(1);
    expect(onWait).toHaveBeenCalledTimes(3);
  });

  it('does not count waits more than two minutes apart', () => {
    const media = fakeMediaElement();
    const { onBuffering } = watch(media.video);
    media.start();
    media.wait(500);
    vi.advanceTimersByTime(61_000);
    media.wait(500);
    vi.advanceTimersByTime(61_000);
    media.wait(500);
    expect(onBuffering).not.toHaveBeenCalled();
  });

  it('reports eight seconds of one wait', () => {
    const media = fakeMediaElement();
    const { onBuffering } = watch(media.video);
    media.start();
    media.state.readyState = 2;
    media.fire('waiting');
    vi.advanceTimersByTime(7_750);
    expect(onBuffering).not.toHaveBeenCalled();
    vi.advanceTimersByTime(250);
    expect(onBuffering).toHaveBeenCalledTimes(1);
  });

  it('reports eight seconds of waiting in total within a minute', () => {
    const media = fakeMediaElement();
    const { onBuffering } = watch(media.video);
    media.start();
    media.wait(4_500);
    vi.advanceTimersByTime(20_000);
    media.state.readyState = 2;
    media.fire('waiting');
    vi.advanceTimersByTime(3_250);
    expect(onBuffering).not.toHaveBeenCalled();
    vi.advanceTimersByTime(250);
    expect(onBuffering).toHaveBeenCalledTimes(1);
  });

  it('does not add wait durations separated by more than a minute of playback', () => {
    const media = fakeMediaElement();
    const { onBuffering, onWait } = watch(media.video);
    media.start();
    media.wait(5_000);
    vi.advanceTimersByTime(61_000);
    media.wait(5_000);
    expect(onWait).toHaveBeenCalledTimes(2);
    expect(onBuffering).not.toHaveBeenCalled();
  });

  it('reports a wait that reaches eight seconds before playback resumes between timer ticks', () => {
    const media = fakeMediaElement();
    const { onBuffering } = watch(media.video);
    media.start();
    vi.advanceTimersByTime(100);
    media.wait(8_000);
    expect(onBuffering).toHaveBeenCalledTimes(1);
  });

  it('counts repeated waiting events during one interruption as one wait', () => {
    const media = fakeMediaElement();
    const { onBuffering, onWait } = watch(media.video);
    media.start();
    media.state.readyState = 2;
    media.fire('waiting');
    vi.advanceTimersByTime(8_000);
    expect(onBuffering).toHaveBeenCalledTimes(1);
    media.fire('waiting');
    vi.advanceTimersByTime(8_000);
    expect(onBuffering).toHaveBeenCalledTimes(1);
    expect(onWait).toHaveBeenCalledTimes(1);
  });

  it('ignores startup, seeks and pauses', () => {
    const media = fakeMediaElement();
    const { onBuffering, onWait } = watch(media.video);
    media.state.paused = false;
    media.fire('play');
    media.fire('waiting');
    vi.advanceTimersByTime(10_000);
    media.state.readyState = 4;
    media.fire('playing');
    media.state.seeking = true;
    media.fire('seeking');
    media.state.readyState = 2;
    media.fire('waiting');
    vi.advanceTimersByTime(10_000);
    media.state.seeking = false;
    media.fire('seeked');
    media.fire('waiting');
    vi.advanceTimersByTime(10_000);
    media.state.readyState = 4;
    media.fire('playing');
    media.state.paused = true;
    media.fire('pause');
    media.fire('waiting');
    vi.advanceTimersByTime(10_000);
    media.state.paused = false;
    media.fire('play');
    media.fire('waiting');
    vi.advanceTimersByTime(10_000);
    expect(onBuffering).not.toHaveBeenCalled();
    expect(onWait).not.toHaveBeenCalled();
  });

  it('reports a mid-play wait after an in-buffer seek without a playing event', () => {
    const media = fakeMediaElement();
    const { onBuffering } = watch(media.video);
    media.start();
    media.state.seeking = true;
    media.fire('seeking');
    media.state.seeking = false;
    media.fire('seeked');
    media.state.readyState = 2;
    media.fire('waiting');
    vi.advanceTimersByTime(8_000);
    expect(onBuffering).toHaveBeenCalledTimes(1);
  });

  it('watches nothing while disabled', () => {
    const media = fakeMediaElement();
    const { onBuffering } = watch(media.video, false);
    media.start();
    media.wait(9_000);
    expect(onBuffering).not.toHaveBeenCalled();
  });
});
