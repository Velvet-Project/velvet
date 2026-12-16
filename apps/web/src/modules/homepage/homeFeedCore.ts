// The home feed's composition rules, as pure functions over explicit inputs.
//
// Web composes its Home on the client, and Web's server composes the VR Hub's with these same
// functions (modules/webxr/server/headset-home-feed.js). The server loads this module with Node's
// type stripping, so every runtime import here, and in what it imports, names its .ts file and
// reaches no browser module (homeFeed.node.test.ts). Native clients reproduce the rules, and
// api/fixtures/home-feed-cases.json (synced to src/platform/velvet/fixtures/home-feed-cases.json)
// holds the cases they all check. A change to a rule here changes the fixture's expectations.
// These functions never read the clock, storage or settings: time, favorites signals and the
// discovery seed are arguments. The browser adapters (the homepage hooks and Homepage) supply them.
import type { ContentFilter, VRFilter, WatchedSceneVisibility } from '../../types/filters';
import type { RecommendationMode } from '../../utils/userPreferences';
import type { ExcludedEntities } from '../../platform/settings/entityExclusions';
import type { CanonicalScenePage } from '../../platform/velvet/canonicalScenesSdk';
import { filterScenesByExcludedEntities } from '../../platform/settings/entityExclusions.ts';
import { filterVRContent } from '../../utils/browseFilters.ts';
import type { filterContent as categoryFilter } from '../../utils/contentCategory.ts';
import {
  buildHomepageFeed,
  generateRecommendations,
  getRecommendedPerformers,
  HOMEPAGE_WEIGHTS,
  type FeedItem,
  type RecommendationSignals,
  type Scene,
  type ViewingHistory,
} from '../../utils/recommendationScoring.ts';
import type { PlaybackProgress } from '../../hooks/playbackProgressStore';
import type { RecommendationFeedback } from '../user-data/recommendationFeedback';
import { applyRecommendationFeedback } from '../recommendations/feedbackOrder.ts';
import { appendStableFeed, markFeedSections } from '../recommendations/feed.ts';
import { liveRecommendationExposure } from '../recommendations/exposureWindow.ts';
import {
  getHomepageFeaturedPerformerHeading,
  selectHomepageFeaturedPerformer,
  type HomepageRailPerformer,
} from '../../app/pages/homepageRail.ts';
import { shouldShowContinueWatching } from '../../platform/discovery/personalization.ts';

/** Cards revealed per feed page. */
export const HOMEPAGE_FEED_PAGE_SIZE = 40;
/** Newest viewing-history entries that personalize the feed. */
export const HOMEPAGE_HISTORY_WINDOW = 50;
/** Newest viewing-history entries that can resolve a continue-watching scene. */
export const CONTINUE_WATCHING_HISTORY_WINDOW = 6;
/** Personal recommendations scored per feed construction. */
export const HOMEPAGE_RECOMMENDATION_LIMIT = 20;
/** Recommended performers shown above the feed. */
export const HOMEPAGE_PERFORMER_LIMIT = 20;
/** Room for every pool scene plus injected performer picks. */
export const HOMEPAGE_FEED_HEADROOM = 100;

/** Cards per feed section: three grid rows at each thumbnail size. */
export const homepageSectionSize = (thumbnailSize: string): number =>
  thumbnailSize === 'small' ? 18 : thumbnailSize === 'large' ? 9 : 12;

/** Cards in the featured performer's rail. */
export const homepagePerformerRailSize = (thumbnailSize: string): number =>
  thumbnailSize === 'small' ? 12 : thumbnailSize === 'large' ? 6 : 8;

export interface HomepageContentPoolInput {
  libraryId: string | null | undefined;
  /** Core's first page of catalog scenes (newest first). */
  catalog: readonly Scene[];
  /** Core's recommendation candidates, each with its `recommendationSources`. */
  candidates: readonly Scene[];
  /** Scenes from later catalog or candidate pages, in arrival order. */
  extra: readonly Scene[];
  history: readonly Pick<ViewingHistory, 'id'>[];
  watchedSceneVisibility: WatchedSceneVisibility;
  excludedEntities?: ExcludedEntities;
}

