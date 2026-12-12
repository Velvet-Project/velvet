import { useMemo } from 'react';
import { queryOptions, useQuery } from '@tanstack/react-query';

import { queryKeys } from '../../platform/query/keys';
import { listSceneSummaries } from '../../platform/velvet/canonicalScenesSdk';
import {
  readAccountQuery,
  useAccountKey,
  type AccountKey,
} from '../../platform/query/accountQueries';
import type { ViewingHistory } from './viewingHistory';

const sceneIDPattern = /^[a-z0-9][a-z0-9-]{0,63}$/i;
const SCENE_SUMMARY_BATCH_LIMIT = 50;

// History and review evidence share one cache entry for the same account and IDs.
// Keep at most two requests in flight and recheck the account before starting more.
export const sceneSummaryOptions = (account: AccountKey, ids: string[]) =>
  queryOptions({
    queryKey: queryKeys.historySceneSummaries(account, ids),
    queryFn: async ({ signal }) => {
      const items = [];
      const batch = (start: number) =>
        readAccountQuery(account, () =>
          listSceneSummaries(ids.slice(start, start + SCENE_SUMMARY_BATCH_LIMIT), signal)
        );
      for (let i = 0; i < ids.length; i += 2 * SCENE_SUMMARY_BATCH_LIMIT) {
        signal.throwIfAborted();
        const next = i + SCENE_SUMMARY_BATCH_LIMIT;
        const pages = await Promise.all(next < ids.length ? [batch(i), batch(next)] : [batch(i)]);
        for (const page of pages) items.push(...page.items);
      }
      return items;
    },
    enabled: ids.length > 0,
    retry: false,
    refetchOnWindowFocus: false,
  });

/** An answer's missing IDs are unavailable. While offline or on error, use the saved entries. */
export function useHistorySceneSummaries(entries: readonly ViewingHistory[]) {
  const account = useAccountKey();
  const ids = useMemo(
    () =>
      [...new Set(entries.filter((entry) => !entry.unavailable).map((entry) => entry.id))]
        .filter((id) => sceneIDPattern.test(id))
        .sort(),
    [entries]
  );
  const query = useQuery({
    ...sceneSummaryOptions(account, ids),
    // Recheck Account Scope when the history surface is opened again.
    staleTime: 0,
    select: (items) => new Map(items.map(({ requestedId, scene }) => [requestedId, scene])),
  });

  return { summaries: query.data, loading: query.isLoading };
}
