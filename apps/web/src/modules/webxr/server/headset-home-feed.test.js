// @vitest-environment node
import { execFileSync } from 'node:child_process';
import { readFileSync } from 'node:fs';

import { describe, expect, it } from 'vitest';

import fixture from '../../../platform/velvet/fixtures/home-feed-cases.json';
import { composeHomepageFeed, toRecommendationScene } from '../../homepage/homeFeed';
import { homeFeedCaseInput } from '../../homepage/__tests__/homeFeedCases';
import {
  HOME_CONTINUE_LIMIT,
  HOME_FEED_MAX_IDS,
  headsetHomeInput,
  headsetHomeRails,
  headsetHomeVrFilter,
  readHomeFeedBody,
} from './headset-home-feed.js';

const uuid = (index) => `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`;
const NOW = Date.parse('2026-12-04T12:00:00Z');
const HUB = {
  exposure: {},
  delivered: [],
  sessionMode: 'local',
  thumbnailSize: 'medium',
  now: NOW,
  vrFilter: 'all',
};
// A Core scene list item.
const coreItem = (index, extra = {}) => ({
  id: uuid(index),
  libraryId: 'lib',
  title: `Scene ${index}`,
  description: '',
  durationMs: 600_000,
  width: 3840,
  height: 1920,
  isVr: false,
  createdAt: '2026-11-01T00:00:00Z',
  artworkState: 'ready',
  artworkUrl: `/art/${index}`,
  studios: [{ id: uuid(500 + (index % 2)), name: `Studio ${index % 2}` }],
  performers: [{ id: uuid(600 + (index % 3)), name: `Performer ${index % 3}` }],
  tags: [],
  ...extra,
});
// The Core reads /home makes, as the route hands them over.
const home = (overrides = {}) => ({
  libraryId: 'lib',
  preferences: { recommendationMode: 'local' },
  visual: null,
  catalog: [],
  candidates: [],
  history: [],
  directory: [],
  favorites: null,
  favoriteScenes: null,
  feedback: [],
  continuing: [],
  ...overrides,
});
const idCard = (scene) => ({ id: scene.id });
const ids = (items) => items.map((item) => item.id);

// Web's Home as homeFeed.ts composes one fixture case.
const webHome = (result) => ({
  continue: result.continueWatchingVisible ? ids(result.continueWatching) : null,
  performer:
    result.featuredPerformer && result.performerRail.length
      ? {
          kind: result.featuredPerformerHeading.startsWith('Because you liked ')
            ? 'favorite_performer'
            : 'watched_performer',
          title: result.featuredPerformerHeading,
          name: result.featuredPerformer.name,
          items: ids(result.performerRail),
        }
      : null,
  feed: ids(result.feed),
  sections: result.feed.flatMap((item, index) =>
    item.sectionBreak
      ? [
          {
            index,
            kind: item.feedReason.type,
            title: item.sectionLabel,
            name: item.feedReason.studioName ?? item.feedReason.performerName ?? null,
          },
        ]
      : []
  ),
  performers: ids(result.performerList),
});
// The same, read back from the Hub's rails.
const hubHome = ({ rails, performers }) => {
  const sections = rails.filter((rail) => rail.key.startsWith('feed:'));
  const performer = rails.find((rail) => rail.key === 'performer');
  let index = 0;
  return {
    continue: rails.find((rail) => rail.key === 'continue')?.items.map((card) => card.id) ?? null,
    performer: performer
      ? {
          kind: performer.kind,
          title: performer.title,
          name: performer.name,
          items: ids(performer.items),
        }
      : null,
    feed: sections.flatMap((rail) => ids(rail.items)),
    sections: sections.map((rail) => {
      const section = { index, kind: rail.kind, title: rail.title, name: rail.name };
      index += rail.items.length;
      return section;
    }),
    performers: ids(performers),
  };
};