/**
 * One scene per ID across the catalog page, the candidates and later pages. A scene keeps the
 * position of its first appearance and the fields of its last one (so a candidate's sources win).
 * Scenes of another library, watched scenes when watched scenes are hidden, and scenes with an
 * excluded scene, studio, performer or tag are dropped. Core already applied the content category
 * and video filter to these lists, so they are not filtered again here.
 */
export function mergeHomepageContentPool({
  libraryId,
  catalog,
  candidates,
  extra,
  history,
  watchedSceneVisibility,
  excludedEntities,
}: HomepageContentPoolInput): Scene[] {
  const byId = new Map<string, Scene>();
  for (const scene of [...catalog, ...candidates, ...extra]) byId.set(scene.id, scene);
  let scenes = [...byId.values()].filter((scene) => scene.libraryId === libraryId);
  if (watchedSceneVisibility === 'hide') {
    const watched = new Set(history.map((entry) => entry.id));
    scenes = scenes.filter((scene) => !watched.has(scene.id));
  }
  if (excludedEntities) scenes = filterScenesByExcludedEntities(scenes, excludedEntities);
  return scenes;
}

/** The "new" source: catalog scenes, and candidates Core found through its recent source. */
export const homepageRecentPool = <T extends Scene>(pool: readonly T[]): T[] =>
  pool.filter(
    (scene) => !scene.recommendationSources || scene.recommendationSources.includes('recent')
  );

/** The newest `limit` history entries, newest first (stable for equal times). */
export function latestViewingHistory<T extends Pick<ViewingHistory, 'viewedAt'>>(
  history: readonly T[] | null | undefined,
  limit: number
): T[] {
  const items = Array.isArray(history) ? [...history] : [];
  items.sort((a, b) => (b.viewedAt || 0) - (a.viewedAt || 0));
  return items.slice(0, limit);
}

/**
 * The history that personalizes the feed: none when recommendations are off; otherwise the latest
 * entries filtered by the browser's copy of Core's content category rule and the VR filter.
 * History is device- or account-local, so Core never filtered it.
 */
export function homepagePersonalHistory(
  {
    latestHistory,
    contentCategory,
    vrFilter,
    recommendationMode,
  }: {
    latestHistory: ViewingHistory[];
    contentCategory: ContentFilter;
    vrFilter: VRFilter;
    recommendationMode: RecommendationMode;
  },
  filterContent: typeof categoryFilter
): ViewingHistory[] {
  return recommendationMode === 'off'
    ? []
    : filterVRContent(filterContent(latestHistory, contentCategory), vrFilter);
}

export interface HomepageDirectoryPerformer {
  id: string;
  name: string;
  sceneCount: number;
  image_path?: string;
}

// Web can also resolve watched cast from titles already visible in the scoped pool.
// The directory alone covers only the newest page. Never mix its fallback into ranked picks.
export function homePerformerPicks(
  history: ViewingHistory[],
  directory: HomepageDirectoryPerformer[],
  pool: Scene[],
  now: number
) {
  const watched = history.filter(
    (item) => item.activeWatchSeconds === undefined || item.activeWatchSeconds > 0
  );
  if (!watched.length) return [];
  const cast = new Map<string, HomepageDirectoryPerformer & { libraryId?: string }>();
  for (const scene of pool) {
    for (const { id, name } of scene.performers ?? []) {
      const person = cast.get(id);
      if (person) person.sceneCount++;
      else cast.set(id, { id, name, sceneCount: 1, libraryId: scene.libraryId });
    }
  }
  for (const person of directory) cast.set(person.id, person);
  // Only cast-only picks need a portrait lookup. Directory entries already include their image or a known absence.
  return getRecommendedPerformers(watched, [...cast.values()], HOMEPAGE_PERFORMER_LIMIT, now).map(
    (person) => ({
      ...person,
      portraitLibraryId: cast.get(person.id)?.libraryId,
    })
  );
}

/**
 * The performer row: the performers the personal history recommends, in their order
 * and with their reasons, then Core's directory in its order, skipping those already listed, up to
 * HOMEPAGE_PERFORMER_LIMIT. A performer filled from the directory has no reason. With
 * recommendations off, no history, or no history performer in the directory, it is the directory
 * as returned. Core filters the directory by the content category and VR choice, so the history
 * can recommend only a few; the rest of the row is the directory, not left empty.
 */
