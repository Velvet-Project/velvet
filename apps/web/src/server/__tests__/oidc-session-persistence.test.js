// @vitest-environment node
import express from 'express';
import session from 'express-session';
import { afterEach, describe, expect, it, vi } from 'vitest';
import KeyValueSessionStore from '../session-store.js';
import { SESSION_COOKIE_NAME } from '../browser-session.js';
import {
  createOidcSessionRecheckMiddleware,
  createOidcSessionRenewal,
} from '../oidc-session-refresh.js';
import { resolveOidcSessionSettings } from '../oidc-session-settings.js';
import { createStashMigrationApiBridge } from '../stash-migration-api-bridge.js';
import { sessionBackend } from './helpers/session-backend.js';

const MINUTE = 60_000;
const LOGIN_AT = Date.UTC(2026, 9, 5, 8);
const stopJob = {
  query: 'mutation StopJob($id: ID!) { stopJob(id: $id) { id status } }',
  variables: { id: 'job-1' },
};
const deferred = () => {
  let resolve;
  const promise = new Promise((done) => {
    resolve = done;
  });
  return { promise, resolve };
};
const cleanups = [];
afterEach(async () => {
  await Promise.all(cleanups.splice(0).map((close) => close()));
});

async function harness({
  userInfo = async () => ({ sub: 'subject-1', roles: ['admin'] }),
  grant,
  discovery,
} = {}) {
  let clock = LOGIN_AT;
  const backend = sessionBackend();
  const claims = new Map();
  backend.setIfAbsent = vi.fn(async (key, _value, ttl) => {
    if (claims.get(key) > clock) return false;
    claims.set(key, clock + ttl * 1000);
    return true;
  });
  const effects = [];
  const command = vi.fn(async (path, options) => {
    effects.push({ path, method: options.method });
    return { id: 'job-1', status: 'cancelled' };
  });
  const bridge = createStashMigrationApiBridge({
    catalog: { getLibraryId: async () => 'library-1' },
    command,
  });
  const client = {
    authority: 'https://identity.invalid',
    clientId: 'fixture',
    clientSecret: 'fixture',
    discovery: discovery ?? (async () => ({})),
    refreshTokenGrant: vi.fn(
      grant ??
        (async (_configuration, token) => ({
          access_token: `access-${token}`,
          refresh_token: `rotated-${token}`,
        }))
    ),
    fetchUserInfo: vi.fn(userInfo),
  };
  const late = deferred();
  const entered = deferred();
  const stores = [];
  const addresses = [];
  // Separate middleware + renewal owners model independent gateway replicas over shared storage.
  for (let replica = 0; replica < 2; replica++) {
    const app = express();
    const store = new KeyValueSessionStore({ store: backend });
    stores.push(store);
    app.use(
      session({
        store,
        secret: 'fixture-session-secret-with-at-least-32-chars',
        name: SESSION_COOKIE_NAME,
        resave: false,
        saveUninitialized: false,
        cookie: { maxAge: 86_400_000 },
      })
    );
    const renewal = createOidcSessionRenewal({
      getOidcClient: () => client,
      settings: resolveOidcSessionSettings({}),
      now: () => clock,
    });
    app.use(createOidcSessionRecheckMiddleware({ renewal }));
    app.post('/auth/login', (req, res, next) => {
      req.session.regenerate((error) => {
        if (error) return next(error);
        req.session.user = { id: 'subject-1', profile: { sub: 'subject-1', roles: ['admin'] } };
        req.session.tokens = { access_token: 'access-1', refresh_token: 'refresh-1' };
        renewal.beginSession(req.session, req.session.tokens);
        res.json({ id: req.sessionID });
      });
    });
    app.post('/auth/logout', (req, res, next) =>
      req.session.destroy((error) => (error ? next(error) : res.sendStatus(204)))
    );
    app.get('/auth/late/:mode', async (req, res) => {
      entered.resolve();
      await late.promise;
      if (req.params.mode === 'save') req.session.note = 'late-response-end-update';
      res.json({ authenticated: Boolean(req.session?.user) });
    });
    app.use((req, res, next) => (req.session?.user ? next() : res.sendStatus(401)));
    app.get('/api/v1/browse', (_req, res) => res.sendStatus(200));
    app.get('/api/v1/playback-sessions/:id/resources/:resource', (req, res) => {
      if (req.session.tokens.expires_at * 1000 <= clock) return res.sendStatus(401);
      return res.sendStatus(206);
    });
    app.get('/owner', (req, res) =>
      res.json({ owner: req.session.user.id, note: req.session.note ?? null })
    );
    app.post('/update', (req, res) => {
      req.session.note = 'ordinary-update';
      res.sendStatus(204);
    });
    app.post('/admin', async (req, res) => {
      const result = await bridge.execute(stopJob, { actor: req.session.user });
      res.status(result.errors ? 403 : 200).json(result);
    });
    app.use((error, req, res, _next) => {
      if (!res.headersSent) res.sendStatus(error.code === 'SESSION_FENCED' ? 401 : 503);
    });
    const server = app.listen(0, '127.0.0.1');
    await new Promise((resolve) => server.once('listening', resolve));
    addresses.push(`http://127.0.0.1:${server.address().port}`);
    cleanups.push(async () => {
      server.closeAllConnections();
      await new Promise((resolve) => server.close(resolve));
    });
  }
  const send = async (path, { cookie, method = 'GET', replica = 0 } = {}) => {
    const response = await fetch(addresses[replica] + path, {
      method,
      headers: cookie ? { Cookie: cookie } : {},
    });
    const body = await response.text();
    return {
      status: response.status,
      body,
      cookie: response.headers.get('set-cookie')?.split(';')[0],
    };
  };
  const login = async (cookie) => {
    const result = await send('/auth/login', { cookie, method: 'POST' });
    expect(result.status).toBe(200);
    return { cookie: result.cookie, id: JSON.parse(result.body).id };
  };
  return {
    backend,
    stores,
    send,
    login,
    effects,
    client,
    entered,
    late,
    advance: (ms) => {
      clock += ms;
    },
  };
}

