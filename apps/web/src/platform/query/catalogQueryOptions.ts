import { queryOptions } from '@tanstack/react-query';

import { listEntityViews, listSceneViews, type EntityViewSort } from '../velvet/catalogViewModels';
import { queryKeys } from './keys';

interface CatalogScenesQueryInput {
  /** Server cursor of the page to read; omit for the first page. */
  cursor?: string | null;
  perPage: number;
  sort: string;
  direction: 'ASC' | 'DESC';
}

interface CatalogPerformersQueryInput {
  perPage: number;
  sort: EntityViewSort;
  direction: 'asc' | 'desc';
}

export const catalogScenesQueryOptions = ({
  cursor = null,
  perPage,
  sort,
  direction,
}: CatalogScenesQueryInput) =>
  queryOptions({
    queryKey: queryKeys.scenes({ cursor, per_page: perPage, sort, direction, source: 'velvet' }),
    queryFn: async ({ signal }) => {
      const pageResult = await listSceneViews(cursor, undefined, signal, perPage, {
        sort: sort === 'date' ? 'created_at' : sort === 'title' ? 'title' : 'updated_at',
        direction: direction.toLowerCase() as 'asc' | 'desc',
      });
      return {
        findScenes: { count: pageResult.total, scenes: pageResult.scenes },
        nextCursor: pageResult.nextCursor,
      };
    },
  });

export const catalogPerformersQueryOptions = ({
  perPage,
  sort,
  direction,
}: CatalogPerformersQueryInput) =>
  queryOptions({
    queryKey: queryKeys.performers({ per_page: perPage, sort, direction, source: 'velvet' }),
    queryFn: async ({ signal }) => {
      const pageResult = await listEntityViews(
        'performer',
        null,
        signal,
        perPage,
        undefined,
        sort,
        // One page, never a cursor: Core sorts and limits instead of sending the directory.
        { direction }
      );
      return {
        findPerformers: {
          performers: pageResult.entities,
        },
      };
    },
  });