export function homepagePerformerList<T extends HomepageDirectoryPerformer>({
  personalHistory,
  directory,
  recommendationMode,
  now,
}: {
  personalHistory: ViewingHistory[];
  directory: T[];
  recommendationMode: RecommendationMode;
  now: number;
}): Array<(T & { reason: null }) | T | ReturnType<typeof getRecommendedPerformers>[number]> {
  if (recommendationMode !== 'off' && personalHistory.length > 0) {
    const recommended = getRecommendedPerformers(
      personalHistory,
      directory,
      HOMEPAGE_PERFORMER_LIMIT,
      now
    );
    if (recommended.length > 0) {
      const listed = new Set(recommended.map((performer) => performer.id));
      const fill = directory
        .filter((performer) => !listed.has(performer.id))
        .slice(0, Math.max(0, HOMEPAGE_PERFORMER_LIMIT - recommended.length))
        .map((performer) => ({ ...performer, reason: null }));
      return [...recommended, ...fill];
    }
  }
  return directory;
}

/**
 * The first listed performer who appears in the personal history, so "Because you watch" is
 * always true. The directory fallback, and the directory performers filling the row after the
 * recommended ones, list performers nobody watched; none of them qualifies.
 */
export function homepageStrongestPerformer<T extends { id: string }>({
  recommendationMode,
  personalHistory,
  performerList,
}: {
  recommendationMode: RecommendationMode;
  personalHistory: readonly Pick<ViewingHistory, 'performers'>[];
  performerList: readonly T[];
}): T | null {
  if (recommendationMode === 'off') return null;
  const watched = new Set(
    personalHistory.flatMap((entry) => (entry.performers ?? []).map((performer) => performer.id))
  );
  return performerList.find((performer) => watched.has(performer.id)) ?? null;
}

/**
 * The featured performer: nobody while personalization is off; otherwise the first favorite
 * performer found in the performer list (as listed), else the first favorite, else the strongest
 * watched performer, else nobody.
 */
export function homepageFeaturedPerformer({
  recommendationMode,
  favoritePerformers,
  performerList,
  strongestPerformer,
}: {
  recommendationMode: RecommendationMode;
  favoritePerformers: HomepageRailPerformer[];
  performerList: HomepageRailPerformer[];
  strongestPerformer: HomepageRailPerformer | null;
}): HomepageRailPerformer | null {
  if (recommendationMode === 'off') return null;
  return selectHomepageFeaturedPerformer(favoritePerformers, performerList, strongestPerformer);
}

/** Personal recommendations from the pool; history entries without a title do not count. */
export function homepageRecommendations(
  pool: Scene[],
  personalHistory: ViewingHistory[],
  signals: RecommendationSignals,
  now: number
): Scene[] {
  const sceneHistory = personalHistory.filter(
    (item) => item.title && typeof item.title === 'string'
  );
  return generateRecommendations(
    pool,
    sceneHistory,
    HOMEPAGE_RECOMMENDATION_LIMIT,
    HOMEPAGE_WEIGHTS,
    signals,
    now
  );
}

/** Pool titles featuring the performer, in pool order, at most one rail of them. */
export function homepagePerformerRail<T extends Scene>(
  featuredPerformer: Pick<HomepageRailPerformer, 'id'> | null,
  pool: readonly T[],
  thumbnailSize: string,
  limit = homepagePerformerRailSize(thumbnailSize)
): T[] {
  if (!featuredPerformer) return [];
  const deduped = new Map<string, T>();
  for (const scene of pool) {
    const hasPerformer = scene.performers?.some((p) => p.id === featuredPerformer.id);
    if (!hasPerformer || deduped.has(scene.id)) continue;
    deduped.set(scene.id, scene);
    if (deduped.size === limit) break;
  }
  return Array.from(deduped.values());
}

export type SceneWithPlaybackProgress = Scene & { _playbackProgress: PlaybackProgress };

