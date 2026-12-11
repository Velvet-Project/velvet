// @vitest-environment node
import express from 'express';
import session from 'express-session';
import { afterEach, describe, expect, it, vi } from 'vitest';
import {
  createAdministratorAuth,
  administratorLoginHandler,
  administratorSessionMiddleware,
} from '../administrator-auth.js';
import { createCrossSiteRequestGuard } from '../cross-site-request-guard.js';
import { sessionUserWithAccountPin } from '../account-pin.js';
import KeyValueSessionStore from '../session-store.js';
import { sessionBackend } from './helpers/session-backend.js';

const servers = [];
afterEach(async () => {
  for (const server of servers.splice(0)) {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  }
});
async function listen(app) {
  const server = app.listen(0, '127.0.0.1');
  servers.push(server);
  await new Promise((resolve) => server.once('listening', resolve));
  return `http://127.0.0.1:${server.address().port}`;
}
async function fixture() {
  const requests = [];
  let sessionStatus = 200;
  const upstream = express();
  upstream.use(express.json());
  upstream.use((req, _res, next) => {
    requests.push({
      path: req.path,
      method: req.method,
      body: req.body,
      authorization: req.headers.authorization,
    });
    next();
  });
  upstream.post('/api/v1/auth/administrator', (req, res) => {
    if (req.body.password !== 'fixture-password') return res.sendStatus(401);
    res.json({
      accessToken: 'velvet_admin_fixture',
      issuer: 'urn:velvet:administrator',
      subject: 'administrator',
      roles: ['admin'],
      username: req.body.username,
      accountPin: 'owner-pin',
      expiresAt: new Date(Date.now() + 3600000).toISOString(),
    });
  });
  upstream.get('/api/v1/auth/administrator/session', (_req, res) => res.sendStatus(sessionStatus));
  upstream.delete('/api/v1/auth/administrator/session', (_req, res) => res.sendStatus(204));
  const core = createAdministratorAuth({ baseUrl: await listen(upstream) });
  const backend = sessionBackend();
  backend.getStrict = backend.get;
  const app = express();
  app.use(
    session({
      store: new KeyValueSessionStore({ store: backend }),
      secret: 'fixture-session-secret-for-tests',
      resave: false,
      saveUninitialized: false,
      cookie: { httpOnly: true, sameSite: 'lax' },
    })
  );
  app.use(administratorSessionMiddleware({ core }));
  app.post(
    '/auth/administrator',
    createCrossSiteRequestGuard({ requireSessionCookie: false }),
    express.json({ limit: '8kb' }),
    administratorLoginHandler({ core })
  );
  app.get('/auth/user', (req, res) =>
    res.json({ user: sessionUserWithAccountPin(req.session.user, req.session) || null })
  );
  const origin = await listen(app);
  const login = (password = 'fixture-password', headers = {}) =>
    fetch(`${origin}/auth/administrator`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...headers },
      body: JSON.stringify({ username: 'owner', password }),
    });
  return {
    origin,
    login,
    requests,
    backend,
    setSessionStatus: (value) => {
      sessionStatus = value;
    },
  };
}

describe('administrator browser session', () => {
  it('keeps Core credentials in the fenced session and retires browser authority when Core revokes it', async () => {
    const f = await fixture();
    const denied = await f.login('wrong');
    expect(denied.status).toBe(401);
    expect(denied.headers.get('set-cookie')).toBeNull();
    const signedIn = await f.login();
    expect(await signedIn.json()).toEqual({ authenticated: true });
    const cookie = signedIn.headers.get('set-cookie');
    expect(cookie).toContain('HttpOnly');
    expect(cookie).toContain('SameSite=Lax');
    expect(cookie).not.toContain('velvet_admin_fixture');
    const headers = { Cookie: cookie.split(';')[0] };
    let response = await fetch(`${f.origin}/auth/user`, { headers });
    expect(await response.json()).toMatchObject({
      user: {
        id: 'administrator',
        issuer: 'urn:velvet:administrator',
        accountPin: 'owner-pin',
        profile: { roles: ['admin'] },
      },
    });
    expect(f.requests.at(-1).authorization).toBe('Bearer velvet_admin_fixture');
    f.setSessionStatus(503);
    response = await fetch(`${f.origin}/auth/user`, { headers });
    expect(response.status).toBe(503);
    f.setSessionStatus(401);
    response = await fetch(`${f.origin}/auth/user`, { headers });
    expect(await response.json()).toEqual({ user: null });
    expect(response.headers.get('x-velvet-session-expired')).toBe('true');
    expect((await fetch(`${f.origin}/auth/user`, { headers })).status).toBe(200);
  });

  it('rejects a cross-site login before sending credentials to Core, even without a cookie', async () => {
    const f = await fixture();
    const response = await f.login('fixture-password', {
      Origin: 'https://evil.example',
      'Sec-Fetch-Site': 'cross-site',
    });
    expect(response.status).toBe(403);
    expect(f.requests).toEqual([]);
  });

  it('revokes a new Core token when browser session persistence fails', async () => {
    const f = await fixture();
    vi.spyOn(f.backend, 'setSessionIfGeneration').mockRejectedValue(
      new Error('storage unavailable')
    );
    const response = await f.login();
    expect(response.status).toBe(503);
    expect(
      f.requests.some(
        (request) =>
          request.method === 'DELETE' && request.authorization === 'Bearer velvet_admin_fixture'
      )
    ).toBe(true);
  });
});
