import { useEffect, useRef } from 'react';
import { useQueryClient } from '@tanstack/react-query';

import { captureAccount } from '../user-data/accountState';
import { useAccountSavedSearches } from '../../platform/query/savedSearchQueryOptions';
import { queryKeys } from '../../platform/query/keys';
import { putSavedSearch } from '../../platform/velvet/savedSearchesSdk';
import { importLocalSavedViews, localSavedViewsImported } from './localSavedViews';

const browserStorage = (): Storage | null => {
  try {
    return window.localStorage;
  } catch {
    return null;
  }
};

/**
 * Moves this browser's old local views into the account's saved searches once the server's list
 * is known. Runs at most once per mount; a failed view is retried on a later visit.
 */
export function useLocalSavedViewImport(): ReturnType<typeof useAccountSavedSearches> {
  const collection = useAccountSavedSearches();
  const client = useQueryClient();
  const started = useRef(false);
  const existing = collection.available ? collection.query.data : undefined;

  useEffect(() => {
    if (!existing || started.current) return;
    const storage = browserStorage();
    if (!storage || localSavedViewsImported(storage)) return;
    started.current = true;
    const account = captureAccount();
    void importLocalSavedViews({
      storage,
      existing,
      save: (input, id) => putSavedSearch(id, input, account),
    }).then(({ imported }) => {
      if (imported > 0) void client.invalidateQueries({ queryKey: queryKeys.savedSearchesRoot() });
    });
  }, [client, existing]);

  return collection;
}
