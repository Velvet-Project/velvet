import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { MAX_NATIVE_RELOADS, reloadLostRange, type NativeHlsReload } from '../nativeHlsReload';

const MASTER = '/api/v1/playback-sessions/s/master.m3u8';
let video: HTMLVideoElement;
let state: {
  time: number;
  ready: number;
  paused: boolean;
  seeking: boolean;
  ended: boolean;
  range: number;
  error: object | null;
  duration: number;
  loadedTo: number | null;
};
let list: string;
let load: ReturnType<typeof vi.fn>;
let watch: NativeHlsReload;

const tell = (...types: string[]) => types.forEach((type) => video.dispatchEvent(new Event(type)));
const wait = (ms: number) => vi.advanceTimersByTimeAsync(ms);
/** What WebKit does: the range goes, the duration falls to the loaded end, the picture plays on. */
const loseRange = () => void Object.assign(state, { range: 0, duration: 190 });
/** The source is there again, at 0; the player's own handlers have run. */
const loadedAgain = async () => {
  Object.assign(state, { ready: 1, range: 1, duration: 600 });
  tell('loadedmetadata');
  state.ready = 4;
  tell('seeked', 'canplay');
  await wait(0);
};

beforeEach(() => {
  vi.useFakeTimers();
  list = '#EXTM3U\n#EXTINF:2,\n0.m4s\n#EXT-X-ENDLIST\n';
  vi.stubGlobal(
    'fetch',
    vi.fn(async (url: string) =>
      url.includes('master')
        ? new Response('#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1\nresources/media\n')
        : new Response(list)
    )
  );
  video = document.createElement('video');
  state = {
    time: 0,
    ready: 4,
    paused: false,
    seeking: false,
    ended: false,
    range: 1,
    error: null,
    duration: 600,
    loadedTo: 190,
  };
  // load() loses the place and the speed, and pauses without an event.
  load = vi.fn(() => {
    Object.assign(state, { time: 0, ready: 0, paused: true, range: 0 });
    video.playbackRate = video.defaultPlaybackRate;
  });
  Object.defineProperties(video, {
    currentTime: {
      configurable: true,
      get: () => state.time,
      set: (time: number) => void (state.time = time),
    },
    readyState: { get: () => state.ready },
    paused: { get: () => state.paused },
    seeking: { get: () => state.seeking },
    ended: { get: () => state.ended },
    error: { get: () => state.error },
    seekable: { get: () => ({ length: state.range }) },
    duration: { get: () => state.duration },
    buffered: {
      get: () => ({
        length: state.loadedTo === null ? 0 : 1,
        start: () => 0,
        end: () => state.loadedTo,
      }),
    },
    load: { value: load },
  });
  watch = reloadLostRange(video, MASTER);
  tell('playing');
  state.time = 42;
});
afterEach(() => {
  watch.detach();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

describe('reloadLostRange', () => {
  it('loads the source again at its place when the range is gone, without a jump', async () => {
    await wait(10_000);
    expect(load).not.toHaveBeenCalled();
    loseRange();
    await wait(1000);
    expect(load).toHaveBeenCalledOnce();
    expect(watch.recovering()).toBe(true);
    expect(watch.heldPosition()).toBe(42);
    await loadedAgain();
    expect(state.time).toBe(42);
    expect(watch.recovering()).toBe(false);
    await wait(60_000);
    expect(load).toHaveBeenCalledOnce();
  });

  it('leaves a range alone that is back when the list was read', async () => {
    const answer = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (...asked) => {
      state.range = 1;
      return answer(...asked);
    });
    loseRange();
    await wait(10_000);
    expect(fetch).toHaveBeenCalled();
    expect(load).not.toHaveBeenCalled();
  });

  it('waits while Core still writes the list', async () => {
    list = '#EXTM3U\n#EXTINF:2,\n0.m4s\n';
    loseRange();
    await wait(20_000);
    expect(load).not.toHaveBeenCalled();
    // Not at every check: the list is read again only now and then.
    expect(vi.mocked(fetch).mock.calls.length).toBeLessThanOrEqual(10);
    list += '#EXT-X-ENDLIST\n';
    await wait(6000);
    expect(load).toHaveBeenCalledOnce();
  });

  it.each([
    ['nothing has played yet', () => void (state.ready = 1)],
    ['the element has failed', () => void (state.error = { code: 3 })],
    ['it has ended', () => void (state.ended = true)],
    [
      'it plays on another device',
      () => void Object.assign(video, { webkitCurrentPlaybackTargetIsWireless: true }),
    ],
    [
      'the list cannot be read',
      () =>
        void vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response('', { status: 404 }))),
    ],
  ])('does nothing when %s', async (_name, given) => {
    given();
    loseRange();
    await wait(30_000);
    expect(load).not.toHaveBeenCalled();
  });

  it('does not reload a source that has not played', async () => {
    watch.detach();
    state.paused = true;
    watch = reloadLostRange(video, MASTER);
    loseRange();
    state.paused = false;
    await wait(10_000);
    expect(load).not.toHaveBeenCalled();
  });

  it('keeps the speed, and what the viewer changes while it loads', async () => {
    Object.assign(video, { playbackRate: 1.5, volume: 0.3 });
    loseRange();
    await wait(1000);
    expect([video.playbackRate, video.defaultPlaybackRate]).toEqual([1.5, 1]);
    Object.assign(video, { playbackRate: 2, volume: 0.6, muted: true });
    await loadedAgain();
    expect([video.playbackRate, video.volume, video.muted]).toEqual([2, 0.6, true]);
  });

  it('loads again at once, whatever is loaded and however long the scene says it is', async () => {
    loseRange();
    await wait(1000);
    expect(load).toHaveBeenCalledOnce();
    expect(watch.heldPosition()).toBe(42);
  });

  it('loads again when WebKit says nothing is loaded any more', async () => {
    loseRange();
    state.loadedTo = null;
    await wait(1000);
    expect(load).toHaveBeenCalledOnce();
  });

  it('asks again when the list was never answered', async () => {
    const answer = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(
      (_url, init) =>
        new Promise((_resolve, reject) =>
          init!.signal!.addEventListener('abort', () => reject(new Error('aborted')))
        )
    );
    loseRange();
    await wait(9000);
    vi.mocked(fetch).mockImplementation(answer);
    await wait(8000);
    expect(load).toHaveBeenCalledOnce();
  });

  it('leaves a paused video alone until it plays or is jumped in, and never starts it', async () => {
    state.paused = true;
    video.autoplay = true;
    loseRange();
    await wait(60_000);
    expect(load).not.toHaveBeenCalled();
    expect(watch.seek(300)).toBe(true);
    await wait(0);
    expect(load).toHaveBeenCalledOnce();
    expect(video.autoplay).toBe(false);
    await loadedAgain();
    expect(state).toMatchObject({ time: 300, paused: true });
  });

  it('takes a jump WebKit would ignore, and the last one while it loads', async () => {
    expect(watch.seek(100)).toBe(false);
    loseRange();
    expect(watch.seek(100)).toBe(true);
    await wait(0);
    expect(watch.heldPosition()).toBe(100);
    expect(watch.seek(200)).toBe(true);
    Object.assign(state, { ready: 1, range: 1 });
    tell('loadedmetadata');
    expect(state.time).toBe(200);
    // With the metadata a further jump is taken at once.
    expect(watch.seek(250)).toBe(true);
    expect(state.time).toBe(250);
    await loadedAgain();
    expect(watch.seek(50)).toBe(false);
  });

  it('forgets a jump it could not carry out', async () => {
    list = '#EXTM3U\n';
    loseRange();
    watch.seek(300);
    await wait(0);
    list = '#EXTM3U\n#EXT-X-ENDLIST\n';
    await wait(8000);
    expect(watch.heldPosition()).toBe(42);
  });

  it(`reloads one source at most ${MAX_NATIVE_RELOADS} times, also when attached anew`, async () => {
    for (let round = 0; round < 6; round += 1) {
      loseRange();
      await wait(6000);
      if (watch.recovering()) await loadedAgain();
      state.paused = false;
      watch.detach();
      watch = reloadLostRange(video, MASTER);
      tell('playing');
    }
    expect(load).toHaveBeenCalledTimes(MAX_NATIVE_RELOADS);
  });

  it('shows Play at the place when the browser refuses to play on', async () => {
    const paused = vi.fn();
    video.addEventListener('pause', paused);
    loseRange();
    await wait(1000);
    await loadedAgain();
    expect(state.paused).toBe(true);
    await wait(2000);
    expect(paused).toHaveBeenCalledOnce();
    expect(state.time).toBe(42);
  });

  it('leaves the pause of a viewer alone right after it is back', async () => {
    const paused = vi.fn();
    loseRange();
    await wait(1000);
    state.paused = false;
    await loadedAgain();
    await wait(500);
    video.addEventListener('pause', paused);
    state.paused = true;
    tell('pause');
    await wait(3000);
    expect(paused).toHaveBeenCalledOnce();
  });

  it('reports no pause for a reload that follows at once', async () => {
    const paused = vi.fn();
    loseRange();
    await wait(1000);
    state.paused = false;
    await loadedAgain();
    video.addEventListener('pause', paused);
    loseRange();
    await wait(1000);
    expect(load).toHaveBeenCalledTimes(2);
    await wait(3000);
    expect(paused).not.toHaveBeenCalled();
  });

  it('loads only once while the range is still missing after the metadata', async () => {
    loseRange();
    await wait(1000);
    // Without a range WebKit ignores the place.
    Object.defineProperty(video, 'currentTime', { get: () => state.time, set: () => {} });
    Object.assign(state, { ready: 4, paused: false });
    tell('loadedmetadata', 'canplay', 'playing');
    await wait(10_000);
    expect(load).toHaveBeenCalledOnce();
    expect(watch.heldPosition()).toBe(42);
  });

  it('does nothing more to a video it has let go of', async () => {
    const paused = vi.fn();
    video.addEventListener('pause', paused);
    loseRange();
    await wait(1000);
    await loadedAgain();
    watch.detach();
    await wait(3000);
    expect(paused).not.toHaveBeenCalled();
  });

  it('does not load again when it was let go of while the list was read', async () => {
    const answer = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (...asked) => {
      await new Promise((resolve) => setTimeout(resolve, 1000));
      return answer(...asked);
    });
    loseRange();
    await wait(1000);
    expect(fetch).toHaveBeenCalled();
    watch.detach();
    await wait(10_000);
    expect(load).not.toHaveBeenCalled();
  });

  it('sets the place again when the range comes only after the metadata', async () => {
    loseRange();
    await wait(1000);
    // Without a range WebKit ignores the place.
    const place = Object.getOwnPropertyDescriptor(video, 'currentTime')!;
    Object.defineProperty(video, 'currentTime', {
      configurable: true,
      get: place.get,
      set: (time: number) => void (state.range && (state.time = time)),
    });
    state.ready = 1;
    // Also after a long wait for the metadata.
    await wait(30_000);
    tell('loadedmetadata');
    expect(state.time).toBe(0);
    Object.assign(state, { ready: 4, range: 1 });
    tell('canplay');
    expect(state.time).toBe(42);
    expect(watch.heldPosition()).toBe(42);
    tell('seeked');
    expect(watch.recovering()).toBe(false);
  });

  it('holds a place WebKit does not take, without trying for ever', async () => {
    const set = vi.fn();
    loseRange();
    await wait(1000);
    Object.defineProperty(video, 'currentTime', { get: () => state.time, set });
    Object.assign(state, { ready: 4, range: 1, time: 0 });
    tell('loadedmetadata');
    for (let second = 1; second < 120; second += 1) {
      state.time = second < 30 ? second : 100 + second;
      tell('timeupdate');
      await wait(1000);
    }
    expect(set.mock.calls.length).toBeLessThan(20);
    expect(watch.heldPosition()).toBe(42);
  });

  it('carries on when the player attaches anew while it loads', async () => {
    loseRange();
    await wait(1000);
    watch.detach();
    watch = reloadLostRange(video, MASTER);
    expect(watch.heldPosition()).toBe(42);
    await loadedAgain();
    expect(state.time).toBe(42);
    expect(watch.recovering()).toBe(false);
  });

  it('puts the place back when the metadata came just before the player attached anew', async () => {
    loseRange();
    await wait(1000);
    watch.detach();
    Object.assign(state, { ready: 1, range: 1 });
    tell('loadedmetadata');
    watch = reloadLostRange(video, MASTER);
    state.ready = 4;
    tell('canplay');
    expect(state.time).toBe(42);
    expect(watch.recovering()).toBe(false);
  });

  it('still holds the place after Retry was pressed', async () => {
    loseRange();
    await wait(1000);
    watch.cancel();
    expect(watch.heldPosition()).toBe(42);
    await loadedAgain();
    expect(state.time).toBe(42);
  });
});
