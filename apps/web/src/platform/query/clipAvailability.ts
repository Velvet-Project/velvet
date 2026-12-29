import { queryOptions, useQuery } from '@tanstack/react-query';
import { clipsAvailable } from '../velvet/clipAvailability';
import { queryKeys } from './keys';

/** Whether this person can save clips: rechecked like the rest of the user-data status. */
export const clipsAvailableQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.clipsAvailable(),
    staleTime: 30_000,
    retry: false,
    queryFn: clipsAvailable,
  });

export const useClipsAvailable = (): boolean =>
  useQuery(clipsAvailableQueryOptions()).data === true;
