import { createContext, useMemo } from 'react';
import { useQuery } from '@tanstack/react-query';
import { queryKeys } from '../query/keys';
import { listCanonicalScenes } from './canonicalScenesSdk';
import { browseLibraryId, librariesQueryOptions } from './librarySelection';

export const CatalogVisibility = createContext({ scenes: true, films: true });

function useVisibleType(library: string, viewer: string, contentType: 'scene' | 'film') {
  const result = useQuery({
    queryKey: queryKeys.catalogVisibility(library, viewer, contentType),
    enabled: Boolean(library),
    queryFn: async ({ signal }) => {
      const page = await listCanonicalScenes(
        library,
        null,
        undefined,
        signal,
        { contentType, limit: 1 },
        { priority: 'low' }
      );
      // Only a settled, unfiltered empty page can hide a destination.
      return page.total !== 0 || page.items.length > 0 || Boolean(page.contentCategoriesPending);
    },
    staleTime: 30_000,
    refetchOnWindowFocus: true,
    refetchInterval: (query) => (query.state.data === false ? 60_000 : 300_000),
  });
  return result.isError || result.data !== false;
}

export function useCatalogVisibility(enabled: boolean, viewer: string, preferred?: string) {
  const libraries = useQuery({ ...librariesQueryOptions(), enabled });
  const library = enabled ? browseLibraryId(libraries.data, preferred) : '';
  const scenes = useVisibleType(library, viewer, 'scene');
  const films = useVisibleType(library, viewer, 'film');
  return useMemo(() => ({ scenes, films }), [scenes, films]);
}