describe('Home for the Hub, against Web’s homeFeed.ts on every shared case', () => {
  it.each(fixture.cases)('$name', ({ input }) => {
    const feedInput = homeFeedCaseInput(input, fixture.constants.discoverySeed);
    expect(hubHome(headsetHomeRails({ input: feedInput, continueScenes: [] }, idCard))).toEqual(
      webHome(composeHomepageFeed(feedInput))
    );
  });
});

describe('headsetHomeInput', () => {
  it('reads Web’s settings from the account’s documents, with Web’s defaults', () => {
    const { input } = headsetHomeInput(home({ preferences: null }), HUB);
    expect(input).toMatchObject({
      recommendationMode: 'off',
      contentCategory: 'all',
      watchedSceneVisibility: 'show',
      excludedEntities: { scenes: [], studios: [], performers: [], tags: [] },
      sessionMode: 'local',
      thumbnailSize: 'medium',
      vrFilter: 'all',
      extra: [],
      discoverySeed: 'home-v1',
      now: NOW,
    });
    expect(input.signals.collectionsEnabled).toBe(false);
    const visual = {
      contentCategory: 'gay',
      watchedSceneVisibility: 'hide',
      excludedEntities: { tags: [{ id: uuid(700), name: 'Tag' }] },
    };
    const set = headsetHomeInput(
      home({ preferences: { recommendationMode: 'account' }, visual }),
      HUB
    );
    expect(set.input).toMatchObject({
      recommendationMode: 'account',
      contentCategory: 'gay',
      watchedSceneVisibility: 'hide',
      excludedEntities: { tags: [{ id: uuid(700), name: 'Tag' }] },
    });
  });

  it('maps Core scenes as Web’s Home does', () => {
    const { input } = headsetHomeInput(
      home({
        catalog: [coreItem(1)],
        candidates: [{ scene: coreItem(2), sources: ['recent'], score: 1, reasons: [] }],
      }),
      HUB
    );
    expect(input.catalog).toEqual([toRecommendationScene(coreItem(1))]);
    expect(input.candidates).toEqual([
      { ...toRecommendationScene(coreItem(2)), recommendationSources: ['recent'] },
    ]);
  });

  it('maps Core history as Web holds it; none unavailable, none in a ghost session', () => {
    const entries = [
      {
        sceneId: uuid(1),
        viewedAt: '2026-12-01T00:00:00Z',
        title: 'Seen',
        watchedSeconds: 30,
        durationSeconds: 60,
        playCount: 2,
        thumbnailUrl: '/thumb',
        performers: [],
        tags: [],
      },
      { sceneId: uuid(2), viewedAt: '2026-12-02T00:00:00Z', unavailable: true },
    ];
    const { input } = headsetHomeInput(home({ history: entries }), HUB);
    expect(input.history).toHaveLength(1);
    expect(input.history[0]).toMatchObject({
      id: uuid(1),
      title: 'Seen',
      viewedAt: Date.parse('2026-12-01T00:00:00Z'),
      watchDuration: 30,
      totalDuration: 60,
      rewatched: true,
      playCount: 2,
      paths: { screenshot: '/thumb' },
      files: [{ duration: 60 }],
    });
    const ghost = headsetHomeInput(home({ history: entries }), { ...HUB, sessionMode: 'ghost' });
    expect(ghost.input.history).toEqual([]);
  });

  it.each([
    ['off', { recommendationMode: 'off' }, []],
    ['not chosen', null, []],
    ['on', { recommendationMode: 'local' }, [uuid(1)]],
  ])(
    'hides watched scenes by the history with personalization %s',
    (_name, preferences, hidden) => {
      const scenes = [coreItem(1), coreItem(2)];
      const { input } = headsetHomeInput(
        home({
          preferences,
          visual: { watchedSceneVisibility: 'hide' },
          catalog: scenes,
          history: [{ sceneId: uuid(1), viewedAt: '2026-12-01T00:00:00Z', watchedSeconds: 600 }],
        }),
        HUB
      );
      expect(ids(input.history)).toEqual(hidden);
      const { rails } = headsetHomeRails({ input, continueScenes: [] }, idCard);
      const shown = new Set(rails.flatMap((rail) => ids(rail.items)));
      expect(ids(scenes).filter((id) => !shown.has(id))).toEqual(hidden);
    }
  );

  it('keeps feedback and exposure only while personalization is on, keyed by library', () => {
    const rows = [
      {
        action: 'dismiss',
        kind: 'scene',
        id: uuid(1),
        libraryId: 'lib',
        updatedAt: '2026-11-01T00:00:00Z',
      },
    ];
    const hub = { ...HUB, exposure: { [uuid(2)]: NOW - 1000 } };
    const on = headsetHomeInput(home({ feedback: rows }), hub).input;
    expect(on.feedback).toEqual(rows);
    expect(on.exposure).toEqual({ [`lib:${uuid(2)}`]: NOW - 1000 });
    const off = headsetHomeInput(
      home({ preferences: { recommendationMode: 'off' }, feedback: rows }),
      hub
    ).input;
    expect(off.feedback).toEqual([]);
    expect(off.exposure).toEqual({});
  });

  it('names favorites as signals and keeps favorite performers in Core’s order', () => {
    const { input } = headsetHomeInput(
      home({
        favorites: {
          performers: [
            { id: uuid(601), name: 'B', createdAt: '2026-11-02T00:00:00Z' },
            { id: uuid(600), name: 'A' },
          ],
          studios: [{ id: uuid(500), name: 'S' }],
          tags: [{ id: uuid(700), name: 'T' }],
        },
        favoriteScenes: new Set([uuid(1)]),
      }),
      HUB
    );
    expect(input.favoritePerformers).toEqual([
      { id: uuid(601), name: 'B' },
      { id: uuid(600), name: 'A' },
    ]);
    const { signals } = input;
    expect([
      signals.collectionsEnabled,
      signals.isSceneFavorited(uuid(1)),
      signals.isPerformerFavorited(uuid(600)),
      signals.isStudioFavorited(uuid(500)),
      signals.isTagFavorited(uuid(700)),
      signals.isTagFavorited(uuid(701)),
    ]).toEqual([true, true, true, true, true, false]);
  });

  it('maps the performer directory and Continue rows as Web does', () => {
    const { input, continueScenes } = headsetHomeInput(
      home({
        directory: [
          { id: uuid(600), name: 'A', sceneCount: 3, artworkState: 'ready', artworkUrl: '/a' },
          { id: uuid(601), name: 'B', sceneCount: 1, artworkState: 'missing', artworkUrl: '/b' },
        ],
        continuing: [
          {
            positionMs: 15_000,
            durationMs: 60_000,
            updatedAt: '2026-12-02T12:00:00Z',
            scene: coreItem(3),
          },
          { positionMs: 1, durationMs: 2, updatedAt: '2026-12-02T12:00:00Z', scene: null },
        ],
      }),
      HUB
    );
    expect(input.directory).toEqual([
      { id: uuid(600), name: 'A', sceneCount: 3, image_path: '/a' },
      { id: uuid(601), name: 'B', sceneCount: 1, image_path: undefined },
    ]);
    expect(input.continueWatching).toEqual([
      {
        sceneId: uuid(3),
        positionSeconds: 15,
        durationSeconds: 60,
        completed: false,
        updatedAt: Date.parse('2026-12-02T12:00:00Z') / 1000,
      },
    ]);
    expect(continueScenes).toEqual([toRecommendationScene(coreItem(3))]);
  });
});

