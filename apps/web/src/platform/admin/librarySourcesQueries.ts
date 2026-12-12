import { infiniteQueryOptions, queryOptions, type QueryClient } from '@tanstack/react-query';

import { listCanonicalScenes, listSceneFileLocations } from '../velvet/canonicalScenesSdk';
import { listCatalogEntities } from './catalogEntitiesApi';
import { queryKeys } from '../query/keys';
import { librariesQueryOptions, refreshLibraries } from '../velvet/librarySelection';
import { defineAdminMutation } from './adminMutation';
import {
  applySourceTypes,
  resolveSourceConflict,
  reviewSourceTypes,
  type SourceChoice,
  browseSourceDirectories,
  createLibrary,
  createLibrarySource,
  deleteLibrary,
  deleteLibrarySource,
  listLibrarySources,
  updateLibrarySource,
  type CreateLibraryInput,
  type Library,
  type CreateLibrarySourceInput,
  type LibrarySource,
  type UpdateLibrarySourceInput,
} from './librarySourcesApi';

// Libraries are read through librarySelection (one cached list for browse and admin); this
// module owns the admin writes to that list and the per-library location reads and writes.

export const librarySourcesQuery = (libraryId: string | null | undefined) =>
  queryOptions({
    queryKey: queryKeys.librarySources(libraryId ?? 'none'),
    queryFn: ({ signal }) => listLibrarySources(libraryId!, signal),
    enabled: Boolean(libraryId),
  });

export const sourceDirectoriesQuery = (path: string | undefined) =>
  queryOptions({
    queryKey: queryKeys.sourceDirectories(path),
    queryFn: ({ signal }) => browseSourceDirectories(path, signal),
    staleTime: 5_000,
  });

const librariesKey = librariesQueryOptions().queryKey;

export const createLibraryMutation = defineAdminMutation({
  mutationFn: (input: CreateLibraryInput) => createLibrary(input),
  onSuccess: (client, created) => {
    client.setQueryData<Library[]>(librariesKey, (current = []) => [
      ...current.filter((library) => library.id !== created.id),
      created,
    ]);
    void refreshLibraries(client);
  },
});

export const deleteLibraryMutation = defineAdminMutation({
  mutationFn: ({ libraryId, confirm }: { libraryId: string; confirm?: boolean }) =>
    deleteLibrary(libraryId, { confirm }),
  onSuccess: (client, _result, { libraryId }) => {
    client.setQueryData<Library[]>(librariesKey, (current = []) =>
      current.filter((library) => library.id !== libraryId)
    );
    void refreshLibraries(client);
  },
});

const putSource = (
  client: QueryClient,
  libraryId: string,
  update: (current: LibrarySource[]) => LibrarySource[]
): void => {
  client.setQueryData<LibrarySource[]>(queryKeys.librarySources(libraryId), (current = []) =>
    update(current)
  );
};

export const createLibrarySourceMutation = defineAdminMutation({
  mutationFn: ({ libraryId, input }: { libraryId: string; input: CreateLibrarySourceInput }) =>
    createLibrarySource(libraryId, input),
  onSuccess: (client, created) =>
    putSource(client, created.libraryId, (current) => [
      ...current.filter((source) => source.id !== created.id),
      created,
    ]),
});

// A location default may reclassify any number of existing titles without a scan.
const refreshSourceClassifications = (client: QueryClient, libraryId: string, sceneId?: string) =>
  Promise.all([
    client.invalidateQueries({ queryKey: queryKeys.sourceConflicts(libraryId) }),
    client.invalidateQueries({ queryKey: queryKeys.canonicalScenesRoot() }),
    client.invalidateQueries({ queryKey: queryKeys.homepageScenesRoot() }),
    client.invalidateQueries({ queryKey: queryKeys.historySceneSummariesRoot() }),
    client.invalidateQueries({
      queryKey: sceneId ? queryKeys.canonicalScene(sceneId) : queryKeys.canonicalSceneDetailsRoot(),
    }),
  ]);

export const updateLibrarySourceMutation = defineAdminMutation({
  mutationFn: ({
    libraryId,
    id,
    input,
  }: {
    libraryId: string;
    id: string;
    input: UpdateLibrarySourceInput;
  }) => updateLibrarySource(libraryId, id, input),
  onSuccess: (client, updated, { input }) => {
    putSource(client, updated.libraryId, (current) =>
      current.map((source) => (source.id === updated.id ? updated : source))
    );
    if (
      input.contentType !== undefined ||
      input.organization !== undefined ||
      input.enabled !== undefined
    ) {
      void refreshSourceClassifications(client, updated.libraryId);
    }
  },
});

export const deleteLibrarySourceMutation = defineAdminMutation({
  mutationFn: ({ libraryId, id }: { libraryId: string; id: string }) =>
    deleteLibrarySource(libraryId, id),
  onSuccess: (client, _result, { libraryId, id }) => {
    putSource(client, libraryId, (current) => current.filter((source) => source.id !== id));
    void refreshSourceClassifications(client, libraryId);
  },
});

export const sourceTypeReviewQuery = (libraryId: string) =>
  queryOptions({
    queryKey: queryKeys.sourceTypeReview(libraryId),
    queryFn: ({ signal }) => reviewSourceTypes(libraryId, signal),
    gcTime: 0,
    refetchOnWindowFocus: false,
    refetchOnReconnect: false,
  });

export const applySourceTypesMutation = defineAdminMutation({
  mutationFn: ({ libraryId, items }: { libraryId: string; items: SourceChoice[] }) =>
    applySourceTypes(libraryId, items),
  onSuccess: async (client, _result, { libraryId }) => {
    await Promise.all([
      client.invalidateQueries({ queryKey: queryKeys.librarySources(libraryId), exact: true }),
      refreshSourceClassifications(client, libraryId),
    ]);
  },
});

export const sourceTagChoicesQuery = (libraryId: string, term: string) =>
  queryOptions({
    queryKey: queryKeys.sourceTagChoices(libraryId, term),
    queryFn: ({ signal }) => listCatalogEntities(libraryId, 'tag', null, signal, 20, term),
    enabled: Boolean(term),
  });

export const sourceConflictsQuery = (libraryId: string, contentType: 'conflict' | 'unclassified') =>
  infiniteQueryOptions({
    queryKey: queryKeys.sourceTypeTitles(libraryId, contentType),
    queryFn: ({ signal, pageParam }) =>
      listCanonicalScenes(libraryId, pageParam, undefined, signal, {
        contentType,
        limit: 12,
      }),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.nextCursor,
  });

export const conflictLocationsQuery = (sceneId: string) =>
  queryOptions({
    queryKey: queryKeys.conflictLocations(sceneId),
    queryFn: ({ signal }) => listSceneFileLocations(sceneId, signal),
    gcTime: 0,
  });

export const resolveSourceConflictMutation = defineAdminMutation({
  mutationFn: ({
    libraryId,
    sceneId,
    contentType,
  }: {
    libraryId: string;
    sceneId: string;
    contentType: 'scene' | 'film';
  }) => resolveSourceConflict(libraryId, sceneId, contentType),
  onSuccess: async (client, _result, { libraryId, sceneId }) => {
    await refreshSourceClassifications(client, libraryId, sceneId);
  },
});
