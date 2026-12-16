import { afterEach, expect, it, vi } from 'vitest';
import { queryClient } from '../../../platform/query/client';
import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';
import { queryKeys } from '../../../platform/query/keys';
import { captureAccount, observeOfflineAccount, retireOfflineAccount } from '../accountState';
import { bootstrapUserDataModule, signInPreferences, warmHomeQueries } from '../module';

afterEach(() => {
  retireOfflineAccount();
  queryClient.clear();
  vi.unstubAllGlobals();
});

it('leaves libraries alone when there is no authenticated session', async () => {
  const request = vi.fn(async () => Response.json({ authenticated: false }));
  vi.stubGlobal('fetch', request);
  await warmHomeQueries();
  expect(request).toHaveBeenCalledTimes(1);
  expect(request).toHaveBeenCalledWith('/auth/user', expect.anything());
});

it('shares the warmed library list with Home', async () => {
  const request = vi.fn(async (input: Request | string) =>
    input === '/auth/user'
      ? Response.json({ authenticated: true, user: { id: 'viewer' } })
      : Response.json({ items: [{ id: 'library' }], nextCursor: null })
  );
  vi.stubGlobal('fetch', request);
  await warmHomeQueries();
  expect(await queryClient.fetchQuery(librariesQueryOptions())).toEqual([{ id: 'library' }]);
  expect(request).toHaveBeenCalledTimes(2);
});

it('overlaps capability discovery and session checks, then shares the verified resume query', async () => {
  const auth = Promise.withResolvers<void>();
  const calls: string[] = [];
  const pin = 'a'.repeat(64);
  vi.stubGlobal('fetch', async (input: Request | string) => {
    const path = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
    calls.push(path);
    if (path === '/auth/user') {
      await auth.promise;
      return Response.json({ authenticated: true, user: { id: 'viewer', accountPin: pin } });
    }
    if (path === '/api/v1/system/info')
      return Response.json({ userData: { available: true, enabled: true } });
    return Response.json({ items: [], nextCursor: null }, { headers: { 'Velvet-Account': pin } });
  });
  const startup = bootstrapUserDataModule();
  expect(calls).toContain('/auth/user');
  await vi.waitFor(() =>
    expect(calls).toEqual(expect.arrayContaining(['/auth/user', '/api/v1/system/info']))
  );
  expect(calls).not.toContain('/api/v1/continue');
  auth.resolve();
  expect(await startup).toEqual({ home: 'core' });
  const preferences = await import('../../../utils/userPreferences');
  const load = vi.spyOn(preferences, 'loadPreferencesFromCore');
  await warmHomeQueries();
  await vi.waitFor(() => expect(load).toHaveBeenCalledOnce());
  await signInPreferences(load);
  expect(load).toHaveBeenCalledOnce();
  load.mockRestore();
  const { learnClearGenerationsAtSignIn } = await import('../clearGenerations');
  await vi.waitFor(() => expect(calls).toContain('/api/v1/user-data'));
  await learnClearGenerationsAtSignIn();
  expect(calls.filter((path) => path === '/api/v1/user-data')).toHaveLength(1);
  expect(calls.filter((path) => path === '/auth/user')).toHaveLength(2);
  expect(calls.filter((path) => path === '/api/v1/continue')).toHaveLength(1);
  const { continueWatchingQueryOptions } =
    await import('../../../platform/query/continueWatchingQueryOptions');
  expect(await queryClient.fetchQuery(continueWatchingQueryOptions({ source: 'core' }))).toEqual(
    []
  );
  expect(calls.filter((path) => path === '/api/v1/continue')).toHaveLength(1);
  retireOfflineAccount();
  observeOfflineAccount('another-viewer', pin);
  const nextLoad = vi.fn(async () => undefined);
  await signInPreferences(nextLoad);
  expect(nextLoad).toHaveBeenCalledOnce();
});

it('does not seed the tab session when the account changes during discovery', async () => {
  let reads = 0;
  vi.stubGlobal('fetch', async (input: Request | string) =>
    input === '/auth/user'
      ? Response.json({ authenticated: true, user: { id: ++reads === 1 ? 'alice' : 'bob' } })
      : Response.json({ userData: { available: true } })
  );
  expect(await bootstrapUserDataModule()).toEqual({ home: 'browser' });
  expect(queryClient.getQueryState(queryKeys.session())).toBeUndefined();
  expect(captureAccount().settled).toBe(false);
});

it('starts both cookie checks before computing the account bucket', async () => {
  const digest = vi.spyOn(crypto.subtle, 'digest');
  let reads = 0;
  vi.stubGlobal('fetch', async (input: Request | string) => {
    if (input !== '/auth/user') return Response.json({ userData: { available: true } });
    reads++;
    expect(digest).not.toHaveBeenCalled();
    return Response.json({ authenticated: true, user: { id: 'startup-order' } });
  });
  try {
    expect(await bootstrapUserDataModule()).toEqual({ home: 'core' });
    expect(reads).toBe(2);
    expect(digest).toHaveBeenCalledOnce();
  } finally {
    digest.mockRestore();
  }
});

