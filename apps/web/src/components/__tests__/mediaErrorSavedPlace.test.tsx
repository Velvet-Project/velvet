import { act, cleanup, render, screen } from '@testing-library/react';
import type Hls from 'hls.js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';
import { setSessionMode } from '../../modules/user-data/sessionMode';
import { playbackProgressStore } from '../../modules/playback/playbackProgressReporting';

// A media error in a scene with a saved place. Real player (as the mini player), Vidstack, hls.js and session hook;
// the media element and the server's answers are simulated.
vi.mock('@vidstack/react', () => import('../../../node_modules/@vidstack/react/prod/vidstack.js'));
vi.mock(
  '@vidstack/react/player/layouts/default',
  () => import('../../../node_modules/@vidstack/react/prod/player/vidstack-default-layout.js')
);
// Vidstack looks for these as soon as it is loaded.
const browser = vi.hoisted(() => {
  class MediaSource extends EventTarget {
    static isTypeSupported = (type: string) => !type.includes('mp4v');
    readyState = 'open';
    duration = NaN;
    sourceBuffers = [];
    constructor() {
      super();
      setTimeout(() => this.dispatchEvent(new Event('sourceopen')));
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
  players: [] as Hls[],
  asked: [] as {
    startPositionMs?: number;
    directPlayFailed?: string;
    decoderFailed?: boolean;
  }[],
  /** The server answers the request for a conversion only when this is called. */
  convert: () => {},
  /** Every position given to be saved, whoever then keeps it. */
  saved: [] as [string, number][],
}));
vi.mock('../playerChunks', async (load) => {
  const { default: Real } = await import('hls.js');
  class Loader {
    context = null;
    stats = { loading: {}, parsing: {}, buffering: {} };
    load() {}
    abort() {}
    destroy() {}
  }
  class QuietHls extends Real {
    constructor(config: object) {
      super({ ...config, loader: Loader as never, enableWorker: false });
      seen.players.push(this);
    }
  }
  return { ...(await load<object>()), loadHlsLibrary: async () => ({ default: QuietHls }) };
});
vi.mock('../../platform/velvet/playbackProbeSource', () => ({
  resolvePlaybackProbeSource: async () => ({}),
}));
vi.mock('../../platform/velvet/browserPlayback', async (load) => ({
  ...(await load<object>()),
  prepareBrowserPlaybackRequest: async (_e: string, _p: string, _r: string, options: object) => {
    seen.asked.push(options);
    return options;
  },
}));
vi.mock('../../platform/velvet/playbackSessions', async (load) => ({
  ...(await load<object>()),
  acquirePlaybackSession: (
    _scene: string,
    asked: { startPositionMs?: number; directPlayFailed?: string }
  ) => {
    const sessionId = asked.directPlayFailed ? 'converted' : 'direct';
    const answered = asked.directPlayFailed
      ? new Promise<void>((resolve) => (seen.convert = resolve))
      : Promise.resolve();
    return {
      ready: answered.then(() => ({
        sessionId,
        rendition: { id: 'rendition-1', durationMs: 1_000_000 },
        presentation: {},
        streamPlan: { video: { action: asked.directPlayFailed ? 'transcode' : 'copy' } },
        masterManifestUrl: `/api/v1/playback-sessions/${sessionId}/master.m3u8`,
        // Only a conversion starts at the place; a copy lists the whole scene.
        startPositionMs: asked.directPlayFailed ? asked.startPositionMs : 0,
      })),
      release() {},
    };
  },
}));
vi.mock('../../modules/playback/playbackProgressReporting', async (load) => {
  const real = await load<typeof import('../../modules/playback/playbackProgressReporting')>();
  return {
    ...real,
    createPlaybackTrustReporters: () => {
      const reporters = real.createPlaybackTrustReporters();
      const watched = (name: keyof typeof reporters) => [
        name,
        (scene: string, position: number, ...rest: unknown[]) => {
          seen.saved.push([name, position]);
          return (reporters[name] as (...all: unknown[]) => unknown)(scene, position, ...rest);
        },
      ];
      return Object.fromEntries(
        (Object.keys(reporters) as (keyof typeof reporters)[]).map(watched)
      );
    },
    flushPlaybackProgressOnHide: async (_scene: string, position: number) => {
      seen.saved.push(['hidden', position]);
      return true;
    },
  };
});

const PLACE = 500;
const element = {
  time: 0,
  ready: 0,
  paused: true,
  error: null as { code: number } | null,
};
const video = () => document.querySelector('video')!;
const tell = (...types: string[]) =>
  act(async () => types.forEach((type) => video().dispatchEvent(new Event(type))));
const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));

