import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// The history save of a page that is leaving, from the player's call to the request. Core keeps
// the longest watched time and the latest view time, adds the plays it is sent, and refuses a save
// from before a clear.
interface Entry {
  playCount: number;
  watchedSeconds: number;
  activeWatchSeconds?: number;
  /** Milliseconds, by the server's clock. */
  viewedAt: number;
}
const SCENE = 'scene-1';
const pinOf = (user: string) => user.charCodeAt(0).toString(16).padStart(64, '0');

const core = {
  user: 'alice' as string | null,
  available: true,
  generation: 1,
  history: new Map<string, Entry>(),
  sent: [] as { body: Record<string, unknown>; keepalive: boolean }[],
};
// Everything sent has been answered, and nothing new follows. A fixed time is too short on a busy machine.
let onTheWay = 0;
let resumePoint: unknown;
let settledHistory: () => Promise<unknown> = async () => undefined;
const settle = async () => {
  for (let quiet = 0; quiet < 3; quiet = onTheWay ? 0 : quiet + 1) {
    await settledHistory();
    await new Promise((resolve) => setTimeout(resolve, 10));
  }
};
const answer = (status: number, body: unknown) =>
  new Response(status === 204 ? null : JSON.stringify(body), {
    status,
    headers: {
      'content-type': 'application/json',
      'Velvet-Account': core.user ? pinOf(core.user) : '',
    },
  });
const serve = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  onTheWay++;
  try {
    return await reply(input, init);
  } finally {
    onTheWay--;
  }
};
const reply = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
  const request =
    input instanceof Request ? input : new Request(new URL(String(input), location.origin), init);
  const { pathname, searchParams } = new URL(request.url);
  const clearGenerations = { resume: 1, history: core.generation };
  if (pathname === '/auth/user') {
    const user = core.user;
    return answer(200, {
      authenticated: Boolean(user),
      user: user && { id: user, sub: user, issuer: 'https://id.example', accountPin: pinOf(user) },
    });
  }
  if (pathname === '/api/v1/system/info')
    return answer(200, {
      serverName: '',
      userData: {
        enabled: true,
        available: core.available,
        syncAvailable: core.available,
        measuredHistoryAvailable: true,
      },
    });
  if (pathname === '/api/v1/user-data') return answer(200, { clearGenerations });
  if (pathname === '/api/v1/history')
    return answer(200, {
      items: [...core.history].map(([sceneId, entry]) => ({
        sceneId,
        ...entry,
        viewedAt: new Date(entry.viewedAt).toISOString(),
      })),
    });
  if (request.method === 'PUT' && pathname.endsWith('/resume')) resumePoint = await request.json();
  if (request.method === 'PUT' && pathname.startsWith('/api/v1/history/')) {
    const { keepalive } = request;
    const body = (await request.json()) as Omit<Entry, 'viewedAt'> & {
      plays: number;
      viewedAt?: string;
    };
    core.sent.push({ body: { ...body }, keepalive });
    if (Number(searchParams.get('clearGeneration')) !== core.generation)
      return answer(409, {
        error: {
          code: 'user_data_erased',
          message: 'Cleared',
          details: { category: 'history', clearGenerations },
        },
      });
    const scene = pathname.split('/').pop()!;
    const entry = core.history.get(scene) ?? { playCount: 0, watchedSeconds: 0, viewedAt: 0 };
    core.history.set(scene, {
      playCount: Math.max(1, entry.playCount + body.plays),
      watchedSeconds: Math.max(entry.watchedSeconds, body.watchedSeconds),
      activeWatchSeconds: Math.max(entry.activeWatchSeconds ?? 0, body.activeWatchSeconds ?? 0),
      // A time to keep, never later than now.
      viewedAt: Math.max(
        entry.viewedAt,
        Math.min(Date.now(), body.viewedAt ? Date.parse(body.viewedAt) : Infinity)
      ),
    });
    return answer(204, null);
  }
  return answer(200, {});
};

const view = (positionSeconds: number, activeWatchSeconds = positionSeconds) => ({
  sceneId: SCENE,
  positionSeconds,
  durationSeconds: 100,
  activeWatchSeconds,
  watchSessionId: 'visit-1',
});

