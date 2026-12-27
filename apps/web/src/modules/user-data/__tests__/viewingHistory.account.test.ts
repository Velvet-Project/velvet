import { act, renderHook } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const session = vi.hoisted(() => ({
  user: null as { id: string; sub?: string } | null,
  coreHasUserData: true,
  lookup: null as (() => Promise<void>) | null,
}));

vi.mock('../../../platform/query/sessionAuthQueryOptions', () => ({
  getAuthenticatedSessionUser: async () => {
    if (session.lookup) await session.lookup();
    return session.user;
  },
}));
vi.mock(
  '../../../platform/velvet/accountCollectionsSdk',
  () => import('../../../test/accountCollectionsFake')
);
// The same stand-in, not a second one.
vi.mock(
  '../../../platform/velvet/sceneWatchedSdk',
  () => import('../../../platform/velvet/accountCollectionsSdk')
);

type Fake = typeof import('../../../test/accountCollectionsFake');
type Owner = typeof import('../viewingHistory') & typeof import('../markUnwatched');

const observeSession = async () => {
  const { observeOfflineAccount } = await import('../accountState');
  const { accountSubject } = await import('../../../platform/query/accountSubject');
  return () => observeOfflineAccount(accountSubject(session.user));
};
const switchToBob = (observe: () => void) => {
  session.user = { id: 'bob', sub: 'bob-sub' };
  observe();
};
const loadPage = async (hydrate = true): Promise<{ owner: Owner; core: Fake }> => {
  vi.resetModules();
  (await observeSession())();
  const core = (await import('../../../platform/velvet/accountCollectionsSdk')) as unknown as Fake;
  const owner = {
    ...(await import('../viewingHistory')),
    ...(await import('../markUnwatched')),
  };
  if (hydrate) {
    const { bootstrapUserDataModule } = await import('../module');
    await bootstrapUserDataModule();
    await owner.hydrateViewingHistory();
  }
  return { owner, core };
};

// Lets fire-and-forget writes (session lookup, lazily loaded capability, Core call) settle.
const flush = () => new Promise((resolve) => setTimeout(resolve, 50));

const storedKeys = (): string[] =>
  Array.from({ length: localStorage.length }, (_, index) => localStorage.key(index) ?? '');

const view = (sceneId: string, positionSeconds = 10) => ({
  sceneId,
  positionSeconds,
  durationSeconds: 100,
  details: { title: `Scene ${sceneId}` },
});

