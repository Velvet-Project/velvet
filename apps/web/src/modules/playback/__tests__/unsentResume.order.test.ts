import { describe, expect, it, vi } from 'vitest';

import {
  core,
  kept,
  LIBRARY,
  openPage,
  pass,
  passAlone,
  passUntil,
  refuse,
  SCENE,
  serve,
  unsentKey,
  useResumeServer,
  watched,
} from './resumeServer';

describe('a position is never put over a newer one', () => {
  useResumeServer();
  const HOUR = 3_600_000;
  const failAt = async (page: Awaited<ReturnType<typeof openPage>>, seconds: number) => {
    core.fail = 502;
    await page.save(seconds);
    core.fail = undefined;
  };
  const failedAt = async (seconds: number) => {
    const page = await watched();
    await failAt(page, seconds);
    return page;
  };

  const slowPut = (ms: number, lost = false) => {
    const real = vi.mocked(fetch).getMockImplementation()!;
    let used = false;
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const request = input as Request;
      if (!used && request.method === 'PUT') {
        used = true;
        await new Promise((r) => setTimeout(r, ms));
        const response = await real(input, init);
        if (lost) throw new TypeError('Failed to fetch');
        return response;
      }
      return real(input, init);
    });
  };
  it.each([true, false])(
    'reopened in the same page while its last save is on its way (answer lost: %s)',
    async (lost) => {
      const page = await watched();
      slowPut(2_000, lost);
      const saving = page.save(100);
      await pass(100);
      // The page knows better than this read.
      expect(await page.openOwn()).toBe(100);
      await pass(3_000);
      await saving;
      expect(core.row()?.positionMs).toBe(100_000);
      expect(await (await openPage()).openOwn()).toBe(100);
    }
  );

  it('forgets its own position when it reopens at a later one of another device', async () => {
    const page = await watched();
    slowPut(3_000, true);
    const saving = page.save(60);
    await pass(100);
    core.put('alice', 90);
    expect(await page.openOwn()).toBe(90);
    // It fails only now, and is over.
    await pass(4_000);
    await saving;
    expect(kept()).toEqual([]);
  });

  it('gives way to a clear, also when the old position is saved again at once', async () => {
    const page = await watched();
    // The server has 60 within the time of this page's own save there.
    core.fail = undefined;
    await page.save(60);
    core.fail = 502;
    await page.save(75);
    core.fail = undefined;
    const keptKey = unsentKey();
    const keptEntry = localStorage.getItem(keptKey)!;
    core.rows.clear();
    core.generation++;
    core.put('alice', 60);
    const next = await openPage();
    // As when the clear is not known to this browser before the read.
    localStorage.setItem(unsentKey() || keptKey, keptEntry);
    expect(await next.openOwn()).toBe(60);
  });

  it('a tab with an older failed save gives way to the later one of another tab', async () => {
    const one = await failedAt(60);
    const two = await openPage();
    expect(await two.openOwn()).toBe(60);
    await pass(5_000);
    await failAt(two, 100);
    await one.leave(60);
    expect(await (await openPage()).openOwn()).toBe(100);
  });

  it('keeps nothing in a Ghost session, and sends nothing kept before it', async () => {
    const page = await failedAt(60);
    localStorage.setItem('sessionMode', 'ghost');
    const before = [localStorage.getItem(unsentKey()), core.requests.length];
    await page.save(80);
    await page.leave(85);
    await pass(200_000);
    expect(localStorage.getItem(unsentKey())).toBe(before[0]);
    expect(core.requests.slice(before[1] as number).filter((r) => !r.startsWith('GET'))).toEqual(
      []
    );
  });

  it('goes on from another device in the same page: a later failed save counts', async () => {
    const page = await failedAt(60);
    await pass(3_000);
    core.put('alice', 90);
    expect(await page.openOwn()).toBe(90);
    await failAt(page, 95);
    expect(await (await openPage()).openOwn()).toBe(95);
  });

  it('goes on from what another tab kept: a later failed save counts', async () => {
    const one = await failedAt(60);
    const two = await openPage();
    expect(await two.openOwn()).toBe(60);
    await two.save(70);
    await pass(5_000);
    await failAt(two, 100);
    expect(await one.openOwn()).toBe(100);
    await failAt(one, 110);
    expect(await (await openPage()).openOwn()).toBe(110);
  });

  it('keeps a later position although the clock was set back', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    vi.setSystemTime(Date.now() - 2 * HOUR);
    await page.save(75);
    core.fail = undefined;
    expect(await (await openPage()).open()).toBe(75);
  });

  it('starts at the server position when the comparison takes too long', async () => {
    const page = await watched();
    core.fail = 502;
    await page.save(60);
    core.fail = undefined;
    vi.doMock('../unsentResume', () => new Promise(() => undefined));
    vi.resetModules();
    try {
      const { readSceneResume } = await import('../scenePlayback');
      const signal = new AbortController().signal;
      let resume: unknown;
      void readSceneResume({ libraryId: LIBRARY, sceneId: SCENE, signal }).then((read) => {
        resume = read;
      });
      await pass(1_000);
      expect(resume).toBeUndefined();
      await pass(1_000);
      expect(resume).toMatchObject({ seconds: 10 });
    } finally {
      vi.doUnmock('../unsentResume');
    }
  });
});