it('does not hand a warm generation read to another sign-in', async () => {
  const { warmSignInGenerations, learnClearGenerationsAtSignIn } =
    await import('../clearGenerations');
  const pin = 'b'.repeat(64);
  const calls: string[] = [];
  vi.stubGlobal('fetch', async (input: Request | string) => {
    const path = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
    calls.push(path);
    if (path === '/api/v1/system/info') return Response.json({ userData: { available: true } });
    return Response.json({}, { headers: { 'Velvet-Account': pin } });
  });
  observeOfflineAccount('viewer', pin);
  warmSignInGenerations(captureAccount());
  await vi.waitFor(() => expect(calls).toContain('/api/v1/user-data'));
  retireOfflineAccount();
  observeOfflineAccount('viewer', pin);
  await learnClearGenerationsAtSignIn();
  expect(calls.filter((path) => path === '/api/v1/user-data')).toHaveLength(2);
});

it('releases Home after verified identity while system info is pending and rechecks after a switch', async () => {
  const info = Promise.withResolvers<Response>();
  const ready = vi.fn();
  let reads = 0;
  vi.stubGlobal('fetch', async (input: Request | string) => {
    if (input !== '/auth/user') return info.promise;
    return Response.json({ authenticated: true, user: { id: ++reads <= 2 ? 'viewer' : 'other' } });
  });
  const startup = bootstrapUserDataModule(ready);
  await vi.waitFor(() => expect(ready).toHaveBeenCalledTimes(1));
  expect(reads).toBe(2);
  expect(queryClient.getQueryData(queryKeys.session())).toMatchObject({ id: 'viewer' });
  info.resolve(Response.json({ userData: { available: true } }));
  expect(await startup).toEqual({ home: 'browser' });
  expect(reads).toBe(3);
});

it('uses the second verification for system info that finishes just after the first cookie check', async () => {
  let checks = 0;
  const info = Promise.withResolvers<Response>();
  vi.stubGlobal('fetch', async (input: Request | string) => {
    if (input !== '/auth/user') return info.promise;
    if (++checks === 1)
      setTimeout(
        () => info.resolve(Response.json({ userData: { available: true, enabled: true } })),
        25
      );
    return Response.json({
      authenticated: true,
      user: { id: 'viewer', accountPin: 'a'.repeat(64) },
    });
  });
  expect(await bootstrapUserDataModule(() => {})).toEqual({ home: 'core' });
  expect(checks).toBe(2);
});

it('shares the final live cookie check across pinned reads and rejects a mid-discovery switch', async () => {
  const { inUserDataHome } = await import('../userDataHome');
  const info = Promise.withResolvers<Response>();
  const ready = Promise.withResolvers<void>();
  let checks = 0;
  vi.stubGlobal('fetch', async (input: Request | string) => {
    if (input !== '/auth/user') return info.promise;
    return Response.json({
      authenticated: true,
      user: { id: ++checks <= 2 ? 'viewer' : 'other', accountPin: 'a'.repeat(64) },
    });
  });
  const startup = bootstrapUserDataModule(() => ready.resolve());
  await ready.promise;
  const read = vi.fn();
  const reads = Promise.allSettled(
    (['preferences', 'history'] as const).map((collection) =>
      inUserDataHome(read, read, { collection, pinnedRead: true, account: captureAccount() })
    )
  );
  info.resolve(Response.json({ userData: { available: true, enabled: true } }));
  expect(await startup).toEqual({ home: 'browser' });
  expect((await reads).map((result) => result.status)).toEqual(['rejected', 'rejected']);
  expect(read).not.toHaveBeenCalled();
  expect(checks).toBe(3);
});

it('lets favorites and recommendations verify together only after the last response', async () => {
  const { readRecommendationHome, waitForRecommendationReads } = await import('../userDataHome');
  const { resolveAccountDigest } = await import('../accountBuckets');
  const pin = 'b'.repeat(64);
  let checks = 0;
  vi.stubGlobal('fetch', async (input: Request | string) => {
    if (input !== '/auth/user')
      return Response.json({ userData: { available: true, enabled: true } });
    checks++;
    return Response.json({ authenticated: true, user: { id: 'viewer', accountPin: pin } });
  });
  await bootstrapUserDataModule();
  const account = captureAccount();
  const started = Promise.withResolvers<void>();
  const finish = Promise.withResolvers<void>();
  const picks = readRecommendationHome(
    account,
    async () => {
      started.resolve();
      await finish.promise;
      return {
        data: 'picks',
        response: new Response(null, { headers: { 'Velvet-Account': pin } }),
      };
    },
    () => 'browser'
  );
  await started.promise;
  const favorites = waitForRecommendationReads(account.epoch).then(() =>
    resolveAccountDigest(account.signal)
  );
  await new Promise((resolve) => setTimeout(resolve, 30));
  expect(checks).toBe(2);
  finish.resolve();
  expect(await picks).toBe('picks');
  expect(await favorites).toBeTruthy();
  expect(checks).toBe(3);
});
