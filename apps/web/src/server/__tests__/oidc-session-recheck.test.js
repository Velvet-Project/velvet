import { describe, expect, it, vi } from 'vitest';

import {
  createOidcDiscovery,
  createOidcSessionRecheckMiddleware,
  createOidcSessionRenewal,
} from '../oidc-session-refresh.js';
import { resolveOidcSessionSettings } from '../oidc-session-settings.js';

const MINUTE = 60 * 1000;
const HOUR = 60 * MINUTE;
const LOGIN_AT = Date.UTC(2026, 9, 5, 8, 0, 0);

// Mimics express-session: each request holds its own copy, reload() re-reads the store and
// save() writes the request's copy back.
function createSessionStore(initial) {
  const records = new Map(Object.entries(initial).map(([id, data]) => [id, JSON.stringify(data)]));
  const load = (request) => {
    const session = JSON.parse(records.get(request.sessionID));
    Object.defineProperties(session, {
      save: {
        value: (callback) => {
          records.set(request.sessionID, JSON.stringify(session));
          callback();
        },
      },
      reload: {
        value: (callback) => {
          load(request);
          callback();
        },
      },
    });
    request.session = session;
  };
  return {
    request(sessionID) {
      const request = { sessionID, path: '/api/v1/libraries' };
      load(request);
      return request;
    },
    read: (sessionID) => {
      const raw = records.get(sessionID);
      return raw ? JSON.parse(raw) : undefined;
    },
    remove: (sessionID) => records.delete(sessionID),
  };
}

const recheckSession = (overrides = {}) => ({
  user: { id: 'subject-1' },
  tokens: {
    access_token: 'access-1',
    refresh_token: 'refresh-1',
    expires_at: 1,
  },
  oidcSession: { loginAt: LOGIN_AT, checkedAt: LOGIN_AT },
  ...overrides,
});

