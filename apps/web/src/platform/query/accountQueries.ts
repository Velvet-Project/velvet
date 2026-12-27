import { useEffect, useSyncExternalStore } from 'react';
import { useQueryClient, type Query, type QueryClient } from '@tanstack/react-query';

import {
  AccountChangedError,
  accountEpoch,
  captureAccount,
  accountCurrent,
  subscribeAccountEpoch,
  subscribeAccountState,
  type AccountToken,
} from '../../modules/user-data/accountState';
import { queryKeys } from './keys';

/**
 * Queries of data that belongs to one signed-in account and lives only in Core (saved searches,
 * `[root, 'list',
 * subject, epoch]`. Another account, a sign-out or a re-session moves the epoch, so a page never
 * reads an earlier account's answer from the cache, a read runs only for the account its key
 * names, and the earlier epochs' queries are canceled and dropped.
 */
export interface AccountKey {
  readonly subject: string | null;
  readonly epoch: number;
}

const subscribe = (listener: () => void): (() => void) => {
  const epoch = subscribeAccountEpoch(listener);
  const state = subscribeAccountState(listener);
  return () => {
    epoch();
    state();
  };
};

let snapshot: AccountKey & { settled: boolean } = { subject: null, epoch: -1, settled: false };
// The account changes the epoch first and its subject after, so both are read together.
export const currentAccountKey = () => {
  const { subject, epoch, settled } = captureAccount();
  if (snapshot.subject !== subject || snapshot.epoch !== epoch || snapshot.settled !== settled)
    snapshot = { subject, epoch, settled };
  return snapshot;
};

/** The account this tab is signed in as now, and its epoch. */
export const useAccountKey = () =>
  useSyncExternalStore(subscribe, currentAccountKey, currentAccountKey);

/** The key of `root`'s list for `account`. */
export const accountListKey = <const TRoot extends readonly string[]>(
  root: TRoot,
  account: AccountKey
) => [...root, 'list', account.subject, account.epoch] as const;

/**
 * A query function that reads for `account` only while it is the account signed in here now, and
 * hands the read that account's token; otherwise it rejects with AccountChangedError and reads
 * nothing.
 */
export const readingFor =
  <T>(account: AccountKey, read: (token: AccountToken) => Promise<T>) =>
  (): Promise<T> => {
    const token = captureAccount();
    if (!token.subject || token.subject !== account.subject || token.epoch !== account.epoch)
      return Promise.reject(new AccountChangedError());
    return read(token);
  };

/** Reads from the account named in a query, including its signed-out browser bucket. */
export const readAccountQuery = async <T>(
  account: AccountKey,
  read: (token: AccountToken) => Promise<T>
): Promise<T> => {
  const token = captureAccount();
  if (token.subject !== account.subject || token.epoch !== account.epoch)
    throw new AccountChangedError();
  const result = await read(token);
  if (!accountCurrent(token)) throw new AccountChangedError();
  return result;
};

const fromAnotherEpoch = (root: readonly string[]) => (query: Query) => {
  const key = query.queryKey;
  return (
    root.every((part, index) => key[index] === part) &&
    key[root.length] === 'list' &&
    key[root.length + 2] !== accountEpoch()
  );
};

/** Cancels and drops `root`'s lists of every account epoch but the current one. */
export const retireAccountQueries = (client: QueryClient, root: readonly string[]): void => {
  const predicate = fromAnotherEpoch(root);
  void client.cancelQueries({ predicate });
  client.removeQueries({ predicate });
};

/** Retires `client`'s lists under `root` now and whenever the account epoch moves on. */
export const watchAccountQueries = (client: QueryClient, root: readonly string[]): (() => void) => {
  retireAccountQueries(client, root);
  return subscribeAccountEpoch(() => retireAccountQueries(client, root));
};

/** Drops the scene lists that leave out what another account epoch's person watched. */
export const retireUnwatchedScenes = (client: QueryClient): void =>
  client.removeQueries({
    queryKey: queryKeys.canonicalScenesRoot(),
    predicate: ({ queryKey }) => queryKey.length === 6 && queryKey[5] !== accountEpoch(),
  });

/** watchAccountQueries for the query client of the calling component. */
export const useAccountQueries = (root: readonly string[]): void => {
  const client = useQueryClient();
  const rootKey = root.join('\0');
  useEffect(
    () => watchAccountQueries(client, rootKey.split('\0')),
    // The root is a constant per caller; its parts identify it.
    [client, rootKey]
  );
};
