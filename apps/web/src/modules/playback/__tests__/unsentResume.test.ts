import { describe, expect, it, vi } from 'vitest';

import {
  core,
  DURATION,
  kept,
  LIBRARY,
  openPage,
  pass,
  pinOf,
  refuse,
  SCENE,
  serve,
  unsentKey,
  useResumeServer,
  watched,
} from './resumeServer';

const failOnce = async (page: Awaited<ReturnType<typeof openPage>>, seconds: number) => {
  core.fail = 502;
  await page.save(seconds);
  core.fail = undefined;
  expect(kept()).toEqual([SCENE]);
};

describe('resume saves the server did not accept', () => {
  useResumeServer();

  it.each([429, 502, 503, 400, 'network'] as const)(
    'starts the next visit at the newest position after %s, and the server gets it',
    async (failure) => {
      const page = await watched();
      core.fail = failure;
      if (failure === 'network') core.failLookup = 'network';
      await page.save(60);
      core.fail = core.failLookup = undefined;
      expect(core.row()?.positionMs).toBe(10_000);

      const next = await openPage();
      const before = core.requests.length;
      expect(await next.open()).toBe(60);
      expect(core.requests.slice(before)).toEqual([
        `GET /api/v1/libraries/${LIBRARY}/scenes/${SCENE}/resume`,
      ]);
      await next.save(60);
      expect(core.row()?.positionMs).toBe(60_000);
      expect(kept()).toEqual([]);
    }
  );

  it('starts there on a page opened directly on the scene', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    core.teaches = false;
    localStorage.removeItem(
      Object.keys(localStorage).find((key) => key.startsWith('velvetClearGenerations'))!
    );
    expect(await (await openPage({ direct: true })).open()).toBe(60);
  });

  it('keeps the position of a page that closed before its last save was answered', async () => {
    const page = await watched();
    vi.mocked(fetch).mockImplementationOnce(() => new Promise(() => undefined));
    void page.leave(64);
    await pass(0);
    expect(await (await openPage()).open()).toBe(64);
  });

  it('drops the position once the last save arrived', async () => {
    const page = await watched();
    await page.leave(64);
    await pass(0);
    expect(core.row()?.positionMs).toBe(64_000);
    expect(kept()).toEqual([]);
  });

  it('uses the server position when the unanswered save had arrived and playback went on', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    core.put('alice', 60);
    expect(await (await openPage()).open()).toBe(60);
    expect(kept()).toEqual([]);
  });

  describe('gives way to', () => {
    const failedAt60 = async () => {
      const page = await watched();
      core.fail = 502;
      await page.save(60);
      core.fail = undefined;
      return page;
    };
    const others: [string, () => void, number | string][] = [
      ['a later position of another device', () => core.put('alice', 90), 90],
      ['an earlier position another device went back to', () => core.put('alice', 5), 5],
      ['the same position saved again by another device', () => core.put('alice', 10), 10],
      ['a restart from 0', () => core.put('alice', 0), 0],
      ['a finished scene', () => core.put('alice', DURATION), 'none'],
      ['a removed position', () => core.rows.clear(), 'none'],
      [
        'a clear',
        () => {
          core.rows.clear();
          core.generation++;
        },
        'none',
      ],
      [
        'a clear with a new view at the old position',
        () => {
          core.generation++;
          core.put('alice', 10);
        },
        10,
      ],
    ];
    it.each(others)('%s, on the next visit', async (_name, write, expected) => {
      await failedAt60();
      core.now += 60_000;
      write();
      expect(await (await openPage()).open()).toBe(expected);
      expect(kept()).toEqual([]);
    });
    it.each(others)('%s, while the page is open', async (_name, write, expected) => {
      await failedAt60();
      core.now += 3_000;
      write();
      const row = structuredClone(core.row());
      await pass(200_000);
      expect(core.row()).toEqual(row);
      expect(await (await openPage()).open()).toBe(expected);
    });
  });

  it('sends the position of this device when the other device wrote before it', async () => {
    const page = await openPage();
    core.put('alice', 2);
    await page.open();
    core.put('alice', 90);
    await pass(5_000);
    await page.save(50);
    await pass(15_000);
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    expect(await (await openPage()).open()).toBe(60);
  });

  it.each([-6, 6])('does not need a right clock (%i hours off)', async (hours) => {
    vi.setSystemTime(core.now + hours * 3_600_000);
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    expect(await (await openPage()).open()).toBe(60);
    core.put('alice', 90);
    expect(await (await openPage()).open()).toBe(90);
  });

  it('keeps the newer position when an earlier save is accepted after it failed', async () => {
    const page = await watched();
    let release!: () => void;
    vi.mocked(fetch).mockImplementationOnce(async (input) => {
      const request = (input as Request).clone();
      await new Promise<void>((resolve) => (release = resolve));
      return serve(request);
    });
    const slow = page.save(45);
    await pass(0);
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    release();
    await slow;
    expect(core.row()?.positionMs).toBe(45_000);
    expect(await (await openPage()).open()).toBe(60);
  });

  describe('when an older save fails after a newer one was accepted', () => {
    const olderFailsLast = async () => {
      const page = await watched();
      let fail!: (error: Error) => void;
      vi.mocked(fetch).mockImplementationOnce(
        () => new Promise((_resolve, reject) => (fail = reject))
      );
      const hanging = page.save(45);
      await pass(15_000);
      await page.save(60);
      await pass(5_000);
      fail(new TypeError('Failed to fetch'));
      await hanging;
      expect(core.row()?.positionMs).toBe(60_000);
    };
    it('leaves the server alone', async () => {
      await olderFailsLast();
      await pass(200_000);
      expect(core.row()?.positionMs).toBe(60_000);
    });
    it('starts the next visit at the newer one', async () => {
      await olderFailsLast();
      expect(await (await openPage()).open()).toBe(60);
    });
  });

  it('lets a second tab win when it saved later', async () => {
    const first = await watched();
    core.fail = 502;
    await first.save(60);
    core.fail = undefined;
    const second = await openPage();
    await second.open();
    core.now += 5_000;
    await second.save(100);
    await pass(200_000);
    expect(core.row()?.positionMs).toBe(100_000);
    expect(await (await openPage()).open()).toBe(100);
  });

  // Its last save failed at 60, or was only resent. A page can stay open for hours after that.
  it('starts there when the page was left long after the failed save', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    await pass(3_600_000);
    await page.leave(60);
    expect(core.row()?.positionMs).toBe(10_000);
    expect(await (await openPage()).open()).toBe(60);
  });

  it('leaves a newer position alone that a merged scene has under its old name', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    core.now += 3_000;
    core.merged = {
      positionMs: 90_000,
      durationMs: 180_000,
      updatedAt: new Date(core.now).toISOString(),
    };
    await pass(200_000);
    expect(core.row()?.positionMs).toBe(10_000);
    expect(await (await openPage()).open()).toBe(90);
  });

  it('does not bring back a scene removed from Continue Watching', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    core.row()!.hiddenAt = new Date(core.now).toISOString();
    await pass(200_000);
    await page.leave(60);
    expect(await (await openPage()).open()).toBe(60);
    expect(core.row()?.hiddenAt).toBeTruthy();
  });

  describe('accounts', () => {
    const aliceFails = async () => {
      const page = await watched();
      core.fail = 502;
      await page.save(60);
      core.fail = undefined;
      return page;
    };

    it('is removed at sign-out: nothing for the next one, nothing sent', async () => {
      const page = await aliceFails();
      core.put('bob', 10);
      page.signOut();
      expect(kept()).toEqual([]);
      core.user = 'bob';
      await page.observe();
      await pass(200_000);
      expect(core.row('bob')?.positionMs).toBe(10_000);
      expect(core.row()?.positionMs).toBe(10_000);
      expect(await (await openPage()).open()).toBe(10);
      core.user = 'alice';
      expect(await (await openPage()).open()).toBe(10);
    });

    it('is removed when another account signs out', async () => {
      await aliceFails();
      core.user = 'bob';
      const bob = await openPage();
      expect(kept()).toEqual([SCENE]);
      bob.signOut();
      expect(kept()).toEqual([]);
    });

    // A restart of the server ends the built-in administrator's session.
    it('stays when the page is told that its session expired', async () => {
      const submitLogout = vi.fn();
      vi.doMock('../../../platform/auth/logout', () => ({ submitLogout }));
      const page = await aliceFails();
      const { installSessionExpiryFetchGuard } =
        await import('../../../platform/auth/sessionExpiry');
      vi.mocked(fetch).mockImplementation(
        async () =>
          new Response(null, { status: 401, headers: { 'X-Velvet-Session-Expired': 'true' } })
      );
      const removeGuard = installSessionExpiryFetchGuard();
      try {
        await page.save(75);
        await vi.waitFor(() => expect(submitLogout).toHaveBeenCalledOnce());
      } finally {
        removeGuard();
        vi.doUnmock('../../../platform/auth/logout');
      }
      expect(core.row()?.positionMs).toBe(10_000);
      vi.mocked(fetch).mockImplementation(serve);
      expect(await (await openPage()).open()).toBe(75);
    });

    it('stays with its account when the session ends without a sign-out', async () => {
      await aliceFails();
      core.rows.set('bob/scene-1', { ...core.row()! });
      core.user = 'bob';
      const bob = await openPage();
      expect(await bob.open()).toBe(10);
      await pass(200_000);
      expect(core.row('bob')?.positionMs).toBe(10_000);
      core.user = 'alice';
      expect(await (await openPage()).open()).toBe(60);
    });

    it('keeps nothing for a session without an account', async () => {
      core.user = null;
      const page = await openPage();
      core.fail = 502;
      await page.save(60);
      expect(kept()).toEqual([]);
    });
  });

  // Core answers the same when sync is off and when only the plugin is down.
  it('keeps nothing, and drops what it kept, once the server holds no user data', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    expect(kept()).toEqual([SCENE]);
    core.fail = 'unavailable';
    await page.save(75);
    expect(kept()).toEqual([]);
    await pass(200_000);
    expect(core.requests.filter((request) => request.includes('account-sync'))).toEqual([]);
  });

  it('keeps nothing with sync off, and starts from this browser as before', async () => {
    core.consent = false;
    const page = await openPage();
    await page.open();
    await page.save(60);
    expect(kept()).toEqual([]);
    expect(await (await openPage()).open()).toBe(60);
  });

  it('is not used after a clear, wherever it was made', async () => {
    const page = await watched();
    await failOnce(page, 60);
    core.generation++;
    // A new view at the very same position and time.
    expect(await (await openPage()).open()).toBe(10);
    expect(kept()).toEqual([]);
  });

  it('is removed by a clear in this browser', async () => {
    const page = await watched();
    await failOnce(page, 60);
    await page.clearHere();
    expect(kept()).toEqual([]);
    expect(await (await openPage()).open()).toBe(10);
  });

  describe('a clear in this browser while a save is on its way', () => {
    const clearedDuringASave = async () => {
      const page = await watched();
      let fail!: (error: Error) => void;
      vi.mocked(fetch).mockImplementationOnce(
        () => new Promise((_resolve, reject) => (fail = reject))
      );
      const saving = page.save(60);
      await pass(100);
      core.rows.clear();
      core.generation++;
      await page.clearHere();
      await page.generations.readClearGenerations();
      expect(kept()).toEqual([]);
      return {
        page,
        failNow: () => {
          fail(new TypeError('Failed to fetch'));
          return saving;
        },
      };
    };

    it('does not store the position again', async () => {
      const { failNow } = await clearedDuringASave();
      await failNow();
      expect(kept()).toEqual([]);
    });

    it('leaves what a later save has kept', async () => {
      const { page, failNow } = await clearedDuringASave();
      // The player goes on: one save is accepted, the next is lost.
      await page.save(65);
      await pass(15_000);
      await failOnce(page, 70);
      await failNow();
      expect(kept()).toEqual([SCENE]);
      expect(await (await openPage()).open()).toBe(70);
    });
  });

  it('knows the position the server accepted, however many saves are lost around it', async () => {
    const page = await watched();
    // Only the saves fail; the server still says that it holds user data.
    const lose = (on: boolean) =>
      vi
        .mocked(fetch)
        .mockImplementation(async (input, init) =>
          on && input instanceof Request && input.method === 'PUT'
            ? refuse(502)
            : serve(input, init)
        );
    lose(true);
    await page.save(20);
    await pass(5_000);
    lose(false);
    await page.save(30);
    lose(true);
    for (let index = 1; index <= 25; index++) {
      await pass(10_000);
      await page.save(30 + index);
    }
    lose(false);
    expect(core.row()?.positionMs).toBe(30_000);
    expect(await (await openPage()).open()).toBe(55);
  });

  it('keeps at most 20 scenes and none older than 14 days', async () => {
    const page = await openPage();
    core.fail = undefined;
    for (let index = 0; index < 23; index++) {
      const scene = `scene-${index}`;
      core.put('alice', 10, scene);
      await page.open(scene);
      core.fail = 502;
      await page.save(60, scene);
      core.fail = undefined;
      await pass(10);
    }
    expect(kept()).toHaveLength(page.unsent.UNSENT_RESUME_LIMIT);
    expect(kept()).not.toContain('scene-0');
    expect(await (await openPage()).open('scene-22')).toBe(60);
    vi.setSystemTime(Date.now() + page.unsent.UNSENT_RESUME_MAX_AGE_MS + 1_000);
    expect(await (await openPage()).open('scene-21')).toBe(10);
  });

  it('keeps none that a clock far ahead has dated', async () => {
    const page = await watched();
    const now = Date.now();
    vi.setSystemTime(now + 400 * 24 * 3_600_000);
    await failOnce(page, 60);
    vi.setSystemTime(now);
    await openPage();
    expect(kept()).toEqual([]);
  });

  it.each(['blocked', 'full', 'damaged'])('plays on as before with %s storage', async (kind) => {
    const page = await watched();
    const { getItem, setItem } = Storage.prototype;
    const isOurs = (key: string) => key.startsWith('unsentResume');
    const failed = () => new DOMException('No storage', 'QuotaExceededError');
    vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (this: Storage, key, value) {
      if (isOurs(key) && kind !== 'damaged') throw failed();
      setItem.call(this, key, value);
    });
    vi.spyOn(Storage.prototype, 'getItem').mockImplementation(function (this: Storage, key) {
      if (isOurs(key) && kind === 'blocked') throw failed();
      return isOurs(key) && kind === 'damaged'
        ? '{"scene-1":{"server":7}'
        : getItem.call(this, key);
    });
    core.fail = 502;
    await expect(page.save(60)).resolves.toBeUndefined();
    core.fail = undefined;
    expect(await page.open()).toBe(10);
    await page.save(70);
    expect(core.row()?.positionMs).toBe(70_000);
  });

  it('waits for this module only with the scene that a closed page left', async () => {
    const page = await watched();
    core.put('alice', 30, 'scene-10');
    // The tab is closed while it plays: the save arrives, but its answer does not.
    vi.mocked(fetch).mockImplementationOnce(async (...request) => {
      await serve(...request);
      return new Promise(() => undefined);
    });
    void page.save(60);
    await pass(0);
    expect(core.row()?.positionMs).toBe(60_000);
    expect(kept()).toEqual([SCENE]);

    vi.doMock('../unsentResume', () => new Promise(() => undefined));
    vi.resetModules();
    const { readSceneResume } = await import('../scenePlayback');
    const opened = vi.fn();
    const open = (sceneId: string) =>
      readSceneResume({
        libraryId: LIBRARY,
        sceneId,
        signal: new AbortController().signal,
      }).then(opened);
    void open('scene-10');
    await pass(200);
    expect(opened).toHaveBeenCalledWith(expect.objectContaining({ seconds: 30 }));
    opened.mockClear();
    void open(SCENE);
    await pass(200);
    expect(opened).not.toHaveBeenCalled();
    await pass(1_500);
    expect(opened).toHaveBeenCalledWith(expect.objectContaining({ seconds: 60 }));
    vi.doUnmock('../unsentResume');
  });

  it('never waits for this module when nothing is kept', async () => {
    const page = await openPage();
    core.put('alice', 30);
    vi.doMock('../unsentResume', () => new Promise(() => undefined));
    vi.resetModules();
    const { readSceneResume } = await import('../scenePlayback');
    const read = (coreOnly: boolean) =>
      readSceneResume({
        libraryId: LIBRARY,
        sceneId: SCENE,
        signal: new AbortController().signal,
        coreOnly,
      });
    const asked = performance.now();
    expect(await read(false)).toMatchObject({ seconds: 30 });
    expect(performance.now() - asked).toBeLessThan(500);
    localStorage.setItem('unsentResume.account.x', '{}');
    expect(await read(true)).toMatchObject({ seconds: 30 });
    vi.doUnmock('../unsentResume');
    expect(page).toBeDefined();
  });

  // Every order in which overlapping saves can begin, reach the server and be answered. The
  // server keeps what it stored last; the page hears answers in any order, or none that is true.
  describe('overlapping saves', () => {
    type Kind = 'answered' | 'answer lost' | 'stored late' | 'never stored' | 'refused';
    type Step = 'begin' | 'store' | 'accept' | 'fail' | 'refuse';
    const steps: Record<Kind, Step[]> = {
      answered: ['begin', 'store', 'accept'],
      // The server stored it, and the page saw an error, before or after that.
      'answer lost': ['begin', 'store', 'fail'],
      'stored late': ['begin', 'fail', 'store'],
      'never stored': ['begin', 'fail'],
      refused: ['begin', 'refuse'],
    };
    const kinds = Object.keys(steps) as Kind[];
    type Event = { save: number; step: Step };
    // Saves begin in their order; everything else interleaves freely.
    const orders = (saves: Kind[]): Event[][] => {
      const found: Event[][] = [];
      const walk = (at: number[], done: Event[]) => {
        if (at.every((step, save) => step === steps[saves[save]].length)) found.push(done);
        at.forEach((step, save) => {
          if (step === steps[saves[save]].length) return;
          if (step === 0 && save > 0 && at[save - 1] === 0) return;
          walk(
            at.map((other, index) => (index === save ? other + 1 : other)),
            [...done, { save, step: steps[saves[save]][step] }]
          );
        });
      };
      walk(
        saves.map(() => 0),
        []
      );
      return found;
    };
    const combinations = (count: number): Kind[][] =>
      count === 0
        ? [[]]
        : combinations(count - 1).flatMap((rest) => kinds.map((k) => [...rest, k]));

    const spell = (order: Event[], positions: number[]) =>
      order.map(({ save, step }) => `${step} ${positions[save]}`).join(', ');

    const load = async () => {
      const page = await openPage();
      const { captureAccount, observeOfflineAccount } =
        await import('../../user-data/accountState');
      const { VelvetSdkError } = await import('../../../platform/velvet/sdkTransport');
      const { client } = await import('../../../platform/velvet/generated/client.gen');
      const { subject } = captureAccount();
      const visit = () => {
        const row = core.row();
        return page.unsent.newerUnsentResume(
          captureAccount(),
          LIBRARY,
          SCENE,
          row ? { ...row } : null
        );
      };
      return {
        ...page,
        visit,
        // Another page load: what this page knew is gone, what the browser kept is not.
        reopen: async () => {
          observeOfflineAccount(null);
          observeOfflineAccount(subject, pinOf('alice'));
          await page.generations.readClearGenerations();
        },
        begin: (seconds: number) =>
          page.unsent.noteResumeSave(captureAccount(), LIBRARY, SCENE, {
            positionMs: seconds * 1000,
            durationMs: DURATION * 1000,
          }),
        refusal: () => new VelvetSdkError('Busy', 'rate_limited', { status: 429, method: 'PUT' }),
        // Any answer tells the page the server's time.
        tick: () => client.get({ url: '/auth/user' }),
      };
    };
    type Page = Awaited<ReturnType<typeof load>>;

    const play = async (page: Page, order: Event[], positions: number[]) => {
      localStorage.removeItem(unsentKey());
      core.rows.clear();
      core.put('alice', 20);
      await page.reopen();
      await page.visit();
      const saves: ReturnType<Page['begin']>[] = [];
      for (const { save, step } of order) {
        vi.setSystemTime(Date.now() + 700);
        core.now += 700;
        await page.tick();
        if (step === 'begin') saves[save] = page.begin(positions[save]);
        if (step === 'store') core.put('alice', positions[save]);
        if (step === 'accept') saves[save]('saved');
        if (step === 'fail') saves[save]('failed', new TypeError('Failed to fetch'));
        if (step === 'refuse') saves[save]('failed', page.refusal());
      }
    };

    it.each([
      { count: 2, positions: [45, 60] },
      { count: 2, positions: [60, 45] },
      { count: 3, positions: [45, 60, 75] },
      { count: 3, positions: [75, 45, 60] },
    ])(
      'ends at the newest attempt: $count saves at $positions',
      async ({ count, positions }) => {
        const page = await load();
        const newest = positions[count - 1];
        const wrong: string[] = [];
        let played = 0;
        for (const saves of combinations(count))
          for (const order of orders(saves)) {
            played++;
            await play(page, order, positions);
            await page.reopen();
            const start = (await page.visit()) ?? core.row()!.positionMs / 1000;
            if (start !== newest) wrong.push(`next visit ${start}: ${spell(order, positions)}`);
          }
        expect(wrong.slice(0, 12)).toEqual([]);
        // Every order was played: this guards the generator, not the module.
        expect(played).toBe(count === 2 ? 162 : 13_980);
      },
      60_000
    );

    const two = combinations(2).flatMap((saves) => orders(saves));

    it.each([5, 45, 60, 90])(
      'leaves a later write of another device alone (%i s)',
      async (other) => {
        const page = await load();
        const positions = [45, 60];
        const wrong: string[] = [];
        for (const order of two) {
          await play(page, order, positions);
          // Later than a save that failed here can still arrive.
          await pass(12_000);
          core.put('alice', other);
          await page.reopen();
          const start = await page.visit();
          if (start !== undefined) wrong.push(`next visit ${start}: ${spell(order, positions)}`);
        }
        expect(wrong).toEqual([]);
      }
    );

    it('never goes back behind the other tab', async () => {
      const tabs = [await load(), await load()];
      const positions = [45, 60];
      const wrong: string[] = [];
      for (const order of two)
        for (const swapped of [false, true]) {
          localStorage.removeItem(unsentKey());
          core.rows.clear();
          core.put('alice', 20);
          for (const tab of tabs) {
            await tab.reopen();
            await tab.visit();
          }
          const saves: ReturnType<Page['begin']>[] = [];
          for (const { save, step } of order) {
            vi.setSystemTime(Date.now() + 700);
            core.now += 700;
            for (const tab of tabs) await tab.tick();
            const tab = tabs[swapped ? 1 - save : save];
            if (step === 'begin') saves[save] = tab.begin(positions[save]);
            if (step === 'store') core.put('alice', positions[save]);
            if (step === 'accept') saves[save]('saved');
            if (step === 'fail') saves[save]('failed', new TypeError('Failed to fetch'));
            if (step === 'refuse') saves[save]('failed', tab.refusal());
          }
          const before = core.row()!.positionMs / 1000;
          await pass(130_000);
          const now = core.row()!.positionMs / 1000;
          // Each tab knows only its own saves. What it changes, it changes to the later one.
          if (now !== before && now !== positions[1])
            wrong.push(`server ${before} to ${now}: ${spell(order, positions)}`);
          await tabs[0].reopen();
          const start = await tabs[0].visit();
          if (start !== undefined && start !== positions[1])
            wrong.push(`next visit ${start}, server ${now}: ${spell(order, positions)}`);
        }
      expect(wrong).toEqual([]);
    });
  });
});