function createHarness({ grant, env = {}, logger } = {}) {
  let clock = LOGIN_AT;
  const configuration = { issuer: 'https://identity.example' };
  const refreshTokenGrant = vi.fn(
    grant ??
      (async (_configuration, refreshToken) => ({
        access_token: `access-after-${refreshToken}`,
        refresh_token: `rotated-${refreshToken}`,
        expires_in: 300,
      }))
  );
  const fetchUserInfo = vi.fn(async () => ({ sub: 'subject-1' }));
  const renewal = createOidcSessionRenewal({
    getOidcClient: () => ({
      discovery: vi.fn().mockResolvedValue(configuration),
      refreshTokenGrant,
      fetchUserInfo,
      authority: 'https://identity.example',
      clientId: 'velvet',
      clientSecret: 'secret',
    }),
    settings: resolveOidcSessionSettings(env),
    now: () => clock,
    logger: logger ?? { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
  });
  return {
    renewal,
    fetchUserInfo,
    refreshTokenGrant,
    configuration,
    advance: (ms) => {
      clock += ms;
    },
    now: () => clock,
  };
}

const invalidGrant = () =>
  Object.assign(new Error('Token is not active'), { error: 'invalid_grant' });
const outage = () => Object.assign(new Error('connect ECONNREFUSED'), { code: 'ECONNREFUSED' });

describe('OIDC session provider re-check', () => {
  it('does not recreate a session signed out while the refresh grant is in flight', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    let releaseGrant;
    const { renewal, advance } = createHarness({
      grant: () =>
        new Promise((resolve) => {
          releaseGrant = () =>
            resolve({ access_token: 'access-2', refresh_token: 'refresh-2', expires_in: 300 });
        }),
    });
    advance(31 * MINUTE);

    const pending = renewal.recheckSession(store.request('s1'));
    await vi.waitFor(() => expect(releaseGrant).toBeTypeOf('function'));
    store.remove('s1');
    releaseGrant();

    await expect(pending).resolves.toBe('expired');
    expect(store.read('s1')).toBeUndefined();
  });

  it('replaces the stored profile from the provider when the refresh grant succeeds', async () => {
    const store = createSessionStore({
      s1: recheckSession({
        user: { id: 'subject-1', profile: { sub: 'subject-1', roles: ['admin'] } },
      }),
    });
    const fetchUserInfo = vi.fn(async () => ({ sub: 'subject-1', roles: ['user'] }));
    const clientRenewal = createOidcSessionRenewal({
      getOidcClient: () => ({
        discovery: vi.fn().mockResolvedValue({ issuer: 'https://identity.example' }),
        refreshTokenGrant: vi.fn(async () => ({
          access_token: 'access-2',
          refresh_token: 'refresh-2',
          expires_in: 300,
        })),
        fetchUserInfo,
        authority: 'https://identity.example',
        clientId: 'velvet',
        clientSecret: 'secret',
      }),
      settings: resolveOidcSessionSettings({}),
      now: () => LOGIN_AT + 31 * MINUTE,
      logger: { info: vi.fn(), warn: vi.fn(), error: vi.fn() },
    });
    await expect(clientRenewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(fetchUserInfo).toHaveBeenCalledOnce();
    expect(store.read('s1').user.profile).toEqual({ sub: 'subject-1', roles: ['user'] });
  });

  it('does not contact the provider before the re-check interval has passed', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    const { renewal, refreshTokenGrant, advance } = createHarness();
    advance(29 * MINUTE);

    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(refreshTokenGrant).not.toHaveBeenCalled();
  });

  it('re-checks a due session once for concurrent requests and stores the rotated tokens', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    let releaseGrant;
    const { renewal, refreshTokenGrant, advance, now, configuration } = createHarness({
      grant: (_configuration, refreshToken) =>
        refreshToken === 'refresh-1'
          ? new Promise((resolve) => {
              releaseGrant = () =>
                resolve({ access_token: 'access-2', refresh_token: 'refresh-2', expires_in: 300 });
            })
          : Promise.resolve({ access_token: 'access-3', refresh_token: 'refresh-3' }),
    });
    advance(31 * MINUTE);

    const requests = [store.request('s1'), store.request('s1'), store.request('s1')];
    const results = requests.map((request) => renewal.recheckSession(request));
    await vi.waitFor(() => expect(refreshTokenGrant).toHaveBeenCalledOnce());
    advance(325);
    releaseGrant();

    await expect(Promise.all(results)).resolves.toEqual(['active', 'active', 'active']);
    expect(refreshTokenGrant).toHaveBeenCalledOnce();
    expect(refreshTokenGrant).toHaveBeenCalledWith(configuration, 'refresh-1');
    expect(requests[0].renewalTiming.grant).toBe(325);
    expect(requests.slice(1).map((request) => request.renewalWaitMs)).toEqual([325, 325]);
    const persisted = store.read('s1');
    expect(persisted.tokens).toEqual({
      access_token: 'access-2',
      refresh_token: 'refresh-2',
      expires_at: Math.floor(now() / 1000) + 300,
    });
    expect(persisted.oidcSession).toEqual({ loginAt: LOGIN_AT, checkedAt: now() });
    for (const request of requests) {
      expect(request.session.tokens.refresh_token).toBe('refresh-2');
    }

    // The next interval uses the rotated refresh token.
    advance(31 * MINUTE);
    await renewal.recheckSession(store.request('s1'));
    expect(refreshTokenGrant).toHaveBeenLastCalledWith(configuration, 'refresh-2');
  });

  it('keeps the prior refresh token when the provider does not rotate it', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    const { renewal, advance } = createHarness({
      grant: async () => ({ access_token: 'access-2' }),
    });
    advance(31 * MINUTE);

    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(store.read('s1').tokens).toEqual({
      access_token: 'access-2',
      refresh_token: 'refresh-1',
    });
  });

  it('ends the session when the provider rejects the refresh token', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    const { renewal, advance } = createHarness({
      grant: async () => {
        throw invalidGrant();
      },
    });
    advance(31 * MINUTE);

    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('expired');
  });

  it('keeps the session through a provider outage within the grace period, then fails closed', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    const { renewal, refreshTokenGrant, advance } = createHarness({
      grant: async () => {
        throw outage();
      },
    });

    advance(31 * MINUTE);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(refreshTokenGrant).toHaveBeenCalledTimes(1);

    // Requests right after a failure do not hammer the provider.
    advance(10 * 1000);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(refreshTokenGrant).toHaveBeenCalledTimes(1);

    // Retries continue while the last successful check is within interval + grace.
    advance(20 * MINUTE);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(refreshTokenGrant).toHaveBeenCalledTimes(2);

    // 61 minutes since the last successful check: beyond one interval of grace.
    advance(10 * MINUTE);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('expired');
    expect(refreshTokenGrant).toHaveBeenCalledTimes(3);
  });

  it('recovers from an outage when a retry succeeds within the grace period', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    const grant = vi
      .fn()
      .mockRejectedValueOnce(outage())
      .mockResolvedValueOnce({ access_token: 'access-2', refresh_token: 'refresh-2' });
    const { renewal, advance, now } = createHarness({ grant });

    advance(31 * MINUTE);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    advance(5 * MINUTE);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(store.read('s1').oidcSession).toEqual({ loginAt: LOGIN_AT, checkedAt: now() });
  });

  it('enforces the absolute session age when the provider granted no refresh token', async () => {
    const store = createSessionStore({
      s1: recheckSession({ tokens: { access_token: 'access-1' } }),
    });
    const { renewal, refreshTokenGrant, advance } = createHarness();

    advance(11 * HOUR + 59 * MINUTE);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    advance(MINUTE);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('expired');
    expect(refreshTokenGrant).not.toHaveBeenCalled();
  });

  it('honors a custom absolute session age', async () => {
    const store = createSessionStore({
      s1: recheckSession({ tokens: { access_token: 'access-1' } }),
    });
    const { renewal, advance } = createHarness({ env: { VELVET_SESSION_MAX_AGE_HOURS: '2' } });

    advance(2 * HOUR);
    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('expired');
  });

  it('shares one provider call between an expired-access-token refresh and a due re-check', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    let releaseGrant;
    const { renewal, refreshTokenGrant, advance } = createHarness({
      grant: () =>
        new Promise((resolve) => {
          releaseGrant = () => resolve({ access_token: 'access-2', refresh_token: 'refresh-2' });
        }),
    });
    advance(31 * MINUTE);

    const refreshed = renewal.refreshAccessToken(store.request('s1'));
    const rechecked = renewal.recheckSession(store.request('s1'));
    await vi.waitFor(() => expect(refreshTokenGrant).toHaveBeenCalledOnce());
    releaseGrant();

    await expect(refreshed).resolves.toBe('access-2');
    await expect(rechecked).resolves.toBe('active');
    expect(refreshTokenGrant).toHaveBeenCalledOnce();
  });

  it('counts an expired-access-token refresh as a successful provider check', async () => {
    const store = createSessionStore({ s1: recheckSession() });
    const { renewal, refreshTokenGrant, advance, now } = createHarness();
    advance(20 * MINUTE);

    await renewal.refreshAccessToken(store.request('s1'));
    expect(store.read('s1').oidcSession.checkedAt).toBe(now());

    advance(20 * MINUTE);
    await renewal.recheckSession(store.request('s1'));
    expect(refreshTokenGrant).toHaveBeenCalledOnce();
  });

  it('starts tracking sessions created before re-checks existed and re-checks them now', async () => {
    const store = createSessionStore({ s1: recheckSession({ oidcSession: undefined }) });
    const { renewal, refreshTokenGrant, now } = createHarness();

    await expect(renewal.recheckSession(store.request('s1'))).resolves.toBe('active');
    expect(refreshTokenGrant).toHaveBeenCalledOnce();
    expect(store.read('s1').oidcSession).toEqual({ loginAt: now(), checkedAt: now() });
  });

  it('ignores requests without an OIDC browser session', async () => {
    const { renewal, refreshTokenGrant } = createHarness();
    await expect(renewal.recheckSession({ session: {} })).resolves.toBe('active');
    await expect(
      renewal.recheckSession({ session: { user: { id: 'development-user' } } })
    ).resolves.toBe('active');
    expect(refreshTokenGrant).not.toHaveBeenCalled();
  });
});

