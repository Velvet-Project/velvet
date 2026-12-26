import { persistQueryClient } from '@tanstack/react-query-persist-client';
import { IDBFactory, IDBObjectStore } from 'fake-indexeddb';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// Runs against a real transaction order (fake-indexeddb), so what a test reads is what the browser
// would keep. `onCacheWrite` acts while a write of the cache is in its transaction.
const CACHE = 'velvet:tanstack-query-cache';
const GRANT = 'velvet:tanstack-query-cache-policy';
const LIBRARY = 'library-1';
const db = {
  writes: 0,
  deletes: [] as unknown[],
  onCacheWrite: undefined as (() => void) | undefined,
  failNextWrites: 0,
  failDeletes: false,
  abortWrite: false,
};

const nativePut = IDBObjectStore.prototype.put;
const nativeDelete = IDBObjectStore.prototype.delete;
const probe = () => {
  vi.spyOn(IDBObjectStore.prototype, 'put').mockImplementation(function (
    this: IDBObjectStore,
    value: unknown,
    key?: IDBValidKey
  ) {
    if (key === CACHE && db.failNextWrites > 0) {
      db.failNextWrites--;
      throw new DOMException('full', 'QuotaExceededError');
    }
    const request = nativePut.call(this, value, key);
    if (key === CACHE) {
      db.writes++;
      const act = db.onCacheWrite;
      db.onCacheWrite = undefined;
      act?.();
      if (db.abortWrite) this.transaction.abort();
      db.abortWrite = false;
    }
    return request;
  });
  vi.spyOn(IDBObjectStore.prototype, 'delete').mockImplementation(function (
    this: IDBObjectStore,
    key: IDBValidKey | IDBKeyRange
  ) {
    if (db.failDeletes) throw new DOMException('broken', 'UnknownError');
    db.deletes.push(key);
    return nativeDelete.call(this, key);
  });
};

// Lets IndexedDB, which runs on real immediates, finish between steps of fake time.
const wait = async (ms = 3_000) => {
  for (let passed = 0; passed <= ms; passed += 50) {
    await vi.advanceTimersByTimeAsync(passed === 0 ? 0 : 50);
    for (let i = 0; i < 6; i++) await new Promise((resolve) => setImmediate(resolve));
  }
};

const open = () =>
  new Promise<IDBDatabase>((resolve, reject) => {
    const request = indexedDB.open('velvet');
    request.onupgradeneeded = () => request.result.createObjectStore('tanstack-query-cache');
    request.onsuccess = () => resolve(request.result);
    request.onerror = () => reject(request.error);
  });
const anotherTab = async (act: (objects: IDBObjectStore) => void) => {
  const database = await open();
  const transaction = database.transaction('tanstack-query-cache', 'readwrite');
  act(transaction.objectStore('tanstack-query-cache'));
  await new Promise((resolve) => (transaction.oncomplete = resolve));
  database.close();
};
interface SavedClient {
  buster: string;
  clientState: { queries: { state: { data: unknown } }[] };
}
interface Stored {
  cache?: SavedClient;
  grant?: { subject: string; allowed?: boolean };
}
const allRules = {
  ...Object.fromEntries(
    [
      ...['images', 'galleries', 'originalMedia', 'downloads', 'offlineStorage', 'casting'],
      ...['externalPlayback', 'immersivePlayback', 'passthrough', 'mixedReality'],
      ...['spatialSensing', 'interactiveDevices'],
    ].map((name) => [`${name}Allowed`, true])
  ),
  ...{ maxDownloadItems: 1, maxDownloadBytes: 1, downloadRetentionHours: 1 },
  ...{ maxPlaybackWidth: 1, maxPlaybackHeight: 1, maxPlaybackBitrate: 1 },
  allowedRenditionClasses: ['stream'],
};
const serverPolicy = (offlineStorageAllowed: boolean) => ({
  version: 'v1',
  environment: 'production',
  revision: 1,
  expiresAt: new Date(Date.now() + 600_000).toISOString(),
  cacheTtlSeconds: 300,
  appliedScopes: [],
  rules: { ...allRules, offlineStorageAllowed },
});
const stored = async (): Promise<Stored> => {
  const result: Stored = {};
  await anotherTab((objects) => {
    objects.get(CACHE).onsuccess = (event) =>
      (result.cache = (event.target as IDBRequest<SavedClient>).result);
    objects.get(GRANT).onsuccess = (event) =>
      (result.grant = (event.target as IDBRequest<Stored['grant']>).result);
  });
  return result;
};
const savedData = async () =>
  (await stored()).cache?.clientState.queries.map(({ state }) => state.data) ?? [];
const text = async () => JSON.stringify(await stored());

/** No data and no grant; an empty copy and the marker of the removal may remain. */
const expectNothingSaved = async () => {
  const { cache, grant } = await stored();
  expect(cache?.clientState.queries ?? []).toEqual([]);
  expect(grant?.allowed ?? false).toBe(false);
  expect(await text()).not.toContain('alice');
};