describe('persisted browser-session authority', () => {
  it.each(['userinfo', 'discovery', 'grant'])(
    'cannot restore a signed-out cookie after late %s completion',
    async (schedule) => {
      const entered = deferred();
      const release = deferred();
      const wait = async () => {
        entered.resolve();
        await release.promise;
      };
      const h = await harness({
        ...(schedule === 'userinfo'
          ? {
              userInfo: async () => {
                await wait();
                return { sub: 'subject-1', roles: ['admin'] };
              },
            }
          : {}),
        ...(schedule === 'discovery'
          ? {
              discovery: async () => {
                await wait();
                throw new Error('retryable discovery outage');
              },
            }
          : {}),
        ...(schedule === 'grant'
          ? {
              grant: async () => {
                await wait();
                throw new Error('retryable grant outage');
              },
            }
          : {}),
      });
      const { cookie, id } = await h.login();
      h.advance(31 * MINUTE);
      const pending = h.send('/owner', { cookie });
      await entered.promise;
      expect((await h.send('/auth/logout', { cookie, method: 'POST', replica: 1 })).status).toBe(
        204
      );
      expect(h.backend.records.has(`sess:${id}`)).toBe(false);
      release.resolve();
      const late = await pending;
      const replay = await h.send('/owner', { cookie, replica: 1 });
      expect({
        late: late.status,
        replay: replay.status,
        oldKeyPresent: h.backend.records.has(`sess:${id}`),
      }).toEqual({ late: 401, replay: 401, oldKeyPresent: false });
    }
  );

  it.each(['save', 'touch'])('fences Express response-end %s after logout', async (mode) => {
    const h = await harness();
    const { cookie, id } = await h.login();
    const pending = h.send(`/auth/late/${mode}`, { cookie });
    await h.entered.promise;
    await h.send('/auth/logout', { cookie, method: 'POST', replica: 1 });
    h.late.resolve();
    await pending;
    expect(h.backend.records.has(`sess:${id}`)).toBe(false);
    expect((await h.send('/owner', { cookie })).status).toBe(401);
  });

  it('keeps new-ID login, cross-replica ordinary updates and regenerated login working', async () => {
    const h = await harness();
    const first = await h.login();
    expect(
      (await h.send('/update', { cookie: first.cookie, method: 'POST', replica: 1 })).status
    ).toBe(204);
    expect(JSON.parse((await h.send('/owner', { cookie: first.cookie })).body).note).toBe(
      'ordinary-update'
    );
    const second = await h.login(first.cookie);
    expect(second.id).not.toBe(first.id);
    expect((await h.send('/owner', { cookie: first.cookie })).status).toBe(401);
    expect((await h.send('/owner', { cookie: second.cookie, replica: 1 })).status).toBe(200);
  });
});

