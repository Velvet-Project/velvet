// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import session from 'express-session';
import { afterEach, describe, expect, it } from 'vitest';

import { API_BUDGETS, clientCredentialDigest, createApiRateLimiter } from '../api-admission.js';

// The default API budgets against a native app's sign-in: the burst one app sends in its first
// seconds, the same from several devices behind one address (a household, an office, a proxy), and
// floods that must still be stopped. Web trusts 127.0.0.1 here, so X-Forwarded-For names the
// client address a request comes from.

const servers = [];
afterEach(async () => {
  await Promise.all(
    servers.splice(0).map(
      (server) =>
        new Promise((resolve) => {
          server.closeAllConnections();
          server.close(resolve);
        })
    )
  );
});

const start = async (limiter = createApiRateLimiter({ trustedProxies: '127.0.0.1/32' })) => {
  const app = express();
  app.use(limiter);
  app.use((req, res) => res.sendStatus(200));
  const server = http.createServer(app);
  servers.push(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const origin = `http://127.0.0.1:${server.address().port}`;
  return ({ path, method = 'GET', token = '', address = '198.51.100.7', headers = {} }) =>
    fetch(origin + path, {
      method,
      headers: {
        'x-forwarded-for': address,
        'velvet-api-version': 'v1',
        ...(token ? { authorization: `Bearer ${token}` } : {}),
        ...headers,
      },
    });
};

const LIBRARY = '/api/v1/libraries/library-1';
// What one native app asked for in the first seconds after sign-in, read from a server's request
// log: Home, Scenes, Collection, settings, account state and their retries.
const STARTUP = [
  ...Array(3).fill('/api/v1/client-policy'),
  ...Array(2).fill('/api/v1/system/info'),
  ...Array(2).fill('/api/v1/libraries'),
  '/api/v1/user-data',
  ...Array(3).fill(`${LIBRARY}/entity-directory`),
  ...Array(4).fill(`${LIBRARY}/scenes?sort=-createdAt`),
  ...Array(2).fill(`${LIBRARY}/recommendations`),
  ...Array(3).fill(`${LIBRARY}/account-recommendations`),
  ...Array(4).fill('/api/v1/user-settings/home'),
  ...Array(2).fill('/api/v1/account/personalization-pin'),
  ...Array(2).fill('/api/v1/account/recommendation-feedback'),
  `${LIBRARY}/favorites`,
  `${LIBRARY}/continue`,
  ...Array(4).fill('/api/v1/favorites/scene'),
  '/api/v1/history',
  '/api/v1/clips',
  '/api/v1/playlists',
].map((path) => ({ path }));
const POSTS = Array(6).fill({ path: '/api/v1/account-sync/read', method: 'POST' });
// Home's rows and the first Scenes page: cover thumbnails, performer portraits, studio marks.
const THUMBNAILS = Array.from({ length: 160 }, (_, index) => ({
  path: `${LIBRARY}/generated-assets/asset-${index}/content`,
}));
const signIn = [...STARTUP, ...POSTS, ...THUMBNAILS];

// Sends requests the way an app does, many at a time.
const burst = async (send, requests, concurrency = 32) => {
  const statuses = [];
  for (let index = 0; index < requests.length; index += concurrency) {
    const batch = requests.slice(index, index + concurrency);
    const responses = await Promise.all(batch.map(send));
    for (const response of responses) {
      statuses.push(response.status);
      await response.arrayBuffer();
    }
  }
  return statuses;
};
const count = (statuses, status) => statuses.filter((value) => value === status).length;

describe('API admission at sign-in', () => {
  it("admits one signed-in app's whole startup burst", async () => {
    const send = await start();
    const statuses = await burst((request) => send({ ...request, token: 'phone' }), signIn);
    expect(count(statuses, 429)).toBe(0);
    expect(statuses).toHaveLength(signIn.length);
  });

  it('admits three devices signing in together behind one address, then a relaunch', async () => {
    const send = await start();
    const devices = ['phone', 'fold', 'tv'];
    const all = await Promise.all(
      devices.map((token) => burst((request) => send({ ...request, token }), signIn))
    );
    expect(all.map((statuses) => count(statuses, 429))).toEqual([0, 0, 0]);
    // A relaunch signs in again within the same minute.
    const relaunch = await burst((request) => send({ ...request, token: 'fold' }), signIn);
    expect(count(relaunch, 429)).toBe(0);
  });

  it("does not charge one client's flood to its neighbors at the same address", async () => {
    const send = await start();
    const flood = Array(API_BUDGETS.browse.client + 20).fill({ path: `${LIBRARY}/scenes` });
    const statuses = await burst((request) => send({ ...request, token: 'scraper' }), flood);
    expect(count(statuses, 200)).toBe(API_BUDGETS.browse.client);
    const neighbor = await burst((request) => send({ ...request, token: 'tv' }), signIn);
    expect(count(neighbor, 429)).toBe(0);
  });
});

// A minute of one viewer who jumps about a scene without pause, as measured with one-second pieces:
// WebKit loads about 100 of them ahead after each jump. One refused piece stops the player for good.
const JUMPING = 4000;
const pieces = (length, session) =>
  Array.from({ length }, (_, index) => ({
    path: `/api/v1/playback-sessions/${session}/resources/piece-${index}`,
  }));

describe('API admission of video pieces', { timeout: 30_000 }, () => {
  it('admits a viewer who jumps about without pause', async () => {
    const send = await start();
    const statuses = await burst(
      (request) => send({ ...request, token: 'tv' }),
      [{ path: '/api/v1/playback-sessions/session-1/master.m3u8' }, ...pieces(JUMPING, 'session-1')]
    );
    expect(count(statuses, 200)).toBe(JUMPING + 1);
  });

  it('admits several such viewers behind one address', async () => {
    const send = await start();
    const all = await Promise.all(
      ['tv', 'phone', 'tablet', 'laptop'].map((token) =>
        burst((request) => send({ ...request, token }), pieces(JUMPING, token))
      )
    );
    expect(all.map((statuses) => count(statuses, 429))).toEqual([0, 0, 0, 0]);
  });

  it('refuses a flood, which spends no other budget', async () => {
    const send = await start();
    const { client } = API_BUDGETS.fragments;
    const statuses = await burst(
      (request) => send({ ...request, token: 'x' }),
      pieces(client + 20, 'session-1')
    );
    expect(count(statuses, 200)).toBe(client);
    expect(statuses.at(-1)).toBe(429);
    // Neither a new play nor a neighbor's pieces pay for it.
    const plan = { path: '/api/v1/scenes/scene-1/playback-plans', method: 'POST' };
    expect((await send({ ...plan, token: 'x' })).status).toBe(200);
    const [neighbor] = await burst(
      (request) => send({ ...request, token: 'tv' }),
      pieces(1, 'session-2')
    );
    expect(neighbor).toBe(200);
  });

  it('caps pieces from an address that rotates credentials', async () => {
    const fragments = { client: 40, address: 100 };
    const send = await start(
      createApiRateLimiter({ trustedProxies: '127.0.0.1/32', budgets: { fragments } })
    );
    const flood = pieces(120, 'session-1').map((request, index) => ({
      ...request,
      token: `forged-${index}`,
    }));
    expect(count(await burst(send, flood), 200)).toBe(fragments.address);
  });
});

describe('API admission still stops floods', () => {
  it('stops one client at its browse budget with Retry-After and an API error', async () => {
    const send = await start();
    const flood = Array(API_BUDGETS.browse.client).fill({ path: `${LIBRARY}/scenes` });
    expect(count(await burst((request) => send({ ...request, token: 'x' }), flood), 200)).toBe(
      flood.length
    );
    const refused = await send({ path: `${LIBRARY}/scenes`, token: 'x' });
    expect(refused.status).toBe(429);
    const retryAfter = Number(refused.headers.get('retry-after'));
    expect(retryAfter).toBeGreaterThan(0);
    expect(retryAfter).toBeLessThanOrEqual(60);
    expect(refused.headers.get('cache-control')).toBe('no-store');
    await expect(refused.json()).resolves.toMatchObject({
      error: { code: 'rate_limited', message: expect.any(String) },
    });
  });

  it('stops one client at its media budget, and media never spends the browse budget', async () => {
    const send = await start();
    const thumbnails = Array.from({ length: API_BUDGETS.media.client + 1 }, (_, index) => ({
      path: `${LIBRARY}/generated-assets/asset-${index}/content`,
    }));
    const statuses = await burst((request) => send({ ...request, token: 'grid' }), thumbnails);
    expect(count(statuses, 200)).toBe(API_BUDGETS.media.client);
    expect(statuses.at(-1)).toBe(429);
    expect((await send({ path: `${LIBRARY}/scenes`, token: 'grid' })).status).toBe(200);
  });

  it('caps an address that rotates credentials at its ceiling', async () => {
    const send = await start();
    const flood = Array.from({ length: API_BUDGETS.browse.address + 1 }, (_, index) => ({
      path: `${LIBRARY}/scenes`,
      token: `forged-${index}`,
    }));
    const statuses = await burst(send, flood, 64);
    expect(count(statuses, 200)).toBe(API_BUDGETS.browse.address);
    expect(statuses.at(-1)).toBe(429);
    // Another address keeps its own budgets.
    expect(
      (await send({ path: `${LIBRARY}/scenes`, token: 'home', address: '203.0.113.9' })).status
    ).toBe(200);
  });

  it('keeps anonymous requests from one address in one bucket', async () => {
    const send = await start();
    const flood = Array(API_BUDGETS.browse.client + 1).fill({ path: '/api/v1/system/info' });
    const statuses = await burst(send, flood);
    expect(count(statuses, 200)).toBe(API_BUDGETS.browse.client);
    expect(statuses.at(-1)).toBe(429);
  });
});

describe('API admission buckets', () => {
  it('gives each signed-in browser session behind one address its own budget', async () => {
    const app = express();
    app.use(
      session({ secret: 'test-only-session-secret', resave: false, saveUninitialized: false })
    );
    app.post('/login', (req, res) => {
      req.session.user = { id: 'viewer' };
      res.sendStatus(204);
    });
    app.use(createApiRateLimiter({ budgets: { browse: { client: 2, address: 10 } } }));
    app.use((req, res) => res.sendStatus(200));
    const server = http.createServer(app);
    servers.push(server);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const origin = `http://127.0.0.1:${server.address().port}`;
    const signIn = async () =>
      (await fetch(`${origin}/login`, { method: 'POST' })).headers.get('set-cookie').split(';')[0];
    const [first, second] = [await signIn(), await signIn()];
    const read = (cookie) =>
      fetch(`${origin}${LIBRARY}/scenes`, { headers: { cookie } }).then((r) => r.status);
    expect([await read(first), await read(first), await read(first)]).toEqual([200, 200, 429]);
    expect([await read(second), await read(second)]).toEqual([200, 200]);
    // A session that is not signed in has no bucket of its own.
    expect(clientCredentialDigest({ headers: {}, session: {}, sessionID: 'a' })).toBe('');
  });

  it('adds no client buckets and charges no client once the address ceiling is spent', async () => {
    const limiter = createApiRateLimiter({
      trustedProxies: '127.0.0.1/32',
      budgets: { browse: { client: 5, address: 10 } },
    });
    const send = await start(limiter);
    const flood = Array.from({ length: 30 }, (_, index) => ({
      path: `${LIBRARY}/scenes`,
      token: `forged-${index}`,
    }));
    const statuses = await burst(send, flood, 1);
    expect(count(statuses, 200)).toBe(10);
    const { perClient } = limiter.classes.browse;
    const bucket = (token) => ({
      headers: { authorization: `Bearer ${token}`, 'x-forwarded-for': '198.51.100.7' },
      socket: { remoteAddress: '127.0.0.1' },
    });
    expect(await perClient.hitsFor(bucket('forged-9'))).toBe(1);
    // Refused at the ceiling: never counted in a client bucket.
    expect(await perClient.hitsFor(bucket('forged-10'))).toBe(0);
    expect(await perClient.hitsFor(bucket('forged-29'))).toBe(0);
    const refused = await send({ path: `${LIBRARY}/scenes`, token: 'tv' });
    expect(refused.status).toBe(429);
    expect(Number(refused.headers.get('retry-after'))).toBeGreaterThan(0);
    expect(await perClient.hitsFor(bucket('tv'))).toBe(0);
  });

  it("reports the client's own budget in its RateLimit headers", async () => {
    const send = await start();
    const response = await send({ path: `${LIBRARY}/scenes`, token: 'phone' });
    expect(response.status).toBe(200);
    expect(response.headers.get('ratelimit-limit')).toBe(String(API_BUDGETS.browse.client));
    expect(response.headers.get('ratelimit-remaining')).toBe(String(API_BUDGETS.browse.client - 1));
  });
});
