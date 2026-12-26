import type {
  PersistedClient,
  PersistQueryClientOptions,
  Persister,
} from '@tanstack/react-query-persist-client';
import { dehydrate, type Query, type QueryClient } from '@tanstack/react-query';
import { createStore, del, get, promisifyRequest, set, type UseStore } from 'idb-keyval';
import {
  fetchEffectiveClientPolicy,
  isClientPolicyFresh,
  resolveBrowserDeviceClass,
  type ClientDeviceClass,
  type EffectiveClientPolicy,
} from '../policy/clientPolicy';
import {
  beforeSignOut,
  captureAccount,
  signingOut,
  subscribeAccountEpoch,
  subscribeAccountState,
} from '../../modules/user-data/accountState';
import { accountSubject } from './accountSubject';
import { queryClient } from './client';
import { queryKeys } from './keys';
import { persistedQueryLibraryId, PERSISTED_QUERY_MAX_AGE } from './persistedQueryScopes';
import { createSaveSchedule } from './saveSchedule';
import {
  getAuthenticatedSessionUser,
  sessionAuthQueryOptions,
  sessionVerifying,
  type SessionUser,
} from './sessionAuthQueryOptions';

const QUERY_CACHE_KEY = 'velvet:tanstack-query-cache';
const QUERY_CACHE_POLICY_KEY = 'velvet:tanstack-query-cache-policy';
const QUERY_CACHE_STORE = createStore('velvet', 'tanstack-query-cache');
let queryPersistenceAllowed = false;
let queryPersistenceSubject: string | null = null;
// Every removal of a grant leaves a marker. This tab may store a grant over a removal it made or
// found while loading. Over any other, only the server's answer to a later question allows it.
let knownRemoval: number | undefined;
let askedRemoval: number | undefined;
let currentGrant: Omit<QueryPersistenceGrant, 'allowed'> | undefined;
// Moves on whenever saves made so far may no longer land.
let revocations = 0;
let runningSave: IDBTransaction | undefined;
// Repeats a delete that failed, at the next cache event.
let retryDelete: (() => Promise<void>) | undefined;
const schedules = new Set<ReturnType<typeof createSaveSchedule>>();
// Catalog queries are not keyed by account. The ones in memory when this tab moves to another
// account are never saved for it.
let memoryAccount: string | null = null;
let otherAccountQueries = new WeakSet<object>();
const observeMemoryAccount = (): void => {
  const { settled, subject } = captureAccount();
  if (!settled || subject === null || subject === memoryAccount) return;
  if (memoryAccount !== null)
    otherAccountQueries = new WeakSet(queryClient.getQueryCache().getAll());
  memoryAccount = subject;
};
subscribeAccountState(observeMemoryAccount);
observeMemoryAccount(); // Startup has usually registered the account already.
// An aborted save leaves the older copy as it was.
const abortSave = (): void => {
  try {
    runningSave?.abort();
  } catch {
    // It has already finished.
  }
};
subscribeAccountEpoch(abortSave);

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
  /** Reads the client when a save runs, in place of the one given with the event. */
  takeSnapshot?: () => PersistedClient;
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

interface Removal {
  allowed: false;
  subject: '';
  removal: number;
  /** When a tab removed it to sign out, or 0. See `askAgain` for what ends such a removal. */
  final: number;
}
type Grant = QueryPersistenceGrant | Removal | undefined;
const errorName = (error: unknown): unknown => (error as { name?: unknown } | null)?.name;
const markRemoval = (objects: IDBObjectStore, final = 0): Removal => {
  const marker: Removal = { allowed: false, subject: '', removal: Math.random(), final };
  objects.put(marker, QUERY_CACHE_POLICY_KEY);
  return marker;
};

/**
 * Reads the stored grant and acts on it in one transaction. IndexedDB runs these one after another
 * across all tabs, so no other tab can change the grant between the check and the write.
 */
