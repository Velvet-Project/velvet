// @vitest-environment node
import fs from 'node:fs';
import vm from 'node:vm';
import express from 'express';
import { describe, expect, it, vi } from 'vitest';
import { consumeOidcLoginState, rememberOidcLoginState } from '../oidc-state.js';
import { sanitizeAuthReturnTo } from '../auth-redirect.js';
import { resolveOidcSessionSettings } from '../oidc-session-settings.js';
import { SESSION_COOKIE_NAME, sessionCookieClearOptions } from '../browser-session.js';
import { createCrossSiteRequestGuard } from '../cross-site-request-guard.js';

const source = fs.readFileSync(new URL('../server.js', import.meta.url), 'utf8');

async function requestRoute(
  route,
  { user, env = {}, destroyError = null, method = 'GET', headers = {} } = {}
) {
  const app = express();
  app.set('trust proxy', 1);
  // The same guard server.js mounts ahead of every route.
  app.use(
    createCrossSiteRequestGuard({
      cookieName: SESSION_COOKIE_NAME,
      publicUrl: 'https://velvet.example',
    })
  );
  const session = {
    ...(user ? { user } : {}),
    save: (done) => done(),
    destroy: vi.fn((done) => done(destroyError)),
  };
  app.use((req, _res, next) => {
    req.session = session;
    next();
  });
  const oidcClient = {
    authority: 'https://identity.example/',
    clientId: 'fixture',
    clientSecret: 'fixture',
    redirectUri: 'https://velvet.example/auth/callback',
    discovery: async () => ({}),
    randomState: () => 'test-state',
    randomNonce: () => 'test-nonce',
    buildAuthorizationUrl: (_config, params) =>
      new URL(`https://identity.example/authorize?${new URLSearchParams(params)}`),
    buildEndSessionUrl: vi.fn(() => new URL('https://identity.example/logout')),
  };
  const start = source.indexOf(`app.${method.toLowerCase()}('${route}'`);
  const end = source.indexOf(
    route === '/auth/login' ? "app.get('/auth/callback'" : '// Backchannel logout endpoint',
    start
  );
  expect(start).toBeGreaterThan(-1);
  expect(end).toBeGreaterThan(start);
  vm.runInNewContext(source.slice(start, end), {
    app,
    AUTH_DISABLED: false,
    administratorAvailable: false,
    USE_BACKCHANNEL_LOGOUT: false,
    oidcClient,
    OIDC_SCOPE: resolveOidcSessionSettings(env).scope,
    authRateLimiter: (_req, _res, next) => next(),
    rememberOidcLoginState,
    sanitizeAuthReturnTo,
    SESSION_COOKIE_NAME,
    sessionCookieClearOptions,
    URL,
    process: { env: { PUBLIC_URL: 'https://velvet.example' } },
    logger: { error: vi.fn() },
  });
  const server = app.listen(0, '127.0.0.1');
  await new Promise((resolve) => server.once('listening', resolve));
  try {
    const response = await fetch(`http://127.0.0.1:${server.address().port}${route}`, {
      method,
      headers,
      redirect: 'manual',
    });
    await response.arrayBuffer();
    return {
      status: response.status,
      location: response.headers.get('location'),
      setCookie: response.headers.get('set-cookie'),
      referrerPolicy: response.headers.get('referrer-policy'),
      session,
      oidcClient,
    };
  } finally {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  }
}

describe('browser OIDC session lifetime', () => {
  it('requests refresh permission in the login authorization redirect', async () => {
    const { status, location, referrerPolicy } = await requestRoute('/auth/login');
    expect(status).toBe(302);
    expect(referrerPolicy).toBe('no-referrer');
    expect(new URL(location).searchParams.get('scope').split(' ')).toEqual([
      'openid',
      'profile',
      'email',
      'groups',
      'offline_access',
    ]);
  });

  it('omits offline_access from the login redirect when it is disabled for the provider', async () => {
    const { location } = await requestRoute('/auth/login', {
      env: { VELVET_OIDC_OFFLINE_ACCESS: 'false' },
    });
    expect(new URL(location).searchParams.get('scope')).toBe('openid profile email groups');
  });

  it('ends only the local session when automatic expiry has already removed the user', async () => {
    const { status, location, session, oidcClient } = await requestRoute('/auth/logout', {
      method: 'POST',
    });
    expect(status).toBe(303);
    expect(location).toBe('/');
    expect(session.destroy).toHaveBeenCalledOnce();
    expect(oidcClient.buildEndSessionUrl).not.toHaveBeenCalled();
  });

  it('preserves provider logout for an explicit sign-out from an authenticated session', async () => {
    const { location, referrerPolicy, session } = await requestRoute('/auth/logout', {
      method: 'POST',
      user: { id: 'viewer' },
    });
    expect(location).toBe('https://identity.example/logout');
    expect(referrerPolicy).toBe('no-referrer');
    expect(session.destroy).toHaveBeenCalledOnce();
  });

  it('reports a failed sign-out when the session store cannot destroy the session', async () => {
    const { status, location, setCookie } = await requestRoute('/auth/logout', {
      method: 'POST',
      user: { id: 'viewer' },
      destroyError: new Error('Session store unavailable: could not destroy the session'),
    });
    expect(status).toBe(503);
    expect(location).toBeNull();
    // No redirect to the provider's logout, and this browser still drops its cookie.
    expect(setCookie).toMatch(/^velvet\.session=;/);
  });

  it('clears the cookie on a failed sign-out with the attributes it was set with', async () => {
    const failedSignOut = (headers) =>
      requestRoute('/auth/logout', {
        method: 'POST',
        user: { id: 'viewer' },
        destroyError: new Error('Session store unavailable'),
        headers,
      });
    const attributes = (setCookie) =>
      setCookie
        .split(';')
        .slice(1)
        .map((part) => part.trim().split('=')[0].toLowerCase())
        .sort();

    // Behind the HTTPS proxy the cookie was Secure, and a browser only deletes a Secure cookie
    // when the clearing Set-Cookie is Secure too.
    const https = await failedSignOut({ 'X-Forwarded-Proto': 'https' });
    expect(attributes(https.setCookie)).toEqual([
      'expires',
      'httponly',
      'path',
      'samesite',
      'secure',
    ]);
    expect(https.setCookie).toContain('Path=/');
    expect(https.setCookie).toContain('SameSite=Lax');

    const http = await failedSignOut({});
    expect(attributes(http.setCookie)).toEqual(['expires', 'httponly', 'path', 'samesite']);
  });
});

