import { useEffect, useRef } from 'react';
import { useQueryClient, type QueryKey } from '@tanstack/react-query';
import { viewingHistoryChangedAt } from '../modules/user-data/viewingHistory';

/**
 * A list without watched scenes stays as it is while someone looks at it. It is read again when
 * they come back to it (a stale list is read when it mounts), and here when the clip viewer over
 * it closes and when the history is cleared. A history that arrives after the list changes nothing.
 */
export const useRefreshUnwatched = (
  queryKey: QueryKey | false,
  clipOpen: boolean,
  noHistory: boolean
) => {
  const client = useQueryClient();
  const before = useRef({ clipOpen, noHistory });
  const key = JSON.stringify(queryKey);
  useEffect(() => {
    const { clipOpen: wasOpen, noHistory: hadNone } = before.current;
    before.current = { clipOpen, noHistory };
    const queryKey = JSON.parse(key) as QueryKey | false;
    if (!queryKey || clipOpen || !(wasOpen || (noHistory && !hadNone))) return;
    const read = client.getQueryState(queryKey)?.dataUpdatedAt;
    if (read && read <= viewingHistoryChangedAt())
      void client.refetchQueries({ queryKey, exact: true }, { cancelRefetch: false });
  }, [client, key, clipOpen, noHistory]);
};
