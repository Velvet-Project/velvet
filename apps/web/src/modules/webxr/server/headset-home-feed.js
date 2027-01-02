// Home for the Hub (/api/headset/v1/home/feed): Web's own home-feed rules (homeFeed.ts, loaded
// by Node's type stripping) over the Core reads /home makes, with the account's settings.
import {
  CONTINUE_WATCHING_HISTORY_WINDOW,
  composeHomepageFeed,
  homepageContinueWatching,
  latestViewingHistory,
  toRecommendationScene,
} from '../../homepage/homeFeed.ts';
import { HOMEPAGE_DISCOVERY_SEED } from '../../recommendations/feed.ts';
import { shouldShowContinueWatching } from '../../../platform/discovery/personalization.ts';
import { headsetEntityBlocked, headsetExcludedEntities } from './headset-account-filters.js';

// Continue cards on Web's Home (continueWatchingQueryOptions.ts HOME_CONTINUE_LIMIT).
export const HOME_CONTINUE_LIMIT = 20;
// Exposure entries and delivered ids a body may carry: past a Home pool (140), within 16 KiB.
export const HOME_FEED_MAX_IDS = 150;

// Any UUID version: Core creates scene ids as UUIDv7.
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;
const SESSION_MODES = new Set(['ghost', 'local', 'forever']);
const THUMBNAIL_SIZES = new Set(['small', 'medium', 'large']);
const RECOMMENDATION_MODES = new Set(['off', 'local', 'account']);
const CONTENT_FILTERS = new Set(['all', 'straight', 'gay', 'trans']);
const VR_FILTERS = new Set(['all', 'vr-only', 'no-vr']);
const VIDEO_OF = { all: '', 'vr-only': 'vr', 'no-vr': 'flat' };
const VR_FILTER_OF = { vr: 'vr-only', flat: 'no-vr' };

const isObject = (value) => value !== null && typeof value === 'object' && !Array.isArray(value);

/**
 * The Hub's Home state from a /home/feed body, or null when any part is invalid. Every field is
 * optional. Exposure times are the Hub's clock; they move to the server's by the clocks' gap.
 */
export function readHomeFeedBody(body, serverNow) {
  const value = body === undefined ? {} : body;
  if (!isObject(value)) return null;
  const {
    exposure = {},
    delivered = [],
    sessionMode = 'local',
    thumbnailSize = 'medium',
    now,
  } = value;
  if (!isObject(exposure)) return null;
  const seen = Object.entries(exposure);
  if (
    seen.length > HOME_FEED_MAX_IDS ||
    !seen.every(([id, at]) => UUID.test(id) && Number.isSafeInteger(at) && at >= 0)
  ) {
    return null;
  }
  if (
    !Array.isArray(delivered) ||
    delivered.length > HOME_FEED_MAX_IDS ||
    !delivered.every((id) => typeof id === 'string' && UUID.test(id))
  ) {
    return null;
  }
  if (!SESSION_MODES.has(sessionMode) || !THUMBNAIL_SIZES.has(thumbnailSize)) return null;
  if (now !== undefined && !(Number.isSafeInteger(now) && now > 0)) return null;
  const gap = now === undefined ? 0 : serverNow - now;
  return {
    exposure: Object.fromEntries(seen.map(([id, at]) => [id, at + gap])),
    delivered: [...delivered],
    sessionMode,
    thumbnailSize,
    now: serverNow,
  };
}

/** Home's VR choice: the request's `video` when given, else the account's VR filter. */
export function headsetHomeVrFilter(video, visual) {
  const vrFilter =
    (Object.hasOwn(VR_FILTER_OF, video) && VR_FILTER_OF[video]) ||
    (VR_FILTERS.has(visual?.vrFilter) ? visual.vrFilter : 'all');
  return { vrFilter, video: VIDEO_OF[vrFilter] };
}

// A Core history entry as Web holds it (viewingHistory.ts fromCoreEntry, toViewingHistory).
const historyEntry = (entry) => {
  const seconds = Date.parse(entry.viewedAt) / 1000;
  return {
    id: entry.sceneId,
    title: entry.title ?? '',
    unavailable: entry.unavailable,
    studio: entry.studio,
    performers: entry.performers,
    tags: entry.tags,
    viewedAt: seconds < 1e12 ? seconds * 1000 : seconds,
    watchDuration: entry.watchedSeconds,
    activeWatchSeconds: entry.activeWatchSeconds,
    totalDuration: entry.durationSeconds,
    rewatched: (entry.playCount ?? 1) > 1,
    playCount: entry.playCount ?? 1,
    paths: entry.thumbnailUrl ? { screenshot: entry.thumbnailUrl } : undefined,
    files: entry.durationSeconds ? [{ duration: entry.durationSeconds }] : undefined,
  };
};

// A Core Continue row as Web holds it (continueWatchingQueryOptions.ts toCorePlaybackProgress).
const continueEntry = (row) => ({
  sceneId: row.scene.id,
  positionSeconds: row.positionMs / 1000,
  durationSeconds: row.durationMs / 1000,
  completed: false,
  updatedAt: Date.parse(row.updatedAt) / 1000,
});

// A performer directory row as Web's Home reads it (catalogViewModels.ts toEntityView).
const directoryEntry = (entity) => ({
  id: entity.id,
  name: entity.name,
  sceneCount: entity.sceneCount,
  image_path: entity.artworkState === 'ready' ? entity.artworkUrl : undefined,
});

const idSet = (rows) => new Set((rows || []).map((row) => row?.id).filter(Boolean));

/**
 * Web's Home input (homeFeed.ts HomepageFeedInput) from the Core reads /home makes, as
 * useHomepageFeed.ts and Homepage.tsx build it, plus the Continue rows' own scenes.
 */
