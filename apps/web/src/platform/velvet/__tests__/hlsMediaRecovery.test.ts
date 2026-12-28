import Hls, { ErrorDetails, ErrorTypes, Events } from 'hls.js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { limitMediaRecovery, type HlsMediaFailure } from '../hlsMediaRecovery';

// The real hls.js; only the media element and what it attaches are simulated.
let hls: Hls;
let media: HTMLVideoElement;
let state: { time: number; paused: boolean; ready: number; seeking: boolean };
let recovery: ReturnType<typeof limitMediaRecovery>;
let failures: HlsMediaFailure[];
let placed: boolean;
// The player's own knowledge: the element's time, or the last one while it has no data.
let known: number;
let attached: number[];
let started: number[];

const fatal = (details: string = ErrorDetails.BUFFER_APPEND_ERROR, mimeType?: string) =>
  hls.trigger(Events.ERROR, {
    type: ErrorTypes.MEDIA_ERROR,
    details: details as ErrorDetails,
    fatal: true,
    error: new Error('media'),
    mimeType,
  } as never);
const play = (seconds: number) => {
  for (let step = 0; step <= seconds * 4; step += 1) {
    media.dispatchEvent(new Event('timeupdate'));
    state.time += 0.25;
    known = state.time;
  }
};
const loaded = (time: number) => {
  known = time;
  Object.assign(state, { time, ready: 4, seeking: false });
  media.dispatchEvent(new Event('timeupdate'));
};