beforeEach(() => {
  Object.assign(seen, { players: [], asked: [], saved: [] });
  Object.assign(element, { time: 0, ready: 0, paused: true, error: null });
  localStorage.clear();
  playbackProgressStore.remove('scene-1');
  setSessionMode('local', false);
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => new Response('{}', { status: 200 }))
  );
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
  const media = HTMLMediaElement.prototype;
  vi.spyOn(media, 'textTracks', 'get').mockReturnValue(
    Object.assign(new EventTarget(), { length: 0 }) as never
  );
  vi.spyOn(media, 'canPlayType').mockReturnValue('');
  vi.spyOn(media, 'currentTime', 'get').mockImplementation(() => element.time);
  vi.spyOn(media, 'currentTime', 'set').mockImplementation(function (
    this: HTMLMediaElement,
    seconds: number
  ) {
    element.time = seconds;
    this.dispatchEvent(new Event('seeking'));
    setTimeout(() => this.dispatchEvent(new Event('seeked')));
  });
  vi.spyOn(media, 'paused', 'get').mockImplementation(() => element.paused);
  // jsdom's media element has no error.
  Object.defineProperty(media, 'error', { configurable: true, get: () => element.error });
  vi.spyOn(media, 'readyState', 'get').mockImplementation(() => element.ready);
  vi.spyOn(media, 'duration', 'get').mockImplementation(() => (element.ready ? 1000 : NaN));
  // As a browser: loading anew loses the place and pauses without a pause event.
  vi.spyOn(media, 'load').mockImplementation(function (this: HTMLMediaElement) {
    Object.assign(element, { time: 0, ready: 0, paused: true, error: null });
    this.dispatchEvent(new Event('emptied'));
  });
  vi.spyOn(media, 'play').mockImplementation(async function (this: HTMLMediaElement) {
    if (!element.paused) return;
    element.paused = false;
    this.dispatchEvent(new Event('play'));
  });
  vi.spyOn(media, 'pause').mockImplementation(function (this: HTMLMediaElement) {
    if (element.paused) return;
    element.paused = true;
    this.dispatchEvent(new Event('pause'));
  });
});
afterEach(async () => {
  cleanup();
  // A save still on its way belongs to this test.
  await wait(100);
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' });
  setSessionMode('local', false);
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  delete (HTMLMediaElement.prototype as { error?: unknown }).error;
});

const onTime = vi.fn();
const player = (
  <VidstackVideoPlayer
    src=""
    sceneId="scene-1"
    load="eager"
    duration={1000}
    initialPosition={PLACE}
    onCurrentTimeChange={onTime}
  />
);

const open = async (shown = player) => {
  onTime.mockClear();
  const view = render(shown);
  for (let turn = 0; turn < 60 && !seen.players.at(-1)?.media; turn += 1) await wait(50);
  const hls = seen.players.at(-1)!;
  expect(hls?.media, 'hls.js has no media').toBeTruthy();
  // The viewer presses play: nothing has arrived yet.
  await act(async () => void video().play());
  return { ...view, hls };
};
const mediaError = (hls: Hls, details: string, mimeType?: string) =>
  hls.trigger(
    'hlsError' as never,
    { type: 'mediaError', details, fatal: true, error: new Error(details), mimeType } as never
  );