describe('browser sign-out request forgery', () => {
  it('rejects a cross-site sign-out POST and keeps the session', async () => {
    const { status, session } = await requestRoute('/auth/logout', {
      method: 'POST',
      user: { id: 'viewer' },
      headers: {
        Cookie: `${SESSION_COOKIE_NAME}=s%3Afixture`,
        Origin: 'https://attacker.example',
        'Sec-Fetch-Site': 'cross-site',
      },
    });
    expect(status).toBe(403);
    expect(session.destroy).not.toHaveBeenCalled();
  });

  it('signs out from a same-origin form POST', async () => {
    const { status, session } = await requestRoute('/auth/logout', {
      method: 'POST',
      user: { id: 'viewer' },
      headers: {
        Cookie: `${SESSION_COOKIE_NAME}=s%3Afixture`,
        Origin: 'https://velvet.example',
        'Sec-Fetch-Site': 'same-origin',
      },
    });
    expect(status).toBe(303);
    expect(session.destroy).toHaveBeenCalledOnce();
  });

  it('never signs out on a GET, so links and images cannot end a session', async () => {
    const { status, session } = await requestRoute('/auth/logout', {
      method: 'GET',
      user: { id: 'viewer' },
    });
    expect(status).toBe(405);
    expect(session.destroy).not.toHaveBeenCalled();
  });
});

describe('browser OIDC sign-in', () => {
  it('records the issuer that qualifies the subject in the session user', async () => {
    const app = express();
    const session = { regenerate: (done) => done() };
    rememberOidcLoginState(session, { state: 'state-1', nonce: 'nonce-1', returnTo: '/' });
    app.use((req, _res, next) => {
      req.session = session;
      next();
    });
    const oidcClient = {
      authority: 'https://identity.example/',
      clientId: 'fixture',
      clientSecret: 'fixture',
      redirectUri: 'https://velvet.example/auth/callback',
      discovery: async () => ({
        serverMetadata: () => ({ issuer: 'https://identity.example/realm' }),
      }),
      authorizationCodeGrant: async () => ({ access_token: 'access', id_token: undefined }),
      fetchUserInfo: async () => ({ sub: 'viewer-sub', email: 'v@example.com', name: 'Viewer' }),
    };
    const start = source.indexOf("app.get('/auth/callback'");
    const end = source.indexOf("app.post('/auth/logout'", start);
    expect(start).toBeGreaterThan(-1);
    expect(end).toBeGreaterThan(start);
    vm.runInNewContext(source.slice(start, end), {
      app,
      AUTH_DISABLED: false,
      administratorAvailable: false,
      oidcClient,
      authRateLimiter: (_req, _res, next) => next(),
      consumeOidcLoginState,
      readIdTokenSessionClaims: () => ({ sub: null, sid: null }),
      extractSessionPermissions: () => [],
      oidcSessionRenewal: { beginSession: () => {} },
      sanitizeAuthReturnTo,
      URL,
      Promise,
      process: { env: { PUBLIC_URL: 'https://velvet.example' } },
      logger: { error: vi.fn() },
    });
    const server = app.listen(0, '127.0.0.1');
    await new Promise((resolve) => server.once('listening', resolve));
    try {
      const response = await fetch(
        `http://127.0.0.1:${server.address().port}/auth/callback?code=c&state=state-1`,
        { redirect: 'manual' }
      );
      await response.arrayBuffer();
      expect(response.status).toBe(302);
    } finally {
      server.closeAllConnections();
      await new Promise((resolve) => server.close(resolve));
    }
    expect(session.user).toMatchObject({
      id: 'viewer-sub',
      issuer: 'https://identity.example/realm',
    });
  });
});
