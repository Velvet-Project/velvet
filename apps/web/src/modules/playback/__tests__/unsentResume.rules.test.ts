import { describe, expect, it, vi } from 'vitest';

import {
  core,
  kept,
  LIBRARY,
  openPage,
  pass,
  refuse,
  SCENE,
  serve,
  unsentKey,
  useResumeServer,
  watched,
} from './resumeServer';

type Page = Awaited<ReturnType<typeof openPage>>;
const next = async () => (await openPage()).openOwn();
const failAt = async (page: Page, seconds: number, how: typeof core.fail = 502) => {
  core.fail = how;
  await page.save(seconds);
  core.fail = undefined;
};
/** Every save of the page fails, and nothing else does. */
const savesFail = (how: 429 | 502, stored = false) =>
  vi.mocked(fetch).mockImplementation(async (input, init) => {
    if (!(input instanceof Request) || input.method !== 'PUT') return serve(input, init);
    if (stored) await serve(input.clone());
    return refuse(how);
  });
const works = () => vi.mocked(fetch).mockImplementation(serve);

describe('an outage of the whole server', () => {
  useResumeServer();
  // The page asks every 30 seconds whether the server holds user data. Then that fails as well.
  it.each([
    { good: 20, bad: 1, how: 'network' },
    { good: 60, bad: 1, how: 502 },
    { good: 60, bad: 1, how: 429 },
    { good: 6, bad: 6, how: 'network' },
    { good: 60, bad: 6, how: 502 },
    { good: 10, bad: 60, how: 'network' },
    { good: 10, bad: 60, how: 502 },
  ] as const)(
    'starts where the page was left: $good good saves, then $bad failing ($how)',
    async ({ good, bad, how }) => {
      core.put('alice', 2);
      const page = await openPage();
      await page.open();
      let at = 2;
      const play = async (saves: number) => {
        for (let save = 0; save < saves; save++) {
          await pass(10_000);
          await page.save(++at);
        }
      };
      await play(good);
      const accepted = core.row()!.positionMs / 1000;
      expect(accepted).toBe(at);
      core.fail = how;
      if (how === 'network') core.failLookup = how;
      await play(bad);
      await page.leave(at + 0.5);
      await pass(50);
      core.fail = core.failLookup = undefined;
      expect(core.row()!.positionMs / 1000).toBe(accepted);
      expect(await next()).toBe(at + 0.5);
    }
  );

  it('keeps nothing once the server answers that it holds no user data', async () => {
    const page = await watched();
    await failAt(page, 60);
    core.consent = false;
    await pass(31_000);
    await page.save(75);
    expect(kept()).toEqual([]);
  });

  it.each([19, 22, 40])('compares with what the server had before %i lost saves', async (lost) => {
    const page = await watched();
    savesFail(502);
    for (let save = 1; save <= lost; save++) {
      await pass(10_000);
      await page.save(10 + save);
    }
    works();
    const { servers } = JSON.parse(localStorage.getItem(unsentKey())!)[SCENE];
    expect(servers.length).toBeLessThanOrEqual(20);
    expect(await next()).toBe(10 + lost);
  });
});

describe('a private play', () => {
  useResumeServer();
  const saveFails = async (page: Page) => {
    await page.save(50);
    await failAt(page, 60);
    await page.leave(65);
    expect(kept()).toEqual([]);
  };

  it('keeps nothing after it is turned off while the player is open', async () => {
    core.put('alice', 2);
    localStorage.setItem('sessionMode', 'ghost');
    const page = await openPage();
    await page.open();
    await page.save(40);
    page.setSessionMode('local');
    await saveFails(page);
  });

  it('keeps nothing when it was on for a moment between two saves', async () => {
    const page = await watched();
    page.setSessionMode('ghost');
    await pass(3_000);
    page.setSessionMode('local');
    await saveFails(page);
  });

  it('keeps nothing when another tab turned it on and off again', async () => {
    const page = await watched();
    window.dispatchEvent(new StorageEvent('storage', { key: 'sessionMode', newValue: 'ghost' }));
    await saveFails(page);
  });

  it('keeps nothing when the position is read again after it', async () => {
    core.put('alice', 2);
    localStorage.setItem('sessionMode', 'ghost');
    const page = await openPage();
    await page.open();
    page.setSessionMode('local');
    expect(await page.openOwn()).toBe(2);
    await saveFails(page);
  });

  it('leaves what was kept before it, and the next page keeps again', async () => {
    const page = await watched();
    await failAt(page, 60);
    page.setSessionMode('ghost');
    await page.save(80);
    page.setSessionMode('local');
    await failAt(page, 90);
    const later = await openPage();
    expect(await later.openOwn()).toBe(60);
    await failAt(later, 70);
    expect(await next()).toBe(70);
  });
});

