import { QueryObserver } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { queryClient } from '../client';
import { queryKeys } from '../keys';
import {
  createIndexedDbPersister,
  createQueryPersistenceOptions,
  setQueryPersistenceAllowed,
} from '../persistence';
import { sessionAuthQueryOptions } from '../sessionAuthQueryOptions';

const POLICY_KEY = 'velvet:tanstack-query-cache-policy';
const DAY_MS = 24 * 60 * 60 * 1_000;

const grant = (overrides: Record<string, unknown> = {}) => ({
  allowed: true,
  expiresAt: new Date(Date.now() + 60_000).toISOString(),
  deviceClass: 'web',
  subject: 'user-1',
  libraryId: 'library-1',
  ...overrides,
});

const storageWith = (savedGrant: unknown) => ({
  get: vi.fn(async (key: IDBValidKey) => (key === POLICY_KEY ? savedGrant : { timestamp: 3 })),
  set: vi.fn(async () => undefined),
  del: vi.fn(async () => undefined),
});

const policy = (offlineStorageAllowed: boolean, expiresInMs = 60_000) => ({
  version: 'v1',
  environment: 'production',
  revision: 1,
  expiresAt: new Date(Date.now() + expiresInMs).toISOString(),
  cacheTtlSeconds: 30,
  appliedScopes: [],
  rules: { offlineStorageAllowed },
});

const allowOffline = (libraryId: string, allowed = true) =>
  queryClient.setQueryData(queryKeys.clientPolicyEffective('web', libraryId), policy(allowed));

const savedQuery = (queryKey: readonly unknown[], data: unknown = { id: 'x' }) => ({
  queryKey,
  queryHash: JSON.stringify(queryKey),
  state: { status: 'success', data, dataUpdatedAt: Date.now() },
});

const savedClient = (queries: ReturnType<typeof savedQuery>[]) => ({
  timestamp: Date.now(),
  buster: 'test',
  clientState: { mutations: [], queries },
});

const storageWithClient = (savedGrant: unknown, client: unknown) => ({
  get: vi.fn(async (key: IDBValidKey) => (key === POLICY_KEY ? savedGrant : client)),
  set: vi.fn(async () => undefined),
  del: vi.fn(async () => undefined),
});

const restoredKeys = (client: unknown) =>
  (client as ReturnType<typeof savedClient>).clientState.queries.map(({ queryKey }) => queryKey);

const shouldPersist = (queryKey: readonly unknown[]) =>
  createQueryPersistenceOptions({
    appVersion: 'test',
    persister: {} as never,
  }).dehydrateOptions?.shouldDehydrateQuery?.({
    queryKey,
    state: { status: 'success', data: { id: 'x' } },
  } as never);

