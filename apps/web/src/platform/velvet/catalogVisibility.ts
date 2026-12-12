import { createContext } from 'react';
import { useQuery } from '@tanstack/react-query';
import { queryKeys } from '../query/keys';
import { getCatalogVisibility } from './canonicalScenesSdk';
import { browseLibraryId, librariesQueryOptions } from './librarySelection';

const showBoth = { scenes: true, films: true };
export const CatalogVisibility = createContext(showBoth);

export function useCatalogVisibility(enabled: boolean, viewer: string, preferred?: string) {
  const libraries = useQuery({ ...librariesQueryOptions(), enabled });
  const library = enabled ? browseLibraryId(libraries.data, preferred) : '';
  const { data, isError } = useQuery({
    queryKey: queryKeys.catalogVisibility(library, viewer),
    enabled: Boolean(library),
    queryFn: ({ signal }) => getCatalogVisibility(library, signal),
    staleTime: 30_000,
    retry: false,
    refetchInterval: ({ state: { data } }) => {
      if (data?.pending) return 10_000;
      return data?.scenes && data.films ? 300_000 : 60_000;
    },
  });
  // Offline, older servers and incomplete snapshots cannot confirm an empty type.
  if (
    isError ||
    data?.pending ||
    typeof data?.scenes !== 'boolean' ||
    typeof data.films !== 'boolean'
  )
    return showBoth;
  return data;
}
