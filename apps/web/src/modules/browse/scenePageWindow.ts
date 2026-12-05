// A scene list held as a bounded window of keyset pages. Each page knows where it starts in the
// whole list, so a grid can keep every scene at the same row when pages are dropped from the front
// (maxPages) or read again through prevCursor.

/**
 * Pages kept per scene list: 6 pages of 50 is 300 scenes, 60 rows at five columns. Measured
 * 2026-12-05: a 50-scene page costs Core about 4 ms and 330 kB of allocations, and a stale
 * refetch reads every kept page in turn, so six keep a return refetch near one round trip per
 * page while holding several screens above and below.
 */
export const SCENE_LIST_MAX_PAGES = 6;

/** A forward read starts at `start`; a backward read (prevCursor) ends just before `end`. */
export type ScenePageParam =
  { cursor: string | null; start: number } | { cursor: string; end: number };

export interface ScenePageEdges {
  nextCursor: string | null;
  prevCursor?: string | null;
}

export type WindowedPage<TPage> = TPage & {
  /** Index of the page's first item in the whole list. */
  start: number;
};

export const firstScenePageParam: ScenePageParam = { cursor: null, start: 0 };

const startOf = (page: { start?: unknown }) =>
  typeof page.start === 'number' && Number.isFinite(page.start) ? Math.max(0, page.start) : 0;

/**
 * A page param as stored. Lists saved by earlier builds (restored for up to a day) hold a bare
 * cursor or null, which reads forward from the start of the window.
 */
export const toScenePageParam = (value: unknown): ScenePageParam => {
  if (value && typeof value === 'object') {
    const param = value as { cursor?: unknown; start?: unknown; end?: unknown };
    const cursor = typeof param.cursor === 'string' && param.cursor ? param.cursor : null;
    if (cursor && typeof param.end === 'number') return { cursor, end: param.end };
    return { cursor, start: typeof param.start === 'number' ? param.start : 0 };
  }
  return { cursor: typeof value === 'string' && value ? value : null, start: 0 };
};

/** Reads one page through `read(cursor)` and places it in the whole list. */
export const readScenePage = async <TPage>(
  stored: unknown,
  read: (cursor: string | null) => Promise<TPage>,
  itemCount: (page: TPage) => number
): Promise<WindowedPage<TPage>> => {
  const param = toScenePageParam(stored);
  const page = await read(param.cursor);
  return {
    ...page,
    start: 'end' in param ? Math.max(0, param.end - itemCount(page)) : Math.max(0, param.start),
  };
};

/** The paging options every windowed scene list shares; pass the page's item count reader. */
export const scenePageWindowOptions = <TPage extends ScenePageEdges>(
  itemCount: (page: TPage) => number
) => ({
  initialPageParam: firstScenePageParam,
  getNextPageParam: (last: WindowedPage<TPage>): ScenePageParam | undefined =>
    last.nextCursor
      ? { cursor: last.nextCursor, start: startOf(last) + itemCount(last) }
      : undefined,
  getPreviousPageParam: (first: WindowedPage<TPage>): ScenePageParam | undefined =>
    first.prevCursor ? { cursor: first.prevCursor, end: startOf(first) } : undefined,
  maxPages: SCENE_LIST_MAX_PAGES,
});

/**
 * Where the loaded items begin in the whole list. A first page without prevCursor is the list's
 * true start; otherwise it is the first page's recorded start.
 */
export const sceneWindowOffset = (pages: readonly (ScenePageEdges & { start?: unknown })[]) => {
  const first = pages[0];
  if (!first || !first.prevCursor) return 0;
  return startOf(first);
};