const openPage = async () => {
  vi.resetModules();
  const { observeOfflineAccount, captureAccount } = await import('../accountState');
  const { accountSubject } = await import('../../../platform/query/accountSubject');
  const { fetchSessionUser } = await import('../../../platform/query/sessionAuthQueryOptions');
  const { queryClient } = await import('../../../platform/query/client');
  const { queryKeys } = await import('../../../platform/query/keys');
  const generations = await import('../clearGenerations');
  const history = await import('../viewingHistory');
  settledHistory = history.viewingHistorySettled;
  const observe = async () => {
    const user = await fetchSessionUser();
    queryClient.setQueryData(queryKeys.session(), user);
    observeOfflineAccount(accountSubject(user), user ? pinOf(core.user!) : null);
    if (user) await generations.learnClearGenerationsAtSignIn();
  };
  await observe();
  await history.hydrateViewingHistory();
  return {
    history,
    generations,
    observe,
    account: captureAccount(),
    signOut: () => observeOfflineAccount(null),
    /** Starts the scene and saves it at ten seconds, as the player does. */
    watch: async () => {
      history.recordSceneView(view(0));
      await settle();
      history.recordSceneWatchProgress(view(10));
      await settle();
      expect(core.history.get(SCENE)).toMatchObject({ playCount: 1, watchedSeconds: 10 });
      core.sent.length = 0;
    },
  };
};

