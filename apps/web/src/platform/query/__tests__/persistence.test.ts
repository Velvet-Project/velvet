import { describe, expect, it, vi } from 'vitest';

const allowLibraryOffline = async (libraryId: string) => {
  const { queryClient } = await import('../client');
  const { queryKeys } = await import('../keys');
  queryClient.setQueryData(queryKeys.clientPolicyEffective('web', libraryId), {
    expiresAt: new Date(Date.now() + 60_000).toISOString(),
    rules: { offlineStorageAllowed: true },
  });
};

describe('query persistence', () => {
  it('persists, restores, and removes the client from IndexedDB storage', async () => {
    const { createIndexedDbPersister, setQueryPersistenceAllowed } = await import('../persistence');
    const storage = {
      get: vi.fn(async () => ({ timestamp: 1 })),
      set: vi.fn(async () => undefined),
      del: vi.fn(async () => undefined),
    };

    const persister = createIndexedDbPersister({
      key: 'test-query-cache',
      storage,
      store: 'test-store',
    });
    await setQueryPersistenceAllowed(true);

    await persister.persistClient({ timestamp: 2 } as never);
    await expect(persister.restoreClient()).resolves.toEqual({ timestamp: 1 });
    await persister.removeClient();

    expect(storage.set).toHaveBeenCalledWith('test-query-cache', { timestamp: 2 }, 'test-store');
    expect(storage.get).toHaveBeenCalledWith('test-query-cache', 'test-store');
    expect(storage.del).toHaveBeenCalledWith('test-query-cache', 'test-store');
    await setQueryPersistenceAllowed(false);
  });

  it('fails closed and deletes persisted queries when offline storage is denied', async () => {
    const { createIndexedDbPersister, setQueryPersistenceAllowed } = await import('../persistence');
    const storage = {
      get: vi.fn(async () => ({ timestamp: 1 })),
      set: vi.fn(async () => undefined),
      del: vi.fn(async () => undefined),
    };
    const persister = createIndexedDbPersister({
      key: 'denied-query-cache',
      storage,
      store: 'test-store',
    });

    await setQueryPersistenceAllowed(false);
    await persister.persistClient({ timestamp: 2 } as never);
    await expect(persister.restoreClient()).resolves.toBeUndefined();

    expect(storage.set).not.toHaveBeenCalled();
    expect(storage.get).toHaveBeenCalledWith('velvet:tanstack-query-cache-policy', 'test-store');
    expect(storage.del).toHaveBeenCalledWith('denied-query-cache', 'test-store');
  });

  it('restores across reloads while a persisted policy grant is still fresh', async () => {
    const { createIndexedDbPersister, setQueryPersistenceAllowed } = await import('../persistence');
    const storage = {
      get: vi.fn(async (key: IDBValidKey) =>
        key === 'velvet:tanstack-query-cache-policy'
          ? {
              allowed: true,
              expiresAt: new Date(Date.now() + 60_000).toISOString(),
              deviceClass: 'web',
              subject: 'user-1',
              libraryId: 'library-1',
            }
          : { timestamp: 7 }
      ),
      set: vi.fn(async () => undefined),
      del: vi.fn(async () => undefined),
    };
    const persister = createIndexedDbPersister({
      key: 'allowed-query-cache',
      resolveLibraryAccess: async (libraryId) => libraryId === 'library-1',
      resolveSubject: async () => 'user-1',
      storage,
      store: 'test-store',
    });

    await setQueryPersistenceAllowed(false);
    await expect(persister.restoreClient()).resolves.toEqual({ timestamp: 7 });

    expect(storage.get).toHaveBeenCalledWith('allowed-query-cache', 'test-store');
    expect(storage.del).not.toHaveBeenCalledWith('allowed-query-cache', 'test-store');
    await setQueryPersistenceAllowed(false);
  });

  it("does not restore another subject's offline catalog", async () => {
    const { createIndexedDbPersister, setQueryPersistenceAllowed } = await import('../persistence');
    const storage = {
      get: vi.fn(async (key: IDBValidKey) =>
        key === 'velvet:tanstack-query-cache-policy'
          ? {
              allowed: true,
              expiresAt: new Date(Date.now() + 60_000).toISOString(),
              deviceClass: 'web',
              subject: 'user-a',
              libraryId: 'library-1',
            }
          : { timestamp: 9 }
      ),
      set: vi.fn(async () => undefined),
      del: vi.fn(async () => undefined),
    };
    const persister = createIndexedDbPersister({
      key: 'subject-query-cache',
      resolveLibraryAccess: async () => true,
      resolveSubject: async () => 'user-b',
      storage,
      store: 'test-store',
    });

    await setQueryPersistenceAllowed(false);
    await expect(persister.restoreClient()).resolves.toBeUndefined();

    expect(storage.get).not.toHaveBeenCalledWith('subject-query-cache', 'test-store');
    expect(storage.del).toHaveBeenCalledWith('subject-query-cache', 'test-store');
  });

  it('does not restore a catalog when its library is no longer authorized', async () => {
    const { createIndexedDbPersister, setQueryPersistenceAllowed } = await import('../persistence');
    const storage = {
      get: vi.fn(async (key: IDBValidKey) =>
        key === 'velvet:tanstack-query-cache-policy'
          ? {
              allowed: true,
              expiresAt: new Date(Date.now() + 60_000).toISOString(),
              deviceClass: 'web',
              subject: 'user-1',
              libraryId: 'library-removed',
            }
          : { timestamp: 11 }
      ),
      set: vi.fn(async () => undefined),
      del: vi.fn(async () => undefined),
    };
    const resolveLibraryAccess = vi.fn(async () => false);
    const persister = createIndexedDbPersister({
      key: 'removed-library-query-cache',
      resolveLibraryAccess,
      resolveSubject: async () => 'user-1',
      storage,
      store: 'test-store',
    });

    await setQueryPersistenceAllowed(false);
    await expect(persister.restoreClient()).resolves.toBeUndefined();

    expect(resolveLibraryAccess).toHaveBeenCalledWith('library-removed');
    expect(storage.get).not.toHaveBeenCalledWith('removed-library-query-cache', 'test-store');
    expect(storage.del).toHaveBeenCalledWith('removed-library-query-cache', 'test-store');
  });

  it('only dehydrates selected app query scopes and busts by app version', async () => {
    const { createQueryPersistenceOptions } = await import('../persistence');
    await allowLibraryOffline('library-1');

    const options = createQueryPersistenceOptions({
      appVersion: '2026.06.01',
      persister: {} as never,
    });
    const shouldDehydrateQuery = options.dehydrateOptions?.shouldDehydrateQuery;

    expect(options.buster).toBe('velvet:2026.06.01');
    expect(
      createQueryPersistenceOptions({
        appVersion: '2026.06.01',
        buildId: 'b1',
        persister: {} as never,
      }).buster
    ).not.toBe(
      createQueryPersistenceOptions({
        appVersion: '2026.06.01',
        buildId: 'b2',
        persister: {} as never,
      }).buster
    );
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['velvet', 'scenes', 'library-1', '', {}],
        state: { status: 'success', data: { scenes: [] } },
      } as never)
    ).toBe(true);
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['scene', '123'],
        state: { status: 'success', data: { id: '123' } },
      } as never)
    ).toBe(false);
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['session'],
        state: { status: 'success', data: { id: 'dev-user' } },
      } as never)
    ).toBe(false);
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['client-policy', 'effective', 'web', 'library-1'],
        state: { status: 'success', data: { expiresAt: '2099-01-01T00:00:00Z' } },
      } as never)
    ).toBe(true);
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['velvet', 'libraries'],
        state: { status: 'success', data: [{ id: 'library-1' }] },
      } as never)
    ).toBe(true);
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['client-policy', 'scopes'],
        state: { status: 'success', data: [{ kind: 'installation' }] },
      } as never)
    ).toBe(false);
  });

  it('does not dehydrate pending or non-cloneable scoped queries', async () => {
    const { createQueryPersistenceOptions } = await import('../persistence');
    await allowLibraryOffline('library-1');

    const options = createQueryPersistenceOptions({
      appVersion: '2026.06.01',
      persister: {} as never,
    });
    const shouldDehydrateQuery = options.dehydrateOptions?.shouldDehydrateQuery;

    expect(
      shouldDehydrateQuery?.({
        queryKey: ['velvet', 'scenes', 'library-1', '', {}],
        state: { status: 'success', data: { scenes: [] } },
      } as never)
    ).toBe(true);
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['velvet', 'scenes', 'library-1', '', {}],
        state: { status: 'pending', data: undefined },
      } as never)
    ).toBe(false);
    expect(
      shouldDehydrateQuery?.({
        queryKey: ['velvet', 'scenes', 'library-1', '', {}],
        state: { status: 'success', data: Promise.resolve([]) },
      } as never)
    ).toBe(false);
  });

  it('falls back to no-op persistence when IndexedDB is unavailable', async () => {
    const { createIndexedDbPersister } = await import('../persistence');
    const originalIndexedDb = globalThis.indexedDB;

    Object.defineProperty(globalThis, 'indexedDB', {
      value: undefined,
      configurable: true,
    });

    const persister = createIndexedDbPersister();

    await expect(persister.restoreClient()).resolves.toBeUndefined();
    await expect(persister.persistClient({ timestamp: 1 } as never)).resolves.toBeUndefined();
    await expect(persister.removeClient()).resolves.toBeUndefined();

    Object.defineProperty(globalThis, 'indexedDB', {
      value: originalIndexedDb,
      configurable: true,
    });
  });
});
