import { afterEach, describe, expect, it, vi } from 'vitest';

import { queryClient } from '../client';
import { queryKeys } from '../keys';

describe('session auth query options', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it('shares simultaneous checks across readers only until dispatch', async () => {
    const fetchMock = vi.fn(async () => Response.json({ authenticated: false }));
    vi.stubGlobal('fetch', fetchMock);
    const { getAuthenticatedSessionUser: read } = await import('../sessionAuthQueryOptions');
    const signal = new AbortController().signal;
    const first = read({ current: true, signal });
    const shared = read({ current: true, signal });
    const other = read({ current: true, signal: new AbortController().signal });
    await Promise.resolve();
    await new Promise((resolve) => setTimeout(resolve, 1));
    const continuation = read({ current: true, signal });
    await Promise.all([first, shared, other, continuation]);
    expect(fetchMock).toHaveBeenCalledTimes(1);
    await read({ current: true, signal });
    expect(fetchMock).toHaveBeenCalledTimes(2);
  });

  it('lets a reader leave without cancelling another reader in the batch', async () => {
    const fetchMock = vi.fn(async () => Response.json({ authenticated: false }));
    vi.stubGlobal('fetch', fetchMock);
    const { getAuthenticatedSessionUser: read } = await import('../sessionAuthQueryOptions');
    const c = new AbortController();
    const cancelled = read({ current: true, signal: c.signal });
    const other = read({ current: true, signal: new AbortController().signal });
    c.abort();
    await expect(cancelled).rejects.toMatchObject({ name: 'AbortError' });
    await expect(other).resolves.toBeNull();
    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('starts a fresh check when an earlier cookie lookup is in flight', async () => {
    const first = Promise.withResolvers<Response>();
    const dispatched = Promise.withResolvers<void>();
    const fetchMock = vi
      .fn()
      .mockImplementationOnce(() => {
        dispatched.resolve();
        return first.promise;
      })
      .mockResolvedValueOnce(Response.json({ authenticated: false }));
    vi.stubGlobal('fetch', fetchMock);
    const { getAuthenticatedSessionUser: read } = await import('../sessionAuthQueryOptions');
    const earlier = read({ current: true });
    await dispatched.promise;
    await expect(read({ current: true })).resolves.toBeNull();
    first.resolve(Response.json({ authenticated: true, user: { id: 'earlier' } }));
    await expect(earlier).resolves.toEqual({ id: 'earlier' });
  });

  it('uses the OIDC session endpoint without persisting user state', async () => {
    const user = { id: 'user-1', email: 'viewer@example.com', name: 'Viewer' };
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      json: async () => ({ authenticated: true, user }),
    });
    vi.stubGlobal('fetch', fetchMock);

    const { sessionAuthQueryOptions } = await import('../sessionAuthQueryOptions');
    const options = sessionAuthQueryOptions();

    expect(options.queryKey).toEqual(queryKeys.session());
    expect(options.refetchOnWindowFocus).toBe(true);
    await expect(
      options.queryFn({ signal: new AbortController().signal } as never)
    ).resolves.toEqual(user);
    expect(fetchMock).toHaveBeenCalledWith('/auth/user', {
      credentials: 'include',
      signal: expect.any(AbortSignal),
    });
  });

  it('treats an unavailable or unauthenticated session as signed out', async () => {
    const fetchMock = vi.fn().mockResolvedValue({ ok: false });
    vi.stubGlobal('fetch', fetchMock);

    const { sessionAuthQueryOptions } = await import('../sessionAuthQueryOptions');
    const options = sessionAuthQueryOptions();

    await expect(
      options.queryFn({ signal: new AbortController().signal } as never)
    ).resolves.toBeNull();
  });

  it('keeps the last known session when a lookup fails instead of signing out', async () => {
    const alice = { id: 'alice', email: '', name: 'Alice', issuer: 'issuer' };
    queryClient.setQueryData(queryKeys.session(), alice);
    const { sessionAuthQueryOptions } = await import('../sessionAuthQueryOptions');
    const options = sessionAuthQueryOptions();
    const lookup = () => options.queryFn({ signal: new AbortController().signal } as never);

    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));
    await expect(lookup()).resolves.toEqual(alice);
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: false, status: 503 }));
    await expect(lookup()).resolves.toEqual(alice);
    // A definite answer still signs out.
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValue({ ok: true, status: 200, json: async () => ({ authenticated: false }) })
    );
    await expect(lookup()).resolves.toBeNull();
    queryClient.clear();
  });

  it('reuses the loaded session instead of asking the server on every write', async () => {
    queryClient.clear();
    const fetchMock = vi.fn().mockResolvedValue({
      ok: true,
      json: async () => ({
        authenticated: true,
        user: { id: 'user-1', email: '', name: 'Viewer' },
      }),
    });
    vi.stubGlobal('fetch', fetchMock);
    const { isSessionAuthenticated } = await import('../sessionAuthQueryOptions');

    await expect(isSessionAuthenticated()).resolves.toBe(true);
    await expect(isSessionAuthenticated()).resolves.toBe(true);

    expect(fetchMock).toHaveBeenCalledTimes(1);
  });

  it('counts only a real OIDC session as signed in for Velvet Core user details', async () => {
    const { isSessionAuthenticated } = await import('../sessionAuthQueryOptions');
    for (const [body, expected] of [
      [{ authenticated: true, user: { id: 'user-1', email: '', name: 'Viewer' } }, true],
      [
        { authenticated: true, user: { id: 'dev', email: '', name: 'Dev', authDisabled: true } },
        false,
      ],
      [{ authenticated: false }, false],
    ] as const) {
      queryClient.clear();
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, json: async () => body }));
      await expect(isSessionAuthenticated()).resolves.toBe(expected);
    }
  });
});