// Tabs of one browser, another device, and requests that are refused, lost, late or slow, in random
// order. Every position is used once, so a stored one tells when it was watched.
describe('random visits', () => {
  useResumeServer({ ownTime: true });
  const START = Date.parse('2026-12-26T12:00:00.400Z');
  const realSetTimeout = globalThis.setTimeout;
  const FATES = ['refused', 'refused', 'lost', 'answerLost', 'late', 'slowIn', 'slowOut'] as const;
  type Fate = 'ok' | (typeof FATES)[number];
  type Page = Awaited<ReturnType<typeof openPage>>;
  interface Tab {
    page: Page;
    at?: number;
    played?: boolean;
  }

  const visit = async (
    seed: number,
    tabCount: number,
    blocks: boolean,
    keeps = true,
    slow = false
  ) => {
    let state = (seed * 2654435761) >>> 0 || 1;
    const random = () => {
      state = (state ^ (state << 13)) >>> 0;
      state ^= state >>> 17;
      state = (state ^ (state << 5)) >>> 0;
      return state / 2 ** 32;
    };
    const pick = <T>(list: readonly T[]): T => list[Math.floor(random() * list.length)];
    // Pages of an earlier run must not hear this one's events.
    const added: [EventTarget, string, EventListenerOrEventListenerObject][] = [];
    const add = EventTarget.prototype.addEventListener;
    const listening = vi
      .spyOn(EventTarget.prototype, 'addEventListener')
      .mockImplementation(function (this: EventTarget, type, listener, options) {
        if ((this === window || this === document) && listener) added.push([this, type, listener]);
        return add.call(this, type, listener, options);
      });
    let blocked = false;
    const { setItem } = Storage.prototype;
    const storing = vi.spyOn(Storage.prototype, 'setItem').mockImplementation(function (
      this: Storage,
      key,
      value
    ) {
      if (blocked) throw new DOMException('Full', 'QuotaExceededError');
      setItem.call(this, key, value);
    });
    localStorage.clear();
    core.rows.clear();
    core.now = START;
    vi.setSystemTime(START);

    const log: string[] = [];
    const wrong: string[] = [];
    let ahead = 0;
    const say = (what: string) => log.push(`${Math.round(core.now / 1000) % 100_000} ${what}`);
    const fail = (what: string) => wrong.push(`seed ${seed}: ${what}\n  ${log.join('\n  ')}`);
    const watchedAt = new Map<number, number>();
    const slots = Array.from({ length: 550 }, (_, index) => 1_000 + index * 300);
    const fresh = () => {
      const [position] = slots.splice(Math.floor(random() * slots.length), 1);
      watchedAt.set(position, watchedAt.size + 1);
      return position;
    };
    const ageOf = (position: number | undefined) => watchedAt.get(position ?? -1) ?? 0;
    const stored = () => ageOf(core.row()?.positionMs);

    let fate: Fate = 'ok';
    // Everything fails, also the question whether the server holds user data.
    let outage = false;
    const writes: string[] = [];
    const respond: typeof fetch = async (input, init) => {
      if (!(input instanceof Request) || input.method === 'GET')
        return outage ? refuse(502) : serve(input, init);
      const { pathname } = new URL(input.url);
      writes.push(`${input.method} ${pathname} ${input.keepalive} ${await input.clone().text()}`);
      if (!pathname.endsWith('/resume')) return serve(input, init);
      const now = fate;
      const wait = 200 + Math.floor(random() * 6_000);
      const later = () => new Promise((resolve) => setTimeout(resolve, wait));
      say(`save: ${now}`);
      if (now === 'refused') return refuse(pick([429, 502, 503, 400]));
      if (now === 'answerLost') await serve(input.clone());
      if (now === 'late') void later().then(() => serve(input.clone()));
      if (now === 'lost' || now === 'answerLost' || now === 'late')
        throw new TypeError('Failed to fetch');
      if (now === 'slowIn') await later();
      const response = await serve(input.clone());
      if (now === 'slowOut') await later();
      return response;
    };
    vi.mocked(fetch).mockImplementation(respond);

    const load = async () => {
      const page = await openPage({ keeps });
      await vi.dynamicImportSettled();
      return page;
    };
    const open = async (tab: Tab) => {
      const had = stored();
      const opened = await passUntil(tab.page.openOwn());
      const ownCopy = typeof opened === 'object';
      const start = ownCopy ? opened.ownCopy : opened;
      tab.at = typeof start === 'number' ? Math.round(start * 1000) : undefined;
      if (ageOf(tab.at) > had) ahead++;
      tab.played = false;
      // Main's own rule, with and without this change: it says nothing about the kept position.
      if (ownCopy) return say(`opened at this browser's own copy, #${ageOf(tab.at)}`);
      say(`opened at #${ageOf(tab.at)}, the server had #${had}`);
      if (ageOf(tab.at) < had) fail(`opened at #${ageOf(tab.at)}, behind #${had}`);
    };
    core.put('alice', fresh() / 1000);
    const tabs: Tab[] = [];
    for (let index = 0; index < tabCount; index++) {
      tabs.push({ page: await load() });
      await open(tabs[index]);
    }
    for (let step = 0; step < 22; step++) {
      // A slow machine: real time goes by while the app is still busy.
      if (slow) await new Promise((resolve) => realSetTimeout(resolve, 25));
      const tab = pick(tabs);
      const name = `tab ${tabs.indexOf(tab)}`;
      fate = outage ? 'refused' : random() < 0.3 ? 'ok' : pick(FATES);
      const what = random();
      if (what < 0.38) {
        tab.at = fresh();
        tab.played = true;
        say(`${name} watches #${ageOf(tab.at)}`);
        void tab.page.save(tab.at / 1000);
      } else if (what < 0.52 && tab.at !== undefined && tab.played) {
        if (random() < 0.3) tab.at = fresh();
        say(`${name} is hidden at #${ageOf(tab.at)}`);
        void tab.page.leave(tab.at / 1000);
      } else if (what < 0.62) {
        const position = fresh();
        core.put('alice', position / 1000);
        say(`another device stores #${ageOf(position)}`);
      } else if (what < 0.7) {
        say('a tab is shown');
        document.dispatchEvent(new Event('visibilitychange'));
      } else if (what < 0.8 && !outage) {
        say(`${name} opens the scene again`);
        await open(tab);
      } else if (what < 0.84) {
        say("this device's clock jumps");
        vi.setSystemTime(Date.now() + (random() - 0.5) * 36_000_000);
      } else if (what < 0.87 && blocks) {
        blocked = !blocked;
        say(`storage is ${blocked ? 'full' : 'free'}`);
      } else if (what > 0.94) {
        outage = !outage;
        say(`the server is ${outage ? 'down' : 'back'}`);
      }
      await passAlone(pick([0, 50, 1_100, 4_300, 16_000, 25_000]));
    }
    fate = 'ok';
    outage = blocked = false;
    await passAlone(130_000);
    await open({ page: await load() });
    storing.mockRestore();
    listening.mockRestore();
    for (const [target, type, listener] of added) target.removeEventListener(type, listener);
    vi.clearAllTimers();
    return { wrong, writes, ahead, log };
  };

  // Here the clock jumps right after a save: on a slow machine the app's own short wait ended before
  // the jump, and with it the time for which a server answer is used again.
  it.each([true, false])('are the same on a slow machine (positions kept: %s)', async (keeps) => {
    const quick = await visit(15, 1, false, keeps);
    const slow = await visit(15, 1, false, keeps, true);
    expect(slow.log).toEqual(quick.log);
    expect(slow.writes).toEqual(quick.writes);
  });

  it.each([
    { tabs: 1, blocks: false },
    { tabs: 2, blocks: false },
    { tabs: 1, blocks: true },
    { tabs: 2, blocks: true },
    { tabs: 3, blocks: true },
  ])(
    'never start behind the server, and send what is sent without it: $tabs tabs, storage blocked at times: $blocks',
    async ({ tabs, blocks }) => {
      const first = Number(process.env.RESUME_SEED ?? 1);
      const runs = Number(process.env.RESUME_RUNS ?? 25);
      const wrong: string[] = [];
      let ahead = 0;
      for (let seed = first; seed < first + runs; seed++) {
        const keeping = await visit(seed, tabs, blocks);
        const plain = await visit(seed, tabs, blocks, false);
        expect(keeping.writes, `seed ${seed}`).toEqual(plain.writes);
        wrong.push(...keeping.wrong);
        ahead += keeping.ahead - plain.ahead;
      }
      expect(wrong.length, wrong.sort((a, b) => a.length - b.length)[0]).toBe(0);
      expect(ahead).toBeGreaterThan(0);
    },
    600_000
  );
});
