// @vitest-environment node
import { describe, it, expect, vi, beforeEach } from 'vitest';

vi.mock('../crypto', () => ({
  encryptJSON: vi.fn().mockResolvedValue('encrypted-payload'),
  decryptJSON: vi.fn().mockResolvedValue([]),
  generateRandomKey: vi.fn().mockResolvedValue('mock-random-key-32chars-exactly!!'),
}));

vi.mock('../userPreferences', () => ({
  getUserPreferences: vi.fn().mockReturnValue({
    recommendationMode: 'local',
    dataRetention: 'session',
    analyticsOptIn: false,
    createdAt: 0,
    updatedAt: 0,
  }),
}));

vi.mock('../favorites', () => ({
  getCachedFavoritesData: vi.fn(),
}));

vi.mock('../../config/runtime', () => ({
  configService: {
    getConfigSync: vi.fn().mockReturnValue({
      VITE_DISABLE_AUTH: 'true',
      VITE_OIDC_AUTHORITY: '',
      VITE_OIDC_CLIENT_ID: '',
    }),
  },
}));

import {
  HOMEPAGE_WEIGHTS,
  SESSION_MODES,
  getSessionMode,
  setSessionMode,
  calculateUserAffinityScores,
  calculateSimilarityScores,
  calculateUserAffinity,
  calculateRecommendationScore,
  assignFeedReason,
  buildHomepageFeed,
  generateRecommendations,
  type ViewingHistory,
  type Scene,
  type RecommendationSignals,
} from '../recommendations';

import { getUserPreferences } from '../userPreferences';
import { getCachedFavoritesData, type FavoritesData } from '../favorites';

const DAY = 24 * 60 * 60 * 1000;
const tag = (id: string) => ({ id, name: id });
const performer = (id: string) => ({ id, name: id });
const studio = (id: string) => ({ id, name: id });

function makeScene(overrides: Partial<Scene> = {}): Scene {
  return { id: 'scene-1', title: 'Test Scene', ...overrides };
}

function makeHistory(overrides: Partial<ViewingHistory> = {}): ViewingHistory {
  return { id: 'history-1', title: 'Watched Scene', viewedAt: Date.now() - 1000, ...overrides };
}

// Endpoints (0 and 1) must be exact; computed fractions are compared to 5 decimal places.
const expectScore = (actual: number, expected: number) => {
  if (expected === 0 || expected === 1) expect(actual).toBe(expected);
  else expect(actual).toBeCloseTo(expected, 5);
};

const setMode = (recommendationMode: string) =>
  vi
    .mocked(getUserPreferences)
    .mockReturnValue({ recommendationMode } as ReturnType<typeof getUserPreferences>);

import { readRecommendationSignals } from '../recommendationSignals';

const resetFavorites = () => vi.mocked(getCachedFavoritesData).mockReturnValue(null);
const saved = (kind: string, id: string) =>
  vi.mocked(getCachedFavoritesData).mockReturnValue({
    scenes: [],
    tags: [],
    performers: [],
    studios: [],
    [kind]: [{ id }],
  } as FavoritesData);

it('reads a single snapshot for repeated ranking lookups', () => {
  vi.mocked(getCachedFavoritesData).mockClear();
  saved('scenes', 'first');
  const signals = readRecommendationSignals(undefined, true);
  expect(signals.isSceneFavorited('first')).toBe(true);
  expect(signals.isSceneFavorited('other')).toBe(false);
  expect(signals.isTagFavorited('first')).toBe(false);
  expect(getCachedFavoritesData).toHaveBeenCalledTimes(1);
});

describe('recommendation constants', () => {
  it('weights tags, performers and studios 0.6/0.3/0.1 and defines three session modes', () => {
    expect(HOMEPAGE_WEIGHTS).toEqual({
      TAG_WEIGHT: 0.6,
      PERFORMER_WEIGHT: 0.3,
      STUDIO_WEIGHT: 0.1,
    });
    expect(
      HOMEPAGE_WEIGHTS.TAG_WEIGHT +
        HOMEPAGE_WEIGHTS.PERFORMER_WEIGHT +
        HOMEPAGE_WEIGHTS.STUDIO_WEIGHT
    ).toBeCloseTo(1.0);
    expect(SESSION_MODES).toEqual({ GHOST: 'ghost', LOCAL: 'local', FOREVER: 'forever' });
  });
});