/**
 * Continue watching: unfinished scenes after one minute or 2% of their duration, whichever comes
 * first. With no known duration, use one minute. Resolve to a pool scene or one of the newest
 * history entries (history wins for a scene in both), most recently updated first.
 */
export function homepageContinueWatching(
  {
    progress,
    pool,
    latestHistory,
    contentCategory,
    vrFilter,
    excludedEntities,
  }: {
    progress: readonly PlaybackProgress[];
    pool: readonly Scene[];
    latestHistory: readonly Scene[];
    contentCategory: ContentFilter;
    vrFilter: VRFilter;
    /** Blocked performers, studios and tags. Continue summaries come from outside the filtered
     * catalog page, so they are excluded here as well. */
    excludedEntities?: ExcludedEntities;
  },
  filterContent: typeof categoryFilter
): SceneWithPlaybackProgress[] {
  const known = new Map<string, Scene>();
  for (const scene of pool) known.set(scene.id, scene);
  for (const scene of latestHistory) {
    // Older history snapshots lack classifications. Prefer the current library
    // decision when a location or title has been edited since playback.
    const contentType = known.get(scene.id)?.contentType;
    known.set(scene.id, contentType ? { ...scene, contentType } : scene);
  }
  const items = progress.flatMap((entry) => {
    const scene = known.get(entry.sceneId);
    if (!scene || entry.completed) return [];
    const duration =
      entry.durationSeconds > 0 ? entry.durationSeconds : (scene.files?.[0]?.duration ?? 0);
    const minimumPosition = duration > 0 ? Math.min(60, duration / 50) : 60;
    return entry.positionSeconds >= minimumPosition ? [{ ...scene, _playbackProgress: entry }] : [];
  });
  items.sort((a, b) => (b._playbackProgress.updatedAt || 0) - (a._playbackProgress.updatedAt || 0));
  const allowed = excludedEntities
    ? filterScenesByExcludedEntities(items, excludedEntities)
    : items;
  return filterVRContent(
    filterContent(allowed, contentCategory),
    vrFilter
  ) as SceneWithPlaybackProgress[];
}

/** Repeat control: cards already visible on this device move after unseen ones, keeping order. */
export function orderByExposure<T extends Pick<Scene, 'id' | 'libraryId'>>(
  items: readonly T[],
  seen: Readonly<Record<string, number>>
): T[] {
  return [...items].sort(
    (a, b) =>
      Number(Boolean(seen[`${a.libraryId}:${a.id}`])) -
      Number(Boolean(seen[`${b.libraryId}:${b.id}`]))
  );
}

const isNamedEntity = (value: unknown): value is { id: string; name: string } => {
  if (!value || typeof value !== 'object') {
    return false;
  }

  const entity = value as { id?: unknown; name?: unknown };
  return typeof entity.id === 'string' && typeof entity.name === 'string';
};

/** Whether a history entry is well formed enough to explain feed reasons. */
export const isViewingHistoryEntry = (value: unknown): value is ViewingHistory => {
  if (!value || typeof value !== 'object') {
    return false;
  }

  const entry = value as {
    id?: unknown;
    title?: unknown;
    viewedAt?: unknown;
    studio?: unknown;
    performers?: unknown;
    tags?: unknown;
    files?: unknown;
    paths?: unknown;
  };

  const hasValidStudio =
    entry.studio === undefined || entry.studio === null || isNamedEntity(entry.studio);
  const hasValidPerformers =
    entry.performers === undefined ||
    (Array.isArray(entry.performers) && entry.performers.every(isNamedEntity));
  const hasValidTags =
    entry.tags === undefined || (Array.isArray(entry.tags) && entry.tags.every(isNamedEntity));
  const hasValidFiles =
    entry.files === undefined ||
    (Array.isArray(entry.files) &&
      entry.files.every(
        (file) =>
          !!file &&
          typeof file === 'object' &&
          typeof (file as { duration?: unknown }).duration === 'number'
      ));
  const hasValidPaths =
    entry.paths === undefined ||
    (!!entry.paths &&
      typeof entry.paths === 'object' &&
      typeof (entry.paths as { screenshot?: unknown }).screenshot === 'string');

  return (
    typeof entry.id === 'string' &&
    typeof entry.title === 'string' &&
    typeof entry.viewedAt === 'number' &&
    hasValidStudio &&
    hasValidPerformers &&
    hasValidTags &&
    hasValidFiles &&
    hasValidPaths
  );
};

