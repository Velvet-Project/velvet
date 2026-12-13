import {
  getCatalogStatistics as sdkGetCatalogStatistics,
  searchCatalog as sdkSearchCatalog,
  type CatalogDiscoveryPage,
  type CatalogDiscoveryResult,
  type CatalogStatistics,
  type ContentCategory,
  type DiscoveryKind,
  type SearchCatalogData,
} from './generated';
import { callVelvetSdk, compatibleVelvetSignal } from './sdkTransport';

export type { CatalogDiscoveryPage, CatalogDiscoveryResult, CatalogStatistics, DiscoveryKind };

export interface CatalogDiscoveryRequest {
  resultMode?: 'both' | 'items' | 'counts';
  limit?: number;
  query?: string;
  targetId?: string;
  queryMode?: 'contains' | 'prefix' | 'equals';
  description?: 'any' | 'present' | 'missing';
  kinds?: DiscoveryKind[];
  parentId?: string;
  includeDescendants?: boolean;
  sort?: 'name' | 'created_at' | 'updated_at' | 'relevance';
  direction?: 'asc' | 'desc';
  cursor?: string | null;
  /** At most this many of each kind (a typeahead); the answer has no next page. */
  perKindLimit?: number;
  category?: ContentCategory;
  excludeSceneId?: string[];
  excludePerformerId?: string[];
  excludeStudioId?: string[];
  excludeTagId?: string[];
}

export const searchVelvetCatalog = (
  libraryId: string,
  input: CatalogDiscoveryRequest,
  signal?: AbortSignal
): Promise<CatalogDiscoveryPage> =>
  callVelvetSdk(() =>
    sdkSearchCatalog({
      path: { libraryId },
      query: {
        limit: input.limit ?? 50,
        ...(input.resultMode ? { resultMode: input.resultMode } : {}),
        ...(input.query ? { q: input.query } : {}),
        ...(input.targetId ? { targetId: input.targetId } : {}),
        ...(input.queryMode ? { qMode: input.queryMode } : {}),
        ...(input.description ? { description: input.description } : {}),
        ...(input.kinds?.length ? { kind: input.kinds } : {}),
        ...(input.parentId ? { parentId: input.parentId } : {}),
        ...(input.includeDescendants ? { includeDescendants: true } : {}),
        ...(input.sort ? { sort: input.sort } : {}),
        ...(input.direction ? { direction: input.direction } : {}),
        ...(input.cursor ? { cursor: input.cursor } : {}),
        ...(input.perKindLimit ? { perKindLimit: input.perKindLimit } : {}),
        ...(input.category ? { category: input.category } : {}),
        ...(input.excludeSceneId?.length ? { excludeSceneId: input.excludeSceneId } : {}),
        ...(input.excludePerformerId?.length
          ? { excludePerformerId: input.excludePerformerId }
          : {}),
        ...(input.excludeStudioId?.length ? { excludeStudioId: input.excludeStudioId } : {}),
        ...(input.excludeTagId?.length ? { excludeTagId: input.excludeTagId } : {}),
      } satisfies SearchCatalogData['query'],
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const getVelvetCatalogStatistics = (
  libraryId: string,
  signal?: AbortSignal
): Promise<CatalogStatistics> =>
  callVelvetSdk(() =>
    sdkGetCatalogStatistics({
      path: { libraryId },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );
