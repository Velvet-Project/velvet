import { infiniteQueryOptions } from '@tanstack/react-query';
import type { SceneBrowseFilter } from '../../modules/browse/sceneBrowseQuery';
import type { WatchedSceneVisibility } from '../../types/filters';
import type { Scene as RecommendationScene } from '../../utils/recommendations';
import { listSceneViews } from '../velvet/catalogViewModels';
import type { CanonicalSceneListOptions } from '../velvet/canonicalScenesSdk';
import { queryKeys } from './keys';

interface SceneBrowseInfiniteQueryInput {
  perPage: number;
  query?: string;
  sortBy: string;
  direction: string;
  sceneFilter?: SceneBrowseFilter;
  watchedSceneIds?: Array<string | number | null | undefined>;
  watchedSceneVisibility?: WatchedSceneVisibility;
}

interface SceneBrowseQueryResult<TScene = RecommendationScene> {
  findScenes: { count: number; scenes: TScene[] };
  nextCursor: string | null;
}

const canonicalSceneOptions = (
  sortBy: string,
  direction: string,
  filter?: SceneBrowseFilter
): CanonicalSceneListOptions => {
  const included = (criterion?: { value: string[]; modifier: string }) =>
    criterion?.modifier === 'INCLUDES' || criterion?.modifier === 'INCLUDES_ALL'
      ? criterion.value
      : undefined;
  const duration = filter?.duration;
  return {
    sort:
      sortBy === 'title' ||
      sortBy === 'updated_at' ||
      sortBy === 'duration' ||
      sortBy === 'release_date'
        ? sortBy
        : 'created_at',
    direction: direction.toLowerCase() === 'asc' ? 'asc' : 'desc',
    performerId: included(filter?.performers),
    studioId: included(filter?.studios),
    tagId: included(filter?.tags),
    ...(filter?.date?.value ? { createdAfter: `${filter.date.value}T00:00:00.000Z` } : {}),
    ...(duration?.modifier === 'GREATER_THAN'
      ? { durationMinMs: Math.max(0, duration.value * 1000) }
      : {}),
    ...(duration?.modifier === 'LESS_THAN'
      ? { durationMaxMs: Math.max(0, duration.value * 1000) }
      : {}),
    ...(filter?.interactive ? { interactive: true } : {}),
  };
};

export const sceneBrowseInfiniteQueryOptions = <TScene = RecommendationScene>({
  perPage,
  query,
  sortBy,
  direction,
  sceneFilter,
  watchedSceneIds,
  watchedSceneVisibility,
}: SceneBrowseInfiniteQueryInput) =>
  infiniteQueryOptions({
    queryKey: queryKeys.scenes({
      perPage,
      query,
      sortBy,
      direction,
      sceneFilter,
      watchedSceneIds,
      watchedSceneVisibility,
      source: 'velvet',
    }),
    initialPageParam: null as string | null,
    queryFn: async ({ pageParam, signal }): Promise<SceneBrowseQueryResult<TScene>> => {
      const page = await listSceneViews(
        pageParam,
        query,
        signal,
        perPage,
        canonicalSceneOptions(sortBy, direction, sceneFilter)
      );
      const watched = new Set((watchedSceneIds ?? []).filter(Boolean).map(String));
      const visible =
        watchedSceneVisibility === 'hide'
          ? page.scenes.filter((scene) => !watched.has(scene.id))
          : page.scenes;
      return {
        findScenes: { count: page.total, scenes: visible as TScene[] },
        nextCursor: page.nextCursor,
      };
    },
    getNextPageParam: (lastPage) => lastPage.nextCursor ?? undefined,
  });
