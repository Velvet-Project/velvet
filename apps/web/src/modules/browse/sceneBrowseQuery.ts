import type { VRFilter, WatchedSceneVisibility } from '../../types/filters';
import { filterVRContent } from '../../utils/browseFilters';
import type { Scene as RecommendationScene } from '../../utils/recommendations';
import type { QueryKeyValue } from '../../platform/query/keys';
import {
  mergeSceneFilterWithWatchedHistoryExclusion,
  type SceneFilterObject,
} from '../../platform/query/sceneFilterUtils';
import {
  filterScenesByExcludedEntities,
  type ExcludedEntities,
} from '../../platform/settings/entityExclusions';

export type ThumbnailSize = 'small' | 'medium' | 'large';
export type ReleasePeriod = 'all' | 'today' | 'week' | 'month' | 'year';
export type LengthFilter = 'all' | 'veryShort' | 'short' | 'medium' | 'long' | 'veryLong' | 'movie';

type SceneFilterModifier = 'INCLUDES' | 'INCLUDES_ALL' | 'EXCLUDES' | 'GREATER_THAN' | 'LESS_THAN';

interface SceneFilterCriterion<TValue extends QueryKeyValue> extends Record<string, QueryKeyValue> {
  value: TValue;
  modifier: SceneFilterModifier;
}

export interface SceneBrowseFilter extends SceneFilterObject {
  performers?: SceneFilterCriterion<string[]>;
  studios?: SceneFilterCriterion<string[]>;
  tags?: SceneFilterCriterion<string[]>;
  date?: SceneFilterCriterion<string>;
  duration?: SceneFilterCriterion<number>;
  interactive?: boolean;
  AND?: SceneFilterObject;
  id?: SceneFilterObject;
}

export interface SceneBrowseFilterInput {
  selectedPerformers: string[];
  selectedStudios: string[];
  selectedTags: string[];
  releasePeriod: ReleasePeriod;
  lengthFilter: LengthFilter;
  interactiveOnly: boolean;
  vrSceneFilter?: SceneBrowseFilter | Record<string, QueryKeyValue>;
  now?: Date;
}

export interface SceneBrowseVariablesInput {
  page: number;
  perPage: number;
  query?: string;
  sortBy: string;
  direction: string;
  sceneFilter?: SceneBrowseFilter;
  watchedSceneIds?: Array<string | number | null | undefined>;
  watchedSceneVisibility?: WatchedSceneVisibility;
}

export interface SceneBrowseVariables extends Record<string, unknown> {
  filter: Record<string, unknown>;
  scene_filter?: SceneBrowseFilter;
}

export interface ViewedHistoryEntry {
  id: string;
}

export interface VisibleBrowseScenesInput {
  scenes: RecommendationScene[];
  showViewed: boolean;
  viewedSceneIds: Set<string | null>;
  vrFilter: VRFilter;
  lengthFilter: LengthFilter;
  excludedEntities?: ExcludedEntities;
}

const LENGTH_QUERY_LOWER_BOUNDS: Partial<Record<LengthFilter, number>> = {
  veryShort: 600,
  short: 600,
  medium: 1200,
  long: 2400,
  veryLong: 3600,
  movie: 7200,
};

const LENGTH_VISIBLE_UPPER_BOUNDS: Partial<Record<LengthFilter, number>> = {
  short: 1200,
  medium: 2400,
  long: 3600,
  veryLong: 7200,
};

const isViewedHistoryEntry = (value: unknown): value is ViewedHistoryEntry =>
  typeof value === 'object' && value !== null && 'id' in value && typeof value.id === 'string';

export const normalizeReleasePeriod = (value: string | null): ReleasePeriod => {
  switch (value) {
    case 'today':
    case 'week':
    case 'month':
    case 'year':
      return value;
    default:
      return 'all';
  }
};

export const normalizeLengthFilter = (value: string | null): LengthFilter => {
  switch (value) {
    case 'veryShort':
    case 'short':
    case 'medium':
    case 'long':
    case 'veryLong':
    case 'movie':
      return value;
    default:
      return 'all';
  }
};

export const buildNamesParam = (ids: string[], selectedNames: Record<string, string>): string => {
  const names = ids.map((id) => selectedNames[id]).filter(Boolean);
  return names.length === ids.length ? names.join(',') : '';
};

export const getSelectedTagIdsFromSearchParams = (searchParams: URLSearchParams): string[] => {
  const tags = searchParams.getAll('tags').flatMap((value) => value.split(',').filter(Boolean));
  const legacyTag = searchParams.get('tag');
  if (!legacyTag) return tags;
  return Array.from(new Set([...tags, legacyTag]));
};