describe('headsetHomeRails', () => {
  const continuing = (count) =>
    Array.from({ length: count }, (_, index) => ({
      positionMs: 120_000,
      durationMs: 600_000,
      updatedAt: new Date(Date.UTC(2026, 11, 1, 0, 60 - index)).toISOString(),
      scene: coreItem(index + 1),
    }));

  it('lists Continue first from the rows’ own scenes, without blocked content, at most 20', () => {
    const composed = headsetHomeInput(
      home({
        continuing: continuing(25),
        visual: { excludedEntities: { scenes: [{ id: uuid(1), name: 'Scene 1' }] } },
      }),
      HUB
    );
    const [first] = headsetHomeRails(composed, idCard).rails;
    expect(first).toMatchObject({
      key: 'continue',
      kind: 'continue',
      title: 'Continue Watching',
      name: null,
    });
    expect(first.items).toHaveLength(HOME_CONTINUE_LIMIT);
    expect(first.items[0].id).toBe(uuid(2));
    expect(ids(first.items)).not.toContain(uuid(1));
  });

  it('shows no Continue with personalization off or in a ghost session', () => {
    for (const [preferences, sessionMode] of [
      [{ recommendationMode: 'off' }, 'local'],
      [{ recommendationMode: 'local' }, 'ghost'],
    ]) {
      const composed = headsetHomeInput(home({ preferences, continuing: continuing(3) }), {
        ...HUB,
        sessionMode,
      });
      expect(headsetHomeRails(composed, idCard).rails.map((rail) => rail.key)).not.toContain(
        'continue'
      );
    }
  });

  it('leaves out scenes without a card, and rails left empty', () => {
    const composed = headsetHomeInput(home({ catalog: [coreItem(1), coreItem(2)] }), HUB);
    const { rails } = headsetHomeRails(composed, (scene) =>
      scene.id === uuid(1) ? null : idCard(scene)
    );
    expect(rails.flatMap((rail) => ids(rail.items))).toEqual([uuid(2)]);
    expect(rails.every((rail) => rail.items.length > 0)).toBe(true);
  });

  it('keys a feed rail by the first card it shows, not a dropped scene', () => {
    const composed = headsetHomeInput(
      home({ catalog: Array.from({ length: 6 }, (_, index) => coreItem(index + 1)) }),
      HUB
    );
    const all = headsetHomeRails(composed, idCard).rails.filter((rail) => rail.key !== 'continue');
    const dropped = all[0].items[0].id;
    const { rails } = headsetHomeRails(composed, (scene) =>
      scene.id === dropped ? null : idCard(scene)
    );
    const feedRails = rails.filter((rail) => rail.key.startsWith('feed:'));
    expect(feedRails.length).toBeGreaterThan(0);
    for (const rail of feedRails) expect(rail.key).toBe(`feed:${rail.items[0].id}`);
    expect(feedRails.map((rail) => rail.key)).not.toContain(`feed:${dropped}`);
  });

  it('holds Web’s Continue limit', () => {
    const source = readFileSync(
      new URL('../../../platform/query/continueWatchingQueryOptions.ts', import.meta.url),
      'utf8'
    );
    expect(Number(source.match(/export const HOME_CONTINUE_LIMIT = (\d+);/)[1])).toBe(
      HOME_CONTINUE_LIMIT
    );
  });

  it('runs in plain Node, as the production server loads it', () => {
    const sample = home({
      catalog: Array.from({ length: 12 }, (_, index) => coreItem(index + 1)),
      continuing: continuing(2),
      favorites: { performers: [{ id: uuid(600), name: 'Performer 0' }], studios: [], tags: [] },
    });
    const script = `
      const { headsetHomeInput, headsetHomeRails } = await import(${JSON.stringify(
        new URL('./headset-home-feed.js', import.meta.url).href
      )});
      const composed = headsetHomeInput(${JSON.stringify(sample)}, ${JSON.stringify(HUB)});
      process.stdout.write(JSON.stringify(headsetHomeRails(composed, (scene) => ({ id: scene.id }))));
    `;
    const output = execFileSync(process.execPath, ['--input-type=module', '-e', script], {
      encoding: 'utf8',
    });
    expect(JSON.parse(output)).toEqual(headsetHomeRails(headsetHomeInput(sample, HUB), idCard));
  });
});