const withStoredGrant = async (
  act: (grant: Grant, objects: IDBObjectStore) => void,
  store: unknown = QUERY_CACHE_STORE
): Promise<void> => {
  if (typeof globalThis.indexedDB === 'undefined') return;
  await (store as UseStore)('readwrite', (objects) => {
    let failure: unknown;
    const read = objects.get(QUERY_CACHE_POLICY_KEY);
    read.onsuccess = () => {
      try {
        act(read.result as Grant, objects);
      } catch (error) {
        failure = error;
        objects.transaction.abort();
      }
    };
    return promisifyRequest(objects.transaction).catch((error: unknown) => {
      throw failure ?? error ?? new DOMException('The save was aborted.', 'AbortError');
    });
  });
};

const deleteSaved = (
  storage = indexedDbStorage,
  key = QUERY_CACHE_KEY,
  store: unknown = QUERY_CACHE_STORE
): Promise<unknown> =>
  Promise.all([storage.del(key, store), storage.del(QUERY_CACHE_POLICY_KEY, store)]);

/** Empties what is stored, except what belongs to `keep`. Only a sign-out replaces a sign-out. */
const clearSaved = (keep: string | null, overwrite: boolean): Promise<void> =>
  withStoredGrant((stored, objects) => {
    if (stored?.allowed && stored.subject === keep) return;
    const leaving = signingOut();
    const final = leaving ? Date.now() : stored?.allowed === false && stored.final;
    if (!overwrite) {
      objects.delete(QUERY_CACHE_KEY);
      if (leaving || !final) objects.delete(QUERY_CACHE_POLICY_KEY);
      return;
    }
    objects.put(EMPTY_CLIENT, QUERY_CACHE_KEY);
    // The number is new also where the sign-out stays: an answer from before this removal is old.
    const marker = markRemoval(objects, final || 0);
    if (!final) knownRemoval = marker.removal;
    else if (!leaving) grantMissing(marker, objects, true);
  });

/**
 * Ends permission in this tab, for another account or for good, and empties what is stored, except
 * what already belongs to `keep`.
 */
export const revokeQueryPersistence = async (keep: string | null = null): Promise<void> => {
  revocations++;
  queryPersistenceAllowed = false;
  queryPersistenceSubject = null;
  for (const schedule of schedules) schedule.cancel();
  abortSave();
  retryDelete = undefined;
  try {
    // Overwriting also works where deleting fails, and the other way round.
    await clearSaved(keep, true)
      .catch(() => clearSaved(keep, false))
      .catch(() => deleteSaved());
  } catch (error) {
    retryDelete = () => revokeQueryPersistence(keep);
    throw error;
  }
};
const EMPTY_CLIENT: PersistedClient = {
  timestamp: 0,
  buster: '',
  clientState: { mutations: [], queries: [] },
};

// Far longer than a sign-out request can take.
const SIGN_OUT_LIMIT_MS = 5 * 60_000;

/**
 * Asks the server about a removal, so the answer is newer than it, and stores the grant again if
 * the account and its policy are confirmed. A sign-out may still be on its way to the server, so
 * an answer that names the account does not end its removal. It ends when nobody is signed in
 * (whoever is next has signed in anew), or when it is so old that the sign-out must have failed.
 */
const askAgain = async ({ removal, final }: Removal): Promise<void> => {
  const at = revocations;
  const grant = currentGrant;
  const failed = Math.abs(Date.now() - final) > SIGN_OUT_LIMIT_MS;
  // Throws when the lookup fails: that is no answer.
  const user = await getAuthenticatedSessionUser({ current: 'immediate' });
  const replace = (act: (objects: IDBObjectStore) => void) =>
    withStoredGrant((stored, objects) => {
      if (stored?.allowed === false && stored.removal === removal) act(objects);
    });
  if (final && !user) return replace((objects) => void markRemoval(objects));
  if ((final && !failed) || !grant || accountSubject(user) !== grant.subject) return;
  const { deviceClass, libraryId, subject } = grant;
  const policy = await fetchEffectiveClientPolicy(libraryId, undefined, deviceClass);
  // A denial is passed on as well.
  let heard = !allowsOfflineStorage(policy);
  await replace((objects) => {
    if (heard || at !== revocations) return;
    objects.put(
      { ...grant, allowed: true, expiresAt: policy.expiresAt } satisfies QueryPersistenceGrant,
      QUERY_CACHE_POLICY_KEY
    );
    heard = true;
  });
  // Also a cache event, which saves the cache again.
  if (heard)
    queryClient.setQueryData(
      queryKeys.clientPolicyEffective(deviceClass, libraryId, subject),
      policy
    );
};