const stops: (() => void)[] = [];
/** `early`: the account that startup registers before the persistence module loads. */
const load = async (buildId = 'b1', early?: string | null) => {
  vi.resetModules();
  const { queryClient } = await import('../client');
  const { queryKeys } = await import('../keys');
  const { accountSubject } = await import('../accountSubject');
  const account = await import('../../../modules/user-data/accountState');
  const userOf = (id: string) => ({ id, sub: id, issuer: 'issuer', email: '', name: id });
  const subjectOf = (id: string) => accountSubject(userOf(id)) as string;
  if (early) account.observeOfflineAccount(subjectOf(early));
  const persistence = await import('../persistence');
  const verification = await import('../sessionAuthQueryOptions');

  const signIn = (id: string) => {
    queryClient.setQueryData(queryKeys.session(), userOf(id));
    account.observeOfflineAccount(subjectOf(id));
  };
  const allow = (id: string, expiresInMs = 600_000) => {
    const expiresAt = new Date(Date.now() + expiresInMs).toISOString();
    queryClient.setQueryData(queryKeys.clientPolicyEffective('web', LIBRARY, subjectOf(id)), {
      expiresAt,
      rules: { offlineStorageAllowed: true },
    });
    return persistence.setQueryPersistenceAllowed(true, {
      expiresAt,
      deviceClass: 'web',
      subject: subjectOf(id),
      libraryId: LIBRARY,
    });
  };
  const deny = () => persistence.setQueryPersistenceAllowed(false);
  const performer = (id: string) => queryKeys.catalogEntity(LIBRARY, id);
  const set = (id: string, data: unknown, updatedAt?: number) =>
    queryClient.setQueryData(performer(id), data, { updatedAt });
  // An event of a query that is never saved, such as a status poll.
  const touch = () => queryClient.setQueryData(['processing-status'], {});
  const options = persistence.createQueryPersistenceOptions({ appVersion: '1', buildId });
  const start = async () => {
    const [stop, restored] = persistQueryClient({ queryClient, ...options });
    stops.push(stop);
    let ready = false;
    void restored.finally(() => (ready = true)).catch(() => undefined);
    while (!ready) await wait(50);
    await restored;
  };
  return {
    ...{ queryClient, queryKeys, account, verification, options, persistence, performer, set },
    ...{ signIn, allow, deny, touch, start, subjectOf },
  };
};

/** A tab of this account that has saved the profile `old`. */
const signedInAs = async (id: string) => {
  const app = await load();
  await app.start();
  app.signIn(id);
  const allowed = app.allow(id);
  app.set('old', { id: `${id}-old` });
  await wait();
  await allowed;
  db.writes = 0;
  return app;
};

const leave = () => {
  vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
  document.dispatchEvent(new Event('visibilitychange'));
  window.dispatchEvent(new Event('pagehide'));
};

