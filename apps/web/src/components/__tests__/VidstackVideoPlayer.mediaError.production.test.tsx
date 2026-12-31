import { act, cleanup, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';
import { savePreferredVideoVolume, viewerChoice } from '../../utils/videoPreferences';

// The real Vidstack, as viewers get it, with the real hls.js. What the player does about a fatal
// media error rests on how these two work together, so an update that changes it must fail here.
vi.mock('@vidstack/react', () => import('../../../node_modules/@vidstack/react/prod/vidstack.js'));
vi.mock(
  '@vidstack/react/player/layouts/default',
  () => import('../../../node_modules/@vidstack/react/prod/player/vidstack-default-layout.js')
);

// Vidstack looks for these as soon as it is loaded.
const browser = vi.hoisted(() => {
  class MediaSource extends EventTarget {
    static isTypeSupported = () => true;
    readyState = 'open';
    duration = NaN;
    sourceBuffers = [];
    constructor() {
      super();
      setTimeout(() => this.dispatchEvent(new Event('sourceopen')));
    }
    addSourceBuffer() {
      throw new DOMException('no', 'NotSupportedError');
    }
    endOfStream() {}
  }
  class SourceBuffer {
    appendBuffer() {}
    remove() {}
  }
  Object.assign(globalThis, { MediaSource, SourceBuffer });
  return { MediaSource, SourceBuffer };
});
const seen = vi.hoisted(() => ({
  players: [] as import('hls.js').default[],
  playlists: 0,
  order: [] as string[],
}));
vi.mock('../playerChunks', async (load) => {
  const { default: Hls } = await import('hls.js');
  const MASTER = '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=800000,CODECS="avc1.64000d"\nmedia.m3u8';
  const MEDIA = '#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXT-X-PLAYLIST-TYPE:EVENT\n#EXTINF:2,\n0.m4s';
  class Loader {
    context: unknown = null;
    stats = {
      aborted: false,
      loaded: 1,
      retry: 0,
      total: 1,
      chunkCount: 0,
      bwEstimate: 0,
      loading: { start: 1, first: 1, end: 1 },
      parsing: { start: 0, end: 0 },
      buffering: { start: 0, first: 0, end: 0 },
    };
    load(
      context: { url: string },
      _config: unknown,
      callbacks: { onSuccess: (...answer: unknown[]) => void }
    ) {
      this.context = context;
      const master = context.url.includes('master');
      if (!master && !context.url.includes('media')) return;
      if (!master) seen.playlists += 1;
      const answer = { url: context.url, data: master ? MASTER : MEDIA };
      setTimeout(() => callbacks.onSuccess(answer, this.stats, context, null));
    }
    abort() {}
    destroy() {}
  }
  class RealHls extends Hls {
    constructor(config: object) {
      super({ ...config, loader: Loader as never, enableWorker: false });
      seen.players.push(this);
    }
  }
  return { ...(await load<object>()), loadHlsLibrary: async () => ({ default: RealHls }) };
});
const reports = vi.hoisted(() => ({
  saveProgress: vi.fn(),
  reportStarted: vi.fn(),
  reportStopped: vi.fn(),
}));
vi.mock('../../modules/playback/playbackProgressReporting', async (load) => ({
  ...(await load<object>()),
  createPlaybackTrustReporters: () => reports,
}));

// The most media playlists a stream that always fails may ask for: one for the start and one for
// each of the three tries, each perhaps twice (hls.js asks again when it starts loading).
const MOST_PLAYLISTS = 8;

beforeEach(() => {
  seen.players.length = 0;
  for (const report of Object.values(reports)) report.mockClear();
  seen.order.length = 0;
  seen.playlists = 0;
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.stubGlobal('PointerEvent', MouseEvent);
  vi.stubGlobal('VTTCue', class {});
  vi.stubGlobal('matchMedia', () => ({
    matches: false,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
  }));
  const Observer = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  vi.stubGlobal('ResizeObserver', Observer);
  vi.stubGlobal('IntersectionObserver', Observer);
  vi.stubGlobal('MediaSource', browser.MediaSource);
  vi.stubGlobal('SourceBuffer', browser.SourceBuffer);
  URL.createObjectURL = () => 'blob:test';
  URL.revokeObjectURL = () => undefined;
  // jsdom's list of text tracks takes no listeners, and hls.js adds one each time.
  vi.spyOn(HTMLMediaElement.prototype, 'textTracks', 'get').mockReturnValue(
    Object.assign(new EventTarget(), { length: 0 }) as never
  );
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => undefined);
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => undefined);
});
afterEach(() => {
  cleanup();
  viewerChoice.muted = false;
  localStorage.clear();
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

const start = async (props: object = {}) => {
  render(
    <VidstackVideoPlayer
      src="https://velvet.test/master.m3u8"
      load="eager"
      duration={60}
      {...props}
    />
  );
  for (let turn = 0; turn < 40 && !seen.playlists; turn += 1) await wait(50);
  const [hls] = seen.players;
  expect(hls, 'Vidstack made no hls.js player').toBeDefined();
  expect(seen.playlists, 'hls.js loaded nothing').toBeGreaterThan(0);
  return hls;
};
const mediaError = (details: string, mimeType?: string) =>
  ({ type: 'mediaError', details, fatal: true, error: new Error(details), mimeType }) as never;

it('stops after three tries when every one fails', async () => {
  const hls = await start();
  // Each time the media is attached, the same error comes back.
  const fail = () => hls.trigger('hlsError' as never, mediaError('bufferAppendError'));
  hls.on('hlsMediaAttached' as never, () => void setTimeout(fail));
  const attached = vi.fn();
  hls.on('hlsMediaAttached' as never, attached);
  fail();
  await wait(60_000);
  expect(attached).toHaveBeenCalledTimes(3);
  expect(seen.playlists).toBeLessThanOrEqual(MOST_PLAYLISTS);
  expect(screen.getByText('This browser could not decode this video.')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
  const asked = seen.playlists;
  await wait(60_000);
  expect(seen.playlists).toBe(asked);
});

it('decides after Vidstack asked this very player to recover, in the same event', async () => {
  const hls = await start();
  const ours = hls.recoverMediaError;
  hls.recoverMediaError = () => {
    seen.order.push('Vidstack asks');
    ours.call(hls);
  };
  hls.on('hlsMediaDetaching' as never, () => void seen.order.push('attached again'));
  hls.trigger('hlsError' as never, mediaError('bufferAppendError'));
  // Had Vidstack attached the media itself, there would be two.
  expect(seen.order).toEqual(['Vidstack asks', 'attached again']);
});

it('asks for a conversion at once when the browser refuses the video codec', async () => {
  const onDirectPlayFailure = vi.fn();
  const hls = await start({ watchDirectPlay: true, onDirectPlayFailure });
  vi.stubGlobal('MediaSource', { isTypeSupported: (type: string) => !type.includes('mp4v') });
  const attached = vi.fn();
  hls.on('hlsMediaAttached' as never, attached);
  hls.trigger(
    'hlsError' as never,
    mediaError('bufferAddCodecError', 'video/mp4;codecs=mp4a.40.2,mp4v')
  );
  expect(onDirectPlayFailure.mock.calls).toEqual([['decode_error']]);
  await wait(20_000);
  expect(attached).not.toHaveBeenCalled();
  expect(onDirectPlayFailure).toHaveBeenCalledOnce();
});

it('changes only this play when a file fails for good, not later files of its codec', async () => {
  const onDirectPlayFailure = vi.fn();
  const hls = await start({ watchDirectPlay: true, onDirectPlayFailure });
  const fail = () => hls.trigger('hlsError' as never, mediaError('bufferAppendError'));
  hls.on('hlsMediaAttached' as never, () => void setTimeout(fail));
  fail();
  await wait(30_000);
  // The server remembers decode_error for this device, and stalled_unverified for nobody.
  expect(onDirectPlayFailure.mock.calls).toEqual([['stalled_unverified', true]]);
});

it('counts no second play and saves no other position while it attaches the media again', async () => {
  const onPlaybackStateChange = vi.fn();
  const hls = await start({ reportingSceneId: 'scene-1', onPlaybackStateChange });
  const video = document.querySelector('video')!;
  const state = { currentTime: 0, readyState: 4, paused: false, seeking: false };
  for (const name of Object.keys(state) as (keyof typeof state)[])
    Object.defineProperty(video, name, {
      configurable: true,
      get: () => state[name],
      set: (value) => Object.assign(state, { [name]: value }),
    });
  const tell = (...types: string[]) =>
    act(async () => types.forEach((type) => video.dispatchEvent(new Event(type))));
  const play = async (from: number, to: number) => {
    for (state.currentTime = from; state.currentTime < to; state.currentTime += 0.5) {
      await tell('timeupdate');
      await wait(500);
    }
  };
  await tell('loadedmetadata', 'canplay', 'play', 'playing');
  await play(0, 20);
  expect(reports.reportStarted).toHaveBeenCalledOnce();
  const told = onPlaybackStateChange.mock.calls.length;

  hls.trigger('hlsError' as never, mediaError('bufferAppendError'));
  // What a browser reports while the media is attached again.
  Object.assign(state, { currentTime: 0, readyState: 1 });
  await tell('emptied', 'timeupdate', 'loadedmetadata', 'play', 'playing');
  await wait(12_000);
  Object.assign(state, { currentTime: 20, readyState: 4 });
  await tell('timeupdate', 'canplay', 'playing');
  await play(20, 32);

  expect(reports.reportStarted).toHaveBeenCalledOnce();
  expect(onPlaybackStateChange.mock.calls.length).toBe(told);
  expect(reports.reportStopped).not.toHaveBeenCalled();
  const saved = reports.saveProgress.mock.calls.map(([, position]) => position as number);
  expect(saved.length).toBeGreaterThan(0);
  expect(saved).toEqual([...saved].sort((a, b) => a - b));
  // Watched time: the 32 seconds that played, not the wait between them.
  const watched = reports.saveProgress.mock.calls.at(-1)?.[3] as { activeWatchSeconds?: number };
  expect(watched.activeWatchSeconds).toBeLessThanOrEqual(33);
});

it('attaches the media again once when hls.js asks for a reset it does not call fatal', async () => {
  const hls = await start();
  const attached = vi.fn();
  hls.on('hlsMediaAttached' as never, attached);
  hls.trigger(
    'hlsError' as never,
    {
      type: 'mediaError',
      details: 'mediaSourceRequiresReset',
      fatal: false,
      error: new Error('closed'),
    } as never
  );
  await wait(500);
  expect(attached).toHaveBeenCalledOnce();
});

it('ends in the error with Retry, not in another conversion, when a converted stream is refused', async () => {
  const onDirectPlayFailure = vi.fn();
  const hls = await start({ watchDirectPlay: false, onDirectPlayFailure });
  const attached = vi.fn();
  hls.on('hlsMediaAttached' as never, attached);
  hls.trigger('hlsError' as never, mediaError('bufferAddCodecError', 'video/mp4;codecs=avc1'));
  await wait(20_000);
  expect(attached).not.toHaveBeenCalled();
  expect(onDirectPlayFailure).not.toHaveBeenCalled();
  expect(screen.getByRole('button', { name: 'Retry' })).toBeTruthy();
});

const film = (name: string, speed?: { current: number }) => (
  <VidstackVideoPlayer
    src={`https://velvet.test/${name}/master.m3u8`}
    load="eager"
    duration={60}
    speed={speed}
  />
);
const listed = async (playlists: number) => {
  for (let turn = 0; turn < 40 && seen.playlists < playlists; turn += 1) await wait(50);
  await wait(100);
  return document.querySelector('video')!;
};
const tell = async (video: HTMLVideoElement, ...types: string[]) => {
  for (const type of types) await act(async () => void video.dispatchEvent(new Event(type)));
  await wait(100);
};
/** Until the browser can play and Vidstack has set the element up. */
const ready = async (playlists: number) => {
  const video = await listed(playlists);
  await tell(video, 'loadstart', 'loadedmetadata', 'canplay');
  return video;
};
const press = async (key: string) => {
  await act(async () => {
    for (const type of ['keydown', 'keyup'])
      document.dispatchEvent(new KeyboardEvent(type, { key, bubbles: true }));
  });
  await wait(100);
};
const setSpeed = async (video: HTMLVideoElement, speed: number) => {
  await act(async () => void (video.playbackRate = speed));
  await wait(100);
};

it("keeps the viewer's mute, speed and volume for the next source of a play", async () => {
  savePreferredVideoVolume(0.4);
  const { rerender } = render(film('copy'));
  const video = await ready(1);
  expect([video.muted, video.playbackRate, video.volume]).toEqual([false, 1, 0.4]);
  await press('m');
  await setSpeed(video, 1.25);
  expect(video.muted).toBe(true);

  // A browser sets the speed to 1 for each source it loads.
  seen.players[0].on('hlsManifestLoading' as never, () => void (video.playbackRate = 1));
  let heard = false;
  video.addEventListener('volumechange', () => (heard ||= !video.muted));
  rerender(film('converted'));
  expect(await ready(seen.playlists + 1)).toBe(video);
  expect([video.muted, video.playbackRate, video.volume]).toEqual([true, 1.25, 0.4]);
  expect(heard).toBe(false);
});

it('keeps mute for the next scene, and the speed only for a new player of the same play', async () => {
  const speed = { current: 1 };
  const first = render(film('copy', speed));
  const video = await ready(1);
  await press('m');
  await setSpeed(video, 1.25);
  first.unmount();

  const again = render(film('again', speed));
  const retried = await listed(seen.playlists + 1);
  expect(retried).not.toBe(video);
  // Before it can play, so before autoplay can be heard.
  expect(retried.muted).toBe(true);
  await ready(seen.playlists);
  expect([retried.muted, retried.playbackRate]).toEqual([true, 1.25]);
  again.unmount();

  render(film('next', { current: 1 }));
  const next = await ready(seen.playlists + 1);
  expect([next.muted, next.playbackRate]).toEqual([true, 1]);
});

it('keeps a mute pressed while the film loads', async () => {
  render(film('copy'));
  await listed(1);
  await press('m');
  expect((await ready(1)).muted).toBe(true);
});

it('gives the next source its sound once the viewer turned it on again', async () => {
  const { rerender } = render(film('copy'));
  const video = await ready(1);
  await press('m');
  await press('m');
  rerender(film('converted'));
  await ready(seen.playlists + 1);
  expect(video.muted).toBe(false);
});

it("takes no mute or sound that comes before the first frame for the viewer's", async () => {
  const first = render(film('copy'));
  const video = await listed(1);
  await act(async () => void (video.muted = true));
  await wait(100);
  expect(viewerChoice.muted).toBe(false);
  first.unmount();

  viewerChoice.muted = true;
  render(film('next'));
  const next = await listed(seen.playlists + 1);
  await act(async () => void (next.muted = false));
  await wait(100);
  expect(viewerChoice.muted).toBe(true);
  await ready(seen.playlists);
  expect(next.muted).toBe(true);
});

it("takes the browser's own mute button for the viewer's while the film plays", async () => {
  render(film('copy'));
  const video = await ready(1);
  await tell(video, 'play', 'playing');
  await act(async () => void (video.muted = true));
  await wait(100);
  expect(viewerChoice.muted).toBe(true);
});