/** Another tab removed the grant. Asks about each removal once, or `again` for a new policy. */
const grantMissing = (stored: Grant, objects: IDBObjectStore, again = false): void => {
  const marker = stored?.allowed === false ? stored : markRemoval(objects);
  const { removal } = marker;
  if (removal === knownRemoval || (removal === askedRemoval && !again)) return;
  askedRemoval = removal;
  void askAgain(marker).catch(() => undefined);
};

/** Whether this tab knows the grant's account to be signed in: not while it verifies or signs out. */
const accountConfirmed = (): boolean => {
  if (queryPersistenceSubject === null) return true;
  const { settled, subject } = captureAccount();
  const user = queryClient.getQueryData<SessionUser | null>(queryKeys.session());
  return (
    settled &&
    !sessionVerifying() &&
    subject === queryPersistenceSubject &&
    accountSubject(user) === queryPersistenceSubject
  );
};

/** Everything whose change is worth a save. The count also notices data changed in place. */
const fingerprint = ({ buster, clientState }: PersistedClient): unknown[] => [
  buster,
  ...(clientState?.mutations ?? []).map(({ state }) => state),
  ...(clientState?.queries ?? []).flatMap(({ queryHash, state }) => [
    queryHash,
    state.data,
    state.dataUpdatedAt,
    state.dataUpdateCount,
    state.isInvalidated,
  ]),
];

export const createIndexedDbPersister = ({
  key = QUERY_CACHE_KEY,
  resolveLibraryAccess = resolveAuthorizedLibraryAccess,
  resolveSubject = resolveAuthenticatedSubject,
  storage = indexedDbStorage,
  store = QUERY_CACHE_STORE,
  takeSnapshot,
}: IndexedDbPersisterOptions = {}): Persister => {
  let latest: PersistedClient;
  let retried = false;
  let saved: unknown[] = [];

  const put = (client: PersistedClient, objects: IDBObjectStore): void => {
    try {
      objects.put(client, key);
    } catch (error) {
      if (errorName(error) !== 'DataCloneError') throw error;
      // Something changed after its check or sits outside the data: leave out what cannot be cloned.
      const { mutations, queries } = client.clientState;
      const clientState = {
        mutations: mutations.filter(canClone),
        queries: queries.filter(canClone),
      };
      objects.put({ ...client, clientState }, key);
    }
  };

  /** Writes only under this account's own stored grant; returns whether it did. */
  const write = async (client: PersistedClient, at: number): Promise<boolean> => {
    // An injected storage has no transactions to check a grant in.
    if (storage !== indexedDbStorage) {
      await storage.set(key, client, store);
      return true;
    }
    let written = false;
    let transaction: IDBTransaction | undefined;
    try {
      await withStoredGrant((grant, objects) => {
        if (at !== revocations || !accountConfirmed()) return;
        if (grant?.allowed !== true) return grantMissing(grant, objects);
        if (grant.subject !== queryPersistenceSubject) return;
        if (!(Date.parse(grant.expiresAt) > Date.now())) {
          // The expired grant stays, so that this tab can renew it.
          objects.delete(key);
          schedule.skipInterval();
          return;
        }
        transaction = runningSave = objects.transaction;
        put(client, objects);
        written = true;
      }, store);
    } finally {
      if (runningSave === transaction) runningSave = undefined;
    }
    return written;
  };

  const schedule = createSaveSchedule(async () => {
    // Asked for by whoever; permission may have ended since.
    if (!queryPersistenceAllowed) return;
    if (!accountConfirmed()) {
      // Unsure, not denied: keep the older copy and save once the account is confirmed.
      requestLater();
      return;
    }
    const client = takeSnapshot?.() ?? latest;
    const at = revocations;
    // The revocation makes what was saved before a delete count as changed.
    const next = [at, ...fingerprint(client)];
    if (next.length === saved.length && next.every((value, i) => value === saved[i])) return;
    saved = [];
    try {
      if (await write(client, at)) saved = next;
      else if (!accountConfirmed()) requestLater();
    } catch (error) {
      if (errorName(error) !== 'AbortError') throw error;
      // Try once more, then wait for the next event.
      if (at !== revocations || retried) return;
      retried = true;
      requestLater();
    }
  });
  schedules.add(schedule);
  const requestLater = (): void => void schedule.request().catch(() => undefined);

  return {
    persistClient: async (client: PersistedClient) => {
      latest = client;
      retried = false;
      if (queryPersistenceAllowed) await schedule.request();
      else await retryDelete?.();
    },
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
        if (queryPersistenceAllowed && grant) {
          // What startup loaded may belong to the account before this one.
          memoryAccount ??= grant.subject;
          currentGrant = grant;
        }
      }
      if (queryPersistenceAllowed) {
        const client = await storage.get<PersistedClient>(key, store);
        return client && restorableClient(client, canOpenLibrary, queryPersistenceSubject);
      }
      queryPersistenceSubject = null;
      // Another tab may have signed out since the grant was read, so this checks it again.
      if (storage === indexedDbStorage) await revokeQueryPersistence();
      else await deleteSaved(storage, key, store);
      return undefined;
    },
    removeClient: async () => {
      revocations++;
      schedule.cancel();
      abortSave();
      await storage.del(key, store);
    },
  };
};

