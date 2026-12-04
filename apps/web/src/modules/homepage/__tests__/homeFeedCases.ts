// The shared home-feed cases (home-feed-cases.json) as composeHomepageFeed inputs, for Web's
// fixture test and the Hub's server tests. It has no runtime imports, so plain Node loads it.
import type { HomepageFeedInput } from '../homeFeed';
import type { RecommendationSignals, Scene, ViewingHistory } from '../../../utils/recommendations';
import type { RecommendationFeedback } from '../../user-data/recommendationFeedback';
import type { ContentFilter, VRFilter, WatchedSceneVisibility } from '../../../types/filters';
import type { RecommendationMode } from '../../../utils/userPreferences';

type Entity = { id: string; name: string };
export interface FixtureScene {
  id: string;
  title: string;
  libraryId: string;
  createdAt: string;
  studios: Entity[];
  performers: Entity[];
  tags: Entity[];
  rating: number | null;
  sources: string[] | null;
}
export interface FixtureHistory {
  id: string;
  title: string;
  viewedAt: number;
  studio: Entity | null;
  performers: Entity[];
  tags: Entity[];
  activeWatchSeconds: number | null;
  totalDuration: number | null;
  rewatched: boolean;
}
export interface FixtureInput {
  now: number;
  libraryId: string;
  settings: {
    recommendationMode: string;
    sessionMode: string;
    contentCategory: string;
    vrFilter: string;
    watchedSceneVisibility: string;
    thumbnailSize: string;
    excludedEntities: Record<'scenes' | 'studios' | 'performers' | 'tags', Entity[]>;
  };
  catalog: FixtureScene[];
  candidates: FixtureScene[];
  extra: FixtureScene[];
  history: FixtureHistory[];
  directory: Array<{ id: string; name: string; sceneCount: number }>;
  favorites: { performers: Entity[]; scenes: string[]; studios: string[]; tags: string[] };
  feedback: Array<{ action: string; kind: string; id: string; libraryId: string }>;
  exposure: Array<{ libraryId: string; sceneId: string; seenAt: number }>;
  delivered: string[];
  continueWatching: Array<{
    sceneId: string;
    positionSeconds: number;
    durationSeconds: number;
    completed: boolean;
    updatedAt: number;
  }>;
}

const toScene = (scene: FixtureScene): Scene => ({
  id: scene.id,
  title: scene.title,
  libraryId: scene.libraryId,
  created_at: scene.createdAt,
  studio: scene.studios[0],
  studios: scene.studios,
  performers: scene.performers,
  tags: scene.tags,
  ...(scene.rating === null ? {} : { rating: scene.rating }),
  ...(scene.sources === null ? {} : { recommendationSources: scene.sources }),
});

const toHistory = (entry: FixtureHistory): ViewingHistory => ({
  id: entry.id,
  title: entry.title,
  viewedAt: entry.viewedAt,
  ...(entry.studio ? { studio: entry.studio } : {}),
  performers: entry.performers,
  tags: entry.tags,
  ...(entry.activeWatchSeconds === null ? {} : { activeWatchSeconds: entry.activeWatchSeconds }),
  ...(entry.totalDuration === null ? {} : { totalDuration: entry.totalDuration }),
  rewatched: entry.rewatched,
});

/** One case's input as composeHomepageFeed takes it. */
export function homeFeedCaseInput(input: FixtureInput, discoverySeed: string): HomepageFeedInput {
  const mode = input.settings.recommendationMode as RecommendationMode;
  const favorites = {
    scenes: new Set(input.favorites.scenes),
    performers: new Set(input.favorites.performers.map((performer) => performer.id)),
    studios: new Set(input.favorites.studios),
    tags: new Set(input.favorites.tags),
  };
  const signals: RecommendationSignals = {
    collectionsEnabled: mode !== 'off',
    isSceneFavorited: (id) => favorites.scenes.has(id),
    isPerformerFavorited: (id) => favorites.performers.has(id),
    isStudioFavorited: (id) => favorites.studios.has(id),
    isTagFavorited: (id) => favorites.tags.has(id),
  };
  return {
    now: input.now,
    libraryId: input.libraryId,
    recommendationMode: mode,
    sessionMode: input.settings.sessionMode,
    contentCategory: input.settings.contentCategory as ContentFilter,
    vrFilter: input.settings.vrFilter as VRFilter,
    watchedSceneVisibility: input.settings.watchedSceneVisibility as WatchedSceneVisibility,
    thumbnailSize: input.settings.thumbnailSize,
    excludedEntities: input.settings.excludedEntities,
    catalog: input.catalog.map(toScene),
    candidates: input.candidates.map(toScene),
    extra: input.extra.map(toScene),
    history: input.history.map(toHistory),
    directory: input.directory,
    favoritePerformers: input.favorites.performers,
    signals,
    feedback: input.feedback.map((row) => ({
      ...row,
      updatedAt: '2026-11-01T00:00:00Z',
    })) as RecommendationFeedback[],
    exposure: Object.fromEntries(
      input.exposure.map((row) => [`${row.libraryId}:${row.sceneId}`, row.seenAt])
    ),
    delivered: input.delivered,
    continueWatching: input.continueWatching,
    discoverySeed,
  };
}