describe('OIDC session start', () => {
  it('records the sign-in time and logs the re-check mode without identifiers', () => {
    const logger = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const { renewal, now } = createHarness({ logger });
    const session = {};

    const mode = renewal.beginSession(session, {
      access_token: 'access-1',
      refresh_token: 'refresh-1',
    });

    expect(mode).toBe('provider-recheck');
    expect(session.oidcSession).toEqual({ loginAt: now(), checkedAt: now() });
    expect(logger.info).toHaveBeenCalledOnce();
    const logged = JSON.stringify(logger.info.mock.calls);
    expect(logged).toContain('provider-recheck');
    expect(logged).not.toContain('refresh-1');
    expect(logged).not.toContain('access-1');
    expect(logger.error).not.toHaveBeenCalled();
  });

  it('uses the absolute age when no refresh token was granted and reports a requested one once', () => {
    const logger = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const { renewal } = createHarness({ logger });

    expect(renewal.beginSession({}, { access_token: 'access-1' })).toBe('absolute-age');
    expect(renewal.beginSession({}, { access_token: 'access-1' })).toBe('absolute-age');
    expect(logger.info).toHaveBeenCalledTimes(2);
    expect(logger.error).toHaveBeenCalledOnce();
    expect(String(logger.error.mock.calls[0][0])).toContain('offline_access');
  });

  it('does not report a missing refresh token when offline_access is disabled', () => {
    const logger = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const { renewal } = createHarness({ logger, env: { VELVET_OIDC_OFFLINE_ACCESS: 'false' } });

    expect(renewal.beginSession({}, { access_token: 'access-1' })).toBe('absolute-age');
    expect(logger.error).not.toHaveBeenCalled();
  });

  it('reports a refresh-token lifetime shorter than the re-check interval plus an hour', () => {
    const logger = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const { renewal } = createHarness({ logger });
    const tokens = { access_token: 'a', refresh_token: 'r', refresh_expires_in: 90 * 60 - 1 };

    renewal.beginSession({}, tokens);
    renewal.beginSession({}, tokens);
    expect(logger.error).toHaveBeenCalledOnce();
    expect(String(logger.error.mock.calls[0][0])).toContain('refresh token');
  });

  it.each([0, 90 * 60])('accepts a refresh_expires_in of %i seconds', (refreshExpiresIn) => {
    const logger = { info: vi.fn(), warn: vi.fn(), error: vi.fn() };
    const { renewal } = createHarness({ logger });

    renewal.beginSession(
      {},
      { access_token: 'a', refresh_token: 'r', refresh_expires_in: refreshExpiresIn }
    );
    expect(logger.error).not.toHaveBeenCalled();
  });
});