export const setQueryPersistenceAllowed = async (
  allowed: boolean,
  grant?: Omit<QueryPersistenceGrant, 'allowed'>
): Promise<void> => {
  if (!allowed) return revokeQueryPersistence();
  const subject = grant?.subject ?? null;
  const replaced =
    queryPersistenceAllowed && subject !== queryPersistenceSubject
      ? revokeQueryPersistence(subject)
      : undefined;
  queryPersistenceAllowed = true;
  queryPersistenceSubject = subject;
  await replaced;
  if (!grant) return;
  currentGrant = grant;
  await withStoredGrant((stored, objects) => {
    if (!queryPersistenceAllowed || queryPersistenceSubject !== subject) return;
    if (stored?.allowed === true) {
      // Another tab signed in as someone else: storage is no longer this tab's.
      if (stored.subject !== subject) return;
    } else {
      if (!stored || stored.removal !== knownRemoval) return grantMissing(stored, objects, true);
      objects.delete(QUERY_CACHE_KEY);
    }
    objects.put(
      { allowed: true, ...grant } satisfies QueryPersistenceGrant,
      QUERY_CACHE_POLICY_KEY
    );
  });
  // Nothing is written if the saved copy is current.
  for (const { request } of schedules) void request().catch(() => undefined);
};

const canClone = (value: unknown): boolean => {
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

// Query data is replaced, not changed, so each object needs the costly check only once.
const cloneable = new WeakMap<object, boolean>();
const isStructuredCloneable = (value: unknown): boolean => {
  if (typeof value !== 'object' || value === null) return canClone(value);
  let result = cloneable.get(value);
  if (result === undefined) {
    result = canClone(value);
    cloneable.set(value, result);
  }
  return result;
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
  // A policy key names its account; other queries may still hold the previous account's data.
  if (query.queryKey[0] !== 'client-policy' && otherAccountQueries.has(query)) return false;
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
  persister,
}: QueryPersistenceOptionsInput): Omit<PersistQueryClientOptions, 'queryClient'> => {
  const buster = buildId ? `velvet:${appVersion}:${buildId}` : `velvet:${appVersion}`;
  const shouldDehydrateQuery = (query: Query) => shouldPersistQuery(query);
  return {
    persister:
      persister ??
      createIndexedDbPersister({
        takeSnapshot: () => ({
          buster,
          timestamp: Date.now(),
          clientState: dehydrate(queryClient, { shouldDehydrateQuery }),
        }),
      }),
    buster,
    maxAge: PERSISTED_QUERY_MAX_AGE,
    dehydrateOptions: {
      // TanStack takes a snapshot on every cache event. Velvet's persister takes its own when it
      // saves, so the one per event stays empty.
      shouldDehydrateQuery: persister ? shouldDehydrateQuery : () => false,
    },
  };
};