describe('viewing history per account', () => {
  afterEach(() => vi.unstubAllGlobals());
  beforeEach(async () => {
    localStorage.clear();
    sessionStorage.clear();
    localStorage.setItem('sessionMode', 'local');
    session.user = null;
    session.lookup = null;
    session.coreHasUserData = true;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        expect(new URL(request.url).pathname).toBe('/api/v1/system/info');
        return Response.json({ userData: { available: session.coreHasUserData } });
      })
    );
    const core =
      (await import('../../../platform/velvet/accountCollectionsSdk')) as unknown as Fake;
    core.coreCollections.reset();
    vi.clearAllMocks();
  });

  it('keeps browser history apart for signed-out use and each account without Core user data', async () => {
    session.coreHasUserData = false;
    let { owner } = await loadPage();
    owner.recordSceneView(view('signed-out'));

    session.user = { id: 'alice', sub: 'alice-sub' };
    ({ owner } = await loadPage());
    expect(owner.readViewingHistory()).toEqual([]);
    owner.recordSceneView(view('alice'));
    await owner.hydrateViewingHistory();

    session.user = { id: 'bob', sub: 'bob-sub' };
    ({ owner } = await loadPage());
    expect(owner.readViewingHistory()).toEqual([]);
    owner.recordSceneView(view('bob'));
    await flush();

    session.user = { id: 'alice', sub: 'alice-sub' };
    ({ owner } = await loadPage());
    expect(owner.readViewingHistory().map((entry) => entry.id)).toEqual(['alice']);
    session.user = null;
    ({ owner } = await loadPage());
    expect(owner.readViewingHistory().map((entry) => entry.id)).toEqual(['signed-out']);
    const keys = storedKeys();
    expect(keys.some((key) => key.includes('alice'))).toBe(false);
  });

  it('reads and writes a signed-in account’s history only through Velvet Core', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const keysBefore = storedKeys();

    expect(owner.recordSceneView(view('scene-a', 5))).toBe(true);
    expect(owner.readViewingHistory().map((entry) => entry.id)).toEqual(['scene-a']);
    expect(owner.recordSceneWatchProgress(view('scene-a', 40))).toBe(true);
    await vi.waitFor(() => expect(core.recordViewingHistory).toHaveBeenCalledTimes(2));

    expect(core.recordViewingHistory).toHaveBeenNthCalledWith(
      1,
      'scene-a',
      expect.objectContaining({ plays: 1, watchedSeconds: 5, title: 'Scene scene-a' }),
      expect.objectContaining({ subject: expect.stringContaining('alice-sub') })
    );
    expect(core.recordViewingHistory).toHaveBeenNthCalledWith(
      2,
      'scene-a',
      expect.objectContaining({ plays: 0, watchedSeconds: 40 }),
      expect.objectContaining({ subject: expect.stringContaining('alice-sub') })
    );
    expect(core.coreCollections.state.history).toMatchObject([
      { sceneId: 'scene-a', playCount: 1, watchedSeconds: 40 },
    ]);
    expect(storedKeys()).toEqual(keysBefore);

    // A new page reads the history back from Core.
    const next = await loadPage();
    expect(next.owner.readViewingHistory()).toMatchObject([
      { id: 'scene-a', watchDuration: 40, title: 'Scene scene-a' },
    ]);
    expect(next.owner.getViewingHistoryPlayCount('scene-a')).toBe(1);

    next.owner.clearViewingHistory();
    expect(next.owner.readViewingHistory()).toEqual([]);
    await vi.waitFor(() => expect(next.core.coreCollections.state.history).toEqual([]));
  });

  it('drops a view when its account changes during storage lookup', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const observe = await observeSession();
    const gate = Promise.withResolvers<void>();
    session.lookup = vi.fn(() => gate.promise);

    owner.recordSceneView(view('alice-only'));
    await vi.waitFor(() => expect(session.lookup).toHaveBeenCalled());
    switchToBob(observe);
    gate.resolve();
    await owner.hydrateViewingHistory();

    expect(core.recordViewingHistory).not.toHaveBeenCalled();
    expect(owner.readViewingHistory()).toEqual([]);
  });

  it('hides the previous account from readers and the mounted hook before the new bucket resolves', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    await core.recordViewingHistory('alice-only', { plays: 1, watchedSeconds: 10 });
    await owner.hydrateViewingHistory();
    const observe = await observeSession();
    const { useSessionHistory } = await import('../../../hooks/useSessionHistory');
    const { result, unmount } = renderHook(() => useSessionHistory(true));
    expect(result.current.history.map(({ id }) => id)).toEqual(['alice-only']);

    const gate = Promise.withResolvers<void>();
    session.lookup = () => gate.promise;
    act(() => switchToBob(observe));
    try {
      expect(owner.exportViewingHistory(true)).toEqual([]);
      expect(owner.getViewingHistoryPlayCount('alice-only')).toBe(0);
      expect(result.current.history).toEqual([]);
      expect(result.current.historyStoredOnCore).toBe(false);
    } finally {
      unmount();
      gate.resolve();
      await owner.hydrateViewingHistory();
    }
  });

  it('rehydrates from Core and sends new views when browser storage loses authority', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    session.coreHasUserData = false;
    const { owner, core } = await loadPage();
    owner.recordSceneView(view('offline-view'));
    await vi.waitFor(() => expect(owner.readViewingHistory()[0]?.id).toBe('offline-view'));

    session.coreHasUserData = true;
    const { queryClient } = await import('../../../platform/query/client');
    const { queryKeys } = await import('../../../platform/query/keys');
    queryClient.removeQueries({ queryKey: queryKeys.userDataStatus() });
    queryClient.removeQueries({ queryKey: queryKeys.userDataCapability() });
    const { resolveUserDataHome } = await import('../userDataHome');
    expect(await resolveUserDataHome()).toBe('core');
    expect(owner.readViewingHistory()).toEqual([]);

    owner.recordSceneView(view('online-view'));
    await vi.waitFor(() =>
      expect(core.coreCollections.state.history).toMatchObject([{ sceneId: 'online-view' }])
    );
    expect(owner.readViewingHistory().map(({ id }) => id)).toEqual(['online-view']);
    expect(owner.viewingHistoryStoredOnCore()).toBe(true);
  });

  it('keeps a new Core view when another collection falls back during the initial History read', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage(false);
    const gate = Promise.withResolvers<[]>();
    core.listViewingHistory.mockImplementationOnce(() => gate.promise);
    const hydration = owner.hydrateViewingHistory();
    await vi.waitFor(() => expect(core.listViewingHistory).toHaveBeenCalledTimes(1));
    const { inUserDataHome } = await import('../userDataHome');
    const { VelvetSdkError } = await import('../../../platform/velvet/sdkTransport');
    expect(
      await inUserDataHome(
        () => {
          throw new VelvetSdkError('Favorites are unavailable.', 'command_forbidden', {
            status: 403,
            method: 'GET',
          });
        },
        () => 'browser'
      )
    ).toBe('browser');

    owner.recordSceneView(view('during-hydration'));
    gate.resolve([]);
    await hydration;

    await vi.waitFor(() =>
      expect(core.coreCollections.state.history).toMatchObject([{ sceneId: 'during-hydration' }])
    );
    expect(owner.readViewingHistory().map(({ id }) => id)).toEqual(['during-hydration']);
  });

  it('keeps the history in the account’s browser bucket when Core’s plugin is too old', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    core.coreCollections.failWith('user_data_upgrade_required');

    owner.recordSceneView(view('scene-a'));
    await vi.waitFor(() =>
      expect(storedKeys().some((key) => key.includes('.account.'))).toBe(true)
    );
    await owner.hydrateViewingHistory();

    expect(owner.readViewingHistory().map((entry) => entry.id)).toEqual(['scene-a']);
    expect(core.recordViewingHistory).toHaveBeenCalledTimes(1);
  });

  it('moves an account’s browser history into Core once Core holds user data, keeping times and plays', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    session.coreHasUserData = false;
    let { owner } = await loadPage();
    owner.recordSceneView(view('scene-a'));
    owner.recordSceneView(view('scene-a'));
    await flush();
    const viewedAt = owner.readViewingHistory()[0].viewedAt;

    session.coreHasUserData = true;
    const page = await loadPage();
    owner = page.owner;
    expect(await owner.moveBrowserHistoryToCore()).toBe(true);

    expect(page.core.coreCollections.state.history).toMatchObject([
      { sceneId: 'scene-a', playCount: 2, viewedAt: new Date(viewedAt).toISOString() },
    ]);
    expect(owner.readViewingHistory().map((entry) => entry.id)).toEqual(['scene-a']);
    expect(await owner.moveBrowserHistoryToCore()).toBe(false);
  });

  it('removes each browser entry once Core has counted it, so a retry never counts it twice', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    session.coreHasUserData = false;
    let { owner } = await loadPage();
    owner.recordSceneView(view('scene-a'));
    owner.recordSceneView(view('scene-a'));
    owner.recordSceneView(view('scene-b'));
    await flush();
    const browserBucket = () =>
      storedKeys()
        .filter((key) => key.includes('.account.'))
        .map((key) => localStorage.getItem(key) ?? '')
        .join('');

    session.coreHasUserData = true;
    const page = await loadPage();
    owner = page.owner;
    const write = vi.mocked(page.core.recordViewingHistory);
    const succeed = write.getMockImplementation()!;
    write.mockImplementation((sceneId, body) =>
      sceneId === 'scene-b' ? Promise.reject(new Error('network down')) : succeed(sceneId, body)
    );

    await expect(owner.moveBrowserHistoryToCore()).rejects.toThrow('network down');
    expect(page.core.coreCollections.state.history).toMatchObject([
      { sceneId: 'scene-a', playCount: 2 },
    ]);
    expect(browserBucket()).not.toContain('scene-a');
    expect(browserBucket()).toContain('scene-b');

    write.mockClear();
    write.mockImplementation(succeed);
    expect(await owner.moveBrowserHistoryToCore()).toBe(true);

    expect(write.mock.calls.map(([sceneId]) => sceneId)).toEqual(['scene-b']);
    const counts = Object.fromEntries(
      page.core.coreCollections.state.history.map((entry) => [entry.sceneId, entry.playCount])
    );
    expect(counts).toEqual({ 'scene-a': 2, 'scene-b': 1 });
    expect(browserBucket()).not.toContain('scene-');
  });

  it('takes a scene marked as unwatched out of the history, after its own view', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    owner.recordSceneView(view('scene-a'));
    owner.recordSceneView(view('scene-b'));

    await owner.markUnwatched('scene-a');

    expect(core.recordViewingHistory).toHaveBeenCalledTimes(2);
    expect(core.coreCollections.state.history.map((entry) => entry.sceneId)).toEqual(['scene-b']);
    expect(owner.readViewingHistory().map((entry) => entry.id)).toEqual(['scene-b']);
  });

  it('stays unwatched while its player saves on, until the next play', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const { captureAccount } = await import('../accountState');
    owner.recordSceneView(view('scene-a'));
    await owner.markUnwatched('scene-a');

    expect(owner.recordSceneWatchProgress(view('scene-a', 40))).toBe(false);
    expect(owner.flushSceneWatchProgress(view('scene-a', 41), captureAccount())).toBe(false);
    // The mini player carries the same playback on.
    expect(owner.recordSceneView(view('scene-a', 41))).toBe(false);
    await owner.viewingHistorySettled();
    expect(core.coreCollections.state.history).toEqual([]);

    const later = Date.now() + 31_000;
    vi.spyOn(Date, 'now').mockImplementation(() => later);
    owner.recordSceneView(view('scene-a'));
    owner.recordSceneWatchProgress(view('scene-a', 50));
    vi.mocked(Date.now).mockRestore();
    await owner.viewingHistorySettled();
    expect(core.coreCollections.state.history).toMatchObject([
      { sceneId: 'scene-a', watchedSeconds: 50 },
    ]);
  });

  it('records a scene that was not playing when it was unmarked, however soon it is played', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const start = Date.now();
    const clock = vi.spyOn(Date, 'now').mockImplementation(() => start);
    owner.recordSceneView(view('scene-a'));
    clock.mockImplementation(() => start + 60_000);
    await owner.markUnwatched('scene-a');

    clock.mockImplementation(() => start + 70_000);
    expect(owner.recordSceneView(view('scene-a', 5))).toBe(true);
    clock.mockImplementation(() => start + 90_000);
    expect(owner.recordSceneWatchProgress(view('scene-a', 25))).toBe(true);
    clock.mockRestore();
    await owner.viewingHistorySettled();
    expect(core.coreCollections.state.history).toMatchObject([
      { sceneId: 'scene-a', watchedSeconds: 25 },
    ]);
  });

  it('counts from zero when the same player goes on after a scene was unmarked', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const start = Date.now();
    const clock = vi.spyOn(Date, 'now').mockImplementation(() => start);
    const sent = () => vi.mocked(core.recordViewingHistory).mock.lastCall?.[1].activeWatchSeconds;
    const watched = (activeWatchSeconds: number, watchSessionId = 'one') => ({
      ...view('scene-a', activeWatchSeconds),
      activeWatchSeconds,
      watchSessionId,
    });
    owner.recordSceneView(watched(0, 'earlier'));
    owner.recordSceneWatchProgress(watched(100, 'earlier'));
    await owner.viewingHistorySettled();
    owner.recordSceneView(watched(0));
    owner.recordSceneWatchProgress(watched(500));
    await owner.viewingHistorySettled();
    expect(sent()).toBe(600);
    // Paused for a while, unmarked, and played on.
    clock.mockImplementation(() => start + 60_000);
    await owner.markUnwatched('scene-a');
    owner.recordSceneWatchProgress(watched(507));
    clock.mockRestore();
    await owner.viewingHistorySettled();
    expect(sent()).toBe(7);
  });

  // Ten more seconds were played by then, nobody knows how many of them before the clear. They do not count.
  const sinceTheLastSave = (save: (seconds: number) => boolean) => {
    save(510);
    return 10;
  };
  // 500 seconds are saved, then something happens to the history, and the same player plays 7 more.
  it.each<
    [string, number, (owner: Owner, core: Fake, save: (seconds: number) => boolean) => unknown]
  >([
    [
      'cleared here',
      7,
      async (owner, _core, save) => {
        owner.clearViewingHistory();
        await owner.viewingHistorySettled();
        return sinceTheLastSave(save);
      },
    ],
    [
      'all data erased',
      7,
      async (owner, _core, save) => {
        const { resolveCurrentAccountBucket } = await import('../accountBuckets');
        await owner.clearViewingHistoryOf(await resolveCurrentAccountBucket(), { core: false });
        return sinceTheLastSave(save);
      },
    ],
    [
      'cleared elsewhere, and the scene watched there again',
      12,
      async (owner, core, save) => {
        const { lastAccountDigest } = await import('../accountBuckets');
        const [entry] = core.coreCollections.state.history;
        core.coreCollections.state.history = [{ ...entry, activeWatchSeconds: 5 }];
        window.dispatchEvent(
          new CustomEvent('velvet-user-data-cleared', {
            detail: { account: lastAccountDigest(), categories: ['history'] },
          })
        );
        await owner.hydrateViewingHistory();
        return sinceTheLastSave(save);
      },
    ],
    ['another account', 7, async () => switchToBob(await observeSession())],
    [
      'a private session, 60 seconds long',
      507,
      (_owner, _core, save) => {
        localStorage.setItem('sessionMode', 'ghost');
        expect(save(560)).toBe(false);
        localStorage.setItem('sessionMode', 'local');
        return 60;
      },
    ],
  ])('adds only what is played after: %s', async (_name, want, happens) => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const save = (activeWatchSeconds: number) =>
      owner.recordSceneWatchProgress({
        ...view('scene-a', 5),
        activeWatchSeconds,
        watchSessionId: 'one',
      });
    save(500);
    await owner.viewingHistorySettled();
    const unsaved = ((await happens(owner, core, save)) as number | undefined) ?? 0;
    await owner.viewingHistorySettled();
    save(507 + unsaved);
    await owner.viewingHistorySettled();
    await flush();
    expect(vi.mocked(core.recordViewingHistory).mock.lastCall?.[1].activeWatchSeconds).toBe(want);
  });

  // 500 seconds were saved long ago; what the server has by now is not what this page shows.
  it.each<[string, number | null, boolean, number[]]>([
    ['unmarked on another device', null, false, [0, 7, 12]],
    ['still there', 500, false, [0, 507, 512]],
    ['watched on another device', 800, false, [0, 807, 812]],
    ['unmarked, and the history cannot be read', null, true, [0, 7, 12]],
  ])('starts a play on an old copy of the history: %s', async (_name, stored, fails, want) => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const entry = {
      sceneId: 'scene-a',
      viewedAt: '2026-12-01T00:00:00.000Z',
      watchedSeconds: 500,
      playCount: 1,
    };
    const core =
      (await import('../../../platform/velvet/accountCollectionsSdk')) as unknown as Fake;
    core.coreCollections.state.history = [{ ...entry, activeWatchSeconds: 500 }];
    const { owner, core: page } = await loadPage();
    page.coreCollections.state.history = [{ ...entry, activeWatchSeconds: 500 }];
    await owner.hydrateViewingHistory();
    const later = Date.now() + 61_000;
    const clock = vi.spyOn(Date, 'now').mockImplementation(() => later);
    page.coreCollections.state.history = stored ? [{ ...entry, activeWatchSeconds: stored }] : [];
    // The stand-in keeps the higher time, as the plugin does.
    const record = vi.mocked(page.recordViewingHistory);
    const sent: (number | undefined)[] = [];
    const save = record.getMockImplementation()!;
    record.mockImplementation(async (id, input, ...rest) => {
      sent.push(input.activeWatchSeconds);
      const before = page.coreCollections.state.history[0]?.activeWatchSeconds ?? 0;
      await save(id, input, ...rest);
      page.coreCollections.state.history[0].activeWatchSeconds = Math.max(
        before,
        input.activeWatchSeconds ?? 0
      );
    });
    page.listViewingHistory.mockClear();
    const list = page.listViewingHistory.getMockImplementation()!;
    if (fails) page.listViewingHistory.mockRejectedValue(new Error('down'));
    const watched = (activeWatchSeconds: number) => ({
      ...view('scene-a', 5),
      activeWatchSeconds,
      watchSessionId: 'new',
    });
    owner.recordSceneView(watched(0));
    await owner.viewingHistorySettled();
    expect(page.listViewingHistory).not.toHaveBeenCalled(); // Nothing more on the way to playback.
    for (const seconds of [7, 12]) {
      owner.recordSceneWatchProgress(watched(seconds));
      await owner.viewingHistorySettled();
    }
    expect(sent).toEqual(want);
    expect(page.listViewingHistory).toHaveBeenCalledTimes(fails ? 2 : 1);
    clock.mockRestore();
    record.mockImplementation(save);
    page.listViewingHistory.mockImplementation(list);
  });

  it.each<[string, boolean, number]>([
    ['an ordinary pause', false, 507],
    ['unmarked on another device meanwhile', true, 7],
  ])('goes on after an hour: %s', async (_name, unmarked, want) => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const start = Date.now();
    const clock = vi.spyOn(Date, 'now').mockImplementation(() => start);
    const watched = (activeWatchSeconds: number) => ({
      ...view('scene-a', 5),
      activeWatchSeconds,
      watchSessionId: 'one',
    });
    owner.recordSceneView(watched(0));
    owner.recordSceneWatchProgress(watched(500));
    await owner.viewingHistorySettled();
    // Short pauses read nothing again.
    core.listViewingHistory.mockClear();
    clock.mockImplementation(() => start + 59_000);
    owner.recordSceneWatchProgress(watched(500));
    await owner.viewingHistorySettled();
    expect(core.listViewingHistory).not.toHaveBeenCalled();
    core.coreCollections.state.history = unmarked
      ? []
      : [{ ...core.coreCollections.state.history[0], activeWatchSeconds: 500 }];
    clock.mockImplementation(() => start + 3_600_000);
    owner.recordSceneWatchProgress(watched(507));
    await owner.viewingHistorySettled();
    clock.mockRestore();
    const sent = () => vi.mocked(core.recordViewingHistory).mock.lastCall?.[1].activeWatchSeconds;
    expect(sent()).toBe(want);
    expect(core.listViewingHistory).toHaveBeenCalledTimes(1);
  });

  it('sends nothing for a paused player long after its last save, until it plays', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    const { captureAccount } = await import('../accountState');
    const start = Date.now();
    const clock = vi.spyOn(Date, 'now').mockImplementation(() => start);
    const watched = (activeWatchSeconds: number) => ({
      ...view('scene-a', 5),
      activeWatchSeconds,
      watchSessionId: 'one',
    });
    const record = vi.mocked(core.recordViewingHistory);
    owner.recordSceneView(watched(0));
    owner.recordSceneWatchProgress(watched(500));
    await owner.viewingHistorySettled();
    // Leaving soon after the pause is saved as before.
    clock.mockImplementation(() => start + 59_000);
    expect(owner.flushSceneWatchProgress(watched(500), captureAccount())).toBe(true);
    await flush();
    expect(record).toHaveBeenCalledTimes(3);
    // Unmarked on another device. An hour later the tab is left, the position moved, the tab left again.
    core.coreCollections.state.history = [];
    clock.mockImplementation(() => start + 3_600_000);
    expect(owner.flushSceneWatchProgress(watched(500), captureAccount())).toBe(false);
    expect(owner.recordSceneWatchProgress(watched(500))).toBe(false);
    expect(owner.flushSceneWatchProgress(watched(500), captureAccount())).toBe(false);
    await flush();
    expect(record).toHaveBeenCalledTimes(3);
    expect(core.coreCollections.state.history).toEqual([]);
    // Played for less than a second and left at once: that is sent, and only that.
    expect(owner.flushSceneWatchProgress(watched(500.5), captureAccount())).toBe(true);
    await flush();
    clock.mockRestore();
    expect(record.mock.lastCall?.[1].activeWatchSeconds).toBe(0.5);
  });

  it('says nothing about the time of a play that was not measured', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    owner.recordSceneView({ ...view('scene-a'), activeWatchSeconds: 70, watchSessionId: 'one' });
    owner.recordSceneView(view('scene-a'));
    await owner.viewingHistorySettled();
    expect(
      vi.mocked(core.recordViewingHistory).mock.calls.map(([, input]) => input.activeWatchSeconds)
    ).toEqual([70, undefined]);
  });

  it('counts nothing twice when sync is turned on while a player is open', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    session.coreHasUserData = false;
    const { owner, core } = await loadPage();
    const watched = (activeWatchSeconds: number) => ({
      ...view('scene-a', 5),
      activeWatchSeconds,
      watchSessionId: 'one',
    });
    owner.recordSceneWatchProgress(watched(30));
    await owner.viewingHistorySettled();
    session.coreHasUserData = true;
    const { queryClient } = await import('../../../platform/query/client');
    const { queryKeys } = await import('../../../platform/query/keys');
    queryClient.removeQueries({ queryKey: queryKeys.userDataStatus() });
    queryClient.removeQueries({ queryKey: queryKeys.userDataCapability() });
    expect(await owner.moveBrowserHistoryToCore()).toBe(true);
    const sent = () => vi.mocked(core.recordViewingHistory).mock.lastCall?.[1].activeWatchSeconds;
    expect(sent()).toBe(30);
    core.coreCollections.state.history[0].activeWatchSeconds = 30;
    await owner.hydrateViewingHistory();
    owner.recordSceneWatchProgress(watched(37));
    await owner.viewingHistorySettled();
    expect(sent()).toBe(37);
  });

  it('holds nothing back for the next account in the same tab', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner } = await loadPage();
    owner.recordSceneView(view('scene-a'));
    await owner.markUnwatched('scene-a');
    expect(owner.recordSceneWatchProgress(view('scene-a', 12))).toBe(false);

    const { observeOfflineAccount } = await import('../accountState');
    const { accountSubject } = await import('../../../platform/query/accountSubject');
    switchToBob(() => observeOfflineAccount(accountSubject(session.user)));
    await owner.hydrateViewingHistory();
    expect(owner.recordSceneView(view('scene-a'))).toBe(true);
    await owner.viewingHistorySettled();
  });

  it('keeps the scene when it could not be marked as unwatched', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    owner.recordSceneView(view('scene-a'));
    await owner.viewingHistorySettled();
    core.coreCollections.failWith('user_data_unavailable');

    await expect(owner.markUnwatched('scene-a')).rejects.toThrow();
    expect(owner.readViewingHistory().map((entry) => entry.id)).toEqual(['scene-a']);
  });

  it('settles only once the views and a clear have reached Core, or failed', async () => {
    session.user = { id: 'alice', sub: 'alice-sub' };
    const { owner, core } = await loadPage();
    // The first read is no change: a list that was faster stays as it is.
    expect(owner.viewingHistoryChangedAt()).toBe(0);
    owner.recordSceneView(view('scene-a'));
    expect(owner.viewingHistoryChangedAt()).toBeGreaterThan(0);
    await owner.viewingHistorySettled();
    expect(core.coreCollections.state.history.map((entry) => entry.sceneId)).toEqual(['scene-a']);

    let finish = () => {};
    const clear = vi.mocked(core.clearViewingHistory);
    const succeed = clear.getMockImplementation()!;
    clear.mockImplementationOnce(async (bound) => {
      await new Promise<void>((resolve) => (finish = resolve));
      return succeed(bound);
    });
    owner.clearViewingHistory();
    let settled = false;
    const waiting = owner.viewingHistorySettled().then(() => (settled = true));
    await flush();
    expect(settled).toBe(false);
    finish();
    await waiting;
    expect(core.coreCollections.state.history).toEqual([]);

    core.coreCollections.failWith('user_data_unavailable');
    owner.recordSceneView(view('scene-b'));
    await owner.viewingHistorySettled();
  });
});