describe('UserInfo freshness at the administrator command boundary', () => {
  it.each([
    {
      name: 'matching administrator',
      profile: { sub: 'subject-1', roles: ['admin'] },
      admin: true,
      fresh: true,
    },
    {
      name: 'matching role removal',
      profile: { sub: 'subject-1', roles: ['user'] },
      admin: false,
      fresh: true,
    },
    {
      name: 'subject mismatch',
      profile: { sub: 'other-subject', roles: ['admin'] },
      admin: true,
      fresh: false,
    },
    { name: 'UserInfo failure', error: true, admin: true, fresh: false },
    { name: 'legacy UserInfo failure', error: true, legacy: true, admin: true, fresh: false },
    { name: 'missing UserInfo profile', profile: undefined, admin: true, fresh: false },
    { name: 'ordinary grant outage', grantError: true, admin: true, fresh: false },
  ])(
    'handles $name with bounded grace and the current refresh token',
    async ({ profile, error, grantError, legacy, admin, fresh }) => {
      const h = await harness({
        userInfo: async () => {
          if (error) throw new Error('UserInfo unavailable');
          return profile;
        },
        ...(grantError
          ? {
              grant: async () => {
                throw new Error('retryable grant outage');
              },
            }
          : {}),
      });
      const { cookie, id } = await h.login();
      if (legacy) {
        const record = JSON.parse(h.backend.records.get(`sess:${id}`));
        delete record.oidcSession;
        h.backend.records.set(`sess:${id}`, JSON.stringify(record));
      }
      h.advance(31 * MINUTE);
      expect((await h.send('/admin', { cookie, method: 'POST' })).status).toBe(admin ? 200 : 403);
      const saved = JSON.parse(h.backend.records.get(`sess:${id}`));
      expect(saved.tokens.refresh_token).toBe(grantError ? 'refresh-1' : 'rotated-refresh-1');
      expect(saved.oidcSession.checkedAt).toBe(
        fresh ? LOGIN_AT + 31 * MINUTE : legacy ? LOGIN_AT + MINUTE : LOGIN_AT
      );
      if (!fresh) {
        expect(saved.user.profile).toEqual({ sub: 'subject-1', roles: ['admin'] });
        // Retry suppression and repeated successful grants cannot extend profile authority.
        const calls = h.client.refreshTokenGrant.mock.calls.length;
        h.advance(10_000);
        await h.send('/owner', { cookie });
        expect(h.client.refreshTokenGrant.mock.calls.length).toBe(calls);
        h.advance(2 * MINUTE);
        await h.send('/owner', { cookie });
        expect(h.client.refreshTokenGrant.mock.calls.at(-1)[1]).toBe(
          grantError ? 'refresh-1' : 'rotated-refresh-1'
        );
        h.advance(28 * MINUTE);
        const before = h.effects.length;
        expect((await h.send('/admin', { cookie, method: 'POST' })).status).toBe(401);
        expect(h.effects.length).toBe(before);
        expect(h.backend.records.has(`sess:${id}`)).toBe(false);
      }
    }
  );
});

