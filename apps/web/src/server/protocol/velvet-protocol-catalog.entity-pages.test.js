import { afterEach, describe, expect, it, vi } from 'vitest';

import { createVelvetProtocolCatalog } from './velvet-protocol-catalog.js';

const libraryId = '11111111-1111-4111-8111-111111111111';
const id = (number) => `00000000-0000-4000-8000-${String(number).padStart(12, '0')}`;
const numbers = (from, to) => Array.from({ length: to - from }, (_, index) => from + index);

/**
 * Core as the entity folder sees it: the entity names its oldest 200 scenes, markers included; the
 * scene list, oldest or newest first, has only the directly linked ones. `second` are the scenes of
 * another entity, id(950).
 */
function coreWith({ kind, scenes, markerOnly = [], mergedFrom = null, second = [] }) {
  const calls = [];
  let all = scenes;
  let broken = () => 0;
  const item = (number) => ({
    id: id(number),
    title: `Scene ${number}`,
    createdAt: '2026-01-02T03:04:05Z',
  });
  const headers = new Set();
  const fetchImpl = async (url, init) => {
    headers.add(JSON.stringify(init.headers));
    const { pathname, searchParams } = new URL(url);
    calls.push(`${pathname}?${searchParams}`);
    const answer = (body, status = 200) => new Response(JSON.stringify(body), { status });
    const failure = broken(calls.at(-1));
    if (failure) return answer({}, failure);
    const direct = all.filter((number) => !markerOnly.includes(number));
    if (pathname.includes('/entities/')) {
      const asked = pathname.split('/').pop();
      expect([id(900), id(950), mergedFrom]).toContain(asked);
      const own = asked === id(950) ? second : all;
      return answer({
        entity: { id: asked === id(950) ? asked : id(900), kind, name: 'Busy' },
        sceneCount: own.length,
        scenes: own.slice(0, 200).map(item),
      });
    }
    if (pathname.endsWith(`/libraries/${libraryId}/scenes`)) {
      // The list does not follow a merge.
      const entity = searchParams.get(`${kind}Id`);
      const linked = entity === id(900) ? direct : entity === id(950) ? second : [];
      const ordered = searchParams.get('direction') === 'asc' ? linked : linked.toReversed();
      // A cursor is the last scene of its page, as Core's is.
      const after = searchParams.get('cursor');
      // As Core refuses a cursor it cannot read.
      if (after && !/^\d+$/.test(after)) return answer({}, 400);
      const start = after ? ordered.findIndex((number) => number > Number(after)) : 0;
      const end = start + Number(searchParams.get('limit'));
      return answer({
        items: ordered.slice(start, end).map(item),
        total: linked.length,
        nextCursor: end < ordered.length ? String(ordered[end - 1]) : null,
      });
    }
    if (pathname.includes('/relationships/') || pathname.endsWith('/markers'))
      return answer({ items: [] });
    return answer({ ...item(Number(pathname.split('-').pop())), editions: [] });
  };
  const parent = { performer: 'PersonIds', studio: 'StudioIds', tag: 'GenreIds' }[kind];
  // A gateway of its own: what it remembers is not shared.
  const gateway = () => {
    const catalog = createVelvetProtocolCatalog({
      baseUrl: 'http://core',
      token: 'token',
      libraryId,
      fetchImpl,
    });
    return (StartIndex, Limit = 50, { entity = id(900), userId = 'viewer' } = {}) =>
      catalog.getProtocolLibraryItems({
        userId,
        query: {
          [parent]: `${kind}-${entity}`,
          StartIndex: String(StartIndex),
          Limit: String(Limit),
        },
      });
  };
  return {
    page: gateway(),
    gateway,
    calls,
    headers,
    // How many scene lists `work` asks Core for.
    lists: async (work) => {
      const before = calls.length;
      await work();
      return calls.slice(before).filter((call) => call.includes('/scenes?')).length;
    },
    change: (next) => (all = next),
    breakWhere: (when, status = 503) => (broken = (call) => (when(call) ? status : 0)),
  };
}

const shown = (page) => page.scenes.map(({ scene }) => Number(scene.id.slice(-12)));

// What an app does: pages until it has the total.
async function walk(page, limit) {
  const all = [];
  for (let start = 0, total = 1; start < total; start += limit) {
    const answer = await page(start, limit);
    all.push(...shown(answer));
    total = answer.total;
  }
  return all;
}