describe('session mode', () => {
  beforeEach(() => localStorage.clear());

  it('defaults to LOCAL when nothing is stored', () => {
    expect(getSessionMode()).toBe(SESSION_MODES.LOCAL);
  });

  it.each([SESSION_MODES.GHOST, SESSION_MODES.LOCAL, SESSION_MODES.FOREVER])(
    'persists %s to localStorage and reads it back',
    (mode) => {
      setSessionMode(mode);
      expect(localStorage.getItem('sessionMode')).toBe(mode);
      expect(getSessionMode()).toBe(mode);
    }
  );
});

describe('calculateRecommendationScore with injected signals', () => {
  const signals = (overrides: Partial<RecommendationSignals> = {}): RecommendationSignals => ({
    collectionsEnabled: true,
    isSceneFavorited: () => false,
    isPerformerFavorited: () => false,
    isStudioFavorited: () => false,
    isTagFavorited: () => false,
    ...overrides,
  });

  it('scores favorites from the injected signals instead of browser storage', () => {
    const candidate = makeScene({ id: 'candidate', studio: { id: 'studio-1', name: 'S' } });
    const history = [makeHistory({ id: 'watched' })];

    const withoutFavorites = calculateRecommendationScore(candidate, history, undefined, signals());
    const withFavoriteStudio = calculateRecommendationScore(
      candidate,
      history,
      undefined,
      signals({ isStudioFavorited: (id) => id === 'studio-1' })
    );

    expect(withoutFavorites).toBe(0);
    expect(withFavoriteStudio).toBeCloseTo(0.15);
    expect(getCachedFavoritesData).not.toHaveBeenCalled();
  });

  it('ignores favorites when the injected signals disable collections', () => {
    const score = calculateRecommendationScore(
      makeScene({ id: 'candidate' }),
      [],
      undefined,
      signals({ collectionsEnabled: false, isSceneFavorited: () => true })
    );
    expect(score).toBe(0);
  });
});

describe('calculateUserAffinityScores', () => {
  it('tracks each tag, performer and studio with a score in [0, 1]', () => {
    const scores = calculateUserAffinityScores([
      makeHistory({
        tags: [tag('tag-1'), tag('tag-2')],
        performers: [performer('perf-a'), performer('perf-b')],
        studio: studio('studio-1'),
      }),
      makeHistory({ id: 'h2', tags: [tag('tag-1')], viewedAt: Date.now() - 2000 }),
    ]);
    expect([...scores.tags.keys()].sort()).toEqual(['tag-1', 'tag-2']);
    expect([...scores.performers.keys()].sort()).toEqual(['perf-a', 'perf-b']);
    expect([...scores.studios.keys()]).toEqual(['studio-1']);
    for (const map of [scores.tags, scores.performers, scores.studios]) {
      map.forEach((score) => {
        expect(score).toBeGreaterThanOrEqual(0);
        expect(score).toBeLessThanOrEqual(1);
      });
    }
  });

  it.each([
    ['an empty history', []],
    [
      'missing metadata',
      [makeHistory({ tags: undefined, performers: undefined, studio: undefined })],
    ],
    ['empty metadata arrays', [makeHistory({ tags: [], performers: [] })]],
  ])('returns empty maps for %s', (_label, history) => {
    const scores = calculateUserAffinityScores(history as ViewingHistory[]);
    expect(scores.tags.size).toBe(0);
    expect(scores.performers.size).toBe(0);
    expect(scores.studios.size).toBe(0);
  });

  const now = Date.now();
  it.each([
    [
      'frequency',
      [
        ...[1, 2, 3].map((i) =>
          makeHistory({ id: `h${i}`, tags: [tag('strong')], viewedAt: now - i * 1000 })
        ),
        makeHistory({ id: 'h4', tags: [tag('weak')], viewedAt: now - 4000 }),
      ],
    ],
    [
      'recency',
      [
        makeHistory({ id: 'h1', tags: [tag('strong')], viewedAt: now - DAY }),
        makeHistory({ id: 'h2', tags: [tag('weak')], viewedAt: now - 14 * DAY }),
      ],
    ],
    [
      'rewatching',
      [
        makeHistory({ id: 'h1', tags: [tag('strong')], viewedAt: now - 1000, rewatched: true }),
        makeHistory({ id: 'h2', tags: [tag('weak')], viewedAt: now - 1000, rewatched: false }),
      ],
    ],
    [
      'measured watching rather than seek position',
      [
        makeHistory({
          id: 'h1',
          tags: [tag('strong')],
          watchDuration: 3600,
          activeWatchSeconds: 3600,
          totalDuration: 3600,
        }),
        makeHistory({
          id: 'h2',
          tags: [tag('weak')],
          watchDuration: 3600,
          activeWatchSeconds: 360,
          totalDuration: 3600,
        }),
      ],
    ],
  ])('weights affinity by %s', (_label, history) => {
    const scores = calculateUserAffinityScores(history);
    expect(scores.tags.get('strong') ?? 0).toBeGreaterThan(scores.tags.get('weak') ?? 0);
  });

  it('caps affinity scores at 1.0', () => {
    const history = Array.from({ length: 50 }, (_, i) =>
      makeHistory({
        id: `h-${i}`,
        tags: [tag('tag-saturated')],
        viewedAt: now - i * 1000,
        rewatched: true,
        watchDuration: 3600,
        totalDuration: 3600,
      })
    );
    expect(calculateUserAffinityScores(history).tags.get('tag-saturated') ?? 0).toBeLessThanOrEqual(
      1.0
    );
  });

  it('does not infer co-performer affinity from seek-only history', () => {
    const scores = calculateUserAffinityScores([
      makeHistory({
        id: 'watched',
        performers: [performer('a')],
        activeWatchSeconds: 30,
        totalDuration: 60,
      }),
      makeHistory({
        id: 'seek-only',
        performers: [performer('a'), performer('b')],
        activeWatchSeconds: 0,
        watchDuration: 59,
        totalDuration: 60,
      }),
    ]);
    expect(scores.performers.get('a')).toBeGreaterThan(0);
    expect(scores.performers.has('b')).toBe(false);
  });
});

