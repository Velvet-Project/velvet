import { infiniteQueryOptions } from '@tanstack/react-query';

import {
  listCanonicalScenes,
  type CanonicalSceneListOptions,
} from '../../platform/velvet/canonicalScenesSdk';
import { queryKeys } from '../../platform/query/keys';
import type { ContentFilter, VRFilter } from '../../types/filters';
import {
  sentExclusions,
  type ExcludedEntities,
  EXCLUDED_ENTITY_LIMITS,
} from '../../platform/settings/entityExclusions';
import type { WatchedSceneVisibility } from '../../types/filters';
import { canonicalVideoFilter } from '../../utils/canonicalVideoFilter';
import { contentCategoryParameter } from '../../utils/browseFilters';
import { getReleasePeriodDate } from './sceneBrowseQuery';
import { parseScenesRouteSearch, type ScenesRouteSearch } from './sceneBrowseRouteState';
import { readScenePage, scenePageWindowOptions } from './scenePageWindow';
import { accountEpoch } from '../user-data/accountState';
import { getSessionMode, SESSION_MODES } from '../user-data/sessionMode';
import { viewingHistoryChangedAt } from '../user-data/viewingHistory';
import type { UnwatchedScenePage } from './unwatchedScenes';

// The Scenes page and its route loader build the canonical scene list read here, so a
// preload fills exactly the cache entry the page then renders from.

const canonicalIdPattern = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;

const durationBounds = (value: ScenesRouteSearch['length']) => {
  const minutes = 60_000;
  switch (value) {
    case 'veryShort':
      return { durationMaxMs: 10 * minutes };
    case 'short':
      return { durationMinMs: 10 * minutes, durationMaxMs: 20 * minutes };
    case 'medium':
      return { durationMinMs: 20 * minutes, durationMaxMs: 40 * minutes };
    case 'long':
      return { durationMinMs: 40 * minutes, durationMaxMs: 60 * minutes };
    case 'veryLong':
      return { durationMinMs: 60 * minutes, durationMaxMs: 120 * minutes };
    case 'movie':
      return { durationMinMs: 120 * minutes };
    default:
      return {};
  }
};

const canonicalSort = (value: string): 'created_at' | 'updated_at' | 'title' | 'duration' => {
  if (value === 'updated_at' || value === 'title' || value === 'duration') return value;
  return 'created_at';
};

/** The library the URL asks for; empty means the first library. */
export const requestedSceneBrowseLibrary = (search: Record<string, unknown>): string =>
  typeof search.library === 'string' ? search.library : '';

export interface CanonicalSceneBrowseViewer {
  isAdmin: boolean;
  vrFilter: VRFilter;
  /** Sent as `category`; Core drops what it hides, so pages stay full. */
  contentCategory?: ContentFilter;
  excludedEntities?: ExcludedEntities;
  watchedSceneVisibility?: WatchedSceneVisibility;
}

export interface CanonicalSceneBrowseRequest {
  route: ScenesRouteSearch;
  query: string;
  sceneOptions: CanonicalSceneListOptions;
  organization?: CanonicalSceneListOptions['organization'];
  fingerprint?: CanonicalSceneListOptions['fingerprint'];
  /** Stash entity ids in the URL; the canonical list cannot filter by them. */
  hasLegacyEntityFilter: boolean;
}