const failures: Record<string, (hls: Hls) => Promise<void>> = {
  'the codec is refused at once': (hls) =>
    act(async () => mediaError(hls, 'bufferAddCodecError', 'video/mp4;codecs=mp4v')),
  'every try fails before the first frame': async (hls) => {
    // Vidstack plays the converted video with the same hls.js player.
    const fail = () => hls.url?.includes('direct') && mediaError(hls, 'bufferAppendError');
    hls.on('hlsMediaAttached' as never, () => void setTimeout(fail));
    await act(async () => void fail());
    await wait(4500);
  },
};
const converted = () => seen.asked.filter((asked) => asked.directPlayFailed);
const convert = () => act(async () => seen.convert());
const metadataArrives = async () => {
  element.ready = 1;
  await tell('loadedmetadata', 'durationchange');
  await wait(50);
};
const hide = async () => {
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' });
  await act(async () => {
    document.dispatchEvent(new Event('visibilitychange'));
    window.dispatchEvent(new Event('pagehide'));
  });
  await wait(50);
};

describe.each(Object.keys(failures))('a saved place of 500 s: %s', (failure) => {
  it.each([
    ['leaving', (view: { unmount: () => void }) => act(async () => view.unmount())],
    ['hiding the tab', hide],
    ['pausing', () => act(async () => video().pause())],
    [
      'pausing after the browser started it again',
      async () => {
        await act(async () => void video().play());
        await act(async () => video().pause());
      },
    ],
  ])('saves no other place on %s', async (_name, go) => {
    const view = await open();
    await failures[failure](view.hls);
    await go(view);
    await wait(50);
    expect(seen.saved.filter(([, position]) => position < PLACE)).toEqual([]);
  });

  it('starts the converted video at the saved place', async () => {
    const { hls } = await open();
    await failures[failure](hls);
    await convert();
    for (let turn = 0; turn < 40 && !seen.players.at(-1)?.url?.includes('converted'); turn += 1)
      await wait(50);
    expect(converted().map((asked) => asked.startPositionMs)).toEqual([PLACE * 1000]);
    // The smaller limits: a refused codec has them by its reason, used-up tries by this alone.
    expect(converted()[0].decoderFailed ?? converted()[0].directPlayFailed).toBe(
      failure === 'the codec is refused at once' ? 'decode_error' : true
    );
    expect(seen.players.at(-1)!.url).toContain('converted');
    expect(seen.players.at(-1)!.config.startPosition).toBe(PLACE);
    // Paused and started again before its first data.
    await act(async () => void video().play());
    await act(async () => video().pause());
    await act(async () => void video().play());
    await metadataArrives();
    expect(element.time).toBe(PLACE);
    expect(seen.saved.filter(([, position]) => position < PLACE)).toEqual([]);
    expect(onTime.mock.calls.filter(([position]) => position < PLACE)).toEqual([]);
  });
});

/** The scene is placed and plays on for whole seconds. */
const play = async (seconds: number) => {
  element.ready = 4;
  await act(async () => void video().play());
  await tell('canplay', 'playing');
  for (let second = 0; second < seconds; second += 1) {
    element.time += 1;
    await tell('timeupdate');
    await wait(1000);
  }
};
const failEveryTry = async (hls: Hls) => {
  const source = hls.url;
  const fail = () => void (hls.url === source && mediaError(hls, 'bufferAppendError'));
  hls.on('hlsMediaAttached' as never, () => void setTimeout(fail));
  await act(async () => fail());
  await wait(6000);
};

it('takes 0 for the place of a viewer who went there', async () => {
  const { hls } = await open();
  await metadataArrives();
  await play(5);
  await act(async () => void (video().currentTime = 0));
  await wait(50);
  await tell('timeupdate');
  await failEveryTry(hls);
  await act(async () => video().pause());
  // toMs leaves 0 out: from the start, not from 500.
  expect(converted().map((asked) => asked.startPositionMs)).toEqual([undefined]);
  expect(seen.saved.at(-1)?.[1]).toBe(0);
});