export function headsetHomeInput(home, hub) {
  const preferences = home.preferences || {};
  const visual = home.visual || {};
  const recommendationMode = RECOMMENDATION_MODES.has(preferences.recommendationMode)
    ? preferences.recommendationMode
    : 'off';
  const personal = recommendationMode !== 'off';
  const favorites = home.favorites || {};
  const [performers, studios, tags] = ['performers', 'studios', 'tags'].map((kind) =>
    idSet(favorites[kind])
  );
  const scenes = home.favoriteScenes || new Set();
  const continuing = (home.continuing || []).filter((row) => row?.scene?.id);
  const excludedEntities = headsetExcludedEntities(visual.excludedEntities);
  const input = {
    now: hub.now,
    libraryId: home.libraryId,
    recommendationMode,
    sessionMode: hub.sessionMode,
    contentCategory: CONTENT_FILTERS.has(visual.contentCategory) ? visual.contentCategory : 'all',
    vrFilter: hub.vrFilter,
    watchedSceneVisibility: visual.watchedSceneVisibility === 'hide' ? 'hide' : 'show',
    thumbnailSize: hub.thumbnailSize,
    excludedEntities,
    catalog: (home.catalog || []).map(toRecommendationScene),
    candidates: (home.candidates || []).map((item) => ({
      ...toRecommendationScene(item.scene),
      recommendationSources: item.sources,
    })),
    extra: [],
    // A ghost session shows no history (viewingHistory.ts readViewingHistory). In Web a session
    // is one while personalization is off; the Hub reports `local` then too.
    history:
      personal && hub.sessionMode !== 'ghost'
        ? (home.history || []).filter((entry) => !entry.unavailable).map(historyEntry)
        : [],
    // Blocked performers stay out of the performer row (useHomepageFeed.ts performersData).
    directory: (home.directory || [])
      .filter((entity) => !headsetEntityBlocked('performer', entity.id, excludedEntities))
      .map(directoryEntry),
    favoritePerformers: (favorites.performers || []).map(({ id, name }) => ({ id, name })),
    signals: {
      collectionsEnabled: personal,
      isSceneFavorited: (id) => scenes.has(id),
      isPerformerFavorited: (id) => performers.has(id),
      isStudioFavorited: (id) => studios.has(id),
      isTagFavorited: (id) => tags.has(id),
    },
    // Feedback and exposure count only while personalization is on (useRecommendationFeedback.ts,
    // useRecommendationExposure.ts).
    feedback: personal ? home.feedback || [] : [],
    exposure: personal
      ? Object.fromEntries(
          Object.entries(hub.exposure).map(([id, at]) => [`${home.libraryId}:${id}`, at])
        )
      : {},
    delivered: hub.delivered,
    continueWatching: continuing.map(continueEntry),
    discoverySeed: HOMEPAGE_DISCOVERY_SEED,
  };
  return { input, continueScenes: continuing.map((row) => toRecommendationScene(row.scene)) };
}

/**
 * Home as rails, in Web's order: Continue Watching, the featured performer's scenes, then the
 * feed's sections. `card(scene)` makes a scene's card, or null to leave it out. Continue resolves
 * as useHomepageFeed.ts does: each Core row's own scene, blocked content out, at most 20.
 */
export function headsetHomeRails({ input, continueScenes }, card) {
  const result = composeHomepageFeed(input);
  const cards = (scenes) => scenes.map((scene) => card(scene)).filter(Boolean);
  const continueWatching = homepageContinueWatching({
    progress: input.continueWatching,
    pool: result.pool,
    // The rows' own scenes come last, so they win over a history entry for the same scene.
    latestHistory: [
      ...latestViewingHistory(input.history, CONTINUE_WATCHING_HISTORY_WINDOW),
      ...continueScenes,
    ],
    contentCategory: input.contentCategory,
    vrFilter: input.vrFilter,
    excludedEntities: input.excludedEntities,
  }).slice(0, HOME_CONTINUE_LIMIT);
  const rails = [];
  if (
    shouldShowContinueWatching({
      recommendationMode: input.recommendationMode,
      sessionMode: input.sessionMode,
      sceneCount: continueWatching.length,
    })
  ) {
    rails.push({
      key: 'continue',
      kind: 'continue',
      title: 'Continue Watching',
      name: null,
      items: cards(continueWatching),
    });
  }
  const featured = result.featuredPerformer;
  if (featured && result.performerRail.length > 0) {
    // The same test as getHomepageFeaturedPerformerHeading's "liked" or "watch".
    const liked = input.favoritePerformers.some((performer) => performer.id === featured.id);
    rails.push({
      key: 'performer',
      kind: liked ? 'favorite_performer' : 'watched_performer',
      title: result.featuredPerformerHeading,
      name: featured.name,
      items: cards(result.performerRail),
    });
  }
  let section = null;
  for (const item of result.feed) {
    if (item.sectionBreak || !section) {
      section = {
        key: null,
        kind: item.feedReason?.type || 'new_release',
        title: item.sectionLabel || '',
        name: item.feedReason?.studioName ?? item.feedReason?.performerName ?? null,
        items: [],
      };
      rails.push(section);
    }
    const made = card(item);
    if (made) {
      // A rail is keyed by the first card it shows, not a scene whose card was dropped.
      section.key ??= `feed:${item.id}`;
      section.items.push(made);
    }
  }
  return {
    rails: rails.filter((rail) => rail.items.length > 0),
    performers: result.performerList.map((performer) => ({
      id: performer.id,
      name: performer.name,
      image: performer.image_path || null,
    })),
  };
}