/**
 * One feed construction: the interleaved feed (buildHomepageFeed), then recommendation feedback
 * (dismissed scenes removed, "less" demoted), then the exposure order. Section headings are
 * assigned later, by homepageVisibleFeed, on the final order.
 */
export function homepageFeedItems({
  recentPool,
  recommendations,
  pool,
  personalHistory,
  thumbnailSize,
  feedback,
  seen,
  signals,
  now,
  discoverySeed,
}: {
  recentPool: Scene[];
  recommendations: Scene[];
  pool: Scene[];
  personalHistory: ViewingHistory[];
  thumbnailSize: string;
  feedback: readonly RecommendationFeedback[];
  seen: Readonly<Record<string, number>>;
  signals: RecommendationSignals;
  now: number;
  discoverySeed: string;
}): FeedItem[] {
  const next = applyRecommendationFeedback(
    buildHomepageFeed(
      recentPool,
      recommendations,
      pool,
      personalHistory.filter(isViewingHistoryEntry),
      pool.length + HOMEPAGE_FEED_HEADROOM,
      homepageSectionSize(thumbnailSize),
      signals,
      now,
      discoverySeed
    ),
    feedback
  );
  return orderByExposure(next, seen);
}

/**
 * The feed as shown: without the featured performer's rail scenes, with section headings assigned
 * on this final order (after feedback, exposure, the delivered order and the rail).
 */
export function homepageVisibleFeed<T extends FeedItem>(
  feed: readonly T[],
  railIds: ReadonlySet<string>,
  thumbnailSize: string,
  pageSize?: number
): T[] {
  return markFeedSections(
    feed.filter((item) => !railIds.has(item.id)),
    pageSize ?? homepageSectionSize(thumbnailSize),
    pageSize !== undefined
  );
}

/** A Core scene list item as a feed scene: Web's catalog, candidates and Continue use it. */
export const toRecommendationScene = (scene: CanonicalScenePage['items'][number]): Scene => ({
  id: scene.id,
  title: scene.title,
  libraryId: scene.libraryId,
  contentType: scene.contentType,
  isVr: scene.isVr,
  releaseDate: scene.releaseDate,
  projections: scene.projections,
  presentationFormats: scene.presentationFormats,
  cardRendition: scene.cardRendition,
  width: scene.width,
  height: scene.height,
  created_at: scene.createdAt,
  studio: scene.studios[0],
  studios: scene.studios,
  performers: scene.performers,
  tags: scene.isVr
    ? [...scene.tags, { id: `velvet-vr-${scene.id}`, name: 'Virtual Reality' }]
    : scene.tags,
  files: [{ duration: scene.durationMs / 1000, width: scene.width, height: scene.height }],
  // The backup still rides beside the screenshot, which stays the cover only.
  artworkWaiting: scene.artworkWaiting,
  paths: {
    screenshot: scene.artworkState === 'ready' ? scene.artworkUrl : '',
    preview: scene.previewState === 'ready' ? scene.previewUrl : undefined,
    scrubber: scene.scrubberState === 'ready' ? scene.scrubberUrl : undefined,
  },
  vrPreview: {
    previewSource: scene.previewSource,
    scrubberSource: scene.scrubberSource,
    stereoPreviewState: scene.stereoPreviewState,
    stereoPreviewUrl: scene.stereoPreviewUrl,
    stereoPreview: scene.stereoPreview,
  },
});

export interface HomepageFeedInput {
  now: number;
  libraryId: string;
  recommendationMode: RecommendationMode;
  sessionMode: string;
  contentCategory: ContentFilter;
  vrFilter: VRFilter;
  watchedSceneVisibility: WatchedSceneVisibility;
  thumbnailSize: string;
  excludedEntities?: ExcludedEntities;
  catalog: Scene[];
  candidates: Scene[];
  extra: Scene[];
  history: ViewingHistory[];
  directory: HomepageDirectoryPerformer[];
  favoritePerformers: HomepageRailPerformer[];
  signals: RecommendationSignals;
  feedback: RecommendationFeedback[];
  /** Exposure record as stored: `libraryId:sceneId` to the time it was seen, oldest first. */
  exposure: Record<string, number>;
  /** IDs of the cards already revealed by the previous construction of the same feed. */
  delivered: readonly string[];
  continueWatching: PlaybackProgress[];
  discoverySeed: string;
}

