// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import {
  HEADSET_ALL_SCENES_LIMIT,
  HEADSET_ALL_SCENES_PAGE_SIZE,
  createAllScenesCache,
  createHeadsetLibrary,
  headsetPersonalizationOn,
  headsetRating,
} from './headset-library.js';
import { headsetListable } from './headset-presentation.js';
import { HeadsetRenewalUnavailableError, HeadsetSignedOutError } from './headset-session-core.js';
import {
  createFixtureCatalog,
  FIXTURE_LIBRARY_ID,
  FIXTURE_SCENE_ID,
  createFixtureOwner,
  fixtureItem,
  fixtureUuid,
} from './headset-catalog.fixture.js';

const library = (owner = 'account', options = {}) =>
  createHeadsetLibrary({
    catalog: createFixtureCatalog(),
    owner: owner ? createFixtureOwner({ mode: owner }) : null,
    ...options,
  });

describe('headset library', () => {
  it('names sections by key and group, never by display text', async () => {
    const sections = await library().home();
    expect(sections.map(({ key, group, name }) => [key, group, name])).toEqual([
      ['recent', undefined, undefined],
      ['latest', undefined, undefined],
      ['flat', undefined, undefined],
      ['favorites', undefined, undefined],
      ['continue', undefined, undefined],
      ['history', undefined, undefined],
      ['mostplayed', undefined, undefined],
      ['group', 'studio', 'studio one'],
      ['group', 'studio', 'studio two'],
      ['group', 'performer', 'performer one'],
      ['group', 'performer', 'performer two'],
      ['group', 'category', 'Outdoor'],
      ['group', 'playlist', 'Mine'],
    ]);
  });

  it('holds Core items and drops scenes no headset can show', async () => {
    const [recent] = await library().home();
    expect(recent.items).toHaveLength(60);
    for (const item of recent.items) {
      expect(item).toHaveProperty('presentationFormats');
      expect(item).not.toHaveProperty('video_url');
      expect(['cubemap_360', 'fisheye_200']).not.toContain(item.presentationFormats[0].projection);
    }
  });

  it('marks the page only where the title shows it', async () => {
    const lib = library();
    expect((await lib.listPage('recent', 2)).page).toBe(2);
    expect((await lib.listPage('recent', 1)).page).toBeUndefined();
    expect((await lib.listPage('favorites', 2)).page).toBe(2);
    expect(await lib.listPage('history', 2)).toEqual({ key: 'history', items: [] });
    expect(await lib.playlist('list-1', '', 2)).toEqual({
      key: 'playlist',
      name: 'Mine',
      items: [],
    });
    expect((await lib.entityScenes('studio', fixtureUuid(900), 'Named', 2)).page).toBe(2);
  });

  it('answers null for unknown lists, kinds and unavailable owner data', async () => {
    expect(await library().listPage('unknown')).toBeNull();
    expect(await library().entityScenes('genre', fixtureUuid(900), 'x')).toBeNull();
    expect(await library(null).listPage('favorites')).toBeNull();
    expect(await library('off').listPage('continue')).toBeNull();
    expect(await library().playlist('missing', '')).toBeNull();
  });

  it('lists what a client draws when given its listable rule', async () => {
    const both = (item) => headsetListable(item, { cubemap: true, eyeOrder: true });
    const [recent] = await library('account', { listable: both }).home();
    expect(recent.items).toHaveLength(100);
  });

  it('walks every scene page, newest first, into one All Scenes section', async () => {
    const catalog = createFixtureCatalog();
    const all = await createHeadsetLibrary({ catalog, listable: () => true }).allScenes({
      pageSize: 100,
    });
    expect(all.key).toBe('all');
    expect(all.items).toHaveLength(150);
    expect(all.items.at(-1).id).toBe(fixtureUuid(149));
    expect(catalog.listScenePage.mock.calls.map(([params]) => params)).toEqual([
      { sort: 'created_at', limit: 100, cursor: '' },
      { sort: 'created_at', limit: 100, cursor: 'cursor-2' },
    ]);
  });

  it('reads at most the cap, keeps the video choice and the listable rule', async () => {
    expect(HEADSET_ALL_SCENES_LIMIT).toBe(50_000);
    const capped = await createHeadsetLibrary({
      catalog: createFixtureCatalog(),
      listable: () => true,
    }).allScenes({ limit: 120, pageSize: 100 });
    expect(capped.items).toHaveLength(120);
    const catalog = createFixtureCatalog();
    const flat = await createHeadsetLibrary({ catalog, video: 'flat' }).allScenes();
    expect(catalog.listScenePage.mock.calls.every(([params]) => params.video === 'flat')).toBe(
      true
    );
    // The default rule drops cubemaps and right-first fisheye: 3 of every 5 remain.
    expect(flat.items).toHaveLength(90);
  });

  it('reads every page of the owner’s favorites as scene ids', async () => {
    expect([...(await library().favoriteIds())]).toEqual([
      fixtureUuid(5),
      fixtureUuid(12),
      fixtureUuid(15),
    ]);
    expect((await library(null).favoriteIds()).size).toBe(0);
  });

  it('answers null for favorites it cannot know, when asked to', async () => {
    const real = createFixtureOwner();
    const owner = {
      json: vi.fn(async (path) => {
        if (path.includes('cursor=')) throw new Error('down');
        return real.json(path);
      }),
    };
    const catalog = createFixtureCatalog();
    expect(
      await createHeadsetLibrary({ catalog, owner }).favoriteIds({ unknownAsNull: true })
    ).toBeNull();
    expect(await library(null).favoriteIds({ unknownAsNull: true })).toBeNull();
    expect([...(await library().favoriteIds({ unknownAsNull: true }))]).toHaveLength(3);
    // Without the option a failed page keeps the ids already read.
    expect([...(await createHeadsetLibrary({ catalog, owner }).favoriteIds())]).toEqual([
      fixtureUuid(5),
      fixtureUuid(12),
    ]);
  });

  it.each([
    [{ recommendationMode: 'account' }, true],
    [{ recommendationMode: 'local' }, true],
    [{ recommendationMode: 'off' }, false],
    [{}, false],
    [null, false],
  ])('reads personalization from preferences %j as %s', (preferences, on) => {
    expect(headsetPersonalizationOn(preferences)).toBe(on);
  });

  it('stops the All Scenes walk on a repeated cursor, without duplicate scenes', async () => {
    const base = createFixtureCatalog();
    const catalog = {
      ...base,
      listScenePage: vi.fn(async (params) => ({
        ...(await base.listScenePage({ ...params, cursor: '' })),
        nextCursor: 'same',
      })),
    };
    const all = await createHeadsetLibrary({ catalog, listable: () => true }).allScenes({
      pageSize: 100,
    });
    expect(catalog.listScenePage).toHaveBeenCalledTimes(2);
    const ids = all.items.map((item) => item.id);
    expect(new Set(ids).size).toBe(ids.length);
    expect(ids).toHaveLength(100);
  });

  it('asks Core for its largest page, and returns the scenes already read on a failed page', async () => {
    expect(HEADSET_ALL_SCENES_PAGE_SIZE).toBe(200);
    const base = createFixtureCatalog();
    const catalog = {
      ...base,
      listScenePage: vi.fn(async (params) => {
        if (params.cursor) throw new Error('page 2 failed');
        return { ...(await base.listScenePage({ ...params, limit: 100 })), nextCursor: 'cursor-2' };
      }),
    };
    const all = await createHeadsetLibrary({ catalog, listable: () => true }).allScenes();
    expect(catalog.listScenePage.mock.calls[0][0].limit).toBe(200);
    expect(all.key).toBe('all');
    expect(all.items).toHaveLength(100);
    const none = await createHeadsetLibrary({
      catalog: { ...base, listScenePage: vi.fn(async () => Promise.reject(new Error('down'))) },
    }).allScenes();
    expect(none).toEqual({ key: 'all', items: [] });
  });

  it('warns when an All Scenes page fails, and only then', async () => {
    const base = createFixtureCatalog();
    const logger = { warn: vi.fn() };
    const catalog = {
      ...base,
      listScenePage: vi.fn(async (params) => {
        if (params.cursor) throw new Error('page 2 failed');
        return { ...(await base.listScenePage({ ...params, limit: 100 })), nextCursor: 'cursor-2' };
      }),
    };
    const all = await createHeadsetLibrary({ catalog, listable: () => true, logger }).allScenes();
    expect(all.items).toHaveLength(100);
    expect(logger.warn).toHaveBeenCalledTimes(1);
    expect(logger.warn).toHaveBeenCalledWith('Headset All Scenes stopped at a failed page', {
      read: 100,
      error: 'page 2 failed',
    });
    await createHeadsetLibrary({
      catalog: createFixtureCatalog(),
      listable: () => true,
      logger,
    }).allScenes({ limit: 100 });
    expect(logger.warn).toHaveBeenCalledTimes(1);
  });

  it('stops on a repeated cursor even when every page holds fresh scenes', async () => {
    let next = 0;
    const base = createFixtureCatalog();
    const catalog = {
      ...base,
      listScenePage: vi.fn(async () => {
        const start = next;
        next += 10;
        return {
          items: Array.from({ length: 10 }, (_, index) => ({
            ...fixtureItem(start + index),
          })),
          nextCursor: 'same',
        };
      }),
    };
    const all = await createHeadsetLibrary({ catalog, listable: () => true }).allScenes();
    expect(catalog.listScenePage).toHaveBeenCalledTimes(2);
    expect(all.items).toHaveLength(20);
  });

  it('stops at the limit after one read when a page fills it', async () => {
    const catalog = createFixtureCatalog();
    const all = await createHeadsetLibrary({ catalog, listable: () => true }).allScenes({
      limit: 100,
    });
    expect(all.items).toHaveLength(100);
    expect(catalog.listScenePage).toHaveBeenCalledTimes(1);
  });

  it.each([new HeadsetSignedOutError('out'), new HeadsetRenewalUnavailableError('down')])(
    'lets a session error from an owner read reach the caller (%s)',
    async (error) => {
      const owner = { json: vi.fn(async () => Promise.reject(error)) };
      await expect(
        createHeadsetLibrary({ catalog: createFixtureCatalog(), owner }).favoriteIds()
      ).rejects.toBe(error);
    }
  );

  it('asks for 200 favorites a page and stops after 50 pages', async () => {
    const real = createFixtureOwner();
    let calls = 0;
    const owner = {
      json: vi.fn(async (path) => {
        if (!path.includes('/favorites')) return real.json(path);
        calls += 1;
        return { items: [], nextCursor: `fav-${calls + 1}` };
      }),
    };
    await createHeadsetLibrary({ catalog: createFixtureCatalog(), owner }).favoriteIds();
    const paths = owner.json.mock.calls
      .map(([path]) => path)
      .filter((p) => p.includes('/favorites'));
    expect(paths).toHaveLength(50);
    expect(paths[0]).toContain('limit=200');
  });

  it('stops the favorite check at the page that holds the scene', async () => {
    const owner = createFixtureOwner();
    const lib = createHeadsetLibrary({ catalog: createFixtureCatalog(), owner });
    const favoriteReads = () =>
      owner.json.mock.calls.filter(([path]) => path.includes('/favorites')).length;

    expect(await lib.isFavorite(fixtureUuid(5))).toBe(true);
    expect(favoriteReads()).toBe(1);
    expect(await lib.isFavorite(fixtureUuid(15))).toBe(true);
    expect(favoriteReads()).toBe(3);
    expect(await lib.isFavorite(fixtureUuid(1))).toBe(false);
    expect(favoriteReads()).toBe(5);
    expect(await library(null).isFavorite(fixtureUuid(5))).toBe(false);
    const down = createHeadsetLibrary({
      catalog: createFixtureCatalog(),
      owner: {
        json: vi.fn(async () => {
          throw new Error('down');
        }),
      },
    });
    expect(await down.isFavorite(fixtureUuid(5))).toBeNull();
  });

  it('reports the owner’s personalization setting', async () => {
    expect(await library('account').personalizationOn()).toBe(true);
    expect(await library('off').personalizationOn()).toBe(false);
    expect(await library(null).personalizationOn()).toBe(false);
  });

  it('reads the owner’s rating of one scene, and nothing when Core cannot say', async () => {
    expect(await library().rating(FIXTURE_SCENE_ID)).toEqual({ rating: 3.5 });
    expect(await library().rating(fixtureUuid(1))).toEqual({ rating: null });
    expect(await library(null).rating(FIXTURE_SCENE_ID)).toBeNull();
    const outdated = createHeadsetLibrary({
      catalog: createFixtureCatalog(),
      owner: {
        json: vi.fn(async () => {
          throw Object.assign(new Error('user_data_upgrade_required'), { status: 503 });
        }),
      },
    });
    expect(await outdated.rating(FIXTURE_SCENE_ID)).toBeNull();
  });

  it('reads every page of the owner’s ratings, keeping only valid ones', async () => {
    const owner = createFixtureOwner();
    const rated = await createHeadsetLibrary({ catalog: createFixtureCatalog(), owner }).ratings();
    expect([...rated]).toEqual([
      [fixtureUuid(5), 4.5],
      [fixtureUuid(12), 3],
      [fixtureUuid(15), 0.5],
    ]);
    expect(
      owner.json.mock.calls.map(([path]) => path).filter((path) => path.includes('/ratings'))
    ).toEqual([
      `/api/v1/libraries/${FIXTURE_LIBRARY_ID}/ratings?limit=200`,
      `/api/v1/libraries/${FIXTURE_LIBRARY_ID}/ratings?limit=200&cursor=rate-2`,
    ]);
    expect((await library(null).ratings()).size).toBe(0);
  });

  it('accepts only half steps from 0.5 to 5 as a rating', () => {
    expect([0.5, 2, 4.5, 5].map(headsetRating)).toEqual([0.5, 2, 4.5, 5]);
    expect(
      [0, 0.25, 4.3, 5.5, -1, '4', null, undefined, Number.NaN].map((value) => headsetRating(value))
    ).toEqual(Array(9).fill(null));
  });
});

