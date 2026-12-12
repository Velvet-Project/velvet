import { queryOptions, useQuery, type QueryClient } from '@tanstack/react-query';

import { queryClient } from '../query/client';
import { queryKeys } from '../query/keys';
import { listVelvetLibraries, type VelvetLibrary } from './canonicalScenesSdk';

// Library selection: the one place the web reads the library list and decides
// which library a view shows. Every caller shares one cached list, so a library
// created or deleted in admin reaches every view through refreshLibraries.

export const librariesQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.libraries(),
    queryFn: ({ signal }) => listVelvetLibraries(signal),
    staleTime: 5 * 60_000,
  });

/** The first non-empty explicit choice (picker, then URL), otherwise the first library. */
export const resolveLibraryId = (
  libraries: readonly Pick<VelvetLibrary, 'id'>[] | undefined,
  ...preferred: Array<string | undefined>
): string => preferred.find((id) => Boolean(id)) || libraries?.[0]?.id || '';

// Existing servers store the location type separately from library names. Explicit
// selections still work for custom libraries, including a single mixed library.
export function browseLibraryId(
  libraries: readonly Pick<VelvetLibrary, 'id' | 'name'>[] | undefined,
  type: unknown,
  preferred?: string
): string {
  const name = type === 'film' ? 'films' : 'main library';
  const defaultId = libraries?.find((item) => item.name?.trim().toLowerCase() === name)?.id;
  return resolveLibraryId(libraries, preferred, defaultId);
}

export interface LibrarySelection {
  libraries: VelvetLibrary[];
  /** Empty until a library is known. */
  libraryId: string;
  isLoading: boolean;
  isError: boolean;
  error: Error | null;
}

const NO_LIBRARIES: VelvetLibrary[] = [];

export function useLibrarySelection(...preferred: Array<string | undefined>): LibrarySelection {
  const query = useQuery(librariesQueryOptions());
  return {
    libraries: query.data ?? NO_LIBRARIES,
    libraryId: resolveLibraryId(query.data, ...preferred),
    isLoading: query.isLoading,
    isError: query.isError,
    error: query.error,
  };
}

/** The default library for callers outside React (search, settings, catalog reads). */
export const getDefaultLibraryId = async (signal?: AbortSignal): Promise<string> => {
  const libraries = await queryClient.fetchQuery({
    ...librariesQueryOptions(),
    queryFn: () => listVelvetLibraries(signal),
  });
  const libraryId = resolveLibraryId(libraries);
  if (!libraryId) throw new Error('No Velvet library is available.');
  return libraryId;
};

/** Call after creating, renaming, or deleting a library. */
export const refreshLibraries = (client: QueryClient): Promise<void> =>
  client.invalidateQueries({ queryKey: queryKeys.libraries() });