export interface HomepageFeedResult {
  pool: Scene[];
  recentPool: Scene[];
  personalHistory: ViewingHistory[];
  recommendations: Scene[];
  performerList: Array<HomepageDirectoryPerformer | { id: string; name: string; reason?: string }>;
  featuredPerformer: HomepageRailPerformer | null;
  featuredPerformerHeading: string;
  performerRail: Scene[];
  feed: FeedItem[];
  continueWatching: SceneWithPlaybackProgress[];
  continueWatchingVisible: boolean;
}

/** The whole homepage composition, stage by stage, as Homepage and its hooks run it. */
export function composeHomepageFeed(
  input: HomepageFeedInput,
  filterContent: typeof categoryFilter
): HomepageFeedResult {
  const pool = mergeHomepageContentPool({
    libraryId: input.libraryId,
    catalog: input.catalog,
    candidates: input.candidates,
    extra: input.extra,
    history: input.history,
    watchedSceneVisibility: input.watchedSceneVisibility,
    excludedEntities: input.excludedEntities,
  });
  const recentPool = homepageRecentPool(pool);
  const personalHistory = homepagePersonalHistory(
    {
      latestHistory: latestViewingHistory(input.history, HOMEPAGE_HISTORY_WINDOW),
      contentCategory: input.contentCategory,
      vrFilter: input.vrFilter,
      recommendationMode: input.recommendationMode,
    },
    filterContent
  );
  const feedbackPool = applyRecommendationFeedback(pool, input.feedback);
  const performerList = homepagePerformerList({
    personalHistory,
    directory: input.directory,
    recommendationMode: input.recommendationMode,
    now: input.now,
  });
  const strongestPerformer = homepageStrongestPerformer({
    recommendationMode: input.recommendationMode,
    personalHistory,
    performerList,
  });
  const recommendations = homepageRecommendations(
    feedbackPool,
    personalHistory,
    input.signals,
    input.now
  );
  const featuredPerformer = homepageFeaturedPerformer({
    recommendationMode: input.recommendationMode,
    favoritePerformers: input.favoritePerformers,
    performerList,
    strongestPerformer,
  });
  const performerRail = homepagePerformerRail(featuredPerformer, feedbackPool, input.thumbnailSize);
  const railIds = new Set(performerRail.map((scene) => scene.id));
  // Only the IDs of delivered cards matter: a kept card takes its new construction's fields.
  const delivered = appendStableFeed(
    input.delivered.map((id) => ({ id }) as FeedItem),
    homepageFeedItems({
      recentPool,
      recommendations,
      pool,
      personalHistory,
      thumbnailSize: input.thumbnailSize,
      feedback: input.feedback,
      seen: liveRecommendationExposure(input.exposure, input.now),
      signals: input.signals,
      now: input.now,
      discoverySeed: input.discoverySeed,
    })
  );
  const feed = homepageVisibleFeed(delivered, railIds, input.thumbnailSize);
  const continueWatching = homepageContinueWatching(
    {
      progress: input.continueWatching,
      pool,
      latestHistory: latestViewingHistory(input.history, CONTINUE_WATCHING_HISTORY_WINDOW),
      contentCategory: input.contentCategory,
      vrFilter: input.vrFilter,
    },
    filterContent
  );
  return {
    pool,
    recentPool,
    personalHistory,
    recommendations,
    performerList,
    featuredPerformer,
    featuredPerformerHeading: getHomepageFeaturedPerformerHeading(
      featuredPerformer,
      input.favoritePerformers
    ),
    performerRail,
    feed,
    continueWatching,
    continueWatchingVisible: shouldShowContinueWatching({
      recommendationMode: input.recommendationMode,
      sessionMode: input.sessionMode,
      sceneCount: continueWatching.length,
    }),
  };
}
