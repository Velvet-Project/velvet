import { renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { DIRECT_PLAY_FIRST_FRAME_MS, useDirectPlayWatchdog } from '../useDirectPlayWatchdog';

/**
 * A video element whose readiness, buffer, time, decoded and dropped frames
 * and error the test sets. `quality: false` models a browser without
 * getVideoPlaybackQuality (or a non-composited element whose counts stall).
 */
function videoElement({ quality = true }: { quality?: boolean } = {}) {
  const video = document.createElement('video');
  const state = {
    readyState: 0,
    paused: true,
    seeking: false,
    currentTime: 0,
    frames: 0,
    dropped: 0,
    bufferedEnd: 0,
    error: null as null | number,
  };
  Object.defineProperty(video, 'readyState', { get: () => state.readyState });
  Object.defineProperty(video, 'paused', { get: () => state.paused });
  Object.defineProperty(video, 'seeking', { get: () => state.seeking });
  Object.defineProperty(video, 'currentTime', { get: () => state.currentTime });
  Object.defineProperty(video, 'error', {
    get: () => (state.error === null ? null : { code: state.error }),
  });
  Object.defineProperty(video, 'buffered', {
    get: () => ({
      length: state.bufferedEnd > 0 ? 1 : 0,
      start: () => 0,
      end: () => state.bufferedEnd,
    }),
  });
  if (quality) {
    Object.defineProperty(video, 'getVideoPlaybackQuality', {
      value: () => ({ totalVideoFrames: state.frames, droppedVideoFrames: state.dropped }),
    });
  }
  const fire = (name: string) => video.dispatchEvent(new Event(name));
  return {
    video,
    state,
    play: () => {
      state.paused = false;
      fire('play');
    },
    /** Plays normally for ms: time and decoded frames advance. */
    advancePlaying: (ms: number) => {
      for (let elapsed = 0; elapsed < ms; elapsed += 250) {
        state.currentTime += 0.25;
        state.frames += 7;
        vi.advanceTimersByTime(250);
      }
    },
    fire,
  };
}

/** Frame callbacks the test presents one at a time. */
function frameCallbacks(video: HTMLVideoElement) {
  let callback: ((now: number, metadata: { presentedFrames?: number }) => void) | null = null;
  let presented = 0;
  Object.defineProperty(video, 'requestVideoFrameCallback', {
    value: (next: typeof callback) => {
      callback = next;
      return 1;
    },
  });
  Object.defineProperty(video, 'cancelVideoFrameCallback', { value: () => undefined });
  return {
    present: () => {
      const current = callback;
      callback = null;
      presented += 1;
      current?.(0, { presentedFrames: presented });
    },
  };
}

/** Puts the video in the page, laid out on screen (jsdom lays out nothing). */
function onScreen(video: HTMLVideoElement) {
  document.body.append(video);
  video.getBoundingClientRect = () =>
    ({ width: 640, height: 360, top: 0, left: 0, bottom: 360, right: 640, x: 0, y: 0 }) as DOMRect;
}

/** A 2D context whose sampled picture the test sets (or makes unreadable). */
function canvasPicture() {
  const picture = { value: 1, tainted: false };
  vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(
    () =>
      ({
        drawImage: () => undefined,
        getImageData: () => {
          if (picture.tainted) throw new DOMException('tainted', 'SecurityError');
          return { data: new Uint8ClampedArray(32 * 18 * 4).fill(picture.value) };
        },
      }) as unknown as CanvasRenderingContext2D
  );
  return picture;
}

describe('useDirectPlayWatchdog', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    // jsdom has no canvas: no canvas signal unless a test provides one.
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockReturnValue(null);
  });
  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    document.body.replaceChildren();
  });

  it('re-asks with no_first_frame when nothing arrives (buffering, not remembered)', () => {
    const { video, play } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    vi.advanceTimersByTime(DIRECT_PLAY_FIRST_FRAME_MS - 500);
    expect(onFailure).not.toHaveBeenCalled();
    vi.advanceTimersByTime(500);
    expect(DIRECT_PLAY_FIRST_FRAME_MS).toBe(8000);
    expect(onFailure).toHaveBeenCalledWith('no_first_frame');
  });

  it('re-asks with no_first_frame when data is buffered but nothing plays and there is no frame signal', () => {
    const { video, state, play } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 1;
    state.bufferedEnd = 6;
    vi.advanceTimersByTime(DIRECT_PLAY_FIRST_FRAME_MS);
    expect(onFailure).toHaveBeenCalledTimes(1);
    expect(onFailure).toHaveBeenCalledWith('no_first_frame');
  });

  it('treats dead counters with frame callbacks firing as playing, with no report', () => {
    const { video, state, play } = videoElement();
    document.body.append(video);
    const callbacks = frameCallbacks(video);
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 60; tick += 1) {
      state.currentTime += 0.5;
      callbacks.present();
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('reports dead counters and silent frame callbacks behind a moving clock as stalled_unverified', () => {
    const { video, state, play } = videoElement();
    onScreen(video);
    frameCallbacks(video);
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 20; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).toHaveBeenCalledTimes(1);
    expect(onFailure).toHaveBeenCalledWith('stalled_unverified');
  });

  it('reports frame callbacks that stop while the clock keeps moving for this session only', () => {
    const { video, state, play } = videoElement({ quality: false });
    onScreen(video);
    const callbacks = frameCallbacks(video);
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 10; tick += 1) {
      state.currentTime += 0.5;
      callbacks.present();
      vi.advanceTimersByTime(500);
    }
    for (let tick = 0; tick < 20; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).toHaveBeenCalledTimes(1);
    expect(onFailure).toHaveBeenCalledWith('stalled_unverified');
  });

  it('does not count frame callbacks of a video the page does not composite (VR texture at opacity 0)', () => {
    const { video, state, play } = videoElement();
    onScreen(video);
    video.style.opacity = '0';
    frameCallbacks(video);
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 40; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('stops judging missing callbacks once the video is no longer composited (VR hides it)', () => {
    const { video, state, play } = videoElement({ quality: false });
    onScreen(video);
    const callbacks = frameCallbacks(video);
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 10; tick += 1) {
      state.currentTime += 0.5;
      callbacks.present();
      vi.advanceTimersByTime(500);
    }
    // The VR viewer takes the video over as a texture: opacity 0, no callbacks.
    video.style.opacity = '0';
    for (let tick = 0; tick < 40; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('does not count frame callbacks of a video scrolled off screen or not displayed', () => {
    for (const hide of ['offscreen', 'display'] as const) {
      const { video, state, play } = videoElement();
      onScreen(video);
      if (hide === 'offscreen') {
        video.getBoundingClientRect = () =>
          ({ width: 640, height: 360, top: 5000, left: 0, bottom: 5360, right: 640 }) as DOMRect;
      } else {
        video.style.display = 'none';
      }
      frameCallbacks(video);
      const onFailure = vi.fn();
      const { unmount } = renderHook(() =>
        useDirectPlayWatchdog(video, { enabled: true, onFailure })
      );
      play();
      state.readyState = 4;
      state.bufferedEnd = 120;
      for (let tick = 0; tick < 40; tick += 1) {
        state.currentTime += 0.5;
        vi.advanceTimersByTime(500);
      }
      expect(onFailure).not.toHaveBeenCalled();
      unmount();
    }
  });

  it('never reads a static title card at the start as a frozen picture', () => {
    const picture = canvasPicture();
    const { video, state, play } = videoElement({ quality: false });
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    // A still title for 15 s while the clock (and audio) runs.
    for (let tick = 0; tick < 30; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
    for (let tick = 0; tick < 20; tick += 1) {
      state.currentTime += 0.5;
      picture.value = (picture.value + 1) % 256;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('samples the picture through a canvas when there is no other frame signal', () => {
    const picture = canvasPicture();
    const { video, state, play } = videoElement({ quality: false });
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 60; tick += 1) {
      state.currentTime += 0.5;
      picture.value = (picture.value + 1) % 256;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
    // The picture freezes; the clock keeps moving.
    for (let tick = 0; tick < 20; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).toHaveBeenCalledTimes(1);
    expect(onFailure).toHaveBeenCalledWith('stalled_unverified');
  });

  it('does not judge a picture the canvas cannot read (cross-origin) as a stall', () => {
    const picture = canvasPicture();
    picture.tainted = true;
    const { video, state, play } = videoElement({ quality: false });
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 40; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('does not stall when the counters exist but never move while the clock advances', () => {
    const { video, state, play } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    for (let tick = 0; tick < 60; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('never judges a hidden tab, and restarts the clock when it is shown again', () => {
    const { video, state, play } = videoElement();
    const onFailure = vi.fn();
    let visibility: DocumentVisibilityState = 'visible';
    const descriptor = Object.getOwnPropertyDescriptor(Document.prototype, 'visibilityState');
    Object.defineProperty(document, 'visibilityState', {
      configurable: true,
      get: () => visibility,
    });
    try {
      renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
      play();
      state.readyState = 1;
      state.bufferedEnd = 6;
      vi.advanceTimersByTime(DIRECT_PLAY_FIRST_FRAME_MS - 1000);
      visibility = 'hidden';
      document.dispatchEvent(new Event('visibilitychange'));
      vi.advanceTimersByTime(60_000);
      expect(onFailure).not.toHaveBeenCalled();
      visibility = 'visible';
      document.dispatchEvent(new Event('visibilitychange'));
      vi.advanceTimersByTime(DIRECT_PLAY_FIRST_FRAME_MS - 1000);
      expect(onFailure).not.toHaveBeenCalled();
      vi.advanceTimersByTime(1000);
      expect(onFailure).toHaveBeenCalledTimes(1);
    } finally {
      delete (document as unknown as Record<string, unknown>).visibilityState;
      if (descriptor) Object.defineProperty(Document.prototype, 'visibilityState', descriptor);
    }
  });

  it('does not count frames dropped before decoding as progress', () => {
    const { video, state, play } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 1;
    state.bufferedEnd = 6;
    for (let tick = 0; tick < 20; tick += 1) {
      state.frames += 5;
      state.dropped += 5;
      vi.advanceTimersByTime(500);
    }
    // Only dropped frames: the counters never showed a decoded frame.
    expect(onFailure).toHaveBeenCalledWith('no_first_frame');
  });

  it('stays quiet while playback progresses after a slow start', () => {
    const { video, state, play, advancePlaying } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    vi.advanceTimersByTime(3000);
    state.readyState = 4;
    state.bufferedEnd = 30;
    advancePlaying(20_000);
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('reports a freeze with data after the first frame as a stall, once', () => {
    const { video, state, play, advancePlaying } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 60;
    advancePlaying(5000);
    vi.advanceTimersByTime(DIRECT_PLAY_FIRST_FRAME_MS * 3);
    expect(onFailure).toHaveBeenCalledTimes(1);
    expect(onFailure).toHaveBeenCalledWith('stalled');
  });

  it('does not count a mid-stream wait for data (network) as a stall', () => {
    const { video, state, play, advancePlaying } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 5;
    advancePlaying(5000);
    state.readyState = 2;
    state.bufferedEnd = state.currentTime;
    vi.advanceTimersByTime(30_000);
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('reports a frozen picture while the audio clock keeps moving', () => {
    const { video, state, play, advancePlaying } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    advancePlaying(3000);
    // The video decoder wedges: frames stop, audio keeps the clock going.
    for (let tick = 0; tick < 20; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).toHaveBeenCalledTimes(1);
    expect(onFailure).toHaveBeenCalledWith('stalled');
  });

  it('counts decoded frames for a video the page does not composite (no frame callbacks)', () => {
    const { video, state, play, advancePlaying } = videoElement();
    Object.defineProperty(video, 'requestVideoFrameCallback', { value: vi.fn(() => 1) });
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 120;
    advancePlaying(20_000);
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('never judges a stall with no frame signal at all (the manual path is the way out)', () => {
    const { video, state, play } = videoElement({ quality: false });
    const onFailure = vi.fn();
    const onNoFrameSignal = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure, onNoFrameSignal }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 60;
    for (let tick = 0; tick < 10; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    vi.advanceTimersByTime(DIRECT_PLAY_FIRST_FRAME_MS * 3);
    expect(onFailure).not.toHaveBeenCalled();
    // The player is told, once, so it can offer "Play converted".
    expect(onNoFrameSignal).toHaveBeenCalledTimes(1);
  });

  it('does not ask for the manual path while a frame signal exists', () => {
    const { video, state, play, advancePlaying } = videoElement();
    const onNoFrameSignal = vi.fn();
    renderHook(() =>
      useDirectPlayWatchdog(video, { enabled: true, onFailure: vi.fn(), onNoFrameSignal })
    );
    play();
    state.readyState = 4;
    state.bufferedEnd = 60;
    advancePlaying(30_000);
    expect(onNoFrameSignal).not.toHaveBeenCalled();
  });

  it('uses time progress when frame counts do not move (a non-composited video)', () => {
    const { video, state, play } = videoElement({ quality: false });
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 60;
    for (let tick = 0; tick < 60; tick += 1) {
      state.currentTime += 0.5;
      vi.advanceTimersByTime(500);
    }
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('still reports a decode error after the first frame, once', () => {
    const { video, state, play, fire, advancePlaying } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 10;
    advancePlaying(1000);
    state.error = 3;
    fire('error');
    fire('error');
    expect(onFailure).toHaveBeenCalledTimes(1);
    expect(onFailure).toHaveBeenCalledWith('decode_error');
  });

  it('does not have the device remembered for data hls.js was fed (a damaged file)', () => {
    const { video, state, play, fire } = videoElement();
    Object.defineProperty(video, 'currentSrc', { value: 'blob:https://velvet.test/1' });
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.error = 3;
    fire('error');
    expect(onFailure.mock.calls).toEqual([['stalled_unverified', true]]);
  });

  it('treats an unsupported source before any data as a slow start, not a decode error', () => {
    const { video, state, play, fire } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.error = 4;
    fire('error');
    expect(onFailure).toHaveBeenCalledWith('no_first_frame');
  });

  it('re-arms after a seek and reports a stall there', () => {
    const { video, state, play, fire, advancePlaying } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 10;
    advancePlaying(1000);
    state.seeking = true;
    fire('seeking');
    state.currentTime = 100;
    state.seeking = false;
    fire('seeked');
    state.readyState = 1;
    state.bufferedEnd = 108;
    vi.advanceTimersByTime(DIRECT_PLAY_FIRST_FRAME_MS);
    expect(onFailure).toHaveBeenCalledWith('stalled');
  });

  it('does not count a seek that only buffers', () => {
    const { video, state, play, fire, advancePlaying } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.readyState = 4;
    state.bufferedEnd = 10;
    advancePlaying(1000);
    state.seeking = true;
    fire('seeking');
    state.currentTime = 100;
    state.readyState = 1;
    vi.advanceTimersByTime(30_000);
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('does not count a pause before the first frame (blocked autoplay)', () => {
    const { video, state, play, fire } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: true, onFailure }));
    play();
    state.paused = true;
    fire('pause');
    vi.advanceTimersByTime(20_000);
    expect(onFailure).not.toHaveBeenCalled();
  });

  it('does nothing when the plan is not direct', () => {
    const { video, state, play, fire } = videoElement();
    const onFailure = vi.fn();
    renderHook(() => useDirectPlayWatchdog(video, { enabled: false, onFailure }));
    play();
    state.error = 3;
    fire('error');
    vi.advanceTimersByTime(20_000);
    expect(onFailure).not.toHaveBeenCalled();
  });

  describe('a frame request that WebKit may have lost', () => {
    const watched = (shown = false) => {
      const media = videoElement();
      media.state.readyState = 4;
      media.state.bufferedEnd = 10_000;
      if (shown) onScreen(media.video);
      const open = new Map<number, (now: number, metadata: { presentedFrames?: number }) => void>();
      let next = 0;
      const ask = vi.fn((callback: (now: number, metadata: object) => void) => {
        open.set(++next, callback);
        return next;
      });
      const cancel = vi.fn((handle: number) => open.delete(handle));
      Object.defineProperty(media.video, 'requestVideoFrameCallback', { value: ask });
      Object.defineProperty(media.video, 'cancelVideoFrameCallback', { value: cancel });
      const onFailure = vi.fn();
      renderHook(() => useDirectPlayWatchdog(media.video, { enabled: true, onFailure }));
      media.play();
      const answer = () => {
        const [entry] = [...open];
        if (!entry) return;
        open.delete(entry[0]);
        entry[1](0, {});
      };
      /** The clock moves; the counters of decoded frames do not, so only the answers tell. */
      const clock = (ms: number, everyMs = Infinity) => {
        for (let at = 50; at <= ms; at += 50) {
          media.state.currentTime += 0.05;
          vi.advanceTimersByTime(50);
          if (at % everyMs === 0) answer();
        }
      };
      return { ...media, open, ask, cancel, onFailure, answer, clock };
    };

    it('is left alone while answers come', () => {
      const { ask, cancel, clock, onFailure } = watched();
      clock(30_000, 400);
      expect(cancel).not.toHaveBeenCalled();
      expect(ask).toHaveBeenCalledTimes(76);
      expect(onFailure).not.toHaveBeenCalled();
    });

    it('is let go for one tick while the page does not show the video; an answer to it no longer counts', () => {
      const { open, ask, clock } = watched();
      const [lost] = [...open.values()];
      clock(1_000);
      expect(open.size).toBe(0);
      lost!(0, {});
      expect(open.size).toBe(0);
      expect(ask).toHaveBeenCalledTimes(1);
      clock(500);
      expect(open.size).toBe(1);
      expect(ask).toHaveBeenCalledTimes(2);
    });

    it('is kept for a video the page shows, where a missing answer counts against it', () => {
      const { ask, cancel, clock, onFailure } = watched(true);
      clock(9_000);
      expect(ask).toHaveBeenCalledTimes(1);
      expect(cancel).not.toHaveBeenCalled();
      expect(onFailure).toHaveBeenCalledExactlyOnceWith('stalled_unverified');
    });

    it('does not take a film with few frames for a frozen one', () => {
      for (const everyMs of [
        1_000, 1_500, 2_000, 2_500, 3_000, 3_500, 4_000, 5_000, 6_000, 7_000,
      ]) {
        for (const shown of [false, true]) {
          const { clock, onFailure } = watched(shown);
          clock(120_000, everyMs);
          expect(onFailure).not.toHaveBeenCalled();
        }
      }
    });

    describe('when the video is shown again just as none is open', () => {
      // As when the VR view is left, or the page is scrolled back.
      const shownInTheGap = () => {
        const watched_ = watched();
        watched_.clock(1_000);
        expect(watched_.open.size).toBe(0);
        onScreen(watched_.video);
        return watched_;
      };

      it('asks again, and finds nothing wrong while answers come', () => {
        const { open, clock, onFailure } = shownInTheGap();
        clock(60_000, 100);
        expect(onFailure).not.toHaveBeenCalled();
        expect(open.size).toBe(1);
      });

      it('finds a frozen picture as soon as without the gap', () => {
        const verdictAfter = ({ clock, onFailure }: ReturnType<typeof watched>) => {
          let ms = 0;
          while (!onFailure.mock.calls.length && ms < 60_000) {
            clock(50);
            ms += 50;
          }
          expect(onFailure).toHaveBeenCalledExactlyOnceWith('stalled_unverified');
          return ms;
        };
        const kept = watched();
        kept.clock(500);
        expect(kept.open.size).toBe(1);
        onScreen(kept.video);
        const withoutGap = verdictAfter(kept);
        expect(verdictAfter(shownInTheGap())).toBe(withoutGap);
      });
    });

    it('finds nothing wrong with a video scrolled out of view and back, again and again', () => {
      const { video, open, clock, onFailure } = watched(true);
      for (let round = 0; round < 20; round += 1) {
        video.remove();
        // Out of view it gets no answers.
        clock(700 + round * 90);
        onScreen(video);
        clock(9_000, 100);
        expect(onFailure).not.toHaveBeenCalled();
        expect(open.size).toBe(1);
      }
    });

    it('finds a film that freezes in the VR view by its decoded frames, after eight seconds', () => {
      const { state, clock, onFailure } = watched();
      for (let second = 0; second < 5; second += 1) {
        state.frames += 25;
        clock(1_000);
      }
      // The last ones came a second ago.
      clock(7_000);
      expect(onFailure).not.toHaveBeenCalled();
      clock(500);
      expect(onFailure).toHaveBeenCalledExactlyOnceWith('stalled');
    });

    it('is kept while the clock stands still', () => {
      const { cancel } = watched();
      vi.advanceTimersByTime(3_000);
      expect(cancel).not.toHaveBeenCalled();
    });
  });
});