describe('persisted cache policy', () => {
  beforeEach(async () => {
    queryClient.clear();
    await setQueryPersistenceAllowed(false);
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('makes no network request when no persistence grant was saved', async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    const storage = storageWith(undefined);
    const persister = createIndexedDbPersister({ key: 'no-grant-cache', storage, store: 's' });

    await expect(persister.restoreClient()).resolves.toBeUndefined();

    expect(fetchMock).not.toHaveBeenCalled();
    expect(storage.del).toHaveBeenCalledWith('no-grant-cache', 's');
  });

  it('makes no network request for an expired or other-device grant', async () => {
    const fetchMock = vi.fn();
    vi.stubGlobal('fetch', fetchMock);
    for (const saved of [
      grant({ expiresAt: new Date(Date.now() - 1_000).toISOString() }),
      grant({ deviceClass: 'vr' }),
    ]) {
      const persister = createIndexedDbPersister({ storage: storageWith(saved), store: 's' });
      await expect(persister.restoreClient()).resolves.toBeUndefined();
    }
    expect(fetchMock).not.toHaveBeenCalled();
  });

  it('reads the signed-in account through the session query instead of a second /auth/user', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const url = String(input);
      if (url === '/auth/user') {
        return Response.json({
          authenticated: true,
          user: { id: 'user-1', email: '', name: 'Viewer', sub: 'user-1' },
        });
      }
      return Response.json({ id: 'library-1' });
    });
    vi.stubGlobal('fetch', fetchMock);
    const storage = storageWith(grant({ subject: 'oidc\0\0user-1' }));
    const persister = createIndexedDbPersister({ key: 'session-cache', storage, store: 's' });

    await persister.restoreClient();
    // The session provider mounts after restore; it must reuse what restore just read.
    const observer = new QueryObserver(queryClient, sessionAuthQueryOptions());
    const unsubscribe = observer.subscribe(() => undefined);
    await Promise.resolve();
    unsubscribe();

    const sessionCalls = fetchMock.mock.calls.filter(([input]) => String(input) === '/auth/user');
    expect(sessionCalls).toHaveLength(1);
    expect(queryClient.getQueryData(queryKeys.session())).toMatchObject({ id: 'user-1' });
  });

  it('never restores another account, even one that can open the same library', async () => {
    const resolveLibraryAccess = vi.fn(async () => true);
    const storage = storageWith(grant({ subject: 'user-a' }));
    const persister = createIndexedDbPersister({
      key: 'other-account-cache',
      resolveLibraryAccess,
      resolveSubject: async () => 'user-b',
      storage,
      store: 's',
    });

    await expect(persister.restoreClient()).resolves.toBeUndefined();

    expect(storage.get).not.toHaveBeenCalledWith('other-account-cache', 's');
    expect(storage.del).toHaveBeenCalledWith('other-account-cache', 's');
    expect(storage.del).toHaveBeenCalledWith(POLICY_KEY, 's');
  });

  it('never restores a library the account can no longer open', async () => {
    const storage = storageWith(grant({ libraryId: 'library-other' }));
    const resolveLibraryAccess = vi.fn(async (libraryId: string) => libraryId === 'library-1');
    const persister = createIndexedDbPersister({
      key: 'other-library-cache',
      resolveLibraryAccess,
      resolveSubject: async () => 'user-1',
      storage,
      store: 's',
    });

    await expect(persister.restoreClient()).resolves.toBeUndefined();

    expect(resolveLibraryAccess).toHaveBeenCalledWith('library-other');
    expect(storage.get).not.toHaveBeenCalledWith('other-library-cache', 's');
    expect(storage.del).toHaveBeenCalledWith('other-library-cache', 's');
  });

  it('never restores when the session is signed out', async () => {
    const storage = storageWith(grant());
    const persister = createIndexedDbPersister({
      key: 'signed-out-cache',
      resolveLibraryAccess: async () => true,
      resolveSubject: async () => null,
      storage,
      store: 's',
    });

    await expect(persister.restoreClient()).resolves.toBeUndefined();
    expect(storage.del).toHaveBeenCalledWith('signed-out-cache', 's');
  });

  it('persists the library-scoped data behind Home, Scenes and Performers/Studios', () => {
    allowOffline('library-1');
    for (const key of [
      queryKeys.libraries(),
      queryKeys.homepageScenes('library-1', 'all'),
      [...queryKeys.canonicalScenesRoot(), 'library-1', '', {}],
      queryKeys.entityDirectory('library-1', 'performer'),
      queryKeys.entityDirectory('library-1', 'studio'),
      queryKeys.catalogEntity('library-1', 'performer-1'),
      queryKeys.catalogEntityAlias('library-1', 'stash-1'),
      queryKeys.entityScenes('library-1', 'performer', 'performer-1', 'all'),
      queryKeys.clientPolicyEffective('web', 'library-1'),
    ]) {
      expect(shouldPersist(key), JSON.stringify(key)).toBe(true);
    }
  });

  it('only persists a library whose own policy allows offline storage', () => {
    allowOffline('library-1');
    allowOffline('library-2', false);
    queryClient.setQueryData(
      queryKeys.clientPolicyEffective('web', 'library-expired'),
      policy(true, -1_000)
    );

    expect(shouldPersist(queryKeys.entityDirectory('library-1', 'performer'))).toBe(true);
    for (const libraryId of ['library-2', 'library-expired', 'library-unknown']) {
      for (const key of [
        queryKeys.entityDirectory(libraryId, 'performer'),
        queryKeys.homepageScenes(libraryId, 'all'),
        [...queryKeys.canonicalScenesRoot(), libraryId, '', {}],
        queryKeys.catalogEntity(libraryId, 'performer-1'),
        queryKeys.clientPolicyEffective('web', libraryId),
      ]) {
        expect(shouldPersist(key), JSON.stringify(key)).toBe(false);
      }
    }
  });

  it('uses only the current account’s policy when saving library queries', () => {
    queryClient.setQueryData(queryKeys.session(), { id: 'alice', issuer: 'issuer', sub: 'alice' });
    allowOffline('library-1'); // An old unqualified cache must not grant Alice access.
    const key = queryKeys.entityDirectory('library-1', 'performer');
    expect(shouldPersist(key)).toBe(false);
    queryClient.setQueryData(
      queryKeys.clientPolicyEffective('web', 'library-1', 'oidc\0issuer\0alice'),
      policy(true)
    );
    expect(shouldPersist(key)).toBe(true);
    expect(
      shouldPersist(queryKeys.clientPolicyEffective('web', 'library-1', 'oidc\0issuer\0bob'))
    ).toBe(false);
    expect(shouldPersist(queryKeys.clientPolicyEffective('web', 'library-1'))).toBe(false);
    queryClient.setQueryData(queryKeys.session(), { id: 'bob', issuer: 'issuer', sub: 'bob' });
    expect(shouldPersist(key)).toBe(false);
  });

  it('does not persist queries whose library is not in the key', () => {
    allowOffline('library-1');
    for (const key of [
      queryKeys.canonicalScene('scene-1'),
      queryKeys.canonicalSceneRelationships('scene-1', 'performer'),
      queryKeys.sceneIdentity('stash-1'),
      queryKeys.homepagePerformers('created_at'),
      queryKeys.scene({ id: 'scene-1', view: 'xr' }),
      queryKeys.scenes({ sort: 'date' }),
      queryKeys.performers({ sort: 'name' }),
      queryKeys.studios({ sort: 'name' }),
      queryKeys.tags({ sort: 'name' }),
    ]) {
      expect(shouldPersist(key), JSON.stringify(key)).toBe(false);
    }
  });

  it('does not persist dead, admin or account scopes', () => {
    allowOffline('library-1');
    for (const key of [
      ['search', 'performer', 'a'],
      queryKeys.galleries({}),
      queryKeys.session(),
      queryKeys.adminCatalogEntity('library-1', 'performer-1'),
      queryKeys.entityProviderMatch('library-1', 'performer', 'stashdb', ''),
      queryKeys.continueWatching('core', 'user-1'),
      queryKeys.clientPolicyScopes(),
    ]) {
      expect(shouldPersist(key), JSON.stringify(key)).toBe(false);
    }
  });

  it('restores only the libraries the account can still open', async () => {
    const client = savedClient([
      savedQuery(queryKeys.libraries(), [{ id: 'library-1' }, { id: 'library-2' }]),
      savedQuery(queryKeys.clientPolicyEffective('web', 'library-1', 'user-1'), policy(true)),
      savedQuery(queryKeys.entityDirectory('library-1', 'performer')),
      savedQuery(queryKeys.clientPolicyEffective('web', 'library-2'), policy(true)),
      savedQuery(queryKeys.entityDirectory('library-2', 'performer')),
    ]);
    const resolveLibraryAccess = vi.fn(async (libraryId: string) => libraryId === 'library-1');
    const persister = createIndexedDbPersister({
      key: 'cross-library-cache',
      resolveLibraryAccess,
      resolveSubject: async () => 'user-1',
      storage: storageWithClient(grant(), client),
      store: 's',
    });

    const restored = await persister.restoreClient();

    expect(resolveLibraryAccess).toHaveBeenCalledWith('library-2');
    expect(restoredKeys(restored)).toEqual([
      queryKeys.libraries(),
      queryKeys.clientPolicyEffective('web', 'library-1', 'user-1'),
      queryKeys.entityDirectory('library-1', 'performer'),
    ]);
  });

  it('does not restore a library whose saved policy no longer allows offline storage', async () => {
    const client = savedClient([
      savedQuery(queryKeys.clientPolicyEffective('web', 'library-1'), policy(true)),
      savedQuery(queryKeys.entityDirectory('library-1', 'performer')),
      savedQuery(queryKeys.clientPolicyEffective('web', 'library-2'), policy(true, -1_000)),
      savedQuery(queryKeys.entityDirectory('library-2', 'performer')),
      savedQuery(queryKeys.entityDirectory('library-3', 'performer')),
    ]);
    const persister = createIndexedDbPersister({
      key: 'stale-library-cache',
      resolveLibraryAccess: async () => true,
      resolveSubject: async () => 'user-1',
      storage: storageWithClient(grant(), client),
      store: 's',
    });

    expect(restoredKeys(await persister.restoreClient())).toEqual([
      queryKeys.clientPolicyEffective('web', 'library-1'),
      queryKeys.entityDirectory('library-1', 'performer'),
    ]);
  });

  it('keeps persisted queries in memory as long as they may be saved, and only those', () => {
    const { maxAge = 0 } = createQueryPersistenceOptions({
      appVersion: 'test',
      persister: {} as never,
    });
    expect(maxAge).toBeGreaterThanOrEqual(DAY_MS);
    const gcTime = (queryKey: readonly unknown[]) =>
      queryClient.defaultQueryOptions({ queryKey }).gcTime ?? 0;

    expect(gcTime(queryKeys.homepageScenes('library-1', 'all'))).toBeGreaterThanOrEqual(maxAge);
    expect(gcTime(queryKeys.entityDirectory('library-1', 'performer'))).toBeGreaterThanOrEqual(
      maxAge
    );
    expect(gcTime(queryKeys.adminCatalogEntity('library-1', 'performer-1'))).toBe(5 * 60_000);
    expect(gcTime(queryKeys.canonicalScene('scene-1'))).toBe(5 * 60_000);
    expect(gcTime(queryKeys.session())).toBe(5 * 60_000);
  });
});
