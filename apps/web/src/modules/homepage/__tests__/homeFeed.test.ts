import { describe, expect, it } from 'vitest';

import {
  homepageFeaturedPerformer,
  homepagePerformerRail,
  homePerformerPicks,
  homepageFeedItems,
  homepageStrongestPerformer,
  homepageVisibleFeed,
} from '../homeFeed';
import { markFeedSections, seededOrder } from '../../recommendations/feed';
import {
  buildHomepageFeed,
  type FeedItem,
  type RecommendationSignals,
  type Scene,
  type ViewingHistory,
} from '../../../utils/recommendations';

const NOW = Date.parse('2026-11-12T00:00:00Z');
const noFavorites: RecommendationSignals = {
  collectionsEnabled: true,
  isSceneFavorited: () => false,
  isPerformerFavorited: () => false,
  isStudioFavorited: () => false,
  isTagFavorited: () => false,
};
const card = (id: string, feedReason: FeedItem['feedReason'], extra: Partial<FeedItem> = {}) =>
  ({ id, title: id, feedReason, ...extra }) as FeedItem;

describe('home feed rules', () => {
  it('assigns headings on the final order and drops headings that moved with their card', () => {
    const feed = [
      card('a', { type: 'new_release' }, { sectionBreak: true, sectionLabel: 'Just Added' }),
      card('b', { type: 'discovery' }),
      card('c', { type: 'discovery' }),
    ];
    const visible = homepageVisibleFeed(feed, new Set(['a']), 'medium');
    expect(visible.map((item) => [item.id, item.sectionLabel ?? null])).toEqual([
      ['b', 'You Might Like'],
      ['c', null],
    ]);
    // The heading that traveled with "a" is gone once it is no longer first.
    const moved = markFeedSections([feed[1], feed[2], feed[0]], 12);
    expect(moved.map((item) => item.sectionBreak ?? false)).toEqual([true, false, false]);
    expect(feed[0].sectionBreak).toBe(true);
  });

  it('features only a favorite or a watched performer, and nobody while personalization is off', () => {
    const directory = [
      { id: 'p-1', name: 'Never Watched' },
      { id: 'p-2', name: 'Watched' },
    ];
    const history = [{ performers: [{ id: 'p-2', name: 'Watched' }] }];
    expect(
      homepageStrongestPerformer({
        recommendationMode: 'local',
        personalHistory: history,
        performerList: directory,
      })
    ).toEqual({ id: 'p-2', name: 'Watched' });
    expect(
      homepageStrongestPerformer({
        recommendationMode: 'local',
        personalHistory: [{ performers: [{ id: 'p-9', name: 'Elsewhere' }] }],
        performerList: directory,
      })
    ).toBeNull();
    expect(
      homepageFeaturedPerformer({
        recommendationMode: 'off',
        favoritePerformers: [directory[0]],
        performerList: directory,
        strongestPerformer: null,
      })
    ).toBeNull();
  });

  it('reserves performer picks before discovery can take them', () => {
    const scene = (id: string, performer: string): Scene => ({
      id,
      title: id,
      libraryId: 'lib-1',
      performers: [{ id: performer, name: performer }],
      recommendationSources: ['exploration'],
    });
    const history: ViewingHistory[] = [
      { id: 'seen', title: 'Seen', viewedAt: NOW, performers: [{ id: 'ava', name: 'Ava' }] },
    ];
    const pool = [scene('s1', 'ava'), scene('s2', 'bea'), scene('s3', 'ava'), scene('seen', 'ava')];
    const feed = buildHomepageFeed([], [], pool, history, 100, 12, noFavorites, NOW, 'home-v1');
    expect(
      feed.filter((item) => item.feedReason.type === 'performer_pick').map((item) => item.id)
    ).toEqual(['s1', 's3']);
    expect(feed.map((item) => item.id)).not.toContain('seen');
  });

  it('breaks discovery hash ties by UTF-16 code units, not the locale', () => {
    // Both hash to 564555848 under home-v1; localeCompare would put the lower-case a first.
    expect(seededOrder([{ id: 'xailemKm-c' }, { id: 'xL3ygiNGqN' }], 'home-v1')).toEqual([
      { id: 'xL3ygiNGqN' },
      { id: 'xailemKm-c' },
    ]);
  });
});

it('ranks watched cast outside the newest directory page without padding with new performers', () => {
  const person = { id: 'watched', name: 'Watched' };
  const directory = [{ id: 'new', name: 'New', sceneCount: 5 }];
  const history = [{ id: 'past', title: 'Past', viewedAt: NOW, performers: [person] }];
  const pool = [{ id: 'available', title: 'Available', libraryId: 'lib', performers: [person] }];
  expect(homePerformerPicks(history, directory, pool, NOW)).toMatchObject([
    { id: 'watched', portraitLibraryId: 'lib' },
  ]);
  expect(
    homePerformerPicks(history, [{ ...person, sceneCount: 1 }], pool, NOW)[0].portraitLibraryId
  ).toBeUndefined();
  expect(homePerformerPicks([], directory, pool, NOW)).toEqual([]);
  expect(homePerformerPicks(history, directory, [], NOW)).toEqual([]);
});

it('feeds films through the same discovery, deduplication and feedback rules as scenes', () => {
  const pool: Scene[] = ['scene', 'film', 'dismissed'].map((id) => ({
    id,
    libraryId: 'lib',
    title: id,
    contentType: id === 'scene' ? 'scene' : 'film',
  }));
  const feed = homepageFeedItems({
    pool,
    recentPool: pool,
    recommendations: pool,
    personalHistory: [],
    thumbnailSize: 'medium',
    feedback: [
      {
        id: 'dismissed',
        libraryId: 'lib',
        kind: 'scene',
        action: 'dismiss',
        updatedAt: '2026-12-11T12:00:00Z',
      },
    ],
    seen: {},
    signals: noFavorites,
    now: NOW,
    discoverySeed: 'mixed',
  });
  expect(feed.map((item) => item.id).sort()).toEqual(['film', 'scene']);
});

it('mixes matching films and scenes in the featured performer row without repeating them in discovery', () => {
  const performers = [{ id: 'p', name: 'Ava' }];
  const film = card('film', { type: 'discovery' }, { contentType: 'film', performers });
  const scene = card('scene', { type: 'discovery' }, { contentType: 'scene', performers });
  const other = card('other', { type: 'discovery' }, { contentType: 'film' });
  const pool = [film, other, scene, film];
  const row = homepagePerformerRail(performers[0], pool, 'medium');
  expect(row).toEqual([film, scene]);
  const reserved = new Set(row.map((item) => item.id));
  expect(homepageVisibleFeed(pool, reserved, 'medium').map((item) => item.id)).toEqual(['other']);
});

it.each([3, 6, 9, 12])(
  'caps consecutive matching reasons at %i titles without dropping overflow',
  (size) => {
    const performer = { id: 'p', name: 'Ava' };
    const pool = Array.from({ length: 25 }, (_, i) =>
      card(String(i), { type: 'discovery' }, { performers: [performer] })
    );
    expect(homepagePerformerRail(performer, pool, 'medium', size)).toHaveLength(size);
    const feed = homepageVisibleFeed(pool, new Set(), 'medium', size);
    expect(feed).toHaveLength(pool.length);
    expect(feed.map((item) => !!item.sectionBreak)).toEqual(pool.map((_, i) => i % size === 0));
  }
);
