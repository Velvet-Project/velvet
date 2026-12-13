import type { FeedItem, FeedReason, Scene } from '../../utils/recommendations';

/** The fixed seed of the homepage discovery order (the candidate seed only goes to Core). */
export const HOMEPAGE_DISCOVERY_SEED = 'home-v1';

// FNV-1a (32-bit) over the string's UTF-16 code units.
const hash = (value: string): number => {
  let result = 2166136261;
  for (let i = 0; i < value.length; i++) result = Math.imul(result ^ value.charCodeAt(i), 16777619);
  return result >>> 0;
};
// UTF-16 code unit order, the same in every locale (localeCompare follows the process locale).
const compareCodeUnits = (a: string, b: string): number => (a < b ? -1 : a > b ? 1 : 0);
export const seededOrder = <T extends { id: string }>(items: readonly T[], seed: string): T[] =>
  [...items].sort((a, b) => hash(seed + a.id) - hash(seed + b.id) || compareCodeUnits(a.id, b.id));

/** A feed section's heading. Only the first phrase of each kind is used. */
export function feedSectionLabel(reason?: FeedReason): string {
  switch (reason?.type) {
    case 'recommendation':
      return 'Based on What You Watched';
    case 'studio_new':
      return `Fresh from ${reason.studioName}`;
    case 'followed_studio':
      return `Because you follow ${reason.studioName}`;
    case 'trending':
      return 'Trending Now';
    case 'discovery':
      return 'You Might Like';
    case 'performer_pick':
      return `More with ${reason.performerName}`;
    default:
      return 'Just Added';
  }
}

const sectionKey = (reason?: FeedReason): string =>
  reason?.type === 'studio_new' || reason?.type === 'followed_studio'
    ? `${reason.type}:${reason.studioName}`
    : reason?.type === 'performer_pick'
      ? `performer_pick:${reason.performerName}`
      : (reason?.type ?? '');

/**
 * Section headings for the cards in their final order: the first card starts a section, and a
 * card whose reason differs from the section's first card starts a new one once the section holds
 * `sectionSize` cards (three grid rows). Earlier headings are cleared, so a heading never travels
 * with a card that feedback, exposure or the performer rail moved. Returns new card objects.
 */
export function markFeedSections<T extends FeedItem>(
  items: readonly T[],
  sectionSize: number,
  // Responsive Home pages end after three rows even if the next reason is identical.
  hardLimit = false
): T[] {
  let sectionReason: string | null = null;
  let cardsInSection = 0;
  return items.map((item) => {
    const key = sectionKey(item.feedReason);
    const card: T = { ...item };
    delete card.sectionBreak;
    delete card.sectionLabel;
    const starts =
      sectionReason === null ||
      ((hardLimit || key !== sectionReason) && cardsInSection >= sectionSize);
    if (starts) {
      sectionReason = key;
      cardsInSection = 0;
    }
    cardsInSection++;
    return starts
      ? { ...card, sectionBreak: true, sectionLabel: feedSectionLabel(item.feedReason) }
      : card;
  });
}

// Soft diversity yields to fill: a small catalog still returns every eligible identity.
export function diversifyScenes<T extends Scene>(items: readonly T[]): T[] {
  const remaining = [...items];
  const result: T[] = [];
  while (remaining.length) {
    const last = result.at(-1);
    const alternative = last
      ? remaining.findIndex(
          (scene) =>
            !(last.studio && scene.studio?.id === last.studio.id) &&
            !scene.performers?.some((p) =>
              last.performers?.some((previous) => previous.id === p.id)
            )
        )
      : 0;
    result.push(remaining.splice(Math.max(0, alternative), 1)[0]);
  }
  return result;
}

// Delivered cards retain order on pagination/refetch; filtered cards disappear immediately.
export function appendStableFeed<T extends { id: string }>(
  previous: readonly T[],
  next: readonly T[]
): T[] {
  const byId = new Map(next.map((item) => [item.id, item]));
  const seen = new Set(previous.map((item) => item.id));
  return [
    ...previous.flatMap((item) => (byId.has(item.id) ? [byId.get(item.id)!] : [])),
    ...next.filter((item) => !seen.has(item.id)),
  ];
}
