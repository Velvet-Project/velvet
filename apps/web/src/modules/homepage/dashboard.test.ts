import { describe, expect, it } from 'vitest';
import { moreSections, dashboardSections, reserveWatchMatches } from './dashboard';
import type { Scene, FeedReason } from '../../utils/recommendations';

const pool: Scene[] = Array.from({ length: 100 }, (_, i) => ({
  id: String(i),
  title: 'Title ' + i,
  contentType: i % 5 === 0 ? 'film' : 'scene',
}));
const reason = ({ id }: Scene): FeedReason =>
  +id < 25
    ? { type: 'recommendation', because: 'Example' }
    : +id < 50
      ? { type: 'followed_studio', studioName: 'Studio' }
      : { type: 'discovery' };
const sections = (cols: number, seed = 'one') =>
  dashboardSections(pool, new Set(['2']), cols, seed, {}, reason, new Set(['1']));

describe('Home dashboard', () => {
  it.each([1, 2, 3, 4])('caps each section at three rows of %i cards', (cols) => {
    const items = sections(cols);
    expect(items.filter((item) => item.sectionBreak).map((item) => item.sectionLabel)).toEqual([
      'Recently Added',
      'Because You Watched',
      'More From Your Favorite Studios',
      'Discover Something New',
    ]);
    expect(items).toHaveLength(cols * 3 * 4);
    expect(new Set(items.map((item) => item.id)).size).toBe(items.length);
    expect(items.some((item) => item.id === '2')).toBe(false);
    for (const item of items.slice(cols * 3, cols * 6)) {
      expect(item.contentType).toBe('scene');
      expect(item.id).not.toBe('1');
      expect(item.feedReason.type).toBe('recommendation');
    }
  });
  it('keeps six-column vertical sections to two rows', () => {
    expect(sections(6).flatMap((item, i) => (item.sectionBreak ? [i] : []))).toEqual([
      0, 12, 24, 36,
    ]);
  });
  it('rotates picks between visits and keeps the same seed stable', () => {
    expect(sections(4)).toEqual(sections(4));
    expect(sections(4, 'other')).not.toEqual(sections(4));
  });
  it('omits sections with fewer than a row of matches', () => {
    expect(dashboardSections(pool.slice(0, 3), new Set(), 4, 'one', {}, reason, new Set())).toEqual(
      []
    );
  });
});

it('reserves a row of explained matches while keeping top picks and excluding films, resume and history', () => {
  const ids = reserveWatchMatches(
    pool,
    pool.slice(0, 23),
    4,
    new Set(['24']),
    new Set(['23']),
    reason
  );
  expect([...ids]).toEqual(['22', '21', '19', '18']);
  expect(reserveWatchMatches(pool.slice(0, 4), [], 4, new Set(), new Set(), reason).size).toBe(0);
  expect(
    reserveWatchMatches(pool, [], 4, new Set(), new Set(), () => ({
      type: 'recommendation',
      because: ' ',
    })).size
  ).toBe(0);
});

it('appends distinct sections without shifting earlier pages or using films as watch matches', () => {
  const append = (pages: Scene[][]) =>
    moreSections(pages, new Set(['1']), 4, reason, new Set(['2']), new Set());
  const first = append([pool.slice(0, 50)]);
  const next = append([pool.slice(0, 50), pool]);
  expect(next.feed.slice(0, first.feed.length)).toEqual(first.feed);
  const ids = next.feed.map((item) => item.id);
  expect(new Set(ids).size).toBe(ids.length);
  expect(ids).not.toContain('1');
  let label;
  let count = 0;
  for (const item of next.feed) {
    if (item.sectionBreak) {
      label = item.sectionLabel;
      count = 0;
    }
    expect(++count).toBeLessThanOrEqual(12);
    if (label === 'Because You Watched') {
      expect(item.contentType).not.toBe('film');
      expect(item.id).not.toBe('2');
    }
  }
});
