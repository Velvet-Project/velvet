import { partialMatchKey, type QueryClient, type QueryKey } from '@tanstack/react-query';

import { queryKeys } from './keys';

/** How long a saved query cache may be restored after it was written. */
export const PERSISTED_QUERY_MAX_AGE = 24 * 60 * 60 * 1_000;

interface PersistedQueryScope {
  /** Matches every key that starts with it (see the factories in keys.ts). */
  prefix: QueryKey;
  /**
   * Where the key holds its library id. A library's data is only saved while that library's own
   * policy allows offline storage, so a key without a library id is never saved. `null` marks the
   * one account-wide read (the library list), which the saved grant's account check covers.
   */
  libraryIdAt: number | null;
  /** Only keys of exactly this length; longer keys under the prefix are not saved. */
  length?: number;
}

/**
 * Key scopes saved for offline/instant restore. Account data (session, viewing history), admin
 * reads, and reads whose key does not name their library (scene detail, artwork, the older VR
 * and SFW surfaces) are never saved.
 */
export const PERSISTED_QUERY_SCOPES: readonly PersistedQueryScope[] = [
  // Library choice and the policy that decides whether a library's data is saved at all.
  { prefix: queryKeys.libraries(), libraryIdAt: null },
  { prefix: ['client-policy', 'effective'], libraryIdAt: 3 },
  // Home scene rails.
  { prefix: queryKeys.homepageScenesRoot(), libraryIdAt: 2 },
  // Scenes page. The key of a list without one person's watched scenes is longer, and never saved.
  { prefix: queryKeys.canonicalScenesRoot(), libraryIdAt: 2, length: 5 },
  // Performers and Studios directories and their detail pages. The admin provider-match view
  // shares the directory prefix with extra elements, so only the plain directory key is saved.
  { prefix: ['velvet', 'entity-directory'], libraryIdAt: 2, length: 4 },
  { prefix: ['velvet', 'entity'], libraryIdAt: 2 },
  { prefix: ['velvet', 'entity-alias'], libraryIdAt: 2 },
  { prefix: ['velvet', 'entity-scenes'], libraryIdAt: 2 },
];

/**
 * The library a saved query belongs to: its library id, `null` for the account-wide library
 * list, or `undefined` when the query is never saved.
 */
export const persistedQueryLibraryId = (queryKey: QueryKey): string | null | undefined => {
  const scope = PERSISTED_QUERY_SCOPES.find(
    ({ prefix, length }) =>
      partialMatchKey(queryKey, prefix) && (length === undefined || queryKey.length === length)
  );
  if (!scope) return undefined;
  if (scope.libraryIdAt === null) return null;
  const libraryId = queryKey[scope.libraryIdAt];
  return typeof libraryId === 'string' && libraryId ? libraryId : undefined;
};

export const isPersistedQueryKey = (queryKey: QueryKey): boolean =>
  persistedQueryLibraryId(queryKey) !== undefined;

/**
 * A query is only saved while it is in the cache, so a persisted query must stay in memory for
 * as long as its saved copy may be restored. Everything else keeps the short default.
 */
export const applyPersistedQueryDefaults = (client: QueryClient): void => {
  for (const { prefix } of PERSISTED_QUERY_SCOPES) {
    client.setQueryDefaults(prefix, { gcTime: PERSISTED_QUERY_MAX_AGE });
  }
};