export const canonicalSceneBrowseRequest = (
  search: Record<string, unknown>,
  {
    isAdmin,
    vrFilter,
    contentCategory,
    excludedEntities,
    watchedSceneVisibility,
  }: CanonicalSceneBrowseViewer
): CanonicalSceneBrowseRequest => {
  const route = parseScenesRouteSearch(search);
  const createdAfter = getReleasePeriodDate(route.period);
  const organization: CanonicalSceneListOptions['organization'] =
    isAdmin && (search.organization === 'organized' || search.organization === 'unorganized')
      ? search.organization
      : undefined;
  const fingerprint: CanonicalSceneListOptions['fingerprint'] =
    isAdmin && search.fingerprint === 'missing' ? 'missing' : undefined;
  const contentType = search.contentType === 'film' ? 'film' : 'scene';
  const year = search.releaseYear;
  const releaseYear =
    contentType === 'film' &&
    (typeof year === 'string' || typeof year === 'number') &&
    /^[1-9]\d{3}$/.test(String(year))
      ? Number(year)
      : undefined;
  const sources =
    isAdmin && typeof search.sourceId === 'string'
      ? [...new Set(search.sourceId.split(',').filter((id) => canonicalIdPattern.test(id)))].slice(
          0,
          50
        )
      : [];
  const clips =
    contentType === 'scene' && (vrFilter === 'clips' || search.orientation === 'portrait');
  const video = clips ? 'flat' : canonicalVideoFilter(vrFilter === 'clips' ? 'all' : vrFilter);
  const category = contentCategoryParameter(contentCategory);
  return {
    route,
    query: route.query,
    organization,
    fingerprint,
    hasLegacyEntityFilter: [
      ...route.performers,
      ...route.studios,
      ...route.tags,
      ...(route.featuredCategory ? [route.featuredCategory] : []),
    ].some((id) => !canonicalIdPattern.test(id)),
    sceneOptions: {
      limit: 50,
      ...(clips ? { orientation: 'portrait' as const } : {}),
      ...(releaseYear ? { releaseYear } : {}),
      contentType,
      ...(sources.length ? { sourceId: sources } : {}),
      sort: canonicalSort(route.sort),
      direction: route.dir.toLowerCase() as 'asc' | 'desc',
      performerId: route.performers,
      studioId: route.studios,
      tagId: route.tags,
      ...(route.featuredCategory ? { featuredCategory: route.featuredCategory } : {}),
      ...sentExclusions(excludedEntities),
      // A private session has no history, so its lists hide nothing and are not personal.
      ...(watchedSceneVisibility === 'hide' && getSessionMode() !== SESSION_MODES.GHOST
        ? { watched: 'hide' as const }
        : {}),
      ...(createdAfter ? { createdAfter: `${createdAfter}T00:00:00.000Z` } : {}),
      ...durationBounds(route.length),
      interactive: route.interactive,
      ...(video ? { video } : {}),
      ...(category ? { category } : {}),
      ...(organization ? { organization } : {}),
      ...(fingerprint ? { fingerprint } : {}),
    },
  };
};

/**
 * A list without watched scenes belongs to one person: its key names the account's session, it is
 * not saved in this browser, and it is read again once the history has changed since.
 */
export const canonicalScenesQueryOptions = (
  libraryId: string,
  { query, sceneOptions, hasLegacyEntityFilter }: CanonicalSceneBrowseRequest
) => {
  const key = queryKeys.canonicalScenes(libraryId, query, sceneOptions);
  const personal = sceneOptions.watched !== undefined;
  return infiniteQueryOptions({
    queryKey: personal ? [...key, accountEpoch()] : key,
    queryFn: ({ signal, pageParam }) =>
      readScenePage(
        pageParam,
        async (cursor): Promise<UnwatchedScenePage> =>
          personal
            ? (await import('./unwatchedScenes')).readUnwatchedScenes(
                libraryId,
                cursor,
                query,
                signal,
                sceneOptions,
                EXCLUDED_ENTITY_LIMITS.scenes
              )
            : listCanonicalScenes(libraryId, cursor, query, signal, sceneOptions, {
                priority: 'high',
              }),
        (page) => page.items.length
      ),
    ...scenePageWindowOptions<UnwatchedScenePage>((page) => page.items.length),
    ...(personal
      ? {
          gcTime: 5 * 60_000,
          staleTime: ({ state }: { state: { dataUpdatedAt: number } }) =>
            state.dataUpdatedAt <= viewingHistoryChangedAt() ? 0 : 30_000,
        }
      : {}),
    enabled: Boolean(libraryId && !hasLegacyEntityFilter),
  });
};
