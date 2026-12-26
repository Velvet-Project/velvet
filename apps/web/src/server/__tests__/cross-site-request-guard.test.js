// @vitest-environment node
import fs from 'node:fs';
import http from 'node:http';
import express from 'express';
import helmet from 'helmet';
import { afterAll, beforeAll, describe, expect, it, vi } from 'vitest';

import { createCrossSiteRequestGuard } from '../cross-site-request-guard.js';
import { buildHelmetOptions } from '../server-security.js';

const COOKIE = 'velvet.session=s%3Afixture';
const handled = vi.fn();

function buildApp({ requireSessionCookie = true } = {}) {
  const app = express();
  app.set('trust proxy', 1);
  app.use(
    createCrossSiteRequestGuard({
      cookieName: 'velvet.session',
      allowedOrigins: ['https://partner.example'],
      publicUrl: 'https://velvet.example',
      requireSessionCookie,
      isExempt: (req) => req.path.startsWith('/jellyfin/'),
    })
  );
  app.all('/{*splat}', (req, res) => {
    handled(req.method, req.path);
    res.json({ ok: true });
  });
  return app;
}

async function listen(app) {
  const server = app.listen(0, '127.0.0.1');
  await new Promise((resolve) => server.once('listening', resolve));
  return server;
}

// node:http (not fetch) so Host, Origin and Sec-Fetch-* can be set exactly as a browser or a
// reverse proxy would send them.
function send(server, { method = 'POST', path = '/api/cache/clear', headers = {} } = {}) {
  return new Promise((resolve, reject) => {
    const request = http.request(
      { host: '127.0.0.1', port: server.address().port, method, path, headers },
      (response) => {
        let body = '';
        response.on('data', (chunk) => (body += chunk));
        response.on('end', () => resolve({ status: response.statusCode, body }));
      }
    );
    request.on('error', reject);
    request.end();
  });
}

describe('cross-site request guard', () => {
  let server;
  beforeAll(async () => {
    server = await listen(buildApp());
  });
  afterAll(async () => {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  });

  const browser = (origin, site, extra = {}) => ({
    Host: 'velvet.local:3000',
    Cookie: COOKIE,
    ...(origin ? { Origin: origin } : {}),
    ...(site ? { 'Sec-Fetch-Site': site } : {}),
    ...extra,
  });

  it('allows a same-origin mutation', async () => {
    const { status } = await send(server, {
      headers: browser('http://velvet.local:3000', 'same-origin'),
    });
    expect(status).toBe(200);
  });

  it('computes same-origin from the trusted proxy protocol and host', async () => {
    const { status } = await send(server, {
      headers: browser('https://velvet.local:3000', 'same-origin', {
        'X-Forwarded-Proto': 'https',
      }),
    });
    expect(status).toBe(200);
  });

  it('allows the PUBLIC_URL origin when the proxy rewrites Host', async () => {
    const { status } = await send(server, {
      headers: browser('https://velvet.example', 'same-origin', { Host: 'web:3000' }),
    });
    expect(status).toBe(200);
  });

  it('allows an ALLOWED_ORIGINS origin even though the browser marks it cross-site', async () => {
    const { status } = await send(server, {
      headers: browser('https://partner.example', 'cross-site'),
    });
    expect(status).toBe(200);
  });

  it('rejects a cross-site mutation with a JSON error and does not run the route', async () => {
    handled.mockClear();
    const { status, body } = await send(server, {
      headers: browser('https://attacker.example', 'cross-site'),
    });
    expect(status).toBe(403);
    expect(JSON.parse(body)).toEqual({
      error: 'Cross-site request rejected',
      code: 'cross_site_request_rejected',
    });
    expect(handled).not.toHaveBeenCalled();
  });

  it('rejects Sec-Fetch-Site: cross-site even without an Origin header', async () => {
    const { status } = await send(server, { headers: browser(null, 'cross-site') });
    expect(status).toBe(403);
  });

  it('rejects a sibling same-site origin that is not allowlisted', async () => {
    const { status } = await send(server, {
      headers: browser('http://other.velvet.local:3000', 'same-site'),
    });
    expect(status).toBe(403);
  });

  it('rejects an opaque null origin', async () => {
    const { status } = await send(server, { headers: browser('null', null) });
    expect(status).toBe(403);
  });

  it('rejects a cross-site PUT, PATCH and DELETE too', async () => {
    for (const method of ['PUT', 'PATCH', 'DELETE']) {
      const { status } = await send(server, {
        method,
        path: '/api/v1/scenes/scene-1',
        headers: browser('https://attacker.example', 'cross-site'),
      });
      expect(status).toBe(403);
    }
  });

  it('allows a mutation with neither Origin nor Sec-Fetch-Site (non-browser clients)', async () => {
    const { status } = await send(server, { headers: browser(null, null) });
    expect(status).toBe(200);
  });

  it('does not inspect safe methods', async () => {
    const { status } = await send(server, {
      method: 'GET',
      headers: browser('https://attacker.example', 'cross-site'),
    });
    expect(status).toBe(200);
  });

  it('ignores requests that carry no session cookie', async () => {
    const { status } = await send(server, {
      headers: { Host: 'velvet.local:3000', Origin: 'https://attacker.example' },
    });
    expect(status).toBe(200);
  });

  it('exempts token-authenticated requests (Authorization header)', async () => {
    const { status } = await send(server, {
      headers: browser('https://attacker.example', 'cross-site', {
        Authorization: 'Bearer device-token',
      }),
    });
    expect(status).toBe(200);
  });

  it('exempts protocol routes that authenticate with their own device credentials', async () => {
    const { status } = await send(server, {
      path: '/jellyfin/Sessions/Playing',
      headers: browser('https://attacker.example', 'cross-site'),
    });
    expect(status).toBe(200);
  });
});