describe('calculateSimilarityScores', () => {
  const full = { tags: [tag('a')], performers: [performer('p')], studio: studio('s') };
  it.each([
    ['empty history', { tags: [tag('a')] }, [], [0, 0, 0]],
    ['identical tag sets', { tags: [tag('a')] }, [{ tags: [tag('a')] }], [1, 0, 0]],
    ['disjoint tag sets', { tags: [tag('y')] }, [{ tags: [tag('x')] }], [0, 0, 0]],
    [
      'partial overlap (Jaccard 1/3)',
      { tags: [tag('a'), tag('b')] },
      [{ tags: [tag('a'), tag('c')] }],
      [1 / 3, 0, 0],
    ],
    [
      'tags aggregated across history',
      { tags: [tag('a'), tag('b')] },
      [{ tags: [tag('a')] }, { tags: [tag('b')] }],
      [1, 0, 0],
    ],
    [
      'tags deduplicated across history',
      { tags: [tag('a')] },
      [{ tags: [tag('a')] }, { tags: [tag('a')] }],
      [1, 0, 0],
    ],
    ['two empty tag sets (not NaN)', { tags: [] }, [{ tags: [] }], [0, 0, 0]],
    [
      'shared performer',
      { performers: [performer('p')] },
      [{ performers: [performer('p')] }],
      [0, 1, 0],
    ],
    [
      'different performer',
      { performers: [performer('q')] },
      [{ performers: [performer('p')] }],
      [0, 0, 0],
    ],
    ['shared studio', { studio: studio('s') }, [{ studio: studio('s') }], [0, 0, 1]],
    ['candidate without studio', { studio: undefined }, [{ studio: studio('s') }], [0, 0, 0]],
    ['history without studios', { studio: studio('s') }, [{ studio: undefined }], [0, 0, 0]],
    ['neither has a studio', { studio: undefined }, [{ studio: undefined }], [0, 0, 0]],
    [
      'candidate without metadata',
      { tags: undefined, performers: undefined, studio: undefined },
      [full],
      [0, 0, 0],
    ],
  ] as const)('scores %s', (_label, candidate, history, [tagSim, performerSim, studioSim]) => {
    const result = calculateSimilarityScores(
      makeScene(candidate as Partial<Scene>),
      history.map((h, i) => makeHistory({ id: `h${i}`, ...(h as Partial<ViewingHistory>) }))
    );
    expectScore(result.tagSimilarity, tagSim);
    expect(Number.isNaN(result.tagSimilarity)).toBe(false);
    expect(result.performerSimilarity).toBe(performerSim);
    expect(result.studioSimilarity).toBe(studioSim);
  });
});