it('refreshes public discovery before expiry and waits for a slow refresh only after expiry', async () => {
  vi.useFakeTimers();
  try {
    const next = Promise.withResolvers();
    const discover = vi.fn().mockResolvedValueOnce('first').mockReturnValueOnce(next.promise);
    const load = createOidcDiscovery(discover);
    expect(await load()).toBe('first');
    await vi.advanceTimersByTimeAsync(270_000);
    expect(discover).toHaveBeenCalledTimes(2);
    expect(await load()).toBe('first');
    await vi.advanceTimersByTimeAsync(30_000);
    const waiting = load();
    next.resolve('second');
    expect(await waiting).toBe('second');
    expect(discover).toHaveBeenCalledTimes(2);
  } finally {
    vi.useRealTimers();
  }
});

it('does not extend discovery lifetime on background failure', async () => {
  vi.useFakeTimers();
  try {
    const discover = vi.fn().mockResolvedValueOnce('first').mockRejectedValue(new Error('offline'));
    const load = createOidcDiscovery(discover);
    await load();
    await vi.advanceTimersByTimeAsync(270_000);
    expect(await load()).toBe('first');
    await vi.advanceTimersByTimeAsync(30_000);
    await expect(load()).rejects.toThrow('offline');
    expect(discover).toHaveBeenCalledTimes(3);
  } finally {
    vi.useRealTimers();
  }
});

