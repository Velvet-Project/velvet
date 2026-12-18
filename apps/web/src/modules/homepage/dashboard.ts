import type { FeedItem, FeedReason, Scene } from '../../utils/recommendations';
import { seededOrder } from '../recommendations/feed';
import { homepageRecentPool, orderByExposure } from './homeFeedCore';

// Three rows at most, or two when portrait cards fit six across.
export const homePageSize = (columns: number) => Math.min(12, columns * 3);

/** Reserve only enough explained, unwatched scenes to form a row. Let the
 * strongest general picks stay at the top when other matches are available. */
export function reserveWatchMatches(
  pool: Scene[],
  recommendations: Scene[],
  columns: number,
  excluded: ReadonlySet<string>,
  watched: ReadonlySet<string>,
  reasonFor: (item: Scene) => FeedReason
) {
  const matches = pool.filter((item) => {
    if (item.contentType === 'film' || excluded.has(item.id) || watched.has(item.id)) return false;
    const reason = reasonFor(item);
    return reason.type === 'recommendation' && reason.because.trim();
  });
  if (matches.length < columns) return new Set<string>();
  const order = new Map(recommendations.map((item, i) => [item.id, i]));
  matches.sort(
    (a, b) =>
      (order.get(b.id) ?? recommendations.length) - (order.get(a.id) ?? recommendations.length)
  );
  return new Set(matches.slice(0, columns).map((item) => item.id));
}

/** Each title belongs to just one section. Reserve genuine matches before filling discovery. */
export function dashboardSections(
  pool: Scene[],
  excluded: ReadonlySet<string>,
  columns: number,
  seed: string,
  seen: Readonly<Record<string, number>>,
  reasonFor: (scene: Scene) => FeedReason,
  watched: ReadonlySet<string>
) {
  const limit = homePageSize(columns);
  const used = new Set(excluded);
  const available = pool.filter((item) => !used.has(item.id));
  const ranked = orderByExposure(seededOrder(available, seed), seen).map((item) => ({
    ...item,
    feedReason: reasonFor(item),
  }));
  const take = (items: FeedItem[]) => {
    const chosen = items.filter((item) => !used.has(item.id)).slice(0, limit);
    if (chosen.length < columns) return [];
    for (const item of chosen) used.add(item.id);
    return chosen;
  };
  const because = take(
    ranked.filter(
      ({ contentType, feedReason: r, id }) =>
        contentType !== 'film' &&
        !watched.has(id) &&
        r.type === 'recommendation' &&
        r.because.trim()
    )
  );
  const studios = take(
    ranked.filter(({ feedReason: r }) => r.type === 'followed_studio' || r.type === 'studio_new')
  );
  const recent = take(
    homepageRecentPool(available)
      .sort((a, b) => (b.created_at ?? '').localeCompare(a.created_at ?? ''))
      .map((item) => ({ ...item, feedReason: { type: 'new_release' as const } }))
  );
  const discovery = take(
    ranked
      .filter((item) => !watched.has(item.id))
      .map((item) => ({ ...item, feedReason: { type: 'discovery' as const } }))
  );
  const section = (items: FeedItem[], sectionLabel: string) =>
    items.map((item, i) => (i === 0 ? { ...item, sectionBreak: true, sectionLabel } : item));
  return [
    ...section(recent, 'Recently Added'),
    ...section(because, 'Because You Watched'),
    ...section(studios, 'More From Your Favorite Studios'),
    ...section(discovery, 'Discover Something New'),
  ];
}

// Keep earlier pages in place as the viewer scrolls. Reserve explained matches
// before filling broader sections, and never call the catalog tail "recent".
export function moreSections(
  pages: Scene[][],
  excluded: ReadonlySet<string>,
  columns: number,
  reasonFor: (scene: Scene) => FeedReason,
  watched: ReadonlySet<string>,
  performers: ReadonlySet<string>
) {
  const used = new Set(excluded);
  const feed: FeedItem[] = [];
  const counts: number[] = [];
  for (const page of pages) {
    const start = feed.length;
    const items = page
      .filter((item) => !used.has(item.id))
      .map((item) => ({ ...item, feedReason: reasonFor(item) }));
    const take = (label: string, matches: (item: FeedItem) => boolean) => {
      const group = items
        .filter((item) => !used.has(item.id) && matches(item))
        .slice(0, homePageSize(columns));
      if (group.length < columns) return;
      group.forEach((item, index) => {
        used.add(item.id);
        feed.push(index === 0 ? { ...item, sectionBreak: true, sectionLabel: label } : item);
      });
    };
    take(
      'Because You Watched',
      (item) =>
        item.contentType !== 'film' &&
        !watched.has(item.id) &&
        item.feedReason.type === 'recommendation' &&
        Boolean(item.feedReason.because.trim())
    );
    take(
      'More From Your Favorite Studios',
      (item) => item.feedReason.type === 'followed_studio' || item.feedReason.type === 'studio_new'
    );
    take('Performers You Might Like', (item) =>
      Boolean(item.performers?.some((p) => performers.has(p.id)))
    );
    take('Watch again', (item) => watched.has(item.id));
    take('Recently Added', (item) => Boolean(item.recommendationSources?.includes('recent')));
    take(
      'Hidden Gems',
      (item) =>
        !watched.has(item.id) && Boolean(item.recommendationSources?.includes('exploration'))
    );
    take('Films', (item) => item.contentType === 'film' && !watched.has(item.id));
    take('Discover Something New', (item) => !watched.has(item.id));
    counts.push(feed.length - start);
  }
  return { feed, counts };
}