describe('All Scenes beyond 5000', () => {
  it('reads the whole library up to the limit', async () => {
    const total = 6_000;
    const catalog = {
      listScenePage: vi.fn(async ({ limit, cursor }) => {
        const start = Number(cursor || 0);
        const items = Array.from({ length: Math.min(limit, total - start) }, (_, n) => ({
          id: `s${start + n}`,
        }));
        const next = start + items.length;
        return { items, nextCursor: next < total ? String(next) : null };
      }),
    };
    const all = await createHeadsetLibrary({ catalog, listable: () => true }).allScenes();
    expect(HEADSET_ALL_SCENES_LIMIT).toBe(50_000);
    expect(all.items).toHaveLength(6_000);
  });

  it('uses three link boundaries at a time, in order, and drops stale lookahead', async () => {
    let active = 0;
    let high = 0;
    let changed = false;
    const catalog = {
      listScenePage: vi.fn(async ({ cursor, linksOnly }) => {
        const start = Number(cursor);
        if (!linksOnly) {
          high = Math.max(high, ++active);
          await Promise.resolve();
          active--;
        }
        const next = changed && !linksOnly && start === 0 ? 10 : start + 1;
        return {
          items: [{ id: String(start), ...(!linksOnly && { title: 'metadata' }) }],
          nextCursor: next < 7 || next === 10 ? String(next) : null,
        };
      }),
    };
    const run = async () => {
      const lib = createHeadsetLibrary({ catalog, allScenesCache: createAllScenesCache() });
      await lib.allScenes({ linksOnly: true, requireComplete: true });
      return (await lib.allScenes({ requireComplete: true })).items;
    };
    const cards = await run();
    expect(high).toBe(3);
    expect(cards.map((x) => x.id)).toEqual(['0', '1', '2', '3', '4', '5', '6']);
    expect(cards.every((x) => x.title === 'metadata')).toBe(true);
    changed = true;
    expect((await run()).map((x) => x.id)).toEqual(['0', '10']);
  });

  it('never caches partial metadata when a prefetched page fails', async () => {
    let fail = true;
    const catalog = {
      listScenePage: vi.fn(async ({ cursor, linksOnly }) => {
        if (!linksOnly && cursor === 'next' && fail) throw new Error('interrupted');
        return { items: [{ id: cursor || 'first' }], nextCursor: cursor ? null : 'next' };
      }),
    };
    const lib = createHeadsetLibrary({ catalog, allScenesCache: createAllScenesCache() });
    await lib.allScenes({ linksOnly: true, requireComplete: true });
    await expect(lib.allScenes({ requireComplete: true })).rejects.toThrow('Incomplete catalog');
    fail = false;
    expect((await lib.allScenes({ requireComplete: true })).items).toHaveLength(2);
  });

  it('shares one walk per video filter within a minute', async () => {
    let clock = 0;
    const cache = createAllScenesCache({ now: () => clock });
    const catalog = {
      listScenePage: vi.fn(async () => ({ items: [{ id: 'a' }], nextCursor: null })),
    };
    const make = (video) =>
      createHeadsetLibrary({ catalog, video, listable: () => true, allScenesCache: cache });
    await make('').allScenes();
    await make('').allScenes();
    expect(catalog.listScenePage).toHaveBeenCalledTimes(1);
    await make('vr').allScenes();
    expect(catalog.listScenePage).toHaveBeenCalledTimes(2);
    clock = 60_001;
    await make('').allScenes();
    expect(catalog.listScenePage).toHaveBeenCalledTimes(3);
  });

  it('does not keep a walk that stopped at a failed page', async () => {
    const cache = createAllScenesCache();
    const catalog = {
      listScenePage: vi
        .fn()
        .mockRejectedValueOnce(new Error('down'))
        .mockResolvedValue({ items: [{ id: 'a' }], nextCursor: null }),
    };
    const make = () =>
      createHeadsetLibrary({ catalog, listable: () => true, allScenesCache: cache });
    expect((await make().allScenes()).items).toEqual([]);
    expect((await make().allScenes()).items).toEqual([{ id: 'a' }]);
  });
});