// Core applies the content category inside its query (the `category` parameter), so a page is full
// without over-fetching.
export const getBrowsePerPage = (thumbnailSize: ThumbnailSize): number => {
  switch (thumbnailSize) {
    case 'small':
      return 30;
    case 'large':
      return 20;
    default:
      return 25;
  }
};

export const getSceneGridClasses = (thumbnailSize: ThumbnailSize): string => {
  switch (thumbnailSize) {
    case 'small':
      return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-6 gap-3';
    case 'large':
      return 'grid grid-cols-1 md:grid-cols-2 lg:grid-cols-4 gap-3';
    default:
      return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-5 gap-3';
  }
};

export const getReleasePeriodDate = (
  releasePeriod: ReleasePeriod,
  now: Date = new Date()
): string | undefined => {
  switch (releasePeriod) {
    case 'today':
      return new Date(now.getFullYear(), now.getMonth(), now.getDate()).toISOString().split('T')[0];
    case 'week':
      return new Date(now.getTime() - 7 * 24 * 60 * 60 * 1000).toISOString().split('T')[0];
    case 'month':
      return new Date(now.getTime() - 30 * 24 * 60 * 60 * 1000).toISOString().split('T')[0];
    case 'year':
      return new Date(now.getTime() - 365 * 24 * 60 * 60 * 1000).toISOString().split('T')[0];
    default:
      return undefined;
  }
};

export const buildSceneBrowseFilter = ({
  selectedPerformers,
  selectedStudios,
  selectedTags,
  releasePeriod,
  lengthFilter,
  interactiveOnly,
  vrSceneFilter,
  now,
}: SceneBrowseFilterInput): SceneBrowseFilter | undefined => {
  const filter: SceneBrowseFilter = {};

  if (selectedPerformers.length > 0) {
    filter.performers = {
      value: selectedPerformers,
      modifier: selectedPerformers.length > 1 ? 'INCLUDES_ALL' : 'INCLUDES',
    };
  }

  if (selectedStudios.length > 0) {
    filter.studios = { value: selectedStudios, modifier: 'INCLUDES' };
  }

  if (selectedTags.length > 0) {
    filter.tags = { value: selectedTags, modifier: 'INCLUDES' };
  }

  const dateAfter = getReleasePeriodDate(releasePeriod, now);
  if (dateAfter) {
    filter.date = { value: dateAfter, modifier: 'GREATER_THAN' };
  }

  const lowerBound = LENGTH_QUERY_LOWER_BOUNDS[lengthFilter];
  if (typeof lowerBound === 'number') {
    filter.duration = {
      value: lowerBound,
      modifier: lengthFilter === 'veryShort' ? 'LESS_THAN' : 'GREATER_THAN',
    };
  }

  if (interactiveOnly) {
    filter.interactive = true;
  }

  if (vrSceneFilter) {
    Object.assign(filter, vrSceneFilter);
  }

  return Object.keys(filter).length > 0 ? filter : undefined;
};

export const buildSceneBrowseVariables = ({
  page,
  perPage,
  query,
  sortBy,
  direction,
  sceneFilter,
  watchedSceneIds,
  watchedSceneVisibility = 'show',
}: SceneBrowseVariablesInput): SceneBrowseVariables => {
  const mergedSceneFilter = mergeSceneFilterWithWatchedHistoryExclusion({
    sceneFilter,
    watchedSceneIds,
    watchedSceneVisibility,
  }) as SceneBrowseFilter | undefined;

  return {
    filter: { page, per_page: perPage, sort: sortBy, direction, ...(query ? { q: query } : {}) },
    scene_filter: mergedSceneFilter,
  };
};

export const getViewedSceneIdsFromHistory = (history: unknown): Set<string | null> =>
  Array.isArray(history)
    ? new Set<string | null>(
        history.map((item) => {
          if (isViewedHistoryEntry(item)) {
            return item.id;
          }

          return null;
        })
      )
    : new Set<string | null>();

export const filterVisibleBrowseScenes = ({
  scenes,
  showViewed,
  viewedSceneIds,
  vrFilter,
  lengthFilter,
  excludedEntities,
}: VisibleBrowseScenesInput): RecommendationScene[] => {
  let filtered: RecommendationScene[] = scenes;

  if (!showViewed) {
    filtered = filtered.filter((scene) => !viewedSceneIds.has(scene.id));
  }

  filtered = filterVRContent(filtered, vrFilter);
  if (excludedEntities) {
    filtered = filterScenesByExcludedEntities(filtered, excludedEntities);
  }

  const upperBound = LENGTH_VISIBLE_UPPER_BOUNDS[lengthFilter];
  if (typeof upperBound === 'number') {
    filtered = filtered.filter((scene) => (scene.files?.[0]?.duration || 0) <= upperBound);
  }

  return filtered;
};