describe('a folder of a performer, studio or tag', () => {
  it.each(['performer', 'studio', 'tag'])(
    'lists every scene of a busy %s once, oldest first',
    async (kind) => {
      for (const count of [199, 200, 201, 455]) {
        const { page } = coreWith({ kind, scenes: numbers(0, count) });
        for (const limit of [50, 70]) expect(await walk(page, limit)).toEqual(numbers(0, count));
        expect((await page(0)).total).toBe(count);
        expect((await page(count)).scenes).toEqual([]);
      }
    }
  );

  it('asks Core for nothing more while the first 200 are enough', async () => {
    const { page, calls } = coreWith({ kind: 'performer', scenes: numbers(0, 455) });
    await page(150);
    expect(calls.filter((call) => call.includes('/scenes?'))).toEqual([]);
  });

  it('reads nothing more for a position past the end', async () => {
    const { page, calls } = coreWith({ kind: 'performer', scenes: numbers(0, 455) });
    const past = await page(900_000_000, 1);
    expect([past.scenes, past.total]).toEqual([[], 455]);
    expect(calls).toHaveLength(1);
  });

  it.each(['performer', 'studio', 'tag'])(
    'goes past 200 for the old ID of a merged %s',
    async (kind) => {
      const mergedFrom = id(901);
      const { page } = coreWith({ kind, scenes: numbers(0, 455), mergedFrom });
      const answer = await page(200, 50, { entity: mergedFrom });
      expect([shown(answer), answer.total]).toEqual([numbers(200, 250), 455]);
    }
  );

  it('keeps two performers read at the same time apart', async () => {
    const second = numbers(2_000, 2_500);
    const { page } = coreWith({ kind: 'performer', scenes: numbers(0, 500), second });
    for (let start = 200; start < 500; start += 50) {
      expect(shown(await page(start))).toEqual(numbers(start, start + 50));
      expect(shown(await page(start, 50, { entity: id(950) }))).toEqual(
        numbers(2_000 + start, 2_050 + start)
      );
    }
  });

  it('fails as a whole when Core fails in the middle, never with half a page', async () => {
    const { page, breakWhere } = coreWith({ kind: 'performer', scenes: numbers(0, 455) });
    for (const failing of [
      (call) => call.includes('/scenes?'),
      (call) => call.includes('/scenes?') && call.includes('cursor='),
      (call) => call.includes(`/scenes/${id(210)}`),
    ]) {
      breakWhere(failing);
      await expect(page(180, 50)).rejects.toMatchObject({ status: 503 });
    }
    breakWhere(() => false);
    expect(shown(await page(180, 50))).toEqual(numbers(180, 230));
  });

  it('keeps its place when a scene is added between two pages', async () => {
    const { page, change } = coreWith({ kind: 'performer', scenes: numbers(0, 455) });
    const first = shown(await page(200));
    change(numbers(0, 460));
    const second = await page(250);
    expect([...first, ...shown(second)]).toEqual(numbers(200, 300));
    expect(second.total).toBe(460);
    // Without one of the earlier scenes it still goes on after the last one shown.
    change(numbers(0, 460).filter((number) => number !== 5));
    const third = await page(300);
    expect([shown(third), third.total]).toEqual([numbers(300, 350), 459]);
  });

  it('repeats and skips nothing when a tag also has scenes tagged through a marker', async () => {
    const markerOnly = [...numbers(10, 30), 250, 260];
    const { page } = coreWith({ kind: 'tag', scenes: numbers(0, 455), markerOnly });
    // The list does not have marker-only scenes, so the two past the first 200 stay out, and the
    // total says so as soon as the folder goes past them.
    expect(await walk(page, 50)).toEqual(numbers(0, 455).filter((n) => n !== 250 && n !== 260));
    expect((await page(400)).total).toBe(453);
  });
});

