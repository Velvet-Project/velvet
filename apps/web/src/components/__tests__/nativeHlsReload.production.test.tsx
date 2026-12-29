import { act, cleanup, render } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';
import { BUFFERING_WAIT_COUNT } from '../../modules/playback/networkShift';
import { playbackHandoffPosition } from '../../utils/playbackHandoff';
import { playbackProgressStore } from '../../modules/playback/playbackProgressReporting';
import { setSessionMode } from '../../modules/user-data/sessionMode';

// WebKit's own HLS player loses its range, and the player loads the source again. The real player
// and the real Vidstack as Safari gets it; the media element and the server are simulated.
vi.hoisted(() => {
  Object.defineProperty(navigator, 'userAgent', {
    configurable: true,
    get: () =>
      'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/605.1.15 (KHTML, like Gecko) Version/27.2 Safari/605.1.15',
  });
  Object.defineProperty(navigator, 'vendor', { configurable: true, value: 'Apple Computer, Inc.' });
});
vi.mock('@vidstack/react', () => import('../../../node_modules/@vidstack/react/prod/vidstack.js'));
vi.mock(
  '@vidstack/react/player/layouts/default',
  () => import('../../../node_modules/@vidstack/react/prod/player/vidstack-default-layout.js')
);
const seen = vi.hoisted(() => ({ saved: [] as [string, number, number][] }));
vi.mock('../../modules/playback/playbackProgressReporting', async (load) => {
  const real = await load<typeof import('../../modules/playback/playbackProgressReporting')>();
  return {
    ...real,
    createPlaybackTrustReporters: () => {
      const reporters = real.createPlaybackTrustReporters() as unknown as Record<
        string,
        (...all: unknown[]) => unknown
      >;
      return Object.fromEntries(
        Object.entries(reporters).map(([name, report]) => [
          name,
          (scene: string, position: number, duration: number, context: object) => {
            const { activeWatchSeconds = 0 } = context as { activeWatchSeconds?: number };
            seen.saved.push([name, position, activeWatchSeconds]);
            return report(scene, position, duration, context);
          },
        ])
      );
    },
    flushPlaybackProgressOnHide: async (_scene: string, position: number) => {
      seen.saved.push(['hidden', position, 0]);
      return true;
    },
  };
});

const element = { time: 0, ready: 0, paused: true, range: 0, refuse: false };
const load = vi.fn();
const video = () => document.querySelector('video')!;
const wait = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
const tell = (...types: string[]) =>
  act(async () => types.forEach((type) => video().dispatchEvent(new Event(type))));

beforeEach(() => {
  seen.saved.length = 0;
  load.mockClear();
  Object.assign(element, { time: 0, ready: 0, paused: true, range: 0, refuse: false });
  localStorage.clear();
  playbackProgressStore.remove('scene-1');
  setSessionMode('local', false);
  vi.useFakeTimers({ shouldAdvanceTime: true });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = input instanceof Request ? input.url : String(input);
      if (url.includes('master')) return new Response('#EXTM3U\n#EXT-X-STREAM-INF:X\nmedia\n');
      if (url.endsWith('/media')) return new Response('#EXTM3U\n#EXT-X-ENDLIST\n');
      return new Response('{}', { status: 200 });
    })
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
  const media = HTMLMediaElement.prototype;
  vi.spyOn(media, 'textTracks', 'get').mockReturnValue(
    Object.assign(new EventTarget(), { length: 0 }) as never
  );
  vi.spyOn(media, 'canPlayType').mockReturnValue('maybe');
  vi.spyOn(media, 'currentTime', 'get').mockImplementation(() => element.time);
  vi.spyOn(media, 'currentTime', 'set').mockImplementation(function (
    this: HTMLMediaElement,
    seconds: number
  ) {
    // As the HTML standard says: without a range a seek ends at once, without an event.
    if (!element.range) return;
    element.time = seconds;
    this.dispatchEvent(new Event('seeking'));
    setTimeout(() => this.dispatchEvent(new Event('seeked')));
  });
  vi.spyOn(media, 'paused', 'get').mockImplementation(() => element.paused);
  vi.spyOn(media, 'readyState', 'get').mockImplementation(() => element.ready);
  // Without its range WebKit names the loaded end as the duration.
  vi.spyOn(media, 'duration', 'get').mockImplementation(() =>
    element.ready ? (element.range ? 1000 : 190) : NaN
  );
  const range = (end: number) => ({ length: element.range, start: () => 0, end: () => end });
  vi.spyOn(media, 'seekable', 'get').mockImplementation(() => range(1000) as TimeRanges);
  vi.spyOn(media, 'buffered', 'get').mockImplementation(
    () => ({ length: 1, start: () => 0, end: () => 190 }) as unknown as TimeRanges
  );
  vi.spyOn(media, 'load').mockImplementation(function (this: HTMLMediaElement) {
    load();
    Object.assign(element, { time: 0, ready: 0, paused: true, range: 0 });
    this.dispatchEvent(new Event('emptied'));
    this.dispatchEvent(new Event('loadstart'));
  });
  vi.spyOn(media, 'play').mockImplementation(async function (this: HTMLMediaElement) {
    if (!element.paused) return;
    if (element.refuse) throw new DOMException('no click', 'NotAllowedError');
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
  await wait(100);
  setSessionMode('local', false);
  vi.useRealTimers();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
});