describe('renewed token permission snapshots', () => {
  const token = (claims) =>
    `header.${Buffer.from(JSON.stringify(claims)).toString('base64url')}.signature`;

  it.each([
    {
      name: 'reduced scope removes download authority',
      granted: { scope: 'openid profile' },
      before: ['media:download'],
      expected: [],
      userInfo: 'matching',
    },
    {
      name: 'opaque grant without claims removes prior authority despite UserInfo failure',
      granted: {},
      before: ['media:download'],
      expected: [],
      userInfo: 'failure',
    },
    {
      name: 'response scope grants download authority',
      granted: { scope: 'openid media:download admin' },
      before: [],
      expected: ['media:download'],
      userInfo: 'matching',
    },
    {
      name: 'new ID token grants download authority despite UserInfo failure',
      granted: { id_token: token({ scp: ['media:download', 'admin'] }) },
      before: [],
      expected: ['media:download'],
      userInfo: 'failure',
    },
    {
      name: 'new access token grants download authority despite mismatched UserInfo',
      granted: { access_token: token({ authorities: ['media:download', 'admin'] }) },
      before: [],
      expected: ['media:download'],
      userInfo: 'mismatch',
    },
    {
      name: 'unallowlisted claims remove download authority despite missing UserInfo',
      granted: { access_token: token({ permissions: ['admin', 'catalog:read'] }) },
      before: ['media:download'],
      expected: [],
      userInfo: 'missing',
    },
  ])('persists $name', async ({ granted, before, expected, userInfo }) => {
    const h = await harness({
      grant: async () => ({
        access_token: 'new-opaque-access',
        refresh_token: 'new-refresh',
        ...granted,
      }),
      userInfo: async () => {
        if (userInfo === 'failure') throw new Error('UserInfo unavailable');
        if (userInfo === 'missing') return undefined;
        return { sub: userInfo === 'mismatch' ? 'other-subject' : 'subject-1', roles: ['user'] };
      },
    });
    const { cookie, id } = await h.login();
    const key = `sess:${id}`;
    const initial = JSON.parse(h.backend.records.get(key));
    initial.user.permissions = before;
    // Previously stored claim material must not leak into the new grant's snapshot.
    initial.tokens.scope = 'openid media:download';
    initial.tokens.id_token = token({ permissions: ['media:download'] });
    h.backend.records.set(key, JSON.stringify(initial));
    h.advance(31 * MINUTE);

    expect((await h.send('/owner', { cookie })).status).toBe(200);
    const saved = JSON.parse(h.backend.records.get(key));
    expect(saved.user.permissions).toEqual(expected);
    expect(saved.tokens.refresh_token).toBe('new-refresh');
    expect(saved.tokens.access_token).toBe(granted.access_token ?? 'new-opaque-access');
    expect(saved.oidcSession.checkedAt).toBe(
      userInfo === 'matching' ? LOGIN_AT + 31 * MINUTE : LOGIN_AT
    );
    expect(saved.user.profile.roles).toEqual(userInfo === 'matching' ? ['user'] : ['admin']);
    if (userInfo !== 'matching') {
      expect(saved.oidcSession.retryAt).toBe(LOGIN_AT + 32 * MINUTE);
    }
  });
});