beforeEach(() => {
  vi.useFakeTimers();
  vi.stubGlobal('MediaSource', { isTypeSupported: () => true });
  media = document.createElement('video');
  state = { time: 40, paused: false, ready: 4, seeking: false };
  Object.defineProperties(media, {
    currentTime: { get: () => state.time },
    paused: { get: () => state.paused },
    readyState: { get: () => state.ready },
    seeking: { get: () => state.seeking },
    play: { value: vi.fn(async () => {}) },
  });
  hls = new Hls({ autoStartLoad: false });
  failures = [];
  attached = [];
  started = [];
  // What hls.js does to recover: the element loses its position and data.
  vi.spyOn(hls, 'recoverMediaError').mockImplementation(() => {
    attached.push(Date.now());
    Object.assign(state, { time: 0, ready: 0 });
    hls.trigger(Events.MEDIA_ATTACHED, { media });
  });
  vi.spyOn(hls, 'startLoad').mockImplementation((at = -1) => void started.push(at));
  placed = true;
  known = 40;
  recovery = limitMediaRecovery(
    hls,
    () => (placed ? known : undefined),
    (failure) => failures.push(failure)
  );
  hls.trigger(Events.MEDIA_ATTACHED, { media });
});
afterEach(() => {
  hls.destroy();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('limitMediaRecovery', () => {
  it('leaves recovery to itself: a call from outside does nothing', () => {
    hls.recoverMediaError();
    expect(attached).toEqual([]);
  });

  it('tries at 0, 1 and 3 seconds, then reports once and stops loading', () => {
    const stop = vi.spyOn(hls, 'stopLoad');
    const from = Date.now();
    fatal();
    for (const wait of [1000, 3000]) {
      fatal();
      fatal();
      vi.advanceTimersByTime(wait);
    }
    expect(attached.map((at) => at - from)).toEqual([0, 1000, 4000]);
    expect(failures).toEqual([]);
    for (let error = 0; error < 50; error += 1) fatal();
    vi.advanceTimersByTime(20_000);
    expect(attached).toHaveLength(3);
    expect(failures).toEqual(['lasting']);
    expect(stop).toHaveBeenCalled();
  });

  it('keeps the place through every try and after the last', () => {
    fatal();
    expect(recovery.heldPosition()).toBe(40);
    fatal();
    vi.advanceTimersByTime(1000);
    // hls.js would start where the element is now, at 0, or where the stream was first asked for.
    expect(started).toEqual([40, 40]);
    loaded(40);
    expect(recovery.heldPosition()).toBeUndefined();
    fatal();
    fatal();
    vi.advanceTimersByTime(20_000);
    fatal();
    expect(failures).toEqual(['lasting']);
    expect(recovery.heldPosition()).toBe(40);
  });

  it('counts afresh only after five seconds of playing', () => {
    fatal();
    loaded(40);
    play(4);
    fatal();
    vi.advanceTimersByTime(1000);
    expect(attached).toHaveLength(2);
    loaded(44);
    play(6);
    const from = Date.now();
    fatal();
    expect(attached.at(-1)).toBe(from);
  });

  it('takes neither a jump nor a reload for playing', () => {
    fatal();
    loaded(40);
    media.dispatchEvent(new Event('timeupdate'));
    state.time = 90;
    media.dispatchEvent(new Event('seeking'));
    media.dispatchEvent(new Event('timeupdate'));
    fatal();
    expect(attached).toHaveLength(1);
    vi.advanceTimersByTime(1000);
    expect(attached).toHaveLength(2);
  });

  it('starts a waiting try at once where the viewer jumps', () => {
    fatal();
    loaded(40);
    fatal();
    Object.assign(state, { time: 90, seeking: true });
    media.dispatchEvent(new Event('seeking'));
    expect(attached).toHaveLength(2);
    expect(recovery.heldPosition()).toBe(90);
    vi.advanceTimersByTime(20_000);
    expect(attached).toHaveLength(2);
  });

  it.each([
    ['another source', () => hls.trigger(Events.MANIFEST_LOADING, { url: 'next.m3u8' } as never)],
    ['Retry', () => recovery.cancel()],
    ['leaving', () => hls.destroy()],
  ])('drops a waiting try on %s', (_name, leave) => {
    fatal();
    fatal();
    leave();
    vi.advanceTimersByTime(20_000);
    expect(attached).toHaveLength(1);
    expect(failures).toEqual([]);
  });

  it('gives another source its own tries', () => {
    fatal();
    fatal();
    hls.trigger(Events.MANIFEST_LOADING, { url: 'next.m3u8' } as never);
    expect(recovery.heldPosition()).toBeUndefined();
    const from = Date.now();
    fatal();
    expect(attached.at(-1)).toBe(from);
  });

  it('plays on after the browser paused a video whose decoder failed', () => {
    fatal();
    fatal();
    Object.assign(state, { paused: true });
    Object.defineProperty(media, 'error', { value: { code: 3 } });
    media.dispatchEvent(new Event('pause'));
    vi.mocked(media.play).mockClear();
    vi.advanceTimersByTime(1000);
    expect(media.play).toHaveBeenCalledOnce();
  });

  it('does not start a video the viewer paused', () => {
    Object.assign(state, { paused: true });
    media.dispatchEvent(new Event('pause'));
    media.autoplay = true;
    fatal();
    expect(attached).toHaveLength(1);
    expect(media.play).not.toHaveBeenCalled();
    expect(media.autoplay).toBe(false);
  });

  it('goes on playing after a try', () => {
    fatal();
    expect(media.play).toHaveBeenCalledOnce();
  });

  it.each([
    ['the video codec', 'video/mp4;codecs=mp4a.40.2,mp4v', ['mp4v'], 'video_refused'],
    ['the audio codec', 'video/mp4;codecs=ac-3,avc1.64001f', ['ac-3'], 'codec_refused'],
    ['both', 'video/mp4;codecs="ac-3,hvc1.1.6.L93.B0"', ['ac-3', 'hvc1'], 'video_refused'],
    ['neither alone', 'video/mp4;codecs=mp4a.40.2,avc1.64001f', [], 'codec_refused'],
    ['one it does not name', undefined, ['avc1'], 'codec_refused'],
  ])('does not try again when the browser refuses %s', (_name, mimeType, refused, failure) => {
    vi.stubGlobal('MediaSource', {
      isTypeSupported: (type: string) => !refused.some((codec) => type.includes(`"${codec}`)),
    });
    fatal(ErrorDetails.BUFFER_ADD_CODEC_ERROR, mimeType);
    vi.advanceTimersByTime(20_000);
    expect(attached).toEqual([]);
    expect(failures).toEqual([failure]);
  });

  it('holds the known place while the next source has no data, and the target during a jump', () => {
    Object.assign(state, { time: 0, ready: 0 });
    fatal();
    expect(recovery.heldPosition()).toBe(40);
    loaded(40);
    Object.assign(state, { time: 90, seeking: true });
    fatal();
    vi.advanceTimersByTime(1000);
    expect(recovery.heldPosition()).toBe(90);
  });

  it('holds the known place while the next source has metadata but is not placed yet', () => {
    Object.assign(state, { time: 0, ready: 1 });
    fatal();
    expect(recovery.heldPosition()).toBe(40);
  });

  it('starts where the stream was asked for when nothing had played yet', () => {
    hls.config.startPosition = 600;
    state.time = 0;
    placed = false;
    fatal();
    expect(started).toEqual([600]);
    // Where the viewer is, nobody knows: not at 0.
    expect(recovery.recovering()).toBe(true);
    expect(recovery.heldPosition()).toBeUndefined();
  });

  it('takes no 0 for a jump before the scene was at its place, but a real target', () => {
    placed = false;
    Object.assign(state, { time: 0, ready: 1 });
    fatal();
    Object.assign(state, { time: 0, ready: 1 });
    media.dispatchEvent(new Event('seeking'));
    expect(recovery.heldPosition()).toBeUndefined();
    state.time = 90;
    media.dispatchEvent(new Event('seeking'));
    expect(recovery.heldPosition()).toBe(90);
  });

  it('counts the reset hls.js asks for without calling it fatal', () => {
    const reset = () =>
      hls.trigger(Events.ERROR, {
        type: ErrorTypes.MEDIA_ERROR,
        details: ErrorDetails.MEDIA_SOURCE_REQUIRES_RESET,
        fatal: false,
        error: new Error('closed'),
      } as never);
    for (let error = 0; error < 50; error += 1) {
      reset();
      vi.advanceTimersByTime(3000);
    }
    expect(attached).toHaveLength(3);
    expect(failures).toEqual(['lasting']);
  });

  it('leaves other errors alone', () => {
    hls.trigger(Events.ERROR, {
      type: ErrorTypes.NETWORK_ERROR,
      details: ErrorDetails.LEVEL_LOAD_ERROR,
      fatal: true,
      error: new Error('network'),
    } as never);
    hls.trigger(Events.ERROR, {
      type: ErrorTypes.MEDIA_ERROR,
      details: ErrorDetails.BUFFER_STALLED_ERROR,
      fatal: false,
      error: new Error('stall'),
    } as never);
    vi.advanceTimersByTime(20_000);
    expect(attached).toEqual([]);
    expect(failures).toEqual([]);
  });
});
