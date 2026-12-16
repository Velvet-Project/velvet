import { describe, expect, it } from 'vitest';
import { dashboardSections } from './dashboard';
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