describe('active browsing renewal', () => {
  it('keeps parallel media reads authorized across two expiries without idle grants', async () => {
    let grants = 0;
    const h = await harness({
      grant: async () => ({
        access_token: 'access-' + ++grants + '-renewed',
        ...(grants === 1 ? { refresh_token: 'rotated' } : {}),
        expires_in: 300,
      }),
    });
    const { cookie, id } = await h.login();
    const key = 'sess:' + id;
    const session = await h.backend.get(key);
    session.tokens.expires_at = LOGIN_AT / 1000 + 300;
    await h.backend.set(key, session);
    const read = async () => {
      const responses = await Promise.all(
        [0, 1, 0, 1].map((replica, i) =>
          h.send('/api/v1/playback-sessions/current/resources/' + i, { cookie, replica })
        )
      );
      expect(responses.map((r) => r.status)).toEqual([206, 206, 206, 206]);
    };
    h.advance(4 * MINUTE - 1000);
    await read();
    expect(grants).toBe(0);
    h.advance(1000);
    for (let cycle = 1; cycle <= 2; cycle++) {
      await read();
      await vi.waitFor(async () =>
        expect((await h.backend.get(key)).tokens.access_token).toBe('access-' + cycle + '-renewed')
      );
      h.advance(MINUTE + 1000);
      await read();
      expect(grants).toBe(cycle);
      h.advance(3 * MINUTE - 1000);
    }
    expect(h.client.refreshTokenGrant.mock.calls.map((args) => args[1])).toEqual([
      'refresh-1',
      'rotated',
    ]);
    const saved = await h.backend.get(key);
    expect(saved.tokens.refresh_token).toBe('rotated');
    expect(saved.oidcSession.checkedAt).toBe(LOGIN_AT);
    h.advance(2 * MINUTE);
    expect(grants).toBe(2);
    // The idle session missed the early window. Resume on one replica.
    expect(
      (await h.send('/api/v1/playback-sessions/current/resources/next', { cookie, replica: 1 }))
        .status
    ).toBe(206);
    expect(h.client.refreshTokenGrant.mock.calls[2][1]).toBe('rotated');
  });

  it('finishes browsing before the profile check and coalesces across replicas', async () => {
    const release = deferred();
    const h = await harness({
      grant: async () => {
        await release.promise;
        return { access_token: 'new', refresh_token: 'rotated' };
      },
    });
    const { cookie, id } = await h.login();
    h.advance(29.5 * MINUTE);
    try {
      for (const replica of [0, 1])
        expect((await h.send('/api/v1/browse', { cookie, replica })).status).toBe(200);
      expect(h.client.refreshTokenGrant).toHaveBeenCalledTimes(1);
    } finally {
      release.resolve();
    }
    await vi.waitFor(async () =>
      expect((await h.backend.get('sess:' + id)).tokens.refresh_token).toBe('rotated')
    );
    h.advance(MINUTE);
    expect((await h.send('/owner', { cookie })).status).toBe(200);
    expect(h.client.fetchUserInfo).toHaveBeenCalledTimes(1);
    expect(h.client.refreshTokenGrant).toHaveBeenCalledTimes(1);
  });

  it('only renews near expiry and leaves a fresh profile deadline intact', async () => {
    const h = await harness();
    const { cookie, id } = await h.login();
    const key = 'sess:' + id;
    const session = await h.backend.get(key);
    session.tokens.expires_at = (LOGIN_AT + 5 * MINUTE) / 1000;
    await h.backend.set(key, session);
    await h.send('/api/v1/browse', { cookie });
    expect(h.backend.setIfAbsent).not.toHaveBeenCalled();
    h.advance(4.5 * MINUTE);
    await h.send('/api/v1/browse', { cookie });
    await vi.waitFor(async () =>
      expect((await h.backend.get(key)).tokens.refresh_token).toBe('rotated-refresh-1')
    );
    expect(h.client.fetchUserInfo).not.toHaveBeenCalled();
    expect((await h.backend.get(key)).oidcSession.checkedAt).toBe(LOGIN_AT);
  });

  it('keeps the original deadline after an early provider failure', async () => {
    const h = await harness();
    const { cookie, id } = await h.login();
    h.client.refreshTokenGrant.mockRejectedValueOnce(new Error('offline'));
    h.advance(29.5 * MINUTE);
    await h.send('/api/v1/browse', { cookie });
    await vi.waitFor(() => expect(h.client.refreshTokenGrant).toHaveBeenCalledTimes(1));
    h.advance(0.5 * MINUTE);
    expect((await h.send('/owner', { cookie })).status).toBe(200);
    expect(h.client.refreshTokenGrant).toHaveBeenCalledTimes(2);
    expect((await h.backend.get('sess:' + id)).oidcSession.checkedAt).toBe(LOGIN_AT + 30 * MINUTE);
  });

  it('cannot resurrect a session signed out while early UserInfo is pending', async () => {
    const entered = deferred();
    const release = deferred();
    const h = await harness({
      userInfo: async () => {
        entered.resolve();
        await release.promise;
        return { sub: 'subject-1' };
      },
    });
    const { cookie, id } = await h.login();
    h.advance(29.5 * MINUTE);
    await h.send('/api/v1/browse', { cookie });
    await entered.promise;
    const save = vi.spyOn(h.backend, 'setSessionIfGeneration');
    try {
      expect((await h.send('/auth/logout', { cookie, method: 'POST', replica: 1 })).status).toBe(
        204
      );
    } finally {
      release.resolve();
    }
    await vi.waitFor(() => expect(save).toHaveBeenCalled());
    expect(h.backend.records.has('sess:' + id)).toBe(false);
    expect((await h.send('/owner', { cookie })).status).toBe(401);
  });

  it('ends the stored session on an early invalid grant', async () => {
    const h = await harness({
      grant: async () => {
        throw Object.assign(new Error('rejected'), { error: 'invalid_grant' });
      },
    });
    const { cookie, id } = await h.login();
    h.advance(29.5 * MINUTE);
    await h.send('/api/v1/browse', { cookie });
    await vi.waitFor(() => expect(h.backend.records.has('sess:' + id)).toBe(false));
  });
});