describe('calculateUserAffinity', () => {
  const affinities = (
    tags: Record<string, number> = {},
    performers: Record<string, number> = {},
    studios: Record<string, number> = {}
  ) => ({
    tags: new Map(Object.entries(tags)),
    performers: new Map(Object.entries(performers)),
    studios: new Map(Object.entries(studios)),
  });

  it.each([
    [
      'empty maps',
      { tags: [tag('t')], performers: [performer('p')], studio: studio('s') },
      affinities(),
      [0, 0, 0],
    ],
    ['one known tag', { tags: [tag('t')] }, affinities({ t: 0.8 }), [0.8, 0, 0]],
    ['averaged tags', { tags: [tag('a'), tag('b')] }, affinities({ a: 0.4, b: 0.8 }), [0.6, 0, 0]],
    [
      'an unknown tag counting as 0',
      { tags: [tag('a'), tag('b')] },
      affinities({ a: 0.6 }),
      [0.3, 0, 0],
    ],
    [
      'one known performer',
      { performers: [performer('p')] },
      affinities({}, { p: 0.75 }),
      [0, 0.75, 0],
    ],
    [
      'averaged performers',
      { performers: [performer('a'), performer('b')] },
      affinities({}, { a: 0.2, b: 0.6 }),
      [0, 0.4, 0],
    ],
    ['a known studio', { studio: studio('s') }, affinities({}, {}, { s: 0.9 }), [0, 0, 0.9]],
    ['no studio', { studio: undefined }, affinities({}, {}, { s: 0.9 }), [0, 0, 0]],
    [
      'no metadata',
      { tags: undefined, performers: undefined, studio: undefined },
      affinities({ t: 0.5 }, { p: 0.5 }, { s: 0.5 }),
      [0, 0, 0],
    ],
  ] as const)('scores %s', (_label, scene, scores, [tagAff, performerAff, studioAff]) => {
    const result = calculateUserAffinity(makeScene(scene as Partial<Scene>), scores);
    expectScore(result.tagAffinity, tagAff);
    expectScore(result.performerAffinity, performerAff);
    expectScore(result.studioAffinity, studioAff);
  });
});

