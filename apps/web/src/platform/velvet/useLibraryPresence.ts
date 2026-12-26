import { useEffect, useState } from 'react';
import { useQuery } from '@tanstack/react-query';

import { librariesQueryOptions } from './librarySelection';

/**
 * Whether the server still has a library. The cached list can be older than the library, so one it
 * lacks is `checking` until a new list arrives; only that list makes it `gone`. After a failed or
 * paused read it counts as `present`.
 */
export function useLibraryPresence(libraryId: string): 'present' | 'checking' | 'gone' {
  const { data, isError, fetchStatus, refetch } = useQuery(librariesQueryOptions());
  const [goneId, setGoneId] = useState('');
  const isMissing =
    Boolean(libraryId && data?.length) && !data?.some((library) => library.id === libraryId);
  const isGone = isMissing && goneId === libraryId;

  useEffect(() => {
    if (!isMissing || isGone || isError) return;
    void refetch({ cancelRefetch: false }).then((fresh) => {
      if (fresh.isSuccess && !fresh.data.some((library) => library.id === libraryId))
        setGoneId(libraryId);
    });
  }, [isMissing, isGone, isError, libraryId, refetch]);

  if (isGone) return 'gone';
  return isMissing && !isError && fetchStatus !== 'paused' ? 'checking' : 'present';
}
