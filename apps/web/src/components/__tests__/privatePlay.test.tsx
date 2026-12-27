import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import type { CoreResumeProtection } from '../../modules/playback/coreResumeProtection';

// A play during which Personalization was off at any moment is recorded nowhere, to its end. Real
// player, real Vidstack, real saves; only the media element and the server are simulated.

const PIN = '61'.padStart(64, '0');
const SESSION = '00000000-0000-4000-8000-000000000001';
interface Entry {
  playCount: number;
  watchedSeconds: number;
  activeWatchSeconds: number;
  viewedAt: string;
}
const server = {
  user: true,
  history: new Map<string, Entry>(),
  resume: undefined as number | undefined,
  puts: [] as string[],
  /** How often the saved position was asked for. */
  places: 0,
  // The playback session of the stream, as the server keeps it, and the requests about it.
  activity: { sequence: 0, kind: '', positionMs: 0 },
  reports: [] as string[],
};
const json = (status: number, body: unknown) =>
  new Response(status === 204 ? null : JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', 'Velvet-Account': server.user ? PIN : '' },
  });
const serve = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const request =
    input instanceof Request ? input : new Request(new URL(String(input), location.origin), init);
  const { pathname } = new URL(request.url);
  if (pathname === '/auth/user')
    return json(
      200,
      server.user
        ? {
            authenticated: true,
            user: { id: 'a', sub: 'a', issuer: 'https://id.example', accountPin: PIN },
          }
        : { authenticated: false }
    );
  if (pathname === '/api/v1/system/info')
    return json(200, {
      serverName: '',
      userData: {
        enabled: true,
        available: true,
        syncAvailable: true,
        measuredHistoryAvailable: true,
      },
    });
  if (pathname === '/api/v1/user-data')
    return json(200, { clearGenerations: { resume: 1, history: 1 } });
  if (pathname === '/api/v1/history')
    return json(200, {
      items: [...server.history].map(([sceneId, entry]) => ({ sceneId, ...entry })),
    });
  if (pathname.startsWith('/api/v1/playback-sessions/')) {
    if (request.method === 'GET') {
      server.reports.push('read');
      return json(200, { sessionId: SESSION, activity: server.activity });
    }
    const event = await request.json();
    const known = server.activity;
    const follows = ['', 'stopped'].includes(known.kind)
      ? event.kind === 'started'
      : event.kind !== 'started';
    if (event.sequence !== known.sequence + 1 || !follows) {
      server.reports.push(`refused ${event.kind} ${event.sequence}`);
      return json(409, { error: { code: 'activity_conflict', message: 'Out of sequence' } });
    }
    server.activity = event;
    server.reports.push(`${event.kind} ${event.sequence} at ${event.positionMs / 1000}s`);
    return json(200, event);
  }
  if (pathname.endsWith('/resume') && request.method === 'GET') {
    server.places += 1;
    return server.resume === undefined
      ? json(404, { error: { code: 'resume_not_found', message: 'None' } })
      : json(200, { positionMs: server.resume * 1000, durationMs: 600_000 });
  }
  if (request.method === 'PUT') {
    const body = await request.json();
    if (pathname.endsWith('/resume')) {
      server.resume = body.positionMs / 1000;
      server.puts.push(`resume ${server.resume}s`);
    } else if (pathname.startsWith('/api/v1/history/')) {
      server.puts.push(
        `history plays=${body.plays} position=${body.watchedSeconds} watched=${body.activeWatchSeconds?.toFixed(0)}`
      );
      const id = pathname.split('/').pop()!;
      const entry = server.history.get(id) ?? {
        playCount: 0,
        watchedSeconds: 0,
        activeWatchSeconds: 0,
      };
      server.history.set(id, {
        playCount: Math.max(1, entry.playCount + body.plays),
        watchedSeconds: Math.max(entry.watchedSeconds, body.watchedSeconds),
        activeWatchSeconds: Math.max(entry.activeWatchSeconds, body.activeWatchSeconds ?? 0),
        viewedAt: new Date().toISOString(),
      });
    }
    return json(204, null);
  }
  return json(200, {});
};