it.each(['Retry', 'Play at lower quality'])('goes on from the held place on %s', async (name) => {
  // No lower quality is offered for the smallest one.
  vi.spyOn(HTMLVideoElement.prototype, 'videoWidth', 'get').mockReturnValue(
    name === 'Retry' ? 1280 : 3840
  );
  vi.spyOn(HTMLVideoElement.prototype, 'videoHeight', 'get').mockReturnValue(
    name === 'Retry' ? 720 : 2160
  );
  const { hls } = await open();
  await failures['the codec is refused at once'](hls);
  await convert();
  await wait(500);
  await metadataArrives();
  await play(100);
  await failEveryTry(seen.players.at(-1)!);
  const asked = seen.asked.length;
  await act(async () => screen.getByRole('button', { name }).click());
  await wait(50);
  expect(seen.asked.slice(asked).map((next) => next.startPositionMs)).toEqual([600_000]);
});

// The page player gets its source from outside: another version, or the converted video.
const onState = vi.fn();
const page = (name: string, place: number) => (
  <VidstackVideoPlayer
    src={`https://velvet.test/${name}/master.m3u8`}
    reportingSceneId="scene-1"
    load="eager"
    duration={1000}
    initialPosition={place}
    onPlaybackStateChange={onState}
  />
);
const ends: Record<string, (view: { unmount: () => void }) => Promise<unknown>> = {
  pausing: () => act(async () => video().pause()),
  leaving: (view) => act(async () => view.unmount()),
  'hiding the tab': hide,
};
describe('the next source fails before its first data', () => {
  const again: typeof failures = {
    'the codec is refused': failures['the codec is refused at once'],
    'every try fails': failEveryTry,
  };
  // The viewer went on to 510, jumped to 800, or started over, just before the source changed.
  const cases = [510, 800, 0].flatMap((place) =>
    Object.keys(again).flatMap((failure) => Object.keys(ends).map((end) => [place, failure, end]))
  ) as [number, string, string][];

  it.each(cases)('keeps the place %i s: %s, %s', async (place, failure, end) => {
    const view = await open(page('first', PLACE));
    await metadataArrives();
    await play(10);
    if (place !== element.time) await act(async () => void (video().currentTime = place));
    await wait(50);
    // It is placed while the element still has the first source's data; that goes only then.
    const load = vi.mocked(HTMLMediaElement.prototype.load);
    const empty = load.getMockImplementation()!;
    load.mockImplementation(() => undefined);
    view.rerender(page('second', place));
    expect(element.ready).toBe(4);
    await tell('seeked');
    load.mockImplementation(empty);
    await act(async () => video().load());
    await wait(100);
    expect(seen.players.at(-1)!.url).toContain('second');
    expect(element).toMatchObject({ time: 0, ready: 0 });
    await act(async () => void video().play());
    seen.saved.length = 0;
    await again[failure](seen.players.at(-1)!);
    if (element.paused) await act(async () => void video().play());
    await ends[end](view);
    await wait(50);
    expect(seen.saved.length).toBeGreaterThan(0);
    expect([...new Set(seen.saved.map(([, position]) => position))]).toEqual([place]);
  });
});

it.each(Object.keys(ends))(
  'keeps the place when the element was loaded again before hls.js reports the error: %s',
  async (end) => {
    const view = await open(page('converted', PLACE));
    const { hls } = view;
    await metadataArrives();
    await play(10);
    const startLoad = vi.spyOn(hls, 'startLoad');
    // The element fails first; the player loads it anew, which closes the media source.
    element.error = { code: 3 };
    await tell('error');
    expect(element).toMatchObject({ time: 0, ready: 0 });
    seen.saved.length = 0;
    await act(async () =>
      hls.trigger(
        'hlsError' as never,
        {
          type: 'mediaError',
          details: 'mediaSourceRequiresReset',
          fatal: false,
          error: new Error('closed'),
        } as never
      )
    );
    await wait(100);
    expect(startLoad.mock.calls.at(-1)?.[0]).toBe(PLACE + 10);
    if (element.paused) await act(async () => void video().play());
    await ends[end](view);
    await wait(50);
    expect(seen.saved.length).toBeGreaterThan(0);
    expect([...new Set(seen.saved.map(([, position]) => position))]).toEqual([PLACE + 10]);
  }
);