const loaded = async () => {
  Object.assign(element, { ready: 1, range: 1 });
  await tell('loadedmetadata', 'durationchange');
  element.ready = 4;
  await tell('canplay');
  if (!element.paused) await tell('playing');
  await wait(50);
};
const play = async (seconds: number) => {
  for (let second = 0; second < seconds; second += 1) {
    element.time += 1;
    await tell('timeupdate');
    await wait(1000);
  }
};
const onState = vi.fn();
const onBuffering = vi.fn();
const player = (props: object = {}) => (
  <VidstackVideoPlayer
    src="https://velvet.test/api/v1/playback-sessions/s/master.m3u8"
    reportingSceneId="scene-1"
    load="eager"
    autoPlay
    duration={1000}
    onPlaybackStateChange={onState}
    network={
      {
        plan: { rendition: { bitrate: 4_000_000 }, streamPlan: {} },
        canStepUp: false,
        shiftNetwork: onBuffering,
      } as never
    }
    {...props}
  />
);
const open = async (props: object = {}) => {
  onState.mockClear();
  onBuffering.mockClear();
  const view = render(player(props));
  await wait(200);
  load.mockClear();
  await act(async () => void video().play());
  await loaded();
  await play(40);
  return view;
};
const loseRange = async () => {
  element.range = 0;
  await tell('durationchange');
  await wait(1100);
};
const jump = (seconds: number) =>
  act(async () => {
    const seek = new CustomEvent('media-seek-request', {
      detail: seconds,
      bubbles: true,
      composed: true,
      cancelable: true,
    });
    // A viewer's jump, as from the keys of a keyboard or headphones.
    Object.assign(seek, { originEvent: { type: 'media-session-action' } });
    video().dispatchEvent(seek);
  });

it('plays on from its place after the range was lost, with nothing told or counted twice', async () => {
  await open();
  const told = onState.mock.calls.length;
  await loseRange();
  expect(load).toHaveBeenCalledOnce();
  await tell('timeupdate');
  await wait(1500);
  await loaded();
  expect(element).toMatchObject({ time: 40, paused: false });
  await play(30);
  expect(load).toHaveBeenCalledOnce();
  await act(async () => video().pause());
  expect(seen.saved.filter(([name]) => name === 'reportStarted')).toHaveLength(1);
  const positions = seen.saved.map(([, position]) => position);
  expect(positions).toEqual([...positions].sort((a, b) => a - b));
  expect(positions.at(-1)).toBe(70);
  // 70 seconds were watched; the reload adds none.
  expect(Math.max(...seen.saved.map(([, , watched]) => watched))).toBeLessThanOrEqual(71);
  expect(onState.mock.calls.slice(told).filter(([playing]) => playing)).toHaveLength(0);
});

it.each([
  ['leaving', (view: { unmount: () => void }) => act(async () => view.unmount())],
  ['hiding the tab', () => act(async () => void window.dispatchEvent(new Event('pagehide')))],
])('saves its place, not 0, on %s while it loads again', async (_name, go) => {
  const view = await open();
  await loseRange();
  seen.saved.length = 0;
  await go(view);
  await wait(50);
  expect(new Set(seen.saved.map(([, position]) => position))).toEqual(new Set([40]));
});

it('carries out a jump that WebKit would ignore', async () => {
  await open();
  element.range = 0;
  await jump(500);
  await wait(50);
  expect(load).toHaveBeenCalledOnce();
  await loaded();
  expect(element).toMatchObject({ time: 500, paused: false });
});

it('keeps a paused video paused', async () => {
  await open();
  await act(async () => video().pause());
  await loseRange();
  await wait(10_000);
  expect(load).not.toHaveBeenCalled();
  await jump(500);
  await wait(50);
  await loaded();
  await wait(3000);
  expect(element).toMatchObject({ time: 500, paused: true });
});

it.each([
  ['an A-B loop is set', { loopRequest: { key: 'a', startSeconds: 30, endSeconds: 600 } }],
  ['casting is switched off', { castingAllowed: false }],
])('keeps the place when %s while it loads again', async (_name, props) => {
  const view = await open();
  await loseRange();
  seen.saved.length = 0;
  await act(async () => view.rerender(player(props)));
  await loaded();
  await play(20);
  await act(async () => video().pause());
  expect(element.time).toBe(60);
  expect(seen.saved.filter(([, position]) => position < 40)).toEqual([]);
});