it('shares discovery through startup, expires it and retries failed discovery', async () => {
  let clock = LOGIN_AT;
  const discover = vi
    .fn()
    .mockResolvedValueOnce({})
    .mockRejectedValueOnce(new Error('offline'))
    .mockResolvedValueOnce({});
  const load = createOidcDiscovery(discover, () => clock);
  const [a, b] = await Promise.all([load(), load()]);
  expect(a).toBe(b);
  expect(await load()).toBe(a);
  expect(discover).toHaveBeenCalledOnce();
  clock += 5 * MINUTE;
  await expect(load()).rejects.toThrow('offline');
  expect(await load()).not.toBe(a);
  expect(discover).toHaveBeenCalledTimes(3);
});

describe('OIDC session re-check middleware', () => {
  const run = async (middleware, request) => {
    const headers = {};
    const response = { setHeader: (name, value) => (headers[name] = value) };
    const next = vi.fn();
    await middleware(request, response, next);
    return { headers, next };
  };

  it('renews an expired token once before parallel Core reads, including a late stale request', async () => {
    const { renewal, refreshTokenGrant, advance } = createHarness();
    const session = recheckSession();
    renewal.beginSession(session, { ...session.tokens, expires_at: undefined, expires_in: 60 });
    const store = createSessionStore({ s1: session });
    const middleware = createOidcSessionRecheckMiddleware({ renewal });
    await run(middleware, store.request('s1'));
    advance(MINUTE);
    await run(middleware, { ...store.request('s1'), path: '/' });
    expect(refreshTokenGrant).not.toHaveBeenCalled();
    const requests = Array.from({ length: 4 }, () => store.request('s1'));
    await Promise.all(requests.slice(0, 3).map((request) => run(middleware, request)));
    await run(middleware, requests[3]);
    expect(refreshTokenGrant).toHaveBeenCalledOnce();
    for (const request of requests)
      expect(request.session.tokens.access_token).toBe('access-after-refresh-1');
  });

  it('rotates short-lived tokens without extending the profile deadline', async () => {
    const { renewal, refreshTokenGrant, fetchUserInfo, advance } = createHarness();
    const store = createSessionStore({
      s1: recheckSession({ user: { id: 'subject-1', profile: { sub: 'subject-1' } } }),
    });
    const middleware = createOidcSessionRecheckMiddleware({ renewal });
    for (let i = 0; i < 5; i++) {
      advance(5 * MINUTE);
      await run(middleware, store.request('s1'));
    }
    expect(refreshTokenGrant).toHaveBeenCalledTimes(5);
    expect(fetchUserInfo).not.toHaveBeenCalled();
    expect(store.read('s1').oidcSession.checkedAt).toBe(LOGIN_AT);
    advance(5 * MINUTE);
    await run(middleware, store.request('s1'));
    expect(fetchUserInfo).toHaveBeenCalledOnce();
    expect(store.read('s1').oidcSession.checkedAt).toBe(LOGIN_AT + 30 * MINUTE);
  });

  it('checks the profile when a slow token grant crosses its deadline', async () => {
    const logger = { warn: vi.fn() };
    const { renewal, fetchUserInfo, advance } = createHarness({
      logger,
      grant: async () => {
        advance(1200);
        return { access_token: 'new', expires_in: 300 };
      },
    });
    const store = createSessionStore({
      s1: recheckSession({ user: { id: 'subject-1', profile: { sub: 'subject-1' } } }),
    });
    advance(30 * MINUTE - 1000);
    await renewal.recheckSession(store.request('s1'), true);
    expect(fetchUserInfo).toHaveBeenCalledOnce();
    expect(logger.warn).toHaveBeenCalledWith('Slow OIDC session renewal', {
      discoveryMs: 0,
      grantMs: 1200,
      profileAndSaveMs: 0,
    });
  });

  it('warms issuer discovery on entry without redeeming an expired token until the API read', async () => {
    let finish;
    const discover = vi.fn(
      () =>
        new Promise((resolve) => {
          finish = resolve;
        })
    );
    const refreshTokenGrant = vi.fn(async () => ({ access_token: 'new', expires_in: 300 }));
    const client = { discovery: createOidcDiscovery(discover), refreshTokenGrant };
    const renewal = createOidcSessionRenewal({
      getOidcClient: () => client,
      settings: resolveOidcSessionSettings({}),
      now: () => LOGIN_AT,
    });
    const store = createSessionStore({ s1: recheckSession() });
    const middleware = createOidcSessionRecheckMiddleware({ renewal });
    await run(middleware, { ...store.request('s1'), method: 'GET', path: '/' });
    expect(discover).toHaveBeenCalledOnce();
    expect(refreshTokenGrant).not.toHaveBeenCalled();
    const api = run(middleware, store.request('s1'));
    finish({});
    await api;
    expect(discover).toHaveBeenCalledOnce();
    expect(refreshTokenGrant).toHaveBeenCalledOnce();
  });

  it('leaves unknown access-token lifetimes to the upstream rejection path', async () => {
    const { renewal, refreshTokenGrant } = createHarness();
    const session = recheckSession();
    delete session.tokens.expires_at;
    const store = createSessionStore({ s1: session });
    await run(createOidcSessionRecheckMiddleware({ renewal }), store.request('s1'));
    expect(refreshTokenGrant).not.toHaveBeenCalled();
  });

  it('ends an expired session with the browser expiry signal and continues unauthenticated', async () => {
    const regenerate = vi.fn(function (callback) {
      request.session = { regenerated: true };
      callback();
    });
    const request = { path: '/api/v1/libraries', session: { user: { id: 'u' }, regenerate } };
    const middleware = createOidcSessionRecheckMiddleware({
      renewal: { recheckSession: vi.fn().mockResolvedValue('expired') },
    });

    const { headers, next } = await run(middleware, request);
    expect(headers).toEqual({ 'X-Velvet-Session-Expired': 'true' });
    expect(regenerate).toHaveBeenCalledOnce();
    expect(request.session).toEqual({ regenerated: true });
    expect(next).toHaveBeenCalledWith();
  });

  it('leaves active sessions untouched', async () => {
    const request = { path: '/api/v1/libraries', session: { user: { id: 'u' } } };
    const middleware = createOidcSessionRecheckMiddleware({
      renewal: { recheckSession: vi.fn().mockResolvedValue('active') },
    });

    const { headers, next } = await run(middleware, request);
    expect(headers).toEqual({});
    expect(request.session.user).toEqual({ id: 'u' });
    expect(next).toHaveBeenCalledWith();
  });

  it('does not interfere with the sign-in and sign-out routes', async () => {
    const recheckSession = vi.fn();
    const middleware = createOidcSessionRecheckMiddleware({ renewal: { recheckSession } });

    for (const path of ['/auth/login', '/auth/callback', '/auth/logout']) {
      const { next } = await run(middleware, { path, session: { user: { id: 'u' } } });
      expect(next).toHaveBeenCalledWith();
    }
    expect(recheckSession).not.toHaveBeenCalled();
  });
});