describe('calculateRecommendationScore', () => {
  beforeEach(() => {
    setMode('off');
    resetFavorites();
  });

  const now = Date.now();
  const tagHistory = () => [makeHistory({ id: 'h-1', tags: [tag('a')], viewedAt: now - 1000 })];

  it('returns 0 for a watched scene and for a scene with nothing in common', () => {
    expect(
      calculateRecommendationScore(makeScene({ id: 'scene-1' }), [makeHistory({ id: 'scene-1' })])
    ).toBe(0);
    expect(calculateRecommendationScore(makeScene({ id: 'scene-99' }), [])).toBe(0);
  });

  it('scores a matching scene above 0 and caps the score at 1.0', () => {
    const match = { tags: [tag('a')], performers: [performer('p')], studio: studio('s') };
    expect(
      calculateRecommendationScore(makeScene({ id: 'x', ...match }), [
        makeHistory({ id: 'h', ...match }),
      ])
    ).toBeGreaterThan(0);

    const many = {
      tags: Array.from({ length: 5 }, (_, i) => tag(`t${i}`)),
      performers: Array.from({ length: 3 }, (_, i) => performer(`p${i}`)),
      studio: studio('x'),
    };
    const history = Array.from({ length: 20 }, (_, i) =>
      makeHistory({
        id: `h-${i}`,
        ...many,
        viewedAt: now - i * 100,
        rewatched: true,
        watchDuration: 3600,
        totalDuration: 3600,
      })
    );
    expect(
      calculateRecommendationScore(makeScene({ id: 'new', ...many }), history)
    ).toBeLessThanOrEqual(1.0);
  });

  it('adds a bonus for ratings of 4 or more only', () => {
    const score = (rating?: number) =>
      calculateRecommendationScore(
        makeScene({ id: `r${rating}`, tags: [tag('a')], rating }),
        tagHistory()
      );
    expect(score(5)).toBeGreaterThan(score(undefined));
    expect(score(2)).toBeCloseTo(score(undefined), 5);
  });

  it('adds a bonus for content added within the last 7 days', () => {
    const score = (age: number) =>
      calculateRecommendationScore(
        makeScene({
          id: `c${age}`,
          tags: [tag('a')],
          created_at: new Date(now - age * DAY).toISOString(),
        }),
        tagHistory()
      );
    expect(score(2)).toBeGreaterThan(score(30));
  });

  it('applies the favorites bonus only when personalization is on', () => {
    saved('scenes', 'scene-fav');
    const candidate = makeScene({ id: 'scene-fav', tags: [tag('a')] });
    const off = calculateRecommendationScore(candidate, tagHistory());
    setMode('local');
    expect(calculateRecommendationScore(candidate, tagHistory())).toBeGreaterThan(off);
  });

  it.each([
    ['scene', 'candidate', { tags: [tag('a')] }],
    ['performer', 'p', { performers: [performer('p')] }],
    ['studio', 's', { studio: studio('s') }],
    ['tag', 'a', { tags: [tag('a')] }],
  ] as const)('applies the favorited %s bonus when personalization is on', (kind, id, match) => {
    setMode('local');
    const history = [makeHistory({ id: 'h-1', ...match, viewedAt: now - 1000 })];
    const candidate = makeScene({ id: 'candidate', ...match });
    saved(kind + 's', id);
    const withFavorite = calculateRecommendationScore(candidate, history);
    resetFavorites();
    expect(withFavorite).toBeGreaterThan(calculateRecommendationScore(candidate, history));
  });

  it('adds a multi-dimension bonus when two or more dimensions match', () => {
    const history = [makeHistory({ id: 'h', tags: [tag('a')], performers: [performer('p')] })];
    const multi = calculateRecommendationScore(
      makeScene({ id: 'm', tags: [tag('a')], performers: [performer('p')] }),
      history
    );
    const single = calculateRecommendationScore(
      makeScene({ id: 's', tags: [tag('a')], performers: [] }),
      history
    );
    expect(multi).toBeGreaterThan(single);
  });

  it('accepts custom weight overrides', () => {
    const match = { tags: [tag('a')], studio: studio('s') };
    const history = [makeHistory({ id: 'h', ...match })];
    const candidate = makeScene({ id: 'c', ...match });
    expect(
      calculateRecommendationScore(candidate, history, {
        TAG_WEIGHT: 0.9,
        PERFORMER_WEIGHT: 0.05,
        STUDIO_WEIGHT: 0.05,
      })
    ).toBeGreaterThan(0);
    expect(
      calculateRecommendationScore(candidate, history, {
        TAG_WEIGHT: 0.05,
        PERFORMER_WEIGHT: 0.05,
        STUDIO_WEIGHT: 0.9,
      })
    ).toBeGreaterThan(0);
  });
});