describe('scene lists asked from Core', () => {
  afterEach(() => vi.useRealTimers());

  it('grow in a straight line over a whole folder, one a page', async () => {
    for (const count of [2_500, 5_000]) {
      const { page, lists } = coreWith({ kind: 'performer', scenes: numbers(0, count) });
      const all = [];
      // The first 200 need none; the first page after them also passes those 200.
      expect(await lists(async () => all.push(...(await walk(page, 50))))).toBe(
        (count - 200) / 50 + 1
      );
      expect(all).toEqual(numbers(0, count));
    }
  });

  it('stay that few for a tag with scenes tagged through a marker', async () => {
    const markerOnly = numbers(0, 2_000).filter((number) => number % 7 === 3);
    const { page, lists } = coreWith({ kind: 'tag', scenes: numbers(0, 2_000), markerOnly });
    const all = [];
    expect(await lists(async () => all.push(...(await walk(page, 50))))).toBeLessThan(40);
    expect(all).toEqual(numbers(0, 2_000).filter((n) => n < 200 || n % 7 !== 3));
  });

  it('serve several apps at once, each in its own pace', async () => {
    const { page, lists } = coreWith({ kind: 'performer', scenes: numbers(0, 1_000) });
    const apps = [50, 50, 50, 30, 70];
    const walks = [];
    const asked = await lists(async () =>
      walks.push(...(await Promise.all(apps.map((limit) => walk(page, limit)))))
    );
    for (const all of walks) expect(all).toEqual(numbers(0, 1_000));
    // At most one a page for each pace, and one more to pass the first 200.
    expect(asked).toBeLessThanOrEqual([50, 30, 70].reduce((sum, n) => sum + 800 / n + 3, 0));
  });

  it('cost one walk for a far jump, also for several at once, and one a page after it', async () => {
    const { page, lists } = coreWith({ kind: 'performer', scenes: numbers(0, 5_000) });
    const jump = async () => expect(shown(await page(4_000))).toEqual(numbers(4_000, 4_050));
    expect(await lists(() => Promise.all([jump(), jump(), jump()]))).toBe(21);
    expect(await lists(() => page(4_050))).toBe(1);
    expect(await lists(jump)).toBe(1);
    // Back a little: from the closest place before it.
    expect(await lists(() => page(3_990, 10))).toBe(1);
  });

  it('give the same scenes when what was remembered is gone', async () => {
    vi.useFakeTimers({ toFake: ['Date'] });
    const { gateway, lists } = coreWith({ kind: 'performer', scenes: numbers(0, 1_000) });
    let page = gateway();
    const all = [];
    for (let start = 0; start < 1_000; start += 50) {
      if (start === 400) page = gateway();
      if (start === 700) vi.advanceTimersByTime(5 * 60_000 + 1);
      all.push(...shown(await page(start)));
    }
    expect(all).toEqual(numbers(0, 1_000));
    vi.advanceTimersByTime(5 * 60_000 + 1);
    // Walked again, 200 at a time.
    expect(await lists(() => page(900))).toBe(5);
  });

  it('start over once when Core refuses a remembered place', async () => {
    const { page, lists, breakWhere } = coreWith({ kind: 'performer', scenes: numbers(0, 1_000) });
    await page(600);
    let refused = 0;
    breakWhere((call) => call.includes('cursor=649') && refused++ === 0, 400);
    expect(await lists(async () => expect(shown(await page(650))).toEqual(numbers(650, 700)))).toBe(
      5
    );
    // Any other failure is none of that.
    breakWhere((call) => call.includes('cursor='));
    expect(await lists(() => expect(page(700)).rejects.toMatchObject({ status: 503 }))).toBe(1);
    breakWhere((call) => call.includes('cursor='), 400);
    await expect(page(700)).rejects.toMatchObject({ status: 400 });
  });

  it('keep the total and the order right while scenes come and go', async () => {
    const { page, change } = coreWith({
      kind: 'tag',
      scenes: numbers(0, 1_000),
      markerOnly: [3, 4, 500],
    });
    const seen = [];
    let all = numbers(0, 1_000);
    for (let start = 0, total = 1, step = 0; start < total; start += 50, step += 1) {
      const answered = all.length;
      const answer = await page(start);
      seen.push(...shown(answer));
      total = answer.total;
      if (step % 3 === 0) all = [...all, 1_000 + step];
      if (step === 6) all = all.filter((number) => number !== 7);
      change(all);
      // Scene 7 goes after it was shown, and marker-only 500 is out of reach.
      if (start >= 200) expect(total).toBe(answered - 1);
    }
    expect(new Set(seen).size).toBe(seen.length);
    expect(seen).toEqual(
      numbers(0, 1_000 + 30).filter((n) => n !== 500 && (n < 1_000 || all.includes(n)))
    );
  });

  it('count anew when a scene only the entity knew is gone', async () => {
    const { page, change } = coreWith({ kind: 'tag', scenes: numbers(0, 600), markerOnly: [3] });
    expect((await page(200)).total).toBe(600);
    change(numbers(0, 600).filter((number) => number !== 3));
    const next = await page(250);
    expect([shown(next), next.total]).toEqual([numbers(251, 301), 599]);
  });

  it('say nothing about who asks, so they cannot differ between accounts', async () => {
    const { page, calls, headers } = coreWith({ kind: 'performer', scenes: numbers(0, 455) });
    await page(200, 50, { userId: 'one' });
    const first = calls.splice(0);
    await page(250, 50, { userId: 'two' });
    expect([...headers]).toHaveLength(1);
    expect([...headers][0]).not.toMatch(/acting|device|one|two/i);
    expect([...first, ...calls].join()).not.toMatch(/user|account/i);
  });
});