describe('cross-site request guard with authentication disabled', () => {
  it('guards mutations without a session cookie, since every caller is the admin', async () => {
    const server = await listen(buildApp({ requireSessionCookie: false }));
    try {
      const rejected = await send(server, {
        headers: { Host: 'velvet.local:3000', Origin: 'https://attacker.example' },
      });
      expect(rejected.status).toBe(403);
      const allowed = await send(server, {
        headers: { Host: 'velvet.local:3000', Origin: 'http://velvet.local:3000' },
      });
      expect(allowed.status).toBe(200);
    } finally {
      server.closeAllConnections();
      await new Promise((resolve) => server.close(resolve));
    }
  });
});

// The Origin a browser sends with a form POST (Fetch, "append a request Origin header"): unlike
// fetch(), a form submission is a navigation, and the page's own Referrer-Policy can hide it.
function formOrigin(referrerPolicy, page, target) {
  const sameOrigin = new URL(page).origin === new URL(target).origin;
  const downgrade = page.startsWith('https:') && target.startsWith('http:');
  if (referrerPolicy === 'no-referrer') return 'null';
  if (referrerPolicy === 'same-origin') return sameOrigin ? new URL(page).origin : 'null';
  if (/^(strict-origin|no-referrer-when-downgrade)/.test(referrerPolicy) && downgrade)
    return 'null';
  return new URL(page).origin;
}

