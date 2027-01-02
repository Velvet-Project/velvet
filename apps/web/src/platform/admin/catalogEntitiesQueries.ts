import { infiniteQueryOptions, queryOptions, type QueryClient } from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import { defineAdminMutation } from './adminMutation';
import {
  createCatalogEntity,
  deleteCatalogEntity,
  getCatalogEntity,
  listCatalogEntities,
  updateCatalogEntity,
  type CatalogEntityKind,
  type CreateCatalogEntityInput,
} from './catalogEntitiesApi';

export const catalogEntitiesQuery = (libraryId: string, kind: CatalogEntityKind) =>
  infiniteQueryOptions({
    queryKey: queryKeys.adminCatalogEntities(libraryId, kind),
    queryFn: ({ signal, pageParam }) => listCatalogEntities(libraryId, kind, pageParam, signal),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.nextCursor,
    enabled: Boolean(libraryId),
  });

export const catalogEntityQuery = (libraryId: string, entityId: string | null) =>
  queryOptions({
    queryKey: queryKeys.adminCatalogEntity(libraryId, entityId),
    queryFn: ({ signal }) => getCatalogEntity(libraryId, entityId!, signal, true),
    enabled: Boolean(libraryId && entityId),
  });

/** The entity graph read by the browse detail page, the edit pages and the edit dialog. */
export const catalogEntityGraphQuery = (libraryId: string, entityId: string | undefined) =>
  queryOptions({
    queryKey: queryKeys.catalogEntity(libraryId, entityId),
    queryFn: ({ signal }) => getCatalogEntity(libraryId, entityId!, signal),
    enabled: Boolean(libraryId && entityId),
  });

/**
 * Any entity write changes the admin lists, the admin detail, the browse detail, the entity
 * directory that browse pages and pickers read (cached in memory and in the query cache), and
 * the performer/studio lists built from that directory (home rail and SFW grids).
 */
export const refreshCatalogEntity = (
  client: QueryClient,
  libraryId: string,
  kind: CatalogEntityKind,
  entityId: string,
  change: 'written' | 'deleted' = 'written'
): void => {
  void client.invalidateQueries({ queryKey: queryKeys.entityDirectory(libraryId, kind) });
  void client.invalidateQueries({ queryKey: queryKeys.adminCatalogEntitiesRoot(libraryId) });
  void client.invalidateQueries({ queryKey: queryKeys.historySceneSummariesRoot() });
  if (kind === 'performer') {
    void client.invalidateQueries({ queryKey: queryKeys.performersRoot() });
    void client.invalidateQueries({ queryKey: queryKeys.homepagePerformers() });
  } else if (kind === 'studio') {
    void client.invalidateQueries({ queryKey: queryKeys.studiosRoot() });
  }
  const detailKeys = [
    queryKeys.adminCatalogEntity(libraryId, entityId),
    queryKeys.catalogEntity(libraryId, entityId),
    queryKeys.catalogEntityById(entityId),
  ];
  for (const queryKey of detailKeys) {
    // A deleted entity has nothing to refetch; drop it instead of asking for a 404.
    if (change === 'deleted') client.removeQueries({ queryKey, exact: true });
    else void client.invalidateQueries({ queryKey });
  }
};

export const createCatalogEntityMutation = defineAdminMutation({
  mutationFn: ({ libraryId, input }: { libraryId: string; input: CreateCatalogEntityInput }) =>
    createCatalogEntity(libraryId, input),
  onSuccess: (client, created, { libraryId, input }) =>
    refreshCatalogEntity(client, libraryId, input.kind, created.id),
});

export interface CatalogEntityTarget {
  libraryId: string;
  kind: CatalogEntityKind;
  entityId: string;
}

export const renameCatalogEntityMutation = defineAdminMutation({
  mutationFn: ({ libraryId, entityId, name }: CatalogEntityTarget & { name: string }) =>
    updateCatalogEntity(libraryId, entityId, { name }),
  onSuccess: (client, _updated, { libraryId, kind, entityId }) =>
    refreshCatalogEntity(client, libraryId, kind, entityId),
});

export const deleteCatalogEntityMutation = defineAdminMutation({
  mutationFn: ({ libraryId, entityId }: CatalogEntityTarget) =>
    deleteCatalogEntity(libraryId, entityId),
  onSuccess: (client, _result, { libraryId, kind, entityId }) =>
    refreshCatalogEntity(client, libraryId, kind, entityId, 'deleted'),
});