describe('where the next visit starts', () => {
  useResumeServer();

  it('knows a save that was stored although it was answered with an error', async () => {
    const page = await watched();
    savesFail(502, true);
    await page.save(60);
    savesFail(429);
    await page.save(75);
    works();
    expect(core.row()?.positionMs).toBe(60_000);
    expect(await next()).toBe(75);
  });

  it('does not take the position of another device for a save that was refused', async () => {
    const page = await watched();
    savesFail(429);
    await page.save(60);
    core.put('alice', 60);
    await page.save(75);
    works();
    expect(await next()).toBe(60);
  });

  it('nor one that was stored before the own save there began', async () => {
    const page = await watched();
    core.put('alice', 60);
    await pass(5_000);
    savesFail(502);
    await page.save(60);
    await page.save(75);
    works();
    expect(await next()).toBe(60);
  });

  it('nor one stored minutes after an own save that was never answered', async () => {
    const page = await watched();
    vi.mocked(fetch).mockImplementation((input, init) =>
      input instanceof Request && input.method === 'PUT'
        ? new Promise(() => undefined)
        : serve(input, init)
    );
    void page.save(60);
    await pass(100);
    void page.save(75);
    await pass(180_000);
    works();
    core.put('alice', 60);
    expect(await next()).toBe(60);
  });

  it('nor one of another version of the scene', async () => {
    const page = await watched();
    await failAt(page, 60);
    core.row()!.durationMs = 90_000;
    expect(await next()).toBe(10);
  });

  it('is at the server without any position to compare with', async () => {
    const page = await openPage();
    expect(await page.openOwn()).toBe('none');
    await failAt(page, 60);
    expect(kept()).toEqual([]);
    expect(await next()).toBe('none');
  });

  it('is not changed by a read that arrives after playback has saved', async () => {
    const page = await watched();
    const { captureAccount } = await import('../../user-data/accountState');
    const row = { ...core.row()! };
    savesFail(502, true);
    await page.save(60);
    // The read was answered before that save, and nobody waited for its comparison.
    await page.unsent.newerUnsentResume(captureAccount(), LIBRARY, SCENE, row, () => true);
    savesFail(429);
    await page.save(75);
    works();
    expect(await next()).toBe(75);
  });

  it('knows a save that was on its way when the scene was opened again', async () => {
    const page = await watched();
    let end!: () => void;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      if (!(input instanceof Request) || input.method !== 'PUT') return serve(input, init);
      await new Promise<void>((resolve) => (end = resolve));
      await serve(input.clone());
      throw new TypeError('Failed to fetch');
    });
    const saving = page.save(100);
    await pass(100);
    expect(await page.openOwn()).toBe(100);
    end();
    await saving;
    savesFail(429);
    await page.save(110);
    works();
    expect(core.row()?.positionMs).toBe(100_000);
    expect(await next()).toBe(110);
  });

  it('keeps the later position of another tab when an earlier save of this one arrives', async () => {
    const one = await watched();
    const two = await openPage();
    await two.openOwn();
    let end!: () => void;
    vi.mocked(fetch).mockImplementationOnce(async (input, init) => {
      await new Promise<void>((resolve) => (end = resolve));
      return serve(input, init);
    });
    const saving = one.save(60);
    await pass(100);
    await failAt(two, 100);
    end();
    await saving;
    expect(JSON.parse(localStorage.getItem(unsentKey())!)[SCENE].positionMs).toBe(100_000);
  });
});

describe('whose position it is', () => {
  useResumeServer();

  it('ends with the account, also when a save of it is answered later', async () => {
    const page = await watched();
    let fail!: (error: Error) => void;
    vi.mocked(fetch).mockImplementationOnce(
      () => new Promise((_resolve, reject) => (fail = reject))
    );
    const saving = page.save(60);
    await pass(0);
    page.signOut();
    core.user = 'bob';
    core.put('bob', 10);
    await page.observe();
    fail(new TypeError('Failed to fetch'));
    await saving;
    const entriesOf = (scenePositions: number[]) =>
      Object.keys(localStorage)
        .filter((key) => key.startsWith('unsentResume'))
        .map((key) => JSON.parse(localStorage.getItem(key)!)[SCENE])
        .filter((entry) => scenePositions.includes(entry.positionMs / 1000));
    // Alice's went with her sign-out, and the late answer does not bring it back.
    expect(entriesOf([60])).toHaveLength(0);
    // Bob's next failed save knows nothing of what Alice's page had sent.
    await page.openOwn();
    await failAt(page, 20);
    const [entry] = entriesOf([20]);
    expect(entry.servers).toHaveLength(1);
  });

  it('is removed after 14 days, also when its account never comes back', async () => {
    const page = await watched();
    await failAt(page, 60);
    const alices = unsentKey();
    core.user = 'bob';
    vi.setSystemTime(Date.now() + 13 * 24 * 3_600_000);
    await openPage();
    expect(localStorage.getItem(alices)).not.toBeNull();
    vi.setSystemTime(Date.now() + 2 * 24 * 3_600_000);
    await openPage();
    expect(localStorage.getItem(alices)).toBeNull();
  });
});
