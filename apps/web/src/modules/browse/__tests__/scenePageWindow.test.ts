import { InfiniteQueryObserver, QueryClient } from '@tanstack/react-query';
import { describe, expect, it } from 'vitest';

import {
  SCENE_LIST_MAX_PAGES,
  readScenePage,
  scenePageWindowOptions,
  sceneWindowOffset,
  toScenePageParam,
} from '../scenePageWindow';

const PAGE = 50;
const TOTAL = 1_000;

interface FakePage {
  items: number[];
  nextCursor: string | null;
  prevCursor: string | null;
}

// A keyset list of 0..999: `n:<index>` reads forward from index, `p:<index>` reads the page before it.
const readPage = (cursor: string | null): FakePage => {
  const [kind, raw] = cursor ? cursor.split(':') : ['n', '0'];
  const at = Number(raw);
  const start = kind === 'p' ? Math.max(0, at - PAGE) : at;
  const end = kind === 'p' ? at : Math.min(TOTAL, at + PAGE);
  const items = Array.from({ length: end - start }, (_, index) => start + index);
  return {
    items,
    nextCursor: end < TOTAL ? `n:${end}` : null,
    prevCursor: cursor && start > 0 ? `p:${start}` : null,
  };
};

const observe = (client = new QueryClient()) =>
  new InfiniteQueryObserver(client, {
    queryKey: ['scene-window'],
    queryFn: ({ pageParam }) =>
      readScenePage(
        pageParam,
        async (cursor) => readPage(cursor),
        (page) => page.items.length
      ),
    ...scenePageWindowOptions<FakePage>((page) => page.items.length),
  });

const flat = (pages: readonly { items: number[] }[]) => pages.flatMap((page) => page.items);

describe('scene page window', () => {
  it('keeps at most the configured pages and knows where the first kept page starts', async () => {
    const observer = observe();
    await observer.refetch();
    for (let page = 1; page < SCENE_LIST_MAX_PAGES + 2; page += 1) await observer.fetchNextPage();

    const result = observer.getCurrentResult();
    const pages = result.data!.pages;
    expect(pages).toHaveLength(SCENE_LIST_MAX_PAGES);
    expect(sceneWindowOffset(pages)).toBe(2 * PAGE);
    expect(flat(pages)[0]).toBe(2 * PAGE);
    expect(result.hasPreviousPage).toBe(true);
    expect(result.hasNextPage).toBe(true);
  });

  it('reads dropped pages back through prevCursor at the same places, without gaps or repeats', async () => {
    const observer = observe();
    await observer.refetch();
    for (let page = 1; page < SCENE_LIST_MAX_PAGES + 2; page += 1) await observer.fetchNextPage();

    await observer.fetchPreviousPage();
    let pages = observer.getCurrentResult().data!.pages;
    expect(pages).toHaveLength(SCENE_LIST_MAX_PAGES);
    expect(sceneWindowOffset(pages)).toBe(PAGE);
    expect(flat(pages)).toEqual(
      Array.from({ length: SCENE_LIST_MAX_PAGES * PAGE }, (_, i) => PAGE + i)
    );

    await observer.fetchPreviousPage();
    const result = observer.getCurrentResult();
    pages = result.data!.pages;
    expect(sceneWindowOffset(pages)).toBe(0);
    expect(flat(pages)[0]).toBe(0);
    expect(result.hasPreviousPage).toBe(false);
  });

  it('refetches a list saved by an earlier build, whose page params are bare cursors', async () => {
    const client = new QueryClient();
    client.setQueryData(['scene-window'], {
      pages: [readPage(null), readPage('n:50')],
      pageParams: [null, 'n:50'],
    });
    const observer = observe(client);
    await observer.refetch();
    const pages = observer.getCurrentResult().data!.pages;
    expect(observer.getCurrentResult().isError).toBe(false);
    expect(pages.map((page) => page.start)).toEqual([0, 50]);
    expect(flat(pages)).toEqual(Array.from({ length: 100 }, (_, index) => index));
  });

  it('reads stored params of every shape', () => {
    expect(toScenePageParam(null)).toEqual({ cursor: null, start: 0 });
    expect(toScenePageParam('n:50')).toEqual({ cursor: 'n:50', start: 0 });
    expect(toScenePageParam({ cursor: 'p:100', end: 100 })).toEqual({ cursor: 'p:100', end: 100 });
    expect(toScenePageParam({ cursor: null, start: 50 })).toEqual({ cursor: null, start: 50 });
    expect(sceneWindowOffset([])).toBe(0);
    expect(sceneWindowOffset([{ nextCursor: 'n:50' }])).toBe(0);
    expect(sceneWindowOffset([{ nextCursor: null, prevCursor: 'p:100', start: 100 }])).toBe(100);
  });
});