describe('sign-out form behind the headers the gateway sends', () => {
  let server;
  beforeAll(async () => {
    const app = express();
    app.set('trust proxy', 1);
    app.use(
      createCrossSiteRequestGuard({
        cookieName: 'velvet.session',
        publicUrl: 'https://velvet.example',
      })
    );
    app.post('/auth/logout', (_req, res) => res.redirect(303, '/'));
    app.use(
      helmet(
        buildHelmetOptions({
          nodeEnv: 'production',
          oidcAuthority: 'https://identity.example/',
        })
      )
    );
    app.get('/scenes', (_req, res) => res.send('<!doctype html>'));
    server = await listen(app);
  });
  afterAll(async () => {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  });

  const pagePolicy = async () => {
    const page = await fetch(`http://127.0.0.1:${server.address().port}/scenes`);
    return page.headers.get('referrer-policy');
  };
  const submit = (origin, headers) =>
    send(server, {
      path: '/auth/logout',
      headers: {
        Host: 'velvet.local:3000',
        Cookie: COOKIE,
        'Content-Type': 'application/x-www-form-urlencoded',
        Origin: origin,
        ...headers,
      },
    });

  it.each([
    ['plain HTTP, which has no Sec-Fetch headers', 'http://velvet.local:3000', {}],
    [
      'HTTPS behind a proxy',
      'https://velvet.local:3000',
      { 'X-Forwarded-Proto': 'https', 'Sec-Fetch-Site': 'same-origin' },
    ],
    [
      'PUBLIC_URL behind a proxy that rewrites Host',
      'https://velvet.example',
      { Host: 'web:3000', 'Sec-Fetch-Site': 'same-origin' },
    ],
  ])('signs out over %s', async (_name, page, headers) => {
    const origin = formOrigin(await pagePolicy(), page, `${page}/auth/logout`);
    expect(origin).toBe(page);
    expect((await submit(origin, headers)).status).toBe(303);
  });

  it('sends no referrer to another site', async () => {
    expect(['no-referrer', 'same-origin']).toContain(await pagePolicy());
  });

  it('still refuses a form on another site and a sandboxed page', async () => {
    const target = 'https://velvet.example/auth/logout';
    for (const [origin, site] of [
      [formOrigin('unsafe-url', 'https://attacker.example', target), 'cross-site'],
      [formOrigin('no-referrer', 'https://attacker.example', target), 'cross-site'],
      // A sandboxed page has an opaque origin, on plain HTTP without Sec-Fetch-Site.
      ['null', 'cross-site'],
      ['null', undefined],
    ]) {
      const { status } = await submit(origin, site ? { 'Sec-Fetch-Site': site } : {});
      expect(status, `${origin} ${site}`).toBe(403);
    }
  });
});

describe('cross-site request guard wiring in server.js', () => {
  const source = fs.readFileSync(new URL('../server.js', import.meta.url), 'utf8');
  const guardMount = source.indexOf('createCrossSiteRequestGuard({');
  const guardBlock = source.slice(guardMount, source.indexOf('\n);', guardMount));

  it('mounts right after the session middleware, ahead of every session-authenticated route', () => {
    expect(guardMount).toBeGreaterThan(source.indexOf('return sessionMiddleware(req, res, next)'));
    for (const route of [
      'registerUserDataPluginRoutes(pluginRuntime',
      "app.post('/auth/logout'",
      'createBrowserGatewayRoutes({',
      "app.post('/api/graphql'",
      "app.post('/api/cache/clear'",
      'app.use(createDeviceTokenRouter());',
    ]) {
      expect(source.indexOf(route), route).toBeGreaterThan(guardMount);
    }
  });

  it('trusts same-origin, PUBLIC_URL and ALLOWED_ORIGINS and guards auth-disabled mode', () => {
    expect(guardBlock).toContain('cookieName: SESSION_COOKIE_NAME');
    expect(guardBlock).toContain('allowedOrigins: ALLOWED_ORIGINS');
    expect(guardBlock).toContain("publicUrl: process.env.PUBLIC_URL || ''");
    expect(guardBlock).toContain('requireSessionCookie: !AUTH_DISABLED');
  });

  it('exempts only back-channel logout and the device-credential protocol adapters', () => {
    const match = guardBlock.match(/isExempt: \(req\) =>([\s\S]*)\}\)$/);
    expect(match).not.toBeNull();
    const isExempt = new Function(
      'JELLYFIN_ENABLED',
      'shouldDispatchToJellyfin',
      `return (req) => ${match[1].trim().replace(/,$/, '')};`
    )(true, (req) => req.path === '/Sessions/Playing');
    const exempt = (path) => isExempt({ path });
    expect(exempt('/auth/backchannel-logout')).toBe(true);
    expect(exempt('/jellyfin/Sessions/Playing')).toBe(true);
    expect(exempt('/emby/Items')).toBe(true);
    expect(exempt('/deovr')).toBe(true);
    expect(exempt('/deovr/video/scene-1')).toBe(true);
    expect(exempt('/heresphere')).toBe(true);
    expect(exempt('/heresphere/v/scene-1')).toBe(true);
    expect(exempt('/Sessions/Playing')).toBe(true);
    for (const path of [
      '/auth/logout',
      '/api/cache/clear',
      '/api/graphql',
      '/api/v1/scenes/scene-1',
      '/api/device-tokens',
      '/jellyfinx',
      '/herespherex',
    ]) {
      expect(exempt(path), path).toBe(false);
    }
  });
});