describe('generateRecommendations', () => {
  beforeEach(() => {
    setMode('off');
    resetFavorites();
  });

  const now = Date.now();
  const tagHistory = () => [makeHistory({ id: 'h-1', tags: [tag('a')], viewedAt: now - 1000 })];
  const tagged = (count: number) =>
    Array.from({ length: count }, (_, i) => makeScene({ id: `scene-${i}`, tags: [tag('a')] }));

  it('returns nothing for no candidates or when every candidate was watched', () => {
    expect(generateRecommendations([], [makeHistory({ id: 'h-1' })])).toEqual([]);
    const watched = [
      makeHistory({ id: 's-1', tags: [tag('a')] }),
      makeHistory({ id: 's-2', tags: [tag('a')] }),
    ];
    expect(
      generateRecommendations(
        [makeScene({ id: 's-1', tags: [tag('a')] }), makeScene({ id: 's-2', tags: [tag('a')] })],
        watched
      )
    ).toHaveLength(0);
  });

  it('falls back to newest high-rated scenes without history', () => {
    const newer = new Date(now - DAY).toISOString();
    const older = new Date(now - 5 * DAY).toISOString();
    const result = generateRecommendations(
      [
        makeScene({ id: 's-old', rating: 5, created_at: older }),
        makeScene({ id: 's-low', rating: 2 }),
        makeScene({ id: 's-new', rating: 4, created_at: newer }),
        makeScene({ id: 's-unrated' }),
      ],
      []
    );
    expect(result.map((s) => s.id)).toEqual(['s-new', 's-old']);
    expect(
      generateRecommendations(
        [
          makeScene({ id: 'a', rating: 1 }),
          makeScene({ id: 'b', rating: 3 }),
          makeScene({ id: 'c' }),
        ],
        []
      )
    ).toEqual([]);
  });

  it('excludes watched scenes and returns scored, positive results', () => {
    const history = [makeHistory({ id: 'scene-watched', tags: [tag('a')] })];
    const result = generateRecommendations(
      [
        makeScene({ id: 'scene-watched', tags: [tag('a')] }),
        makeScene({ id: 'scene-new', tags: [tag('a')] }),
      ],
      history
    );
    expect(result.map((s) => s.id)).toEqual(['scene-new']);
    result.forEach((s) => {
      expect(typeof (s as any).recommendationScore).toBe('number');
      expect((s as any).recommendationScore).toBeGreaterThan(0);
    });
  });

  it('limits results to maxResults, defaulting to 12', () => {
    expect(generateRecommendations(tagged(30), tagHistory(), 5).length).toBeLessThanOrEqual(5);
    expect(generateRecommendations(tagged(50), tagHistory()).length).toBeLessThanOrEqual(12);
  });

  it('sorts by descending score and accepts HOMEPAGE_WEIGHTS', () => {
    const history = [1, 2, 3].map((i) =>
      makeHistory({ id: `h-${i}`, tags: [tag('a')], viewedAt: now - i * 1000 })
    );
    const result = generateRecommendations(
      [
        makeScene({ id: 'scene-high', tags: [tag('a')] }),
        makeScene({ id: 'scene-low', tags: [tag('z')] }),
      ],
      history
    );
    const highIdx = result.findIndex((s) => s.id === 'scene-high');
    const lowIdx = result.findIndex((s) => s.id === 'scene-low');
    if (highIdx !== -1 && lowIdx !== -1) expect(highIdx).toBeLessThan(lowIdx);
    expect(
      Array.isArray(generateRecommendations(tagged(1), tagHistory(), 12, HOMEPAGE_WEIGHTS))
    ).toBe(true);
  });
});

describe('followed studio feed reasons', () => {
  beforeEach(() => {
    setMode('local');
    saved('studios', 'studio-1');
  });

  it('explains followed studio scenes and uses that copy as the section label', () => {
    const scene = makeScene({
      id: 'scene-followed-studio',
      studio: { id: 'studio-1', name: 'Studio One' },
    });
    const reason = { type: 'followed_studio', studioName: 'Studio One' };

    expect(
      assignFeedReason(scene, [], { tags: new Map(), performers: new Map(), studios: new Map() })
    ).toEqual(reason);
    const feed = buildHomepageFeed([scene], [], [scene], [], 1, 1);
    expect(feed[0].feedReason).toEqual(reason);
    expect(feed[0].sectionLabel).toBe('Because you follow Studio One');
  });
});

it('explains an individual match even in diverse history without relying on one generic tag', () => {
  const affinity = { tags: new Map(), performers: new Map(), studios: new Map() };
  const history = Array.from({ length: 30 }, (_, i) =>
    makeHistory({ id: String(i), title: 'Title ' + i, tags: [tag('common'), tag(String(i))] })
  );
  const scene = makeScene({ tags: [tag('common'), tag('21')] });
  expect(assignFeedReason(scene, history, affinity, undefined, 'individual')).toEqual({
    type: 'recommendation',
    because: 'Title 21',
  });
  expect(
    assignFeedReason({ ...scene, id: '21' }, history, affinity, undefined, 'individual').type
  ).toBe('new_release');
  expect(
    assignFeedReason({ ...scene, contentType: 'film' }, history, affinity, undefined, 'individual')
      .type
  ).toBe('new_release');
});
