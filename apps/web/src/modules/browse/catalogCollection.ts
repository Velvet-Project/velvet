import { useCallback, useEffect, useMemo, useState } from 'react';
import {
  infiniteQueryOptions,
  queryOptions,
  useInfiniteQuery,
  useMutation,
  useQueryClient,
  type InfiniteData,
  type QueryClient,
  type UseInfiniteQueryResult,
  type UseMutationResult,
} from '@tanstack/react-query';

import { useSentExclusions } from '../../hooks/useSentExclusions';
import { queryKeys } from '../../platform/query/keys';
import type { SentExclusions } from '../../platform/settings/entityExclusions';
import {
  bulkUpdateCatalogGalleries,
  bulkUpdateCatalogImages,
  getCatalogGallery,
  getCatalogImage,
  listCatalogGalleries,
  listCatalogImages,
  type CatalogGalleryList,
  type CatalogImageList,
} from '../../platform/velvet/imageGallerySdk';

// The shared browse-and-curate behavior of the Images and Galleries pages: the paged list
// read, the bulk selection (capped at what one server bulk edit accepts), the bulk description
// edit, and which reads a write refreshes.

/** The server accepts at most this many items in one bulk edit. */
export const MAX_BULK_SELECTION = 100;

export const catalogImageQuery = (libraryId: string, imageId: string, blocks: SentExclusions) =>
  queryOptions({
    queryKey: queryKeys.catalogImage(libraryId, imageId, blocks),
    queryFn: ({ signal }) => getCatalogImage(libraryId, imageId, signal, blocks),
    enabled: Boolean(libraryId && imageId),
  });

/**
 * A gallery without what `blocks` hides. To edit one, read it with none (`{}`): a save replaces all
 * its items, so the hidden ones would be lost.
 */
export const catalogGalleryQuery = (
  libraryId: string,
  galleryId: string | null,
  blocks: SentExclusions
) =>
  queryOptions({
    queryKey: queryKeys.catalogGallery(libraryId, galleryId, blocks),
    queryFn: ({ signal }) => getCatalogGallery(libraryId, galleryId || '', signal, blocks),
    enabled: Boolean(libraryId && galleryId),
  });

/** Call after any image write in the library. */
export const refreshCatalogImages = (client: QueryClient, libraryId: string): Promise<unknown> =>
  Promise.all([
    client.invalidateQueries({ queryKey: queryKeys.catalogImages(libraryId) }),
    client.invalidateQueries({ queryKey: queryKeys.catalogImageForLibrary(libraryId) }),
  ]);

/** Call after any gallery write in the library, including image-gallery imports. */
export const refreshCatalogGalleries = (client: QueryClient, libraryId: string): Promise<unknown> =>
  Promise.all([
    client.invalidateQueries({ queryKey: queryKeys.catalogGalleriesForLibrary(libraryId) }),
    client.invalidateQueries({ queryKey: queryKeys.catalogGalleryForLibrary(libraryId) }),
  ]);

export interface CatalogPage {
  items: Array<{ id: string }>;
  total: number;
  nextCursor: string | null;
}

/** One pageable catalog collection: how to read it, bulk-edit it, and refresh it. */
export interface CatalogCollectionSource<TPage extends CatalogPage> {
  key: (libraryId: string, scope: string, blocks: SentExclusions) => readonly unknown[];
  list: (
    libraryId: string,
    cursor: string | null,
    signal: AbortSignal,
    scope: string,
    blocks: SentExclusions
  ) => Promise<TPage>;
  bulkUpdateDescriptions: (
    libraryId: string,
    items: Array<{ id: string; description: string }>
  ) => Promise<unknown>;
  refresh: (client: QueryClient, libraryId: string) => Promise<unknown>;
}

export const catalogCollectionQuery = <TPage extends CatalogPage>(
  source: CatalogCollectionSource<TPage>,
  libraryId: string,
  scope: string,
  blocks: SentExclusions
) =>
  infiniteQueryOptions({
    queryKey: source.key(libraryId, scope, blocks),
    queryFn: ({ signal, pageParam }) => source.list(libraryId, pageParam, signal, scope, blocks),
    initialPageParam: null as string | null,
    getNextPageParam: (page: TPage) => page.nextCursor,
    enabled: Boolean(libraryId),
  });

export const catalogImagesSource: CatalogCollectionSource<CatalogImageList> = {
  key: (libraryId, _scope, blocks) => queryKeys.catalogImageList(libraryId, blocks),
  list: (libraryId, cursor, signal, _scope, blocks) =>
    listCatalogImages(libraryId, cursor, signal, blocks),
  bulkUpdateDescriptions: (libraryId, items) => bulkUpdateCatalogImages(libraryId, { items }),
  refresh: refreshCatalogImages,
};

