import type {
  PersistedClient,
  PersistQueryClientOptions,
  Persister,
} from '@tanstack/react-query-persist-client';
import type { Query, QueryClient } from '@tanstack/react-query';
import { createStore, del, get, set, type UseStore } from 'idb-keyval';
import {
  isClientPolicyFresh,
  resolveBrowserDeviceClass,
  type ClientDeviceClass,
  type EffectiveClientPolicy,
} from '../policy/clientPolicy';
import { beforeSignOut } from '../../modules/user-data/accountState';
import { accountSubject } from './accountSubject';
import { queryClient } from './client';
import { queryKeys } from './keys';
import { persistedQueryLibraryId, PERSISTED_QUERY_MAX_AGE } from './persistedQueryScopes';
import { sessionAuthQueryOptions } from './sessionAuthQueryOptions';

const QUERY_CACHE_KEY = 'velvet:tanstack-query-cache';
const QUERY_CACHE_POLICY_KEY = 'velvet:tanstack-query-cache-policy';
const QUERY_CACHE_STORE = createStore('velvet', 'tanstack-query-cache');
let queryPersistenceAllowed = false;
let queryPersistenceSubject: string | null = null;

interface IndexedDbStorage {
  del(key: IDBValidKey, store?: unknown): Promise<void>;
  get<T>(key: IDBValidKey, store?: unknown): Promise<T | undefined>;
  set(key: IDBValidKey, value: unknown, store?: unknown): Promise<void>;
}

interface QueryPersistenceGrant {
  allowed: true;
  expiresAt: string;
  deviceClass: ClientDeviceClass;
  subject: string;
  libraryId: string;
}

interface IndexedDbPersisterOptions {
  key?: string;
  resolveLibraryAccess?: (libraryId: string) => Promise<boolean>;
  resolveSubject?: () => Promise<string | null>;
  storage?: IndexedDbStorage;
  store?: unknown;
}

interface QueryPersistenceOptionsInput {
  appVersion: string;
  // Changes on every build, so a cache written by older code is dropped even when the version string is unchanged.
  buildId?: string;
  persister?: Persister;
}

const indexedDbStorage: IndexedDbStorage = {
  del: (key, store) =>
    typeof globalThis.indexedDB === 'undefined'
      ? Promise.resolve()
      : del(key, store as UseStore | undefined),
  get: (key, store) =>
    typeof globalThis.indexedDB === 'undefined'
      ? Promise.resolve(undefined)
      : get(key, store as UseStore | undefined),
  set: (key, value, store) =>
    typeof globalThis.indexedDB === 'undefined'
      ? Promise.resolve()
      : set(key, value, store as UseStore | undefined),
};

// Read through the session query so the session provider reuses this answer after restore.
const resolveAuthenticatedSubject = async (): Promise<string | null> => {
  try {
    return accountSubject(await queryClient.fetchQuery(sessionAuthQueryOptions()));
  } catch {
    return null;
  }
};

const resolveAuthorizedLibraryAccess = async (libraryId: string): Promise<boolean> => {
  try {
    const response = await fetch(`/api/v1/libraries/${encodeURIComponent(libraryId)}`, {
      cache: 'no-store',
      credentials: 'include',
    });
    if (!response.ok) return false;
    const payload = (await response.json()) as { id?: unknown };
    return payload.id === libraryId;
  } catch {
    return false;
  }
};

const allowsOfflineStorage = (policy: EffectiveClientPolicy | undefined): boolean =>
  isClientPolicyFresh(policy ?? null) && policy?.rules.offlineStorageAllowed === true;

/**
 * Keeps the saved queries of each library only while the account can still open that library
 * and the policy saved with it still allows offline storage on this device class.
 */
const restorableClient = async (
  client: PersistedClient,
  canOpenLibrary: (libraryId: string) => Promise<boolean>,
  subject: string | null
): Promise<PersistedClient> => {
  const queries = client.clientState?.queries;
  if (!queries) return client;
  const deviceClass = resolveBrowserDeviceClass();
  const savedPolicies = new Map(
    queries.map(({ queryKey, state }) => [JSON.stringify(queryKey), state.data])
  );
  const libraryIds = new Set(
    queries
      .map(({ queryKey }) => persistedQueryLibraryId(queryKey))
      .filter((libraryId): libraryId is string => typeof libraryId === 'string')
  );
  const restorable = new Set<string>();
  await Promise.all(
    [...libraryIds].map(async (libraryId) => {
      const policyKey = JSON.stringify(
        queryKeys.clientPolicyEffective(deviceClass, libraryId, subject)
      );
      // Older caches used unqualified policy keys, but their enclosing grant
      // has already been checked against this exact authenticated principal.
      const legacyKey = JSON.stringify(queryKeys.clientPolicyEffective(deviceClass, libraryId));
      const policy = (savedPolicies.get(policyKey) ?? savedPolicies.get(legacyKey)) as
        EffectiveClientPolicy | undefined;
      if (allowsOfflineStorage(policy) && (await canOpenLibrary(libraryId))) {
        restorable.add(libraryId);
      }
    })
  );
  return {
    ...client,
    clientState: {
      ...client.clientState,
      queries: queries.filter(({ queryKey }) => {
        if (
          subject &&
          queryKey[0] === 'client-policy' &&
          queryKey[1] === 'effective' &&
          queryKey.length > 4 &&
          queryKey[4] !== subject
        )
          return false;
        const libraryId = persistedQueryLibraryId(queryKey);
        return libraryId === null || (libraryId !== undefined && restorable.has(libraryId));
      }),
    },
  };
};