// Every session lookup has its own deadline, matching the gateway's.
describe('session lookups after a retirement', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });

  // A lookup that never answers; it rejects only when its signal aborts.
  const hanging = () =>
    vi.fn(
      (_input: unknown, init?: { signal?: AbortSignal }) =>
        new Promise((_resolve, reject) => {
          init?.signal?.addEventListener('abort', () => reject(init.signal!.reason), {
            once: true,
          });
        })
    );

  it('a lookup that reaches its deadline after a retirement answers signed-out', async () => {
    vi.resetModules();
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    vi.stubGlobal('fetch', hanging());
    const session = await import('../sessionAuthQueryOptions');
    const { queryClient: client } = await import('../client');
    session.beginSessionVerification();
    const lookup = client.fetchQuery(session.sessionAuthQueryOptions());
    await vi.advanceTimersByTimeAsync(30_000);
    await expect(lookup).resolves.toBeNull();
    expect(session.sessionVerifying()).toBe(false);
    client.clear();
  });

  it('a lookup superseded by a later one settles nothing', async () => {
    vi.resetModules();
    vi.stubGlobal('fetch', hanging());
    const session = await import('../sessionAuthQueryOptions');
    const { queryClient: client } = await import('../client');
    session.beginSessionVerification();
    const lookup = client.fetchQuery(session.sessionAuthQueryOptions()).catch(() => undefined);
    await client.cancelQueries({ queryKey: queryKeys.session() });
    await lookup;
    expect(session.sessionVerifying()).toBe(true);
    client.clear();
  });

  it('the account check after a refusal has its own deadline', async () => {
    vi.resetModules();
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    vi.stubGlobal('fetch', hanging());
    const session = await import('../sessionAuthQueryOptions');
    const check = session.getAuthenticatedSessionUser({ current: true });
    const settled = expect(check).rejects.toThrow();
    await vi.advanceTimersByTimeAsync(30_000);
    await settled;
  });
});

// A verification is bounded as a whole, and only the lookup that is still wanted settles it.
describe('session verification bounds', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
  });
  const viewer = { id: 'user-1', email: '', name: 'Viewer' };

  it('a lookup canceled after its answer was read settles nothing', async () => {
    vi.resetModules();
    let finishBody: (() => void) | undefined;
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ok: true,
        status: 200,
        json: () =>
          new Promise((resolve) => {
            finishBody = () => resolve({ authenticated: true, user: viewer });
          }),
      }))
    );
    const session = await import('../sessionAuthQueryOptions');
    const { queryClient: client } = await import('../client');
    session.beginSessionVerification();
    const lookup = client.fetchQuery(session.sessionAuthQueryOptions()).catch(() => undefined);
    await vi.waitFor(() => expect(finishBody).toBeTypeOf('function'));
    // A later lookup supersedes this one after its response arrived, before its body was read.
    await client.cancelQueries({ queryKey: queryKeys.session() });
    finishBody!();
    await lookup;
    for (let tick = 0; tick < 5; tick++) await new Promise((resolve) => setTimeout(resolve, 0));
    expect(session.sessionVerifying()).toBe(true);
    client.clear();
  });

  it('verification ends within one deadline even while retirements keep arriving', async () => {
    vi.resetModules();
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    const session = await import('../sessionAuthQueryOptions');
    const { queryClient: client } = await import('../client');
    // Every lookup takes 20 seconds, and another retirement arrives during each one.
    vi.stubGlobal(
      'fetch',
      vi.fn((_input: unknown, init?: { signal?: AbortSignal }) => {
        session.beginSessionVerification();
        return new Promise((resolve, reject) => {
          const timer = setTimeout(
            () =>
              resolve({
                ok: true,
                status: 200,
                json: async () => ({ authenticated: true, user: viewer }),
              }),
            20_000
          );
          init?.signal?.addEventListener(
            'abort',
            () => {
              clearTimeout(timer);
              reject(init.signal!.reason);
            },
            { once: true }
          );
        });
      })
    );
    session.beginSessionVerification();
    let answer: unknown = 'pending';
    void client.fetchQuery(session.sessionAuthQueryOptions()).then(
      (value) => (answer = value),
      () => (answer = 'failed')
    );
    await vi.advanceTimersByTimeAsync(30_000);
    expect(answer).toBeNull();
    expect(session.sessionVerifying()).toBe(false);
    await client.cancelQueries();
    client.clear();
  });
});