describe('the history save of a page that is leaving', () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem('sessionMode', 'local');
    Object.assign(core, {
      user: 'alice',
      available: true,
      generation: 1,
      history: new Map(),
      sent: [],
    });
    vi.stubGlobal('fetch', vi.fn(serve));
    vi.spyOn(console, 'warn').mockImplementation(() => undefined);
    vi.spyOn(console, 'debug').mockImplementation(() => undefined);
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
  });

  // Chromium ends a leaving page before an import() resolves, even of a loaded module.
  it('is sent without loading anything', async () => {
    const page = await openPage();
    await page.watch();
    const never = () => new Promise<never>(() => undefined);
    vi.doMock('../../../platform/velvet/userDataCapability', never);
    vi.doMock('../clearGenerations', never);
    try {
      expect(page.history.flushSceneWatchProgress(view(14), page.account)).toBe(true);
      await settle();
      expect(core.sent).toMatchObject([{ keepalive: true, body: { watchedSeconds: 14 } }]);
    } finally {
      vi.doUnmock('../../../platform/velvet/userDataCapability');
      vi.doUnmock('../clearGenerations');
    }
  });

  it('is one request that adds the last stretch, and no view', async () => {
    const page = await openPage();
    await page.watch();
    page.history.flushSceneWatchProgress(view(14, 13), page.account);
    await settle();
    expect(core.sent).toMatchObject([
      { keepalive: true, body: { plays: 0, watchedSeconds: 14, activeWatchSeconds: 13 } },
    ]);
    expect(core.history.get(SCENE)).toMatchObject({
      playCount: 1,
      watchedSeconds: 14,
      activeWatchSeconds: 13,
    });
  });

  it('never shortens what another device watched meanwhile', async () => {
    const page = await openPage();
    await page.watch();
    core.history.set(SCENE, {
      playCount: 2,
      watchedSeconds: 60,
      activeWatchSeconds: 50,
      viewedAt: Date.now(),
    });
    page.history.flushSceneWatchProgress(view(14), page.account);
    await settle();
    expect(core.history.get(SCENE)).toMatchObject({
      playCount: 2,
      watchedSeconds: 60,
      activeWatchSeconds: 50,
    });
  });

  it('does not bring a history back that another device cleared', async () => {
    const page = await openPage();
    await page.watch();
    core.history.clear();
    core.generation++;
    page.history.flushSceneWatchProgress(view(14), page.account);
    await settle();
    expect(core.sent).toHaveLength(1);
    expect(core.history.size).toBe(0);
  });

  it('sends nothing once this page knows of the clear', async () => {
    const page = await openPage();
    await page.watch();
    core.history.clear();
    core.generation++;
    await page.generations.readClearGenerations();
    await settle();
    expect(page.history.flushSceneWatchProgress(view(14), page.account)).toBe(false);
    await settle();
    expect(core.sent).toEqual([]);
  });

  it('sends nothing after a sign-out, nor for the next account', async () => {
    const page = await openPage();
    await page.watch();
    page.signOut();
    core.user = 'bob';
    expect(page.history.flushSceneWatchProgress(view(14), page.account)).toBe(false);
    await page.observe();
    expect(page.history.flushSceneWatchProgress(view(14), page.account)).toBe(false);
    await settle();
    expect(core.sent).toEqual([]);
  });

  it('sends nothing in a Ghost session', async () => {
    const page = await openPage();
    await page.watch();
    localStorage.setItem('sessionMode', 'ghost');
    expect(page.history.flushSceneWatchProgress(view(14), page.account)).toBe(false);
    await settle();
    expect(core.sent).toEqual([]);
  });

  it('sends nothing with sync off', async () => {
    core.available = false;
    const page = await openPage();
    page.history.recordSceneView(view(0));
    await settle();
    page.history.flushSceneWatchProgress(view(14), page.account);
    await settle();
    expect(core.sent).toEqual([]);
  });

  it('adds a new scene when its first save was cut off', async () => {
    const page = await openPage();
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (input instanceof Request && input.method === 'PUT' && !input.keepalive)
        throw new TypeError('Failed to fetch');
      return serve(input, init);
    });
    page.history.recordSceneView(view(0));
    page.history.flushSceneWatchProgress(view(1), page.account);
    await settle();
    expect(core.history.get(SCENE)).toMatchObject({ playCount: 1, watchedSeconds: 1 });
  });

  describe('and the time the scene was last watched', () => {
    const START = Date.parse('2026-12-27T08:00:00Z');
    const HOUR = 3_600_000;
    const later = (ms: number) => vi.setSystemTime(Date.now() + ms);
    beforeEach(() => {
      vi.useFakeTimers({ toFake: ['Date'], now: START });
    });
    afterEach(() => {
      vi.useRealTimers();
    });
    const viewedAt = () => core.history.get(SCENE)?.viewedAt;
    const leave = async (page: Awaited<ReturnType<typeof openPage>>, seconds: number) => {
      page.history.flushSceneWatchProgress(view(seconds), page.account);
      await settle();
    };

    it('stays at the pause when a paused tab is closed hours later', async () => {
      const page = await openPage();
      await page.watch();
      const paused = Date.now();
      later(2 * HOUR);
      core.history.set('scene-2', { playCount: 1, watchedSeconds: 5, viewedAt: Date.now() });
      later(3 * HOUR);
      await leave(page, 10);
      expect(core.sent).toHaveLength(0); // It could bring back what another device took out.
      expect(viewedAt()).toBe(paused);
      // This page shows the same order as the server.
      expect(page.history.readViewingHistory().find(({ id }) => id === SCENE)?.viewedAt).toBe(
        paused
      );
    });

    it('brings a pause save that was lost, dated to the pause', async () => {
      const page = await openPage();
      await page.watch();
      later(10_000);
      vi.mocked(fetch).mockImplementation(async (input, init) => {
        if (input instanceof Request && input.method === 'PUT' && !input.keepalive)
          throw new TypeError('Failed to fetch');
        return serve(input, init);
      });
      const paused = Date.now();
      page.history.recordSceneWatchProgress(view(20));
      await settle();
      expect(viewedAt()).toBe(START);
      later(5 * HOUR);
      await leave(page, 20);
      expect(core.history.get(SCENE)).toMatchObject({ watchedSeconds: 20, viewedAt: paused });
      // Once it has arrived, leaving again has nothing to send.
      const { length } = core.sent;
      later(HOUR);
      await leave(page, 20);
      expect(core.sent).toHaveLength(length);
    });

    it.each(['saved', 'left'])(
      'brings nothing back after a clear refused what was %s',
      async (way) => {
        const page = await openPage();
        await page.watch();
        core.generation++;
        core.history.clear();
        later(10_000);
        if (way === 'saved') page.history.recordSceneWatchProgress(view(20));
        else await leave(page, 20);
        await settle();
        expect(core.history.size).toBe(0);
        core.sent.length = 0;
        // Still paused, an hour later: the position is moved, and the tab is left.
        later(HOUR);
        page.history.recordSceneWatchProgress(view(20));
        await settle();
        await leave(page, 20);
        expect(core.sent).toEqual([]);
        expect(core.history.size).toBe(0);
      }
    );

    it('is now when playback went on, also after a long pause', async () => {
      const page = await openPage();
      await page.watch();
      later(5 * HOUR);
      await leave(page, 12);
      expect(viewedAt()).toBe(START + 5 * HOUR);
      expect(core.sent[0].body).not.toHaveProperty('viewedAt');
    });

    it('never moves back behind a later view on another device', async () => {
      const page = await openPage();
      await page.watch();
      later(HOUR);
      const other = Date.now();
      core.history.set(SCENE, { ...core.history.get(SCENE)!, viewedAt: other });
      later(HOUR);
      await leave(page, 10);
      expect(viewedAt()).toBe(other);
    });

    it('is now, as before, without a measured watch time', async () => {
      const page = await openPage();
      await page.watch();
      later(HOUR);
      const input = { ...view(10), activeWatchSeconds: undefined };
      page.history.flushSceneWatchProgress(input, page.account);
      await settle();
      expect(core.sent[0].body).not.toHaveProperty('viewedAt');
      expect(viewedAt()).toBe(START + HOUR);
    });

    it('needs an earlier save of the scene', async () => {
      const page = await openPage();
      expect(page.history.flushSceneWatchProgress(view(1), page.account)).toBe(false);
      await settle();
      expect(core.sent).toEqual([]);
    });

    it('counts a scene of last week that is watched again', async () => {
      const week = START - 7 * 24 * HOUR;
      core.history.set(SCENE, {
        playCount: 1,
        watchedSeconds: 50,
        activeWatchSeconds: 40,
        viewedAt: week,
      });
      const page = await openPage();
      await leave(page, 3);
      expect(core.history.get(SCENE)).toMatchObject({ activeWatchSeconds: 43, viewedAt: START });
    });

    // The player saves the same way when the tab is hidden and when the page goes away.
    it.each(['closed', 'hidden, shown and closed'])(
      'is measured by the player: a paused tab %s',
      async (way) => {
        await openPage();
        const { createPlaybackTrustRuntime } = await import('../../../utils/playbackTrust');
        const { captureAccount } = await import('../accountState');
        const runtime = createPlaybackTrustRuntime({});
        const media = document.createElement('video');
        let paused = false;
        Object.defineProperties(media, {
          paused: { get: () => paused },
          readyState: { get: () => 4 },
          duration: { get: () => 100 },
        });
        const detach = runtime.attachMedia(media, {
          source: '/watch.mp4',
          autoPlay: false,
          requestPlay: vi.fn(),
          reload: vi.fn(),
          onRecoveryChange: vi.fn(),
        });
        const context = {
          sceneId: SCENE,
          libraryId: 'library-1',
          duration: 100,
          resumeAccountEpoch: captureAccount().epoch,
        };
        const play = (seconds: number) => {
          for (let second = 0; second < seconds; second++) {
            later(1000);
            media.currentTime += 1;
            const time = media.currentTime;
            runtime.dispatch({ type: 'timeupdate', time, duration: 100 }, context);
          }
        };
        const hide = async () => {
          await runtime.flushProgressOnHide(media.currentTime, 100, context);
          await settle();
        };
        try {
          runtime.dispatch({ type: 'play', time: 0, duration: 100 }, context);
          play(6);
          await settle();
          paused = true;
          const time = media.currentTime;
          runtime.dispatch({ type: 'pause', time, duration: 100 }, context);
          await settle();
          const pausedAt = Date.now();
          expect(core.history.get(SCENE)).toMatchObject({ watchedSeconds: 6, viewedAt: pausedAt });
          if (way !== 'closed') {
            later(HOUR);
            await hide();
            expect(viewedAt()).toBe(pausedAt);
          }
          later(5 * HOUR);
          core.sent.length = 0;
          // The position is moved while it is paused. Its resume point is saved at once; it is no viewing.
          vi.mocked(fetch).mockClear();
          media.currentTime = 60;
          runtime.dispatch({ type: 'seek', time: 60, duration: 100 }, context);
          await settle();
          await hide();
          const saves = vi
            .mocked(fetch)
            .mock.calls.map(([request]) => request as Request)
            .filter(({ method }) => method === 'PUT');
          expect(saves.map(({ url }) => new URL(url).pathname)).toEqual([
            `/api/v1/libraries/library-1/scenes/${SCENE}/resume`,
          ]);
          expect(resumePoint).toMatchObject({ positionMs: 60_000 });
          expect(core.sent).toEqual([]);
          media.currentTime = time;
          runtime.dispatch({ type: 'seek', time, duration: 100 }, context);
          await settle();
          expect(core.history.get(SCENE)).toMatchObject({ playCount: 1, viewedAt: pausedAt });

          later(HOUR);
          paused = false;
          runtime.dispatch({ type: 'play', time, duration: 100 }, context);
          play(1);
          await settle(); // The save at the start reads the history again after so long a pause.
          play(2);
          await hide();
          expect(core.history.get(SCENE)).toMatchObject({
            watchedSeconds: 9,
            activeWatchSeconds: 9,
            viewedAt: Date.now(),
          });
        } finally {
          detach();
          runtime.reset();
        }
      }
    );
  });
});