export const createIndexedDbPersister = ({
  key = QUERY_CACHE_KEY,
  resolveLibraryAccess = resolveAuthorizedLibraryAccess,
  resolveSubject = resolveAuthenticatedSubject,
  storage = indexedDbStorage,
  store = QUERY_CACHE_STORE,
}: IndexedDbPersisterOptions = {}): Persister => ({
  persistClient: (client: PersistedClient) =>
    queryPersistenceAllowed ? storage.set(key, client, store) : storage.del(key, store),
  restoreClient: async () => {
    const libraryAccess = new Map<string, Promise<boolean>>();
    const canOpenLibrary = (libraryId: string): Promise<boolean> => {
      let access = libraryAccess.get(libraryId);
      if (!access) {
        access = resolveLibraryAccess(libraryId);
        libraryAccess.set(libraryId, access);
      }
      return access;
    };
    if (!queryPersistenceAllowed) {
      const grant = await storage.get<QueryPersistenceGrant>(QUERY_CACHE_POLICY_KEY, store);
      // Check the saved grant locally first: without a usable one there is nothing to restore,
      // so the server is not asked who is signed in or which libraries they can open.
      const usableGrant =
        grant?.allowed === true &&
        Boolean(grant.subject) &&
        Boolean(grant.libraryId) &&
        grant.deviceClass === resolveBrowserDeviceClass() &&
        Date.parse(grant.expiresAt) > Date.now();
      queryPersistenceSubject = usableGrant ? await resolveSubject() : null;
      queryPersistenceAllowed =
        usableGrant &&
        grant.subject === queryPersistenceSubject &&
        (await canOpenLibrary(grant.libraryId));
    }
    if (queryPersistenceAllowed) {
      const client = await storage.get<PersistedClient>(key, store);
      return client && restorableClient(client, canOpenLibrary, queryPersistenceSubject);
    }
    queryPersistenceSubject = null;
    await Promise.all([storage.del(key, store), storage.del(QUERY_CACHE_POLICY_KEY, store)]);
    return undefined;
  },
  removeClient: () => storage.del(key, store),
});

export const setQueryPersistenceAllowed = async (
  allowed: boolean,
  grant?: Omit<QueryPersistenceGrant, 'allowed'>
): Promise<void> => {
  queryPersistenceAllowed = allowed;
  queryPersistenceSubject = allowed ? (grant?.subject ?? null) : null;
  if (allowed && grant) {
    await indexedDbStorage.set(
      QUERY_CACHE_POLICY_KEY,
      { allowed: true, ...grant } satisfies QueryPersistenceGrant,
      QUERY_CACHE_STORE
    );
    return;
  }
  if (!allowed) {
    await Promise.all([
      indexedDbStorage.del(QUERY_CACHE_KEY, QUERY_CACHE_STORE),
      indexedDbStorage.del(QUERY_CACHE_POLICY_KEY, QUERY_CACHE_STORE),
    ]);
  }
};

const isStructuredCloneable = (value: unknown): boolean => {
  if (typeof globalThis.structuredClone !== 'function') {
    return true;
  }

  try {
    globalThis.structuredClone(value);
    return true;
  } catch {
    return false;
  }
};

/** A library's data is saved only while that library's own policy allows offline storage. */
const libraryAllowsOfflineStorage = (client: QueryClient, libraryId: string): boolean =>
  allowsOfflineStorage(
    client.getQueryData<EffectiveClientPolicy>(
      queryKeys.clientPolicyEffective(
        resolveBrowserDeviceClass(),
        libraryId,
        accountSubject(client.getQueryData(queryKeys.session())) ?? queryPersistenceSubject
      )
    )
  );

// Slow or failing storage never holds a sign-out for longer than this.
const FORGET_DEADLINE_MS = 1_000;
beforeSignOut(() =>
  Promise.race([
    setQueryPersistenceAllowed(false),
    new Promise((resolve) => setTimeout(resolve, FORGET_DEADLINE_MS)),
  ])
);

export const shouldPersistQuery = (
  query: Pick<Query, 'queryKey' | 'state'>,
  client: QueryClient = queryClient
): boolean => {
  const libraryId = persistedQueryLibraryId(query.queryKey);
  const subject =
    accountSubject(client.getQueryData(queryKeys.session())) ?? queryPersistenceSubject;
  if (
    subject &&
    query.queryKey[0] === 'client-policy' &&
    query.queryKey[1] === 'effective' &&
    query.queryKey[4] !== subject
  )
    return false;
  return (
    libraryId !== undefined &&
    (libraryId === null || libraryAllowsOfflineStorage(client, libraryId)) &&
    query.state.status === 'success' &&
    isStructuredCloneable(query.state.data)
  );
};

export const createQueryPersistenceOptions = ({
  appVersion,
  buildId,
  persister = createIndexedDbPersister(),
}: QueryPersistenceOptionsInput): Omit<PersistQueryClientOptions, 'queryClient'> => ({
  persister,
  buster: buildId ? `velvet:${appVersion}:${buildId}` : `velvet:${appVersion}`,
  maxAge: PERSISTED_QUERY_MAX_AGE,
  dehydrateOptions: {
    shouldDehydrateQuery: (query) => shouldPersistQuery(query),
  },
});