/** Scope is an optional performer or studio id that limits the list to its galleries. */
export const catalogGalleriesSource: CatalogCollectionSource<CatalogGalleryList> = {
  key: (libraryId, entityId, blocks) => queryKeys.catalogGalleries(libraryId, entityId, blocks),
  list: (libraryId, cursor, signal, entityId, blocks) =>
    listCatalogGalleries(libraryId, cursor, signal, entityId || undefined, blocks),
  bulkUpdateDescriptions: (libraryId, items) => bulkUpdateCatalogGalleries(libraryId, { items }),
  refresh: refreshCatalogGalleries,
};

export interface BulkSelection {
  ids: ReadonlySet<string>;
  size: number;
  has: (id: string) => boolean;
  /** False once the selection is full, unless the id is already selected. */
  canSelect: (id: string) => boolean;
  toggle: (id: string, selected: boolean) => void;
  replace: (ids: Iterable<string>) => void;
  clear: () => void;
}

export function useBulkSelection(limit = MAX_BULK_SELECTION): BulkSelection {
  const [ids, setIds] = useState<ReadonlySet<string>>(() => new Set());
  const toggle = useCallback(
    (id: string, selected: boolean) =>
      setIds((current) => {
        const next = new Set(current);
        if (selected && next.size < limit) next.add(id);
        else if (!selected) next.delete(id);
        return next;
      }),
    [limit]
  );
  const replace = useCallback(
    (next: Iterable<string>) => setIds(new Set([...next].slice(0, limit))),
    [limit]
  );
  const clear = useCallback(() => setIds(new Set()), []);
  return useMemo(
    () => ({
      ids,
      size: ids.size,
      has: (id: string) => ids.has(id),
      canSelect: (id: string) => ids.has(id) || ids.size < limit,
      toggle,
      replace,
      clear,
    }),
    [clear, ids, limit, replace, toggle]
  );
}

/** Writes the selection. Without one, the selection's descriptions are bulk-updated. */
export type SelectionWrite = (libraryId: string, ids: string[]) => Promise<unknown>;

export interface CatalogCollection<TPage extends CatalogPage> {
  query: UseInfiniteQueryResult<InfiniteData<TPage>, Error>;
  /** What the viewer blocked, for the reads of single items. */
  blocks: SentExclusions;
  items: TPage['items'];
  total: number;
  selection: BulkSelection;
  /** Description applied to every selected item by the default bulk save. */
  description: string;
  setDescription: (value: string) => void;
  /** Saves the selection, then clears it and the description and refreshes the collection. */
  saveSelection: UseMutationResult<void, Error, SelectionWrite | void>;
  /** Refresh after another write to this collection (create, delete, import). */
  refresh: () => Promise<unknown>;
}

export function useCatalogCollection<TPage extends CatalogPage>(
  source: CatalogCollectionSource<TPage>,
  {
    libraryId,
    scope = '',
    enabled = true,
  }: { libraryId: string; scope?: string; enabled?: boolean }
): CatalogCollection<TPage> {
  const client = useQueryClient();
  const blocks = useSentExclusions();
  const query = useInfiniteQuery({
    ...catalogCollectionQuery(source, libraryId, scope, blocks),
    enabled: Boolean(libraryId) && enabled,
  });
  const items = useMemo(
    () => (query.data?.pages.flatMap((page) => page.items) ?? []) as TPage['items'],
    [query.data]
  );
  const selection = useBulkSelection();
  const [description, setDescription] = useState('');
  // A changed block list can hide selected items: nobody saves or deletes what they no longer see.
  const { clear } = selection;
  useEffect(clear, [blocks, clear]);
  const refresh = useCallback(() => source.refresh(client, libraryId), [client, libraryId, source]);
  const saveSelection = useMutation<void, Error, SelectionWrite | void>({
    mutationFn: async (write) => {
      const ids = [...selection.ids];
      if (write) await write(libraryId, ids);
      else
        await source.bulkUpdateDescriptions(
          libraryId,
          ids.map((id) => ({ id, description }))
        );
    },
    onSuccess: async () => {
      selection.clear();
      setDescription('');
      await refresh();
    },
  });
  return {
    query,
    blocks,
    items,
    total: query.data?.pages[0]?.total ?? 0,
    selection,
    description,
    setDescription,
    saveSelection,
    refresh,
  };
}