it('hands its place, not 0, to the next player while it loads again', async () => {
  const view = await open();
  await loseRange();
  expect(playbackHandoffPosition(video())).toBe(40);
  await act(async () => view.rerender(player({ castingAllowed: false })));
  expect(playbackHandoffPosition(video())).toBe(40);
  // The metadata came, the range not yet.
  Object.assign(element, { ready: 1, range: 0 });
  await tell('loadedmetadata');
  expect(playbackHandoffPosition(video())).toBe(40);
});

it('keeps the pause of a viewer who presses it while it loads again', async () => {
  await open();
  await loseRange();
  expect(element.paused).toBe(false);
  seen.saved.length = 0;
  await act(async () => video().pause());
  await loaded();
  await wait(4000);
  expect(element).toMatchObject({ time: 40, paused: true });
  expect(seen.saved.filter(([name]) => name === 'reportStopped')).toHaveLength(1);
});

it('saves nothing lower when the range comes only after the metadata', async () => {
  await open();
  await loseRange();
  seen.saved.length = 0;
  Object.assign(element, { ready: 1, range: 0 });
  await tell('loadedmetadata', 'durationchange');
  Object.assign(element, { ready: 4, range: 1 });
  await tell('canplay', 'playing');
  await play(20);
  await act(async () => video().pause());
  expect(element.time).toBeGreaterThanOrEqual(59);
  expect(seen.saved.filter(([, position]) => position < 40)).toEqual([]);
});

it('asks at once for a new session for a jump before the start of this one', async () => {
  const onSeekOutsideStream = vi.fn();
  await open({ initialPosition: 600, streamStart: 600, onSeekOutsideStream });
  element.range = 0;
  await jump(100);
  expect(onSeekOutsideStream).toHaveBeenCalledWith(100);
  expect(load).not.toHaveBeenCalled();
});

it('offers Play at the place when the browser refuses to play on', async () => {
  await open();
  element.refuse = true;
  await loseRange();
  await loaded();
  await wait(4000);
  expect(element).toMatchObject({ time: 40, paused: true });
  expect(document.querySelector('[data-media-player]')!.hasAttribute('data-paused')).toBe(true);
  expect(document.querySelector('[data-testid=video-decode-failure]')).toBeNull();
  element.refuse = false;
  await act(async () => void video().play());
  await tell('playing');
  await play(3);
  expect(element).toMatchObject({ time: 43, paused: false });
});

it('does not take the reload for a slow network', async () => {
  await open();
  await loseRange();
  await tell('waiting');
  await wait(9000);
  await loaded();
  // WebKit reports a short wait right after it plays again.
  element.ready = 2;
  await tell('waiting');
  await wait(200);
  element.ready = 4;
  await tell('playing');
  await play(20);
  expect(BUFFERING_WAIT_COUNT).toBeGreaterThan(1);
  expect(onBuffering).not.toHaveBeenCalled();
});

it('leaves a private play unrecorded', async () => {
  setSessionMode('ghost', false);
  await open();
  await loseRange();
  setSessionMode('local', false);
  await loaded();
  await play(20);
  await act(async () => video().pause());
  await wait(100);
  expect(seen.saved.length).toBeGreaterThan(0);
  expect(playbackProgressStore.getSceneProgress('scene-1')).toBeNull();
});

const asked = () =>
  vi
    .mocked(fetch)
    .mock.calls.map(([input]) => (input instanceof Request ? input.url : String(input)))
    .filter((url) => /velvet\.test/.test(url));

it('leaves a direct file alone', async () => {
  await open({ src: 'https://velvet.test/file.mp4' });
  await loseRange();
  await wait(10_000);
  expect(load).not.toHaveBeenCalled();
  expect(asked()).toEqual([]);
});

it('leaves every browser alone that plays through hls.js', async () => {
  vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(
    'Mozilla/5.0 (Macintosh; Intel Mac OS X 10_15_7) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/140.0.0.0 Safari/537.36'
  );
  await open();
  await loseRange();
  await wait(10_000);
  expect(load).not.toHaveBeenCalled();
});

it('lets go of the video when the player goes', async () => {
  const view = await open();
  await act(async () => view.unmount());
  // Vidstack empties the element itself, a moment later.
  await wait(100);
  load.mockClear();
  vi.mocked(fetch).mockClear();
  // As if the element lived on elsewhere and lost its range there.
  Object.assign(element, { time: 40, paused: false, ready: 4, range: 0 });
  await wait(10_000);
  expect(asked()).toEqual([]);
  expect(load).not.toHaveBeenCalled();
});
