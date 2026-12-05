import { useCallback } from 'react';
import {
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
  type MutateOptions,
} from '@tanstack/react-query';

import {
  deleteSavedSearch,
  listSavedSearches,
  newSavedSearchId,
  putSavedSearch,
  savedSearchesAvailable,
  searchSavedSearchesAvailable,
  type SavedSearch,
} from '../velvet/savedSearchesSdk';
import { scenesFallbackOf, type CapturedSearch } from '../../modules/browse/savedSearchState';
import { captureAccount, type AccountToken } from '../../modules/user-data/accountState';
import {
  accountListKey,
  readingFor,
  useAccountKey,
  useAccountQueries,
  watchAccountQueries,
  type AccountKey,
} from './accountQueries';
import { queryClient } from './client';
import { queryKeys } from './keys';

// Saved searches belong to one signed-in account: the list is keyed by the account
// and its epoch (see accountQueries), and every change is made for the account the person acted
// as.
watchAccountQueries(queryClient, queryKeys.savedSearchesRoot());

/** Whether this person can save searches: rechecked like the rest of the user-data status. */
export const savedSearchesAvailableQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.savedSearchesAvailable(),
    staleTime: 30_000,
    retry: false,
    queryFn: savedSearchesAvailable,
  });

/** `account`'s saved searches, newest first. */
export const savedSearchesQueryOptions = (account: AccountKey) =>
  queryOptions({
    queryKey: accountListKey(queryKeys.savedSearchesRoot(), account),
    retry: false,
    queryFn: readingFor(account, async (token) =>
      (await listSavedSearches(token)).sort(
        (left, right) =>
          right.createdAt.localeCompare(left.createdAt) || left.id.localeCompare(right.id)
      )
    ),
  });

export const useSavedSearchesAvailable = (): boolean =>
  useQuery(savedSearchesAvailableQueryOptions()).data === true;

/** Whether this person can save the search page itself (home-rails.v12). */
export const searchSavedSearchesAvailableQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.searchSavedSearchesAvailable(),
    staleTime: 30_000,
    retry: false,
    queryFn: () => searchSavedSearchesAvailable(),
  });

/** Whether the search page itself can be saved; undefined until known. */
export const useSearchSavedSearchesAvailable = (): boolean | undefined =>
  useQuery(searchSavedSearchesAvailableQueryOptions()).data;

/** The signed-in account's saved searches, read once the server is known to store them. */
export const useAccountSavedSearches = () => {
  const available = useSavedSearchesAvailable();
  const account = useAccountKey();
  useAccountQueries(queryKeys.savedSearchesRoot());
  const query = useQuery({
    ...savedSearchesQueryOptions(account),
    enabled: available && account.subject !== null,
  });
  return { available, query };
};

const inputOf = (search: Pick<SavedSearch, 'name' | 'page' | 'query' | 'filters'>) => ({
  name: search.name,
  page: search.page,
  query: search.query,
  filters: search.filters,
});

interface ForAccount<V> {
  variables: V;
  account: AccountToken;
}

/**
 * A saved-search change made for the account the person acted as: `mutate` captures it
 * synchronously, as the person acts (before any of the mutation's own awaits), and the change is
 * made only for it.
 */
const useSavedSearchMutation = <V, R>(
  send: (variables: V, account: AccountToken) => Promise<R>
) => {
  const client = useQueryClient();
  const mutation = useMutation({
    mutationFn: ({ variables, account }: ForAccount<V>) => send(variables, account),
    onSettled: (_data, _error, { account }) =>
      client.invalidateQueries({
        queryKey: accountListKey(queryKeys.savedSearchesRoot(), account),
      }),
  });
  const { mutate } = mutation;
  const mutateForAccount = useCallback(
    (variables: V, options?: MutateOptions<R, Error, ForAccount<V>>) =>
      mutate({ variables, account: captureAccount() }, options),
    [mutate]
  );
  return { ...mutation, mutate: mutateForAccount };
};

/**
 * Saves the captured search under a new ID with name. A search page is checked against the server
 * first: one that cannot store it (an older user-data plugin) gets the Scenes search it always got,
 * and is never sent a page it would refuse.
 */
export const useSaveSearch = () =>
  useSavedSearchMutation(
    async ({ name, captured }: { name: string; captured: CapturedSearch }, account) => {
      const saved =
        captured.page === 'search' && !(await searchSavedSearchesAvailable(0))
          ? scenesFallbackOf(captured)
          : captured;
      return putSavedSearch(newSavedSearchId(), inputOf({ name, ...saved }), account);
    }
  );

/** Renames a saved search: the same search stored again with its new name. */
export const useRenameSavedSearch = () =>
  useSavedSearchMutation(({ search, name }: { search: SavedSearch; name: string }, account) =>
    putSavedSearch(search.id, inputOf({ ...search, name }), account)
  );

export const useDeleteSavedSearch = () =>
  useSavedSearchMutation((id: string, account) => deleteSavedSearch(id, account));