it('tells no new play while it attaches the media again before the saved place was reached', async () => {
  onState.mockClear();
  const { hls } = await open(page('first', PLACE));
  const told = onState.mock.calls.length;
  await act(async () => mediaError(hls, 'bufferAppendError'));
  await tell('play', 'playing');
  await wait(100);
  expect(onState.mock.calls.length).toBe(told);
});

describe('a pause while the element has an error', () => {
  // The browser pauses it by itself. After a play, the next pause is the viewer's.
  const pauses = async (viewer: boolean) => {
    element.error = { code: 3 };
    element.paused = true;
    await tell('pause');
    if (!viewer) return;
    element.paused = false;
    await tell('play');
    element.paused = true;
    await tell('pause');
  };
  const cases = [
    ['plays on after the browser’s', false],
    ['stays paused after the viewer’s', true],
  ] as const;

  it.each(cases)('%s: the waiting try', async (_name, viewer) => {
    const { hls } = await open();
    await metadataArrives();
    await play(2);
    await act(async () => mediaError(hls, 'bufferAppendError'));
    await wait(50);
    await metadataArrives();
    await play(1);
    await act(async () => mediaError(hls, 'bufferAppendError'));
    await pauses(viewer);
    await wait(1100);
    expect(element.error).toBeNull();
    expect(element.paused).toBe(viewer);
  });

  it.each(cases)('%s: the converted video', async (_name, viewer) => {
    const { hls } = await open();
    await metadataArrives();
    await play(2);
    await failures['the codec is refused at once'](hls);
    await pauses(viewer);
    await convert();
    await wait(500);
    expect(seen.players.at(-1)!.url).toContain('converted');
    await metadataArrives();
    await wait(1000);
    expect(element.paused).toBe(viewer);
  });
});

describe('a private play', () => {
  // `mode` is the setting when the scene opens. Personalization is turned on during the tries.
  const playThroughAnError = async (mode: 'ghost' | 'local') => {
    setSessionMode(mode, false);
    const { hls, unmount } = await open();
    await metadataArrives();
    await play(20);
    // One try helps ...
    await act(async () => mediaError(hls, 'bufferAppendError'));
    await wait(100);
    await metadataArrives();
    element.time = PLACE + 20;
    await play(3);
    // ... then none does, and the converted video takes over.
    hls.on('hlsMediaAttached' as never, () => {
      if (hls.url?.includes('direct')) setTimeout(() => mediaError(hls, 'bufferAppendError'));
    });
    await act(async () => mediaError(hls, 'bufferAppendError'));
    setSessionMode('local', false);
    await wait(6000);
    expect(converted()).toHaveLength(1);
    await convert();
    await wait(500);
    expect(seen.players.at(-1)!.url).toContain('converted');
    await metadataArrives();
    await play(20);
    await act(async () => video().pause());
    await hide();
    unmount();
    await wait(50);
  };
  const kept = () => ({
    progress: playbackProgressStore.getSceneProgress('scene-1'),
    writes: vi
      .mocked(fetch)
      .mock.calls.map(([input, init]) =>
        input instanceof Request ? input.method : (init?.method ?? 'GET')
      )
      .filter((method) => method !== 'GET'),
  });

  it('keeps nothing of it, through a try and through the handover', async () => {
    const before = JSON.stringify(kept());
    await playThroughAnError('ghost');
    // The player did report; the private play is why nothing was kept.
    expect(seen.saved.length).toBeGreaterThan(0);
    expect(JSON.stringify(kept())).toBe(before);
  });

  it('keeps the place of a play that is not private', async () => {
    const before = JSON.stringify(kept());
    await playThroughAnError('local');
    expect(JSON.stringify(kept())).not.toBe(before);
    expect(seen.saved.filter(([, position]) => position < PLACE)).toEqual([]);
  });
});
