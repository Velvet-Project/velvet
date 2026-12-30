import { renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useBufferingDetector } from '../useBufferingDetector';
import { fakeMediaElement, NATIVE_HLS } from '../../test/fakeMediaElement';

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

  describe("a standstill in WebKit's own player", () => {
    const watchNative = (options: {
      immersive?: boolean;
      standstill?: boolean;
      source?: string;
    }) => {
      const media = fakeMediaElement();
      media.state.currentSrc = options.source ?? NATIVE_HLS;
      const onBuffering = vi.fn();
      const onWait = vi.fn();
      const { immersive = true, standstill = true } = options;
      renderHook(() =>
        useBufferingDetector(media.video, {
          enabled: true,
          immersive,
          standstill,
          onBuffering,
          onWait,
        })
      );
      media.start();
      media.play(5_000);
      media.state.readyState = 3;
      return { media, onBuffering, onWait };
    };
    /** What WebKit did when the line broke down: `waiting`, and `playing` 0.3 s later. */
    const breakDown = (media: ReturnType<typeof fakeMediaElement>) => {
      media.state.readyState = 2;
      media.fire('waiting');
      vi.advanceTimersByTime(300);
      media.state.readyState = 3;
      media.fire('playing');
    };

    it('is reported although the player says it plays', () => {
      const { media, onBuffering, onWait } = watchNative({});
      breakDown(media);
      vi.advanceTimersByTime(2_000);
      expect(onBuffering).not.toHaveBeenCalled();
      vi.advanceTimersByTime(500);
      expect(onBuffering).toHaveBeenCalledTimes(1);
      expect(onWait).toHaveBeenCalledTimes(1);
    });

    it('is reported after eight seconds for a flat video', () => {
      const { media, onBuffering } = watchNative({ immersive: false });
      breakDown(media);
      vi.advanceTimersByTime(7_250);
      expect(onBuffering).not.toHaveBeenCalled();
      vi.advanceTimersByTime(750);
      expect(onBuffering).toHaveBeenCalledTimes(1);
    });

    it('is reported without any event', () => {
      const { onBuffering, onWait } = watchNative({});
      vi.advanceTimersByTime(3_000);
      expect(onBuffering).toHaveBeenCalledTimes(1);
      expect(onWait).toHaveBeenCalledTimes(1);
    });

    it('is reported once until the position moves, whatever the player says meanwhile', () => {
      const { media, onBuffering } = watchNative({});
      for (let round = 0; round < 20; round += 1) {
        breakDown(media);
        vi.advanceTimersByTime(3_000);
      }
      expect(onBuffering).toHaveBeenCalledTimes(1);
      media.play(5_000);
      vi.advanceTimersByTime(3_000);
      expect(onBuffering).toHaveBeenCalledTimes(2);
    });

    it.each([
      [
        'a hidden page',
        () => {
          const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
          vi.advanceTimersByTime(60_000);
          visibility.mockRestore();
        },
      ],
      ['a sleeping device', () => vi.setSystemTime(Date.now() + 3_600_000)],
    ])('does not count %s after a short wait, and counts again later', (_name, away) => {
      const { media, onBuffering } = watchNative({});
      breakDown(media);
      vi.advanceTimersByTime(500);
      away();
      vi.advanceTimersByTime(60_000);
      expect(onBuffering).not.toHaveBeenCalled();
      media.play(60_000);
      vi.advanceTimersByTime(2_750);
      expect(onBuffering).toHaveBeenCalledTimes(1);
    });

    it.each([
      ['has enough data as soon as it plays', 0],
      ['gets enough data a moment later', 500],
    ])('does not blame the line for a slow decoder that %s', (_name, later) => {
      const { media, onBuffering, onWait } = watchNative({});
      media.state.readyState = 2;
      media.fire('waiting');
      vi.advanceTimersByTime(300);
      media.state.readyState = later ? 3 : 4;
      media.fire('playing');
      vi.advanceTimersByTime(later);
      media.state.readyState = 4;
      vi.advanceTimersByTime(30_000);
      expect(onWait).toHaveBeenCalledTimes(1);
      expect(onBuffering).not.toHaveBeenCalled();
      media.play(1_000);
      media.state.readyState = 3;
      vi.advanceTimersByTime(3_000);
      expect(onBuffering).toHaveBeenCalledTimes(1);
    });

    /** As WebKit did: `play` and `playing` at once, no `waiting`, and the position stays. */
    const pauseAndPlay = (media: ReturnType<typeof fakeMediaElement>, ms = 2_000) => {
      media.state.paused = true;
      media.fire('pause');
      vi.advanceTimersByTime(ms);
      media.state.paused = false;
      media.fire('play');
      media.fire('playing');
    };

    it.each([true, false])(
      'is reported, once, after a pause in it (immersive: %s)',
      (immersive) => {
        const { media, onBuffering } = watchNative({ immersive });
        breakDown(media);
        vi.advanceTimersByTime(1_000);
        pauseAndPlay(media);
        // Pressed twice.
        vi.advanceTimersByTime(3_000);
        pauseAndPlay(media);
        vi.advanceTimersByTime(9_500);
        expect(onBuffering).not.toHaveBeenCalled();
        vi.advanceTimersByTime(750);
        expect(onBuffering).toHaveBeenCalledTimes(1);
        vi.advanceTimersByTime(60_000);
        expect(onBuffering).toHaveBeenCalledTimes(1);
      }
    );

    it('is forgotten after a long pause: then the server may take its time', () => {
      const { media, onBuffering } = watchNative({});
      breakDown(media);
      pauseAndPlay(media, 180_000);
      vi.advanceTimersByTime(12_000);
      media.play(5_000);
      expect(onBuffering).not.toHaveBeenCalled();
    });

    it('is not reported again after a pause when it was before', () => {
      const { media, onBuffering } = watchNative({});
      breakDown(media);
      vi.advanceTimersByTime(3_000);
      expect(onBuffering).toHaveBeenCalledTimes(1);
      pauseAndPlay(media);
      vi.advanceTimersByTime(60_000);
      expect(onBuffering).toHaveBeenCalledTimes(1);
    });

    it.each([
      ['it moved after that', (media: ReturnType<typeof fakeMediaElement>) => media.play(500)],
      [
        'the person went elsewhere',
        (media: ReturnType<typeof fakeMediaElement>) => {
          media.state.currentTime = 90;
          media.fire('seeking');
          media.fire('seeked');
        },
      ],
      ['a new source came', (media: ReturnType<typeof fakeMediaElement>) => media.fire('emptied')],
    ])('is forgotten after a pause when %s', (_name, then) => {
      const { media, onBuffering } = watchNative({});
      breakDown(media);
      vi.advanceTimersByTime(1_000);
      pauseAndPlay(media);
      then(media);
      media.state.paused = true;
      media.fire('pause');
      media.state.paused = false;
      media.fire('play');
      media.fire('playing');
      vi.advanceTimersByTime(60_000);
      expect(onBuffering).not.toHaveBeenCalled();
    });

    it.each([
      ['before the first look', 0],
      ['after the first look', 250],
    ])('does not count waking up when the player says that it waits %s', (_name, later) => {
      const { media, onBuffering } = watchNative({});
      media.state.readyState = 4;
      media.play(1_000);
      vi.setSystemTime(Date.now() + 3_600_000);
      vi.advanceTimersByTime(later);
      media.state.currentTime += 0.1;
      media.state.readyState = 2;
      media.fire('waiting');
      vi.advanceTimersByTime(later ? 2_000 : 6_000);
      media.state.readyState = 4;
      media.play(5_000);
      expect(onBuffering).not.toHaveBeenCalled();
    });

    it('is one wait also when earlier waits have it reported at once', () => {
      const { media, onBuffering, onWait } = watchNative({ immersive: false });
      media.state.readyState = 2;
      media.fire('waiting');
      vi.advanceTimersByTime(7_600);
      media.state.readyState = 4;
      media.play(5_000);
      breakDown(media);
      // Before the standstill itself is noticed.
      vi.advanceTimersByTime(400);
      expect(onBuffering).toHaveBeenCalledTimes(1);
      expect(onWait).toHaveBeenCalledTimes(2);
      vi.advanceTimersByTime(60_000);
      expect(onBuffering).toHaveBeenCalledTimes(1);
      expect(onWait).toHaveBeenCalledTimes(2);
    });

    it('counts a short wait as the player tells it when it does play on', () => {
      const { media, onBuffering, onWait } = watchNative({});
      breakDown(media);
      media.play(5_000);
      expect(onWait).toHaveBeenCalledTimes(1);
      expect(onBuffering).not.toHaveBeenCalled();
      breakDown(media);
      media.play(1_000);
      expect(onBuffering).toHaveBeenCalledTimes(1);
    });

    it.each([
      ['a copied stream', { standstill: false }],
      ['hls.js', { source: 'blob:https://velvet.test/1' }],
    ])('is not looked for in %s', (_name, options) => {
      const { media, onBuffering, onWait } = watchNative(options);
      breakDown(media);
      vi.advanceTimersByTime(60_000);
      expect(onWait).toHaveBeenCalledTimes(1);
      expect(onBuffering).not.toHaveBeenCalled();
    });
  });
});