const medias = new WeakMap<object, { time: number; paused: boolean }>();
const stateOf = (media: object) => {
  let state = medias.get(media);
  if (!state) medias.set(media, (state = { time: 0, paused: true }));
  return state;
};
// Until nothing has been on its way for a moment, however slow the machine is.
let onItsWay = 0;
let lastAnswer = 0;
const wait = () =>
  act(async () => {
    lastAnswer = performance.now();
    while (onItsWay || performance.now() - lastAnswer < 60)
      await new Promise<void>((resolve) => setTimeout(resolve, 10));
  });
const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
/** Another tab turns Personalization off or on: this one gets an event. */
const setPrivate = (on: boolean) => {
  const newValue = on ? 'ghost' : 'local';
  localStorage.setItem('sessionMode', newValue);
  window.dispatchEvent(new StorageEvent('storage', { key: 'sessionMode', newValue }));
};

beforeEach(() => {
  vi.resetModules();
  vi.useFakeTimers({ toFake: ['Date'], now: Date.parse('2026-12-27T08:00:00Z') });
  localStorage.clear();
  sessionStorage.clear();
  Object.assign(server, { user: true, history: new Map(), resume: undefined, puts: [] });
  Object.assign(server, { activity: { sequence: 0, kind: '', positionMs: 0 }, reports: [] });
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      onItsWay += 1;
      try {
        return await serve(input, init);
      } finally {
        onItsWay -= 1;
        lastAnswer = performance.now();
      }
    })
  );
  vi.stubGlobal('PointerEvent', MouseEvent);
  vi.stubGlobal('VTTCue', class {});
  vi.stubGlobal('matchMedia', (query: string) => ({
    media: query,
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
  vi.spyOn(media, 'currentTime', 'get').mockImplementation(function (this: HTMLMediaElement) {
    return stateOf(this).time;
  });
  vi.spyOn(media, 'currentTime', 'set').mockImplementation(function (
    this: HTMLMediaElement,
    seconds: number
  ) {
    stateOf(this).time = seconds;
    this.dispatchEvent(new Event('seeking'));
    setTimeout(() => this.dispatchEvent(new Event('seeked')), 0);
  });
  vi.spyOn(media, 'paused', 'get').mockImplementation(function (this: HTMLMediaElement) {
    return stateOf(this).paused;
  });
  vi.spyOn(media, 'duration', 'get').mockReturnValue(600);
  vi.spyOn(media, 'readyState', 'get').mockReturnValue(4);
  vi.spyOn(media, 'seekable', 'get').mockReturnValue({ length: 1, start: () => 0, end: () => 600 });
  vi.spyOn(media, 'load').mockImplementation(() => undefined);
  vi.spyOn(media, 'play').mockImplementation(async function (this: HTMLMediaElement) {
    if (!stateOf(this).paused) return;
    stateOf(this).paused = false;
    this.dispatchEvent(new Event('play'));
    this.dispatchEvent(new Event('playing'));
  });
  vi.spyOn(media, 'pause').mockImplementation(function (this: HTMLMediaElement) {
    if (stateOf(this).paused) return;
    stateOf(this).paused = true;
    this.dispatchEvent(new Event('pause'));
  });
  vi.spyOn(console, 'warn').mockImplementation(() => undefined);
  vi.spyOn(console, 'debug').mockImplementation(() => undefined);
});
afterEach(async () => {
  await act(async () => cleanup());
  Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'visible' });
  vi.useRealTimers();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

interface Opening {
  /** Whether this page has read the history. */
  readHistory?: boolean;
  isPrivate?: boolean;
  /** The account's setting is still being read; `isPrivate` is only what the browser has stored. */
  reading?: boolean;
  at?: number;
  /** The saved position could not be read when the scene was opened. */
  placeUnknown?: boolean;
}
/** Opens the scene on a new page. */
const open = async ({
  readHistory = true,
  isPrivate = true,
  reading = false,
  at,
  placeUnknown = false,
}: Opening = {}) => {
  const { observeOfflineAccount, captureAccount } =
    await import('../../modules/user-data/accountState');
  const { accountSubject } = await import('../../platform/query/accountSubject');
  const { fetchSessionUser } = await import('../../platform/query/sessionAuthQueryOptions');
  const { queryClient } = await import('../../platform/query/client');
  const { queryKeys } = await import('../../platform/query/keys');
  const generations = await import('../../modules/user-data/clearGenerations');
  const history = await import('../../modules/user-data/viewingHistory');
  const local = await import('../../modules/user-data/localPlaybackProgress');
  const { default: Player } = await import('../VidstackVideoPlayer');
  const { setSessionMode, awaitSessionMode } = await import('../../modules/user-data/sessionMode');
  const user = await fetchSessionUser();
  queryClient.setQueryData(queryKeys.session(), user);
  observeOfflineAccount(accountSubject(user), user ? PIN : null);
  setSessionMode(isPrivate ? 'ghost' : 'local', reading);
  awaitSessionMode(reading ? 10_000 : 0);
  if (user) await generations.learnClearGenerationsAtSignIn();
  if (readHistory) await history.hydrateViewingHistory();
  let handover: CoreResumeProtection | undefined;
  const player = (source: string, protection?: CoreResumeProtection, position?: number) => (
    <Player
      src={source}
      duration={600}
      autoPlay={false}
      load="eager"
      reportingSceneId="scene-1"
      libraryId="library-1"
      sessionId={SESSION}
      initialPosition={position}
      coreResumeProtection={protection}
      keepSavedResume={placeUnknown}
      onPlaybackStateChange={(_playing: boolean, current?: CoreResumeProtection) => {
        handover = current;
      }}
    />
  );
  let video!: HTMLVideoElement;
  let view!: ReturnType<typeof render>;
  const ready = async (source: string) => {
    video = await waitFor(() => {
      const found = view.container.querySelector('video');
      expect(found?.getAttribute('src')).toContain(source);
      return found!;
    });
    await act(async () => {
      for (const type of ['loadstart', 'loadedmetadata', 'canplay'])
        video.dispatchEvent(new Event(type));
    });
  };
  view = render(player('/f.mp4', undefined, at));
  await ready('/f.mp4');
  await screen.findByRole('button', { name: 'Forward 10 seconds' });
  await wait();
  return {
    setSessionMode,
    awaitSessionMode,
    /** Another quality or version, or a recovery with a new stream. */
    changeSource: async (source: string) => {
      view.rerender(player(source, undefined, stateOf(video).time));
      await ready(source);
      await wait();
    },
    /** The player ends here and another one carries the play on: the mini player, or back. */
    handOver: async () => {
      const [protection, position] = [handover, stateOf(video).time];
      await act(async () => view.unmount());
      view = render(player('/f.mp4', protection, position));
      await ready('/f.mp4');
      await wait();
    },
    /** The scene is closed and opened anew on the same page. */
    openAnew: async () => {
      await act(async () => view.unmount());
      await wait();
      view = render(player('/f.mp4'));
      await ready('/f.mp4');
      await wait();
    },
    play: () => act(async () => video.play()),
    pause: async () => {
      await act(async () => video.pause());
      await wait();
    },
    /** Plays on for whole seconds, by the test's clock. */
    run: async (seconds: number) => {
      for (let second = 0; second < seconds; second++)
        await act(async () => {
          later(1000);
          stateOf(video).time += 1;
          video.dispatchEvent(new Event('timeupdate'));
        });
      await wait();
    },
    moveTo: async (seconds: number) => {
      await act(async () => {
        video.currentTime = seconds;
      });
      await wait();
    },
    leaveInApp: async () => {
      await act(async () => view.unmount());
      await wait();
    },
    close: async () => {
      Object.defineProperty(document, 'visibilityState', { configurable: true, value: 'hidden' });
      await act(async () => {
        document.dispatchEvent(new Event('visibilitychange'));
        window.dispatchEvent(new Event('pagehide'));
      });
      await wait();
    },
    /** Resume points this browser holds. */
    browser: async () =>
      (await local.loadLocalPlaybackProgress('x', captureAccount())).map(
        (item) => `${item.sceneId}@${item.positionSeconds}s`
      ),
    /** The history as this page has it; signed out, that is the browser's own. */
    history: () =>
      history
        .exportViewingHistory()
        .map(
          (entry) =>
            `plays=${entry.playCount} position=${entry.watchDuration} watched=${entry.activeWatchSeconds?.toFixed(0)}`
        ),
  };
};
type Page = Awaited<ReturnType<typeof open>>;

const ways: [string, (page: Page) => Promise<void>][] = [
  ['tab closed or hidden', (page) => page.close()],
  ['left inside the app', (page) => page.leaveInApp()],
  ['position moved', (page) => page.moveTo(100)],
  [
    'position moved, then closed',
    async (page) => {
      await page.moveTo(100);
      await page.close();
    },
  ],
  [
    'played on 10 s, then paused',
    async (page) => {
      await page.play();
      await page.run(10);
      await page.pause();
    },
  ],
];
const nothing = async (page: Page) => {
  expect(server.puts).toEqual([]);
  expect(server.reports).toEqual([]);
  expect(await page.browser()).toEqual([]);
  expect(page.history()).toEqual([]);
};

// recent: history read under a minute ago; old: longer ago; never: not read by this page.
const cases = (['recent', 'old', 'never', 'signed out'] as const).flatMap((read) =>
  ways.map(([name, go]) => [read, name, go] as const)
);

describe('a play that was private', () => {
  // Played 40 s in private and paused; private is turned off; then `go`.
  it.each(cases)('leaves nothing: %s / %s', async (read, _name, go) => {
    server.user = read !== 'signed out';
    const page = await open({ readHistory: read === 'recent' || read === 'old' });
    await page.play();
    await page.run(40);
    await page.pause();
    await nothing(page);
    later(read === 'old' ? 61_000 : 5_000);
    setPrivate(false);
    later(5_000);
    await go(page);
    await nothing(page);
  });

  it.each([31, 38, 45])('leaves nothing when it is turned off at %i s', async (seconds) => {
    const page = await open();
    await page.play();
    await page.run(seconds);
    setPrivate(false);
    await page.run(10);
    await page.pause();
    await nothing(page);
  });

  it('leaves nothing when it stays private to the end', async () => {
    const page = await open();
    await page.play();
    await page.run(40);
    await page.pause();
    await page.close();
    await nothing(page);
  });

  describe('that began with Personalization on', () => {
    const played20 = async () => {
      const page = await open({ isPrivate: false });
      await page.play();
      await page.run(20);
      expect(server.puts.length).toBeGreaterThan(0);
      return page;
    };
    const asBefore = async (page: Page, go: () => Promise<void>) => {
      const sent = () => [server.puts, server.resume, [...server.history], server.reports];
      const before = structuredClone(sent());
      const shown = page.history();
      await go();
      await page.run(10);
      await page.pause();
      await page.moveTo(200);
      await page.close();
      // The server's row keeps the last report from before, and hears of no end.
      expect(sent()).toEqual(before);
      expect(page.history()).toEqual(shown);
      expect(await page.browser()).toEqual([]);
    };

    it('keeps what was saved before, and nothing after it', async () => {
      const page = await played20();
      await asBefore(page, async () => {
        page.setSessionMode('ghost');
        await page.run(20);
        page.setSessionMode('local');
      });
    });

    // No save falls between off and on: the play has to notice by itself.
    it.each(['this tab', 'another tab'])(
      'notices a moment between two saves in %s',
      async (tab) => {
        const page = await played20();
        await asBefore(page, async () => {
          const set = (on: boolean) =>
            tab === 'this tab' ? page.setSessionMode(on ? 'ghost' : 'local') : setPrivate(on);
          set(true);
          await page.run(1);
          set(false);
        });
      }
    );

    it('notices it while paused', async () => {
      const page = await played20();
      await page.pause();
      await asBefore(page, async () => {
        page.setSessionMode('ghost');
        page.setSessionMode('local');
        await page.play();
      });
    });
  });

  describe('is the same play', () => {
    const afterwards = async (page: Page, go: () => Promise<void>) => {
      await page.play();
      await page.run(20);
      setPrivate(false);
      await go();
      await page.play();
      await page.run(20);
      await page.pause();
      await page.close();
      await nothing(page);
    };
    it('with another quality or version, or a new stream after an error', async () => {
      const page = await open();
      await afterwards(page, () => page.changeSource('/other.mp4'));
    });
    it('in the mini player and back', async () => {
      const page = await open();
      await afterwards(page, async () => {
        await page.handOver();
        await page.play();
        await page.pause();
        await page.handOver();
      });
    });
    it('with another version after it came back from the mini player', async () => {
      const page = await open();
      await afterwards(page, async () => {
        await page.handOver();
        await page.changeSource('/other.mp4');
        await page.play();
        await page.pause();
        await page.handOver();
      });
    });
  });

  it('is followed by a new play that reports on in the same stream', async () => {
    const page = await open({ isPrivate: false });
    await page.play();
    await page.run(20);
    const last = server.activity.sequence;
    expect(last).toBeGreaterThan(0);
    page.setSessionMode('ghost');
    await page.run(20);
    await page.pause();
    page.setSessionMode('local');
    expect(server.activity.sequence).toBe(last);
    server.reports.length = 0;
    await page.openAnew();
    await page.play();
    await page.run(20);
    await page.pause();
    expect(server.reports[0]).toMatch(new RegExp(`^progress ${last + 1} at `));
    expect(server.reports.at(-1)).toMatch(/ at 20s$/);
    expect(server.reports.filter((report) => report.startsWith('refused'))).toEqual([]);
  });

  it('stays unrecorded when another device turns Personalization on', async () => {
    const page = await open();
    page.setSessionMode('local', false);
    await page.play();
    await page.run(20);
    await page.pause();
    await nothing(page);
  });

  it('leaves an older resume point as it was', async () => {
    const page = await open({ at: 300 });
    server.resume = 300;
    await page.play();
    await page.run(40);
    setPrivate(false);
    await page.pause();
    await page.close();
    expect(server.resume).toBe(300);
    await nothing(page);
  });

  it.each([
    ['opened anew on the same page', (page: Page) => page.openAnew().then(() => page)],
    [
      'opened after a reload',
      () => {
        cleanup();
        vi.resetModules();
        return open({ isPrivate: false });
      },
    ],
  ] as [string, (page: Page) => Promise<Page>][])(
    'ends with it: the scene is recorded when %s',
    async (_name, again) => {
      const first = await open();
      await first.play();
      await first.run(20);
      setPrivate(false);
      await first.pause();
      await nothing(first);
      const page = await again(first);
      await page.play();
      await page.run(20);
      await page.pause();
      expect(server.resume).toBe(20);
      expect([...server.history.values()]).toMatchObject([{ playCount: 1, watchedSeconds: 20 }]);
      expect(server.activity.positionMs).toBe(20_000);
      expect(server.reports.filter((report) => report.startsWith('refused'))).toEqual([]);
    }
  );
});

describe.each([
  ['off', true],
  ['on', false],
])('a scene opened while the setting is read, with "%s" left in the browser', (_left, left) => {
  const played8 = async () => {
    const page = await open({ isPrivate: left, reading: true });
    await page.play();
    await page.run(8);
    await nothing(page);
    return page;
  };
  const isRecorded = (seconds: number) => {
    expect(server.resume).toBe(seconds);
    expect([...server.history.values()]).toMatchObject([
      { playCount: 1, watchedSeconds: seconds, activeWatchSeconds: seconds },
    ]);
    expect(server.activity.positionMs).toBe(seconds * 1000);
  };

  it('is private from its opening when the setting is off', async () => {
    const page = await played8();
    page.setSessionMode('ghost', false);
    page.awaitSessionMode(0);
    await page.run(10);
    page.setSessionMode('local');
    await page.run(20);
    await page.pause();
    await page.close();
    await nothing(page);
  });

  it('is recorded from its opening when the setting is on', async () => {
    const page = await played8();
    page.setSessionMode('local', false);
    page.awaitSessionMode(0);
    await page.run(4);
    await page.pause();
    isRecorded(12);
  });

  it('goes by what is left in the browser when the setting cannot be read', async () => {
    const page = await played8();
    page.awaitSessionMode(0);
    await page.run(4);
    await page.pause();
    if (!left) return isRecorded(12);
    await nothing(page);
    // Read later after all, and it is on: nobody had turned it off.
    page.setSessionMode('local', false);
    await page.play();
    await page.run(4);
    await page.pause();
    isRecorded(16);
  });

  it('is private when the person had to turn it on', async () => {
    const page = await played8();
    page.awaitSessionMode(0);
    page.setSessionMode('ghost', true);
    page.setSessionMode('local');
    await page.run(20);
    await page.pause();
    await page.close();
    await nothing(page);
  });

  it('does not wait for a slow answer longer than ten seconds', async () => {
    const page = await played8();
    await page.run(4);
    await page.pause();
    if (left) await nothing(page);
    else isRecorded(12);
  });
});

describe('a play that began while the setting was refused, before its saved position was read', () => {
  const began = async (saved?: number) => {
    const page = await open({ isPrivate: true, reading: true, placeUnknown: true });
    page.awaitSessionMode(0);
    server.resume = saved;
    server.places = 0;
    await page.play();
    await page.run(1);
    return page;
  };
  /** The next look at the setting, and the first gap of the read. */
  const readSoon = () => act(() => new Promise<void>((resolve) => setTimeout(resolve, 3_300)));

  it('gets its resume point once the setting is on', async () => {
    const page = await began();
    page.setSessionMode('local', false);
    await readSoon();
    expect(server.places).toBe(1);
    await page.run(20);
    await page.pause();
    expect(server.resume).toBe(21);
  }, 15_000);

  it('still does not replace a later position', async () => {
    const page = await began(300);
    page.setSessionMode('local', false);
    await readSoon();
    expect(server.places).toBe(1);
    await page.run(20);
    await page.pause();
    expect(server.resume).toBe(300);
  }, 15_000);

  it('asks for nothing when the setting is off, or the play is private', async () => {
    const page = await began();
    page.setSessionMode('ghost', false);
    await readSoon();
    expect(server.places).toBe(0);
    page.setSessionMode('local');
    await readSoon();
    await page.run(20);
    await page.pause();
    expect(server.places).toBe(0);
    await nothing(page);
  }, 15_000);
});

it('changes nothing with Personalization on throughout', async () => {
  const page = await open({ isPrivate: false });
  await page.play();
  await page.run(20);
  await page.changeSource('/other.mp4');
  await page.play();
  await page.run(20);
  await page.pause();
  await page.handOver();
  await page.moveTo(100);
  await page.close();
  expect(server.reports).toMatchInlineSnapshot(`
    [
      "read",
      "started 1 at 2s",
      "progress 2 at 15s",
      "progress 3 at 20s",
      "progress 4 at 20s",
      "progress 5 at 35s",
      "stopped 6 at 40s",
      "read",
      "started 7 at 40s",
      "progress 8 at 40s",
      "progress 9 at 100s",
    ]
  `);
  // Each in its own order: they are sent independently of each other.
  const sent = (kind: string) => server.puts.filter((put) => put.startsWith(kind));
  expect(sent('resume')).toMatchInlineSnapshot(`
    [
      "resume 2s",
      "resume 15s",
      "resume 20s",
      "resume 20s",
      "resume 35s",
      "resume 40s",
      "resume 40s",
      "resume 40s",
      "resume 100s",
    ]
  `);
  expect(sent('history')).toMatchInlineSnapshot(`
    [
      "history plays=1 position=2 watched=2",
      "history plays=0 position=15 watched=15",
      "history plays=1 position=20 watched=15",
      "history plays=0 position=20 watched=15",
      "history plays=0 position=35 watched=29",
      "history plays=0 position=40 watched=34",
      "history plays=0 position=40 watched=34",
      "history plays=0 position=40 watched=34",
      "history plays=0 position=100 watched=34",
    ]
  `);
  expect(await page.browser()).toEqual([]);
});