describe('saving the query cache', () => {
  beforeEach(() => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout', 'Date', 'performance'] });
    vi.stubGlobal('indexedDB', new IDBFactory());
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) =>
        String(input) === '/auth/user'
          ? Response.json({
              authenticated: true,
              user: { id: 'alice', sub: 'alice', issuer: 'issuer', email: '', name: 'alice' },
            })
          : Response.json({ id: LIBRARY })
      )
    );
    Object.assign(db, { writes: 0, onCacheWrite: undefined, failNextWrites: 0 });
    db.failDeletes = false;
    probe();
  });

  afterEach(() => {
    for (const stop of stops.splice(0)) stop();
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  describe('combining and skipping', () => {
    it('writes a burst of cache events once, with the latest data', async () => {
      const app = await signedInAs('alice');
      for (let i = 0; i < 20; i++) app.set('p', { i });
      await wait();
      expect(db.writes).toBe(1);
      expect(await savedData()).toContainEqual({ i: 19 });
    });

    it('saves a first change promptly, without waiting for the page to be left', async () => {
      const app = await signedInAs('alice');
      app.set('p', { id: 'p' });
      await wait(50);
      expect(await savedData()).toContainEqual({ id: 'p' });
    });

    it('limits how often it writes while changes never stop', async () => {
      const app = await signedInAs('alice');
      for (let i = 0; i < 100; i++) {
        app.set('p', { i });
        await wait(50);
      }
      expect(db.writes).toBeGreaterThanOrEqual(14);
      expect(db.writes).toBeLessThanOrEqual(22);
    });

    it('does not write for events of queries that are never saved', async () => {
      const app = await signedInAs('alice');
      app.touch();
      await wait();
      expect(db.writes).toBe(0);
    });

    it('notices new data, a repeated fetch and a change in place under one timestamp', async () => {
      const app = await signedInAs('alice');
      const at = Date.now();
      const data = { v: 2 };
      app.set('p', { v: 1 }, at);
      await wait();
      app.set('p', data, at);
      await wait();
      expect(await savedData()).toContainEqual({ v: 2 });
      data.v = 3;
      app.set('p', data, at);
      await wait();
      expect(await savedData()).toContainEqual({ v: 3 });
      app.set('p', { v: 3 });
      await wait();
      expect(db.writes).toBe(4);
    });

    it('notices an invalidated and a removed query', async () => {
      const app = await signedInAs('alice');
      await app.queryClient.invalidateQueries({ queryKey: app.performer('old') });
      await wait();
      expect(db.writes).toBe(1);
      app.queryClient.removeQueries({ queryKey: app.performer('old') });
      await wait();
      expect(await text()).not.toContain('alice-old');
    });

    it('notices a changed buster', async () => {
      const { persistence } = await load();
      await persistence.setQueryPersistenceAllowed(true);
      const storage = {
        get: async () => undefined,
        del: async () => undefined,
        set: vi.fn<(key: IDBValidKey, client: unknown) => Promise<void>>(async () => undefined),
      };
      const persister = persistence.createIndexedDbPersister({ storage });
      const client = { timestamp: 1, clientState: { mutations: [], queries: [] } };
      for (const buster of ['one', 'one', 'two']) {
        void persister.persistClient({ ...client, buster });
        await wait();
      }
      expect(storage.set.mock.calls.map(([, saved]) => saved)).toEqual([
        { ...client, buster: 'one' },
        { ...client, buster: 'two' },
      ]);
    });

    it('checks each data object for cloning once', async () => {
      const app = await signedInAs('alice');
      const data = { id: 'p' };
      app.set('p', data);
      await wait();
      const clone = vi.spyOn(globalThis, 'structuredClone');
      app.set('q', { id: 'q' });
      await wait();
      expect(clone.mock.calls.filter(([value]) => value === data)).toHaveLength(0);
    });
  });

  describe('ending permission', () => {
    it.each(['waiting', 'running'])('denying storage ends a %s save', async (phase) => {
      const app = await signedInAs('alice');
      let denied: Promise<void> | undefined;
      if (phase === 'running') db.onCacheWrite = () => (denied = app.deny());
      app.set('p', { secret: 'alice-data' });
      if (phase === 'waiting') denied = app.deny();
      await wait();
      await denied;
      await expectNothingSaved();
    });

    it.each(['waiting', 'running'])('removeClient ends a %s save', async (phase) => {
      const app = await signedInAs('alice');
      const remove = () => void app.options.persister.removeClient();
      if (phase === 'running') db.onCacheWrite = remove;
      app.set('p', { id: 'p' });
      if (phase === 'waiting') remove();
      await wait();
      expect((await stored()).cache).toBeUndefined();
    });

    it('saves nothing when permission ends while it is being given', async () => {
      const app = await signedInAs('alice');
      app.queryClient.setQueryData(app.queryKeys.libraries(), [{ name: 'alice-library' }]);
      await wait();
      const allowed = app.allow('alice');
      await app.persistence.revokeQueryPersistence(null);
      await allowed;
      await wait();
      await expectNothingSaved();
    });

    it('never writes to the real storage without a grant', async () => {
      const app = await load();
      await app.start();
      await app.persistence.setQueryPersistenceAllowed(true);
      app.queryClient.setQueryData(app.queryKeys.libraries(), [{ name: 'alice-library' }]);
      await wait();
      await expectNothingSaved();
    });

    it('saves unchanged data again after it was denied and allowed again', async () => {
      const app = await signedInAs('alice');
      void app.deny();
      await wait();
      void app.allow('alice');
      app.touch();
      await wait();
      expect(await text()).toContain('alice-old');
    });

    it('saves when it is allowed again, without waiting for a cache event', async () => {
      const app = await signedInAs('alice');
      void app.deny();
      await wait();
      void app.allow('alice');
      await wait();
      expect(await text()).toContain('alice-old');
    });

    it('deletes the data once the stored grant has expired, and renews it', async () => {
      const app = await signedInAs('alice');
      void app.allow('alice', 5_000);
      await wait(6_000);
      app.set('p', { id: 'p' });
      await wait();
      expect((await stored()).cache).toBeUndefined();
      app.touch();
      await wait(50);
      void app.allow('alice');
      app.touch();
      await wait(100); // Deleting did not use up the save interval.
      expect(await text()).toContain('alice-old');
    });

    it('drops a library whose changed policy forbids offline storage', async () => {
      const app = await signedInAs('alice');
      app.queryClient.setQueryData(
        app.queryKeys.clientPolicyEffective('web', LIBRARY, app.subjectOf('alice')),
        {
          expiresAt: new Date(Date.now() + 60_000).toISOString(),
          rules: { offlineStorageAllowed: false },
        }
      );
      await wait();
      expect(await text()).not.toContain('alice-old');
    });

    it('overwrites the data when it cannot be deleted', async () => {
      const app = await signedInAs('alice');
      db.failDeletes = true;
      void app.deny().catch(() => undefined);
      await wait();
      expect(await text()).not.toContain('alice');
    });

    it('repeats a delete that failed completely', async () => {
      const app = await signedInAs('alice');
      db.failDeletes = true;
      db.failNextWrites = 1;
      const denied = app.deny().then(
        () => 'deleted',
        () => 'failed'
      );
      await wait();
      expect(await denied).toBe('failed');
      expect(await text()).toContain('alice-old');
      db.failDeletes = false;
      app.touch();
      await wait();
      await expectNothingSaved();
    });
  });

  describe('an uncertain session', () => {
    it.each(['check', 'refused request'])('keeps the saved copy on a %s', async (kind) => {
      const app = await signedInAs('alice');
      db.onCacheWrite = () => {
        if (kind === 'refused request') app.account.retireOfflineAccount();
        app.verification.beginSessionVerification();
      };
      app.set('p', { id: 'p' });
      await wait(1_000);
      expect(await text()).toContain('alice-old');

      // The same account is confirmed.
      void app.queryClient.fetchQuery({
        ...app.verification.sessionAuthQueryOptions(),
        staleTime: 0,
      });
      await wait(0);
      app.account.observeOfflineAccount(app.subjectOf('alice'));
      await wait();
      expect(await savedData()).toContainEqual({ id: 'p' });
      expect(await text()).toContain('alice-old');
    });

    it('writes nothing until the session is confirmed, page leave included', async () => {
      const app = await signedInAs('alice');
      app.verification.beginSessionVerification();
      app.set('p', { id: 'p' });
      leave();
      await wait();
      expect(db.writes).toBe(0);
    });

    it('discards a write that runs when sign-out begins, keeping the older copy', async () => {
      const app = await signedInAs('alice');
      db.onCacheWrite = () => app.account.beginOfflineLogout(app.subjectOf('alice'));
      app.set('p', { secret: 'newest' });
      await wait();
      app.set('q', { secret: 'newest' });
      leave();
      await wait();
      expect(await text()).toContain('alice-old');
      expect(await text()).not.toContain('newest');
    });
  });

  describe('changing account', () => {
    it.each(['waiting', 'running'])('keeps the accounts apart (%s save)', async (phase) => {
      const app = await signedInAs('alice');
      const change = () => {
        app.signIn('bob');
        void app.deny();
        void app.allow('bob');
      };
      if (phase === 'running') db.onCacheWrite = change;
      app.set('p', { secret: 'alice-data' });
      if (phase === 'waiting') change();
      await wait();
      app.set('b', { own: 'bob-data' });
      await wait();
      expect((await stored()).grant?.subject).toBe(app.subjectOf('bob'));
      expect(await text()).not.toContain('alice');
      expect(await savedData()).toContainEqual({ own: 'bob-data' });
    });

    it('deletes the old data when permission moves on without a denial', async () => {
      const app = await signedInAs('alice');
      app.signIn('bob');
      void app.allow('bob');
      await wait();
      expect((await stored()).grant?.subject).toBe(app.subjectOf('bob'));
      expect(await text()).not.toContain('alice');
    });

    it('keeps the accounts apart when the first was registered before this module loaded', async () => {
      const app = await load('b1', 'alice');
      await app.start();
      app.signIn('alice');
      app.queryClient.setQueryData(app.queryKeys.libraries(), [{ name: 'alice-library' }]);
      app.set('a', { secret: 'alice-data' });
      void app.allow('alice');
      await wait();

      // A session check answers with another account; nothing was refused before.
      app.signIn('bob');
      void app.persistence.revokeQueryPersistence(app.subjectOf('bob'));
      void app.allow('bob');
      app.set('b', { own: 'bob-data' });
      await wait();
      expect((await stored()).grant?.subject).toBe(app.subjectOf('bob'));
      expect(await savedData()).toContainEqual({ own: 'bob-data' });
      expect(await text()).not.toContain('alice');
    });

    it('keeps the accounts apart when the account changes while the page starts', async () => {
      await signedInAs('bob'); // Another tab, whose grant and data are already stored.
      const app = await load('b1', 'alice');
      app.queryClient.setQueryData(app.queryKeys.libraries(), [{ name: 'alice-library' }]);
      app.set('a', { secret: 'alice-data' });
      vi.mocked(fetch).mockImplementation(async (input) =>
        Response.json(
          String(input) === '/auth/user'
            ? { authenticated: true, user: { id: 'bob', sub: 'bob', issuer: 'issuer' } }
            : { id: LIBRARY }
        )
      );
      await app.start();
      app.signIn('bob');
      void app.allow('bob');
      app.set('b', { own: 'bob-data' });
      await wait();
      expect(await savedData()).toContainEqual({ own: 'bob-data' });
      expect(await text()).not.toContain('alice');
    });

    it("saves an account's own data loaded before its first permission", async () => {
      const app = await load();
      await app.start();
      app.signIn('alice');
      app.set('early', { id: 'early' });
      void app.allow('alice');
      app.touch();
      await wait();
      expect(await savedData()).toContainEqual({ id: 'early' });
    });

    it('stores no other grant while the old data can be neither deleted nor replaced', async () => {
      const app = await signedInAs('alice');
      db.failDeletes = true;
      db.failNextWrites = Infinity;
      app.signIn('bob');
      void app.allow('bob').catch(() => undefined);
      app.set('b', { own: 'bob-data' });
      await wait();
      expect((await stored()).grant?.subject).toBe(app.subjectOf('alice'));
      expect(await text()).not.toContain('bob-data');
    });
  });

  describe('several tabs', () => {
    it.each(['leaving at once', 'staying', 'renewing its grant'])(
      'writes nothing back after another tab signed out (%s)',
      async (kind) => {
        const app = await signedInAs('alice');
        await anotherTab((objects) => {
          objects.delete(CACHE);
          objects.delete(GRANT);
        });
        app.set('p', { secret: 'alice-data' });
        if (kind === 'leaving at once') leave();
        if (kind === 'renewing its grant') void app.allow('alice');
        await wait();
        await expectNothingSaved();
      }
    );

    it('deletes both together when they cannot be overwritten', async () => {
      const app = await signedInAs('alice');
      db.deletes = [];
      db.failNextWrites = 1;
      void app.deny();
      await wait();
      expect(db.deletes).toEqual([CACHE, GRANT]);
      await expectNothingSaved();
    });

    describe('when another tab removed the grant', () => {
      const server = { user: 'alice' as string | null, allowed: true, fails: false };
      const asked = () =>
        vi.mocked(fetch).mock.calls.filter(([input]) => String(input) === '/auth/user').length;
      let release: (() => void) | undefined;
      let held: Promise<void> | undefined;
      beforeEach(() => {
        Object.assign(server, { user: 'alice', allowed: true, fails: false });
        held = undefined;
        vi.mocked(fetch).mockImplementation(async (input) => {
          const { user, allowed, fails } = server;
          await held;
          if (fails) return new Response(null, { status: 503 });
          if (String(input) === '/auth/user')
            return Response.json(
              user
                ? { authenticated: true, user: { id: user, sub: user, issuer: 'issuer' } }
                : { authenticated: false }
            );
          return Response.json(serverPolicy(allowed));
        });
      });
      const remove = (removal: number | undefined, final = 0) =>
        anotherTab((objects) => {
          objects.delete(CACHE);
          if (removal === undefined) objects.delete(GRANT);
          else objects.put({ allowed: false, subject: '', removal, final }, GRANT);
        });

      it.each([1, undefined])(
        'saves again once the server confirms the account (%s)',
        async (removal) => {
          const app = await signedInAs('alice');
          await remove(removal);
          app.set('p', { id: 'p' });
          await wait();
          expect((await stored()).grant?.subject).toBe(app.subjectOf('alice'));
          expect(await savedData()).toContainEqual({ id: 'p' });
        }
      );

      it('asks again when its policy is renewed, not at every event', async () => {
        const app = await signedInAs('alice');
        server.fails = true;
        await remove(1);
        for (let i = 0; i < 5; i++) {
          app.set('p', { i });
          await wait(500);
        }
        expect(asked()).toBe(1);
        await expectNothingSaved();
        server.fails = false;
        void app.allow('alice');
        await wait();
        expect(await savedData()).toContainEqual({ i: 4 });
      });

      it.each([
        ['nobody is signed in', { user: null }],
        ['someone else is signed in', { user: 'bob' }],
        ['the policy denies it', { allowed: false }],
      ])('stays out when %s', async (_, answer) => {
        const app = await signedInAs('alice');
        Object.assign(server, answer);
        await remove(1);
        app.set('p', { id: 'p' });
        await wait();
        void app.allow('alice');
        app.set('q', { id: 'q' });
        await wait();
        await expectNothingSaved();
      });

      it('passes on a denial it hears while asking', async () => {
        const app = await signedInAs('alice');
        server.allowed = false;
        await remove(1);
        app.set('p', { id: 'p' });
        await wait();
        const key = app.queryKeys.clientPolicyEffective('web', LIBRARY, app.subjectOf('alice'));
        expect(app.queryClient.getQueryData(key)).toMatchObject({
          rules: { offlineStorageAllowed: false },
        });
      });

      it('does not use an answer from before a later removal', async () => {
        const app = await signedInAs('alice');
        held = new Promise((resolve) => (release = resolve));
        await remove(1);
        app.set('p', { id: 'p' });
        await wait(500);
        server.user = null; // Signed out after the question; the late answer still says alice.
        await remove(2);
        held = undefined;
        release?.();
        await wait();
        await expectNothingSaved();
      });

      describe('for a sign-out', () => {
        const signOut = (at = Date.now()) => remove(7, at);
        const marker = async () => (await stored()).grant as { removal: number; final: number };
        const saveAs = async (app: Awaited<ReturnType<typeof load>>, id: string) => {
          app.set('p', { id });
          void app.allow('alice');
          await wait();
        };

        it('marks only its own removal at sign-out as final', async () => {
          const app = await signedInAs('alice');
          await app.deny();
          expect((await marker()).final).toBe(0);
          app.account.beginOfflineLogout(app.subjectOf('alice'));
          await app.deny();
          expect((await marker()).final).toBe(Date.now());
        });

        it('stays out though the server still names the account', async () => {
          const app = await signedInAs('alice');
          await signOut();
          await saveAs(app, 'p');
          await expectNothingSaved();
        });

        it('stays out after a third tab removed the data because a lookup failed', async () => {
          const first = await signedInAs('alice');
          const third = await load();
          await third.start();
          third.signIn('alice');
          await signOut(); // The second tab; its request takes 1.5 s.
          await wait(250);
          server.fails = true;
          await third.persistence.revokeQueryPersistence(null);
          await third.deny();
          server.fails = false;
          await wait(100);
          await saveAs(first, 'after the failed lookup');
          expect((await marker()).final).toBeGreaterThan(0);
          await expectNothingSaved();
        });

        it.each(['before', 'while'])('survives a page load that began %s it', async (when) => {
          const app = await signedInAs('alice');
          if (when === 'before') await signOut();
          else {
            held = new Promise((resolve) => (release = resolve));
            server.fails = true; // The lookup of the loading page fails, but only later.
          }
          const page = await load();
          const started = page.start();
          await wait(250);
          if (when === 'while') {
            await signOut();
            held = undefined;
            release?.();
          }
          await wait(100);
          await started;
          server.fails = false;
          page.signIn('alice');
          await saveAs(page, 'loaded during the sign-out');
          await saveAs(app, 'an older tab');
          expect((await marker()).final).toBeGreaterThan(0);
          await expectNothingSaved();
        });

        it('ends once the server says nobody is signed in, so a new sign-in saves', async () => {
          await signedInAs('alice');
          await signOut();
          server.user = null;
          await (await load()).start();
          await wait();
          expect((await marker()).final).toBe(0);

          server.user = 'alice';
          const again = await load();
          await again.start();
          again.signIn('alice');
          await saveAs(again, 'signed in again');
          expect(await savedData()).toContainEqual({ id: 'signed in again' });
        });

        it('does not end because a lookup fails', async () => {
          await signedInAs('alice');
          await signOut();
          server.fails = true;
          await (await load()).start();
          await wait();
          expect((await marker()).final).toBeGreaterThan(0);
        });

        it('ends when it is old and the account is still signed in', async () => {
          const app = await signedInAs('alice');
          const start = Date.now();
          await signOut(start);
          await saveAs(app, 'too early');
          await expectNothingSaved();
          vi.setSystemTime(start + 4 * 60_000);
          await saveAs(app, 'still too early');
          await expectNothingSaved();
          vi.setSystemTime(start + 5 * 60_000 + 1);
          await saveAs(app, 'the sign-out failed');
          expect(await savedData()).toContainEqual({ id: 'the sign-out failed' });
        });

        it('clears again when an unfinished sign-out is tried again', async () => {
          const leaving = await signedInAs('alice');
          leaving.account.beginOfflineLogout(leaving.subjectOf('alice'));
          await leaving.account.clearBeforeSignOut();
          await expectNothingSaved();

          const other = await load();
          await other.start();
          other.signIn('alice');
          vi.setSystemTime(Date.now() + 5 * 60_000 + 1);
          await saveAs(other, 'saved after the limit');
          expect(await savedData()).toContainEqual({ id: 'saved after the limit' });

          await leaving.account.clearBeforeSignOut();
          await expectNothingSaved();
          expect((await marker()).final).toBe(Date.now());
          await saveAs(other, 'while it is tried again');
          await expectNothingSaved();
        });

        it('does not use an answer from before a denial, though the marker stays', async () => {
          const app = await signedInAs('alice');
          const start = Date.now();
          await signOut(start);
          vi.setSystemTime(start + 5 * 60_000 + 1);
          const slow = new Promise<void>((resolve) => (release = resolve));
          const answers = vi.mocked(fetch).getMockImplementation()!;
          vi.mocked(fetch).mockImplementation(async (input, init) => {
            const answer = await answers(input, init);
            if (String(input).includes('client-policy')) await slow;
            return answer;
          });

          app.set('p', { id: 'p' });
          await wait(500); // It asks, and the server still allows storage.
          server.allowed = false;
          const other = await load();
          await other.deny();
          expect((await marker()).final).toBe(start);
          release?.();
          await wait();
          await expectNothingSaved();
        });

        it('keeps the marker when the data can only be deleted', async () => {
          const app = await signedInAs('alice');
          await signOut();
          db.failNextWrites = 1;
          await app.deny();
          expect((await marker()).removal).toBe(7);
        });
      });
    });

    it("leaves another account's grant and data alone", async () => {
      const app = await signedInAs('alice');
      const cache = { timestamp: 1, buster: 'b', clientState: { mutations: [], queries: [] } };
      const grant = { allowed: true, subject: app.subjectOf('bob') };
      await anotherTab((objects) => {
        objects.put(cache, CACHE);
        objects.put(grant, GRANT);
      });
      void app.allow('alice');
      app.set('p', { secret: 'alice-data' });
      await wait();
      leave();
      await wait();
      expect(await stored()).toEqual({ cache, grant });
    });
  });

  describe('failures', () => {
    it('stops after a second aborted write, until the next cache event', async () => {
      const app = await signedInAs('alice');
      let tries = 0;
      const abort = () => {
        tries++;
        db.onCacheWrite = abort;
        db.abortWrite = true;
      };
      db.onCacheWrite = abort;
      app.set('p', { id: 'p' });
      await wait(10_000);
      expect(tries).toBe(2);
      expect(await text()).toContain('alice-old');
      db.onCacheWrite = undefined;
      app.touch();
      await wait();
      expect(await savedData()).toContainEqual({ id: 'p' });
    });

    it('keeps the older copy when a write fails, and tries again at the next event', async () => {
      const app = await signedInAs('alice');
      db.failNextWrites = 1;
      app.set('p', { id: 'p' });
      await wait();
      expect(await text()).toContain('alice-old');
      expect(await savedData()).not.toContainEqual({ id: 'p' });
      app.touch();
      await wait();
      expect(await savedData()).toContainEqual({ id: 'p' });
    });

    it('leaves out data that cannot be cloned, also when it became so after the check', async () => {
      const app = await signedInAs('alice');
      const changing: Record<string, unknown> = { id: 'changing' };
      app.set('bad', { run: () => undefined });
      app.set('changing', changing);
      await wait();
      expect(await savedData()).toContainEqual({ id: 'changing' });
      changing.run = () => undefined;
      app.set('good', { id: 'good' });
      await wait();
      expect(await savedData()).toContainEqual({ id: 'good' });
      expect(await text()).not.toContain('changing');
    });
  });

  // Random events in up to three tabs. Whatever happens, data is stored only under a grant for the
  // account the server knows, and only that account's data; and saving always comes back.
  it.each(Array.from({ length: 48 }, (_, i) => i + 1))(
    'stays safe at random (seed %i)',
    async (seed) => {
      let state = seed * 0x9e3779b9;
      const random = (size: number) => {
        state = Math.imul(state ^ (state >>> 15), state | 1);
        state ^= state + Math.imul(state ^ (state >>> 7), state | 61);
        return ((state ^ (state >>> 14)) >>> 0) % size;
      };
      const server = { user: 'alice' as string | null, allowed: true, fails: false };
      // An answer is what the server knew when it was asked; some arrive several steps later.
      let requests = 0;
      vi.mocked(fetch).mockImplementation(async (input) => {
        const { user, allowed, fails } = server;
        const body = String(input).includes('client-policy')
          ? serverPolicy(allowed)
          : { id: LIBRARY };
        await new Promise((resolve) => setTimeout(resolve, [0, 300, 20, 900][requests++ % 4]));
        if (fails) return new Response(null, { status: 503 });
        if (String(input) === '/auth/user')
          return Response.json(
            user
              ? { authenticated: true, user: { id: user, sub: user, issuer: 'issuer' } }
              : { authenticated: false }
          );
        return user ? Response.json(body) : new Response(null, { status: 401 });
      });

      interface Tab {
        app: Awaited<ReturnType<typeof load>>;
        as: string | null;
        /** The session its sign-out request was sent with, and when. */
        leaving?: { session: number; sentAt: number };
      }
      const tabs: Tab[] = [];
      const trace: string[] = [];
      let saves = 0;
      let session = 1;
      const save = ({ app, as }: Tab) => {
        if (as) app.set(`p${random(4)}`, { owner: as, save: ++saves });
      };
      // What the session and policy providers do with an answer.
      const answer = (tab: Tab) => {
        const { app } = tab;
        if (tab.leaving) return;
        const user = server.fails ? null : server.user;
        if (user !== tab.as) {
          tab.as = user;
          if (user) app.signIn(user);
          else {
            app.queryClient.setQueryData(app.queryKeys.session(), null);
            app.account.observeOfflineAccount(null);
          }
          void app.persistence.revokeQueryPersistence(user && app.subjectOf(user));
        }
        if (user) app.queryClient.setQueryData(app.queryKeys.libraries(), [{ owner: user }]);
        void (user && server.allowed ? app.allow(user) : app.deny());
      };
      const loadTab = async (index: number) => {
        // Startup may register the account before the module loads, as the app does, or after.
        const app = await load('b1', random(2) ? server.user : null);
        tabs[index] = { app, as: null };
        await app.start();
        answer(tabs[index]);
      };
      const check = async () => {
        const { cache, grant } = await stored();
        const queries = cache?.clientState.queries ?? [];
        const where = `seed ${seed}: ${trace.join(', ')}`;
        if (!queries.length) return;
        expect(grant?.allowed, where).toBe(true);
        expect(server.allowed, where).toBe(true);
        expect(grant?.subject, where).toBe(server.user && tabs[0].app.subjectOf(server.user));
        expect(JSON.stringify(queries), where).not.toContain(
          server.user === 'bob' ? 'alice' : 'bob'
        );
      };

      const actions: Record<string, (tab: Tab, index: number) => unknown> = {
        save,
        'save again': save,
        answer,
        reload: (_, index) => loadTab(index),
        'failed lookup': (tab) => {
          // For one render the old account still counts, so permission is given and then ended.
          if (tab.as && server.allowed && !tab.leaving) void tab.app.allow(tab.as);
          server.fails = true;
          answer(tab);
          server.fails = false;
        },
        'change policy': (tab) => {
          server.allowed = !server.allowed;
          for (const each of tabs) if (each === tab || random(2)) answer(each);
          // The tab that heard of a denial may be leaving; then the first other one hears of it.
          if (tab.leaving) tabs.forEach(answer);
        },
        'sign out': async (tab) => {
          if (!tab.as || tab.leaving) return;
          tab.app.account.beginOfflineLogout(tab.app.subjectOf(tab.as));
          tab.leaving = { session, sentAt: Date.now() };
          await tab.app.account.clearBeforeSignOut();
        },
        'sign-out arrives': async () => {
          const index = tabs.findIndex(({ leaving }) => leaving?.session);
          if (index < 0) return;
          const { app, leaving } = tabs[index];
          // No request takes this long; "Try again" clears once more and sends a new one.
          if (Date.now() - leaving!.sentAt > 4 * 60_000) {
            await app.account.clearBeforeSignOut();
            leaving!.session = session;
          }
          if (leaving!.session === session) server.user = null;
          await check();
          if (random(2)) await loadTab(index);
          else tabs[index] = { app, as: null, leaving: { session: 0, sentAt: Infinity } }; // On another site.
        },
        'sign in': async (_, index) => {
          if (server.user) return;
          server.user = random(3) ? 'bob' : 'alice';
          session++;
          await loadTab(index);
        },
        'switch without a refused request': async (tab, index) => {
          // Someone else signs in in another tab; this one hears of it in a normal answer.
          if (!server.user || tab.leaving) return;
          server.user = server.user === 'bob' ? 'alice' : 'bob';
          session++;
          await loadTab((index + 1) % tabs.length);
          answer(tab);
        },
        'minutes pass': () => vi.setSystemTime(Date.now() + [1, 6, 11][random(3)] * 60_000),
      };
      for (let i = 0; i < 2 + (seed % 2); i++) await loadTab(i);
      const names = [
        ...Object.keys(actions),
        'failed lookup',
        'sign out',
        'sign-out arrives',
        'sign in',
      ];
      for (let step = 0; step < 40; step++) {
        const index = random(tabs.length);
        const name = names[random(names.length)];
        trace.push(`${name} ${index + 1}`);
        await actions[name](tabs[index], index);
        for (const tab of tabs) if (random(2)) save(tab);
        await wait([50, 100, 400][random(3)]);
        await check();
      }

      // The network recovers and everybody can save again.
      server.user ??= 'alice';
      server.allowed = true;
      vi.setSystemTime(Date.now() + 6 * 60_000);
      await loadTab(0);
      await wait(2_000);
      answer(tabs[0]);
      save(tabs[0]);
      await wait(2_000);
      expect(await savedData(), `seed ${seed}: ${trace.join(', ')}`).toContainEqual(
        expect.objectContaining({ save: saves })
      );
    }
  );

  it('restores after a reload what was saved before it', async () => {
    const app = await signedInAs('alice');
    app.set('p', { id: 'p' });
    await wait(50);
    for (const stop of stops.splice(0)) stop();

    const next = await load();
    await next.start();
    expect(next.queryClient.getQueryData(next.performer('p'))).toEqual({ id: 'p' });

    const upgraded = await load('b2');
    await upgraded.start();
    expect(upgraded.queryClient.getQueryData(upgraded.performer('p'))).toBeUndefined();
    expect((await stored()).cache).toBeUndefined();
  });
});