describe('readHomeFeedBody', () => {
  it('fills every field Web’s Home needs, and moves exposure to the server’s clock', () => {
    expect(readHomeFeedBody(undefined, 5)).toEqual({
      exposure: {},
      delivered: [],
      sessionMode: 'local',
      thumbnailSize: 'medium',
      now: 5,
    });
    expect(
      readHomeFeedBody(
        {
          exposure: { [uuid(1)]: 1_000 },
          delivered: [uuid(2)],
          sessionMode: 'ghost',
          thumbnailSize: 'small',
          now: 2_000,
        },
        10_000
      )
    ).toEqual({
      exposure: { [uuid(1)]: 9_000 },
      delivered: [uuid(2)],
      sessionMode: 'ghost',
      thumbnailSize: 'small',
      now: 10_000,
    });
  });

  it('takes Core’s UUIDv7 scene ids', () => {
    const v7 = '0195f3a2-1111-7000-8000-000000000001';
    expect(readHomeFeedBody({ exposure: { [v7]: 1_000 }, delivered: [v7] }, 5)).toEqual({
      exposure: { [v7]: 1_000 },
      delivered: [v7],
      sessionMode: 'local',
      thumbnailSize: 'medium',
      now: 5,
    });
  });

  it('takes the largest body within 16 KiB', () => {
    const body = {
      exposure: Object.fromEntries(
        Array.from({ length: HOME_FEED_MAX_IDS }, (_, i) => [uuid(i), NOW])
      ),
      delivered: Array.from({ length: HOME_FEED_MAX_IDS }, (_, i) => uuid(1000 + i)),
      sessionMode: 'forever',
      thumbnailSize: 'medium',
      now: NOW,
    };
    expect(JSON.stringify(body).length).toBeLessThan(16 * 1024);
    expect(readHomeFeedBody(body, NOW)).not.toBeNull();
  });

  it.each([
    ['a list', []],
    ['an exposure list', { exposure: [] }],
    ['an exposure key that is not a scene id', { exposure: { nope: 1 } }],
    ['a fractional exposure time', { exposure: { [uuid(1)]: 1.5 } }],
    ['a negative exposure time', { exposure: { [uuid(1)]: -1 } }],
    [
      'too many exposure entries',
      { exposure: Object.fromEntries(Array.from({ length: 151 }, (_, i) => [uuid(i), 1])) },
    ],
    ['delivered that is not a list', { delivered: uuid(1) }],
    ['a delivered id that is not a scene id', { delivered: ['x'] }],
    ['too many delivered cards', { delivered: Array.from({ length: 151 }, (_, i) => uuid(i)) }],
    ['an unknown session mode', { sessionMode: 'incognito' }],
    ['an unknown thumbnail size', { thumbnailSize: 'huge' }],
    ['a clock that is not a time', { now: 'soon' }],
    ['a zero clock', { now: 0 }],
  ])('refuses %s', (_name, body) => {
    expect(readHomeFeedBody(body, NOW)).toBeNull();
  });
});

describe('headsetHomeVrFilter', () => {
  it.each([
    ['', null, { vrFilter: 'all', video: '' }],
    ['vr', { vrFilter: 'no-vr' }, { vrFilter: 'vr-only', video: 'vr' }],
    ['flat', null, { vrFilter: 'no-vr', video: 'flat' }],
    ['', { vrFilter: 'no-vr' }, { vrFilter: 'no-vr', video: 'flat' }],
    ['', { vrFilter: 'sideways' }, { vrFilter: 'all', video: '' }],
    ['toString', null, { vrFilter: 'all', video: '' }],
    ['__proto__', { vrFilter: 'no-vr' }, { vrFilter: 'no-vr', video: 'flat' }],
  ])('takes %j over the account’s %j', (video, visual, expected) => {
    expect(headsetHomeVrFilter(video, visual)).toEqual(expected);
  });
});
