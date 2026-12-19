// @vitest-environment node
import express from 'express';
import session from 'express-session';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createApiRateLimiter } from '../api-admission.js';
import { createDeviceIdentity } from '../device-identity.js';
import { createVelvetServerGateway } from '../velvet-server-gateway.js';
import { getSceneView } from '../../platform/velvet/catalogViewModels';
import { client } from '../../platform/velvet/generated/client.gen';
import { getCanonicalScene } from '../../platform/velvet/generated';
import { callVelvetSdk } from '../../platform/velvet/sdkTransport';
import { queryClient } from '../../platform/query/client';

const servers = [];
afterEach(async () => {
  queryClient.clear();
  client.setConfig({ baseUrl: 'http://localhost', headers: { cookie: null } });
  await Promise.all(
    servers.splice(0).map(
      (server) =>
        new Promise((resolve) => {
          server.close(resolve);
          server.closeAllConnections();
        })
    )
  );
});

async function gateway({
  browseMax = 2,
  mediaMax = 30,
  playbackMax = 30,
  upstreamFetch,
  cacheStore,
  accessToken = 'test-access-token',
} = {}) {
  const app = express();
  app.use(express.json());
  app.use(session({ secret: 'test-only-session-secret', resave: false, saveUninitialized: false }));
  // Session issuance stands in for the external OIDC callback, not request authorization.
  app.post('/login', (req, res) => {
    req.session.user = { id: 'viewer' };
    req.session.tokens = { access_token: accessToken };
    res.sendStatus(204);
  });
  const identity = createDeviceIdentity({});
  app.use(async (req, res, next) =>
    (await identity.resolveBrowser(req)).status === 'authenticated' ? next() : res.sendStatus(401)
  );
  app.use(createApiRateLimiter({ browseMax, mediaMax, playbackMax }));
  app.use(
    createVelvetServerGateway({
      origin: 'https://upstream.example',
      cacheStore,
      fetchImpl: async (request, options) => {
        if (request.headers.get('authorization') !== `Bearer ${accessToken}`) {
          return new Response('{}', { status: 401 });
        }
        if (upstreamFetch) return upstreamFetch(request, options);
        if (request.url.includes('forbidden-scene')) return new Response('{}', { status: 403 });
        if (request.method === 'HEAD') return new Response(null, { status: 200 });
        if (request.url.includes('/relationships/')) return Response.json({ items: [] });
        if (/\/scenes\/11111111-1111-1111-1111-111111111111$/.test(request.url)) {
          return Response.json({
            id: '11111111-1111-1111-1111-111111111111',
            library: { id: 'library-1' },
            title: 'Playable scene',
            editions: [],
          });
        }
        if (options.headers.range)
          return new Response('part', {
            status: 206,
            headers: { 'content-range': 'bytes 0-3/10' },
          });
        return Response.json({ ok: true });
      },
    })
  );
  const server = app.listen(0, '127.0.0.1');
  servers.push(server);
  await new Promise((resolve) => server.once('listening', resolve));
  const origin = `http://127.0.0.1:${server.address().port}`;
  const login = await fetch(`${origin}/login`, { method: 'POST' });
  const cookie = login.headers.get('set-cookie').split(';')[0];
  const request = (path, options = {}) =>
    fetch(origin + path, {
      ...options,
      headers: { cookie, ...options.headers },
    });
  request.origin = origin;
  request.cookie = cookie;
  return request;
}

describe('authenticated API admission', () => {
  it('serves catalog reads from Redis and invalidates them after a successful mutation', async () => {
    const values = new Map();
    const cacheStore = {
      get: vi.fn(async (key) => values.get(key) ?? null),
      set: vi.fn(async (key, value) => values.set(key, value)),
      incr: vi.fn(async (key) => {
        const next = Number(values.get(key) || 0) + 1;
        values.set(key, next);
        return next;
      }),
    };
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 20,
      cacheStore,
      upstreamFetch: async (upstreamRequest) => {
        if (upstreamRequest.method !== 'GET') return Response.json({ updated: true });
        upstreamReads += 1;
        await new Promise((resolve) => setTimeout(resolve, 10));
        return Response.json({ items: [{ id: `scene-${upstreamReads}` }] });
      },
    });
    const path = '/api/v1/libraries/library-1/scenes?sort=-releaseDate';

    const [first, concurrent] = await Promise.all([request(path), request(path)]);
    await expect(first.json()).resolves.toEqual({ items: [{ id: 'scene-1' }] });
    await expect(concurrent.json()).resolves.toEqual({ items: [{ id: 'scene-1' }] });
    expect(upstreamReads).toBe(1);

    await expect((await request(path)).json()).resolves.toEqual({
      items: [{ id: 'scene-1' }],
    });
    expect(upstreamReads).toBe(1);

    expect(
      (
        await request('/api/v1/scenes/scene-1', {
          method: 'PATCH',
          headers: { 'content-type': 'application/json' },
          body: JSON.stringify({ title: 'Updated scene' }),
        })
      ).status
    ).toBe(200);
    await expect((await request(path)).json()).resolves.toEqual({
      items: [{ id: 'scene-2' }],
    });
    expect(upstreamReads).toBe(2);
    expect(cacheStore.incr).toHaveBeenCalledTimes(1);
  });

  it('separates cached catalog reads by effective authorization', async () => {
    const values = new Map();
    const cacheStore = {
      get: vi.fn(async (key) => values.get(key) ?? null),
      set: vi.fn(async (key, value) => values.set(key, value)),
      incr: vi.fn(),
    };
    let upstreamReads = 0;
    const upstreamFetch = async (upstreamRequest) => {
      upstreamReads += 1;
      return Response.json({ authorization: upstreamRequest.headers.get('authorization') });
    };
    const firstUser = await gateway({
      browseMax: 10,
      cacheStore,
      upstreamFetch,
      accessToken: 'viewer-one',
    });
    const secondUser = await gateway({
      browseMax: 10,
      cacheStore,
      upstreamFetch,
      accessToken: 'viewer-two',
    });

    await expect((await firstUser('/api/v1/libraries')).json()).resolves.toEqual({
      authorization: 'Bearer viewer-one',
    });
    await expect((await secondUser('/api/v1/libraries')).json()).resolves.toEqual({
      authorization: 'Bearer viewer-two',
    });
    expect(upstreamReads).toBe(2);
  });

  it('separates cached catalog reads by URL, representation, and device class', async () => {
    const values = new Map();
    const cacheStore = {
      get: vi.fn(async (key) => values.get(key) ?? null),
      set: vi.fn(async (key, value) => values.set(key, value)),
      incr: vi.fn(),
    };
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 20,
      cacheStore,
      upstreamFetch: async () => Response.json({ read: ++upstreamReads }),
    });
    const baseHeaders = { accept: 'application/json', 'velvet-device-class': 'desktop' };

    await expect(
      (await request('/api/v1/libraries/library-1/scenes?page=1', { headers: baseHeaders })).json()
    ).resolves.toEqual({ read: 1 });
    await expect(
      (await request('/api/v1/libraries/library-1/scenes?page=1', { headers: baseHeaders })).json()
    ).resolves.toEqual({ read: 1 });
    await expect(
      (await request('/api/v1/libraries/library-1/scenes?page=2', { headers: baseHeaders })).json()
    ).resolves.toEqual({ read: 2 });
    await expect(
      (
        await request('/api/v1/libraries/library-1/scenes?page=1', {
          headers: { ...baseHeaders, accept: 'application/vnd.velvet+json' },
        })
      ).json()
    ).resolves.toEqual({ read: 3 });
    await expect(
      (
        await request('/api/v1/libraries/library-1/scenes?page=1', {
          headers: { ...baseHeaders, 'velvet-device-class': 'tv' },
        })
      ).json()
    ).resolves.toEqual({ read: 4 });
  });

  it('keeps old generations bypassed until a failed invalidation recovers', async () => {
    const values = new Map();
    const increments = [null, null, 1];
    const cacheStore = {
      get: vi.fn(async (key) => values.get(key) ?? null),
      set: vi.fn(async (key, value) => values.set(key, value)),
      incr: vi.fn(async (key) => {
        const next = increments.shift();
        if (Number.isInteger(next)) values.set(key, next);
        return next;
      }),
    };
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 20,
      cacheStore,
      upstreamFetch: async (upstreamRequest) => {
        if (upstreamRequest.method !== 'GET') return Response.json({ updated: true });
        return Response.json({ read: ++upstreamReads });
      },
    });
    const path = '/api/v1/libraries/library-1/scenes';

    await expect((await request(path)).json()).resolves.toEqual({ read: 1 });
    expect((await request('/api/v1/scenes/scene-1', { method: 'PATCH' })).status).toBe(200);
    await expect((await request(path)).json()).resolves.toEqual({ read: 2 });
    await expect((await request(path)).json()).resolves.toEqual({ read: 3 });
    await expect((await request(path)).json()).resolves.toEqual({ read: 3 });
    expect(upstreamReads).toBe(3);
  });

  it('does not invalidate a warm catalog read after a failed mutation', async () => {
    const values = new Map();
    const cacheStore = {
      get: vi.fn(async (key) => values.get(key) ?? null),
      set: vi.fn(async (key, value) => values.set(key, value)),
      incr: vi.fn(),
    };
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 20,
      cacheStore,
      upstreamFetch: async (upstreamRequest) => {
        if (upstreamRequest.method === 'PATCH') {
          return Response.json({ error: 'not updated' }, { status: 500 });
        }
        return Response.json({ read: ++upstreamReads });
      },
    });
    const path = '/api/v1/libraries/library-1/scenes';

    await expect((await request(path)).json()).resolves.toEqual({ read: 1 });
    expect((await request('/api/v1/scenes/scene-1', { method: 'PATCH' })).status).toBe(500);
    await expect((await request(path)).json()).resolves.toEqual({ read: 1 });
    expect(cacheStore.incr).not.toHaveBeenCalled();
  });

  it('keeps a coalesced catalog load alive when the first browser request disconnects', async () => {
    const values = new Map();
    const cacheStore = {
      get: vi.fn(async (key) => values.get(key) ?? null),
      set: vi.fn(async (key, value) => values.set(key, value)),
      incr: vi.fn(),
    };
    let releaseUpstream;
    let signalUpstreamStarted;
    const upstreamStarted = new Promise((resolve) => {
      signalUpstreamStarted = resolve;
    });
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 20,
      cacheStore,
      upstreamFetch: async () => {
        upstreamReads += 1;
        signalUpstreamStarted();
        await new Promise((resolve) => {
          releaseUpstream = resolve;
        });
        return Response.json({ read: upstreamReads });
      },
    });
    const path = '/api/v1/libraries/library-1/scenes';
    const controller = new AbortController();

    const disconnected = request(path, { signal: controller.signal });
    await upstreamStarted;
    const connected = request(path);
    await new Promise((resolve) => setTimeout(resolve, 25));
    controller.abort();
    await expect(disconnected).rejects.toThrow();
    releaseUpstream();
    await expect((await connected).json()).resolves.toEqual({ read: 1 });
    expect(upstreamReads).toBe(1);
  });

  it('keeps catalog reads available when Redis operations fail', async () => {
    const unavailableCache = {
      get: vi.fn(async () => {
        throw new Error('redis unavailable');
      }),
      set: vi.fn(async () => {
        throw new Error('redis unavailable');
      }),
      incr: vi.fn(async () => {
        throw new Error('redis unavailable');
      }),
    };
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 10,
      cacheStore: unavailableCache,
      upstreamFetch: async () => {
        upstreamReads += 1;
        return Response.json({ ok: true });
      },
    });

    expect((await request('/api/v1/libraries/library-1/scenes')).status).toBe(200);
    expect((await request('/api/v1/libraries/library-1/scenes')).status).toBe(200);
    expect(upstreamReads).toBe(2);
  });

  it('bounds stalled Redis operations before falling through to Velvet Server', async () => {
    const stalledCache = {
      get: vi.fn(() => new Promise(() => {})),
      set: vi.fn(() => new Promise(() => {})),
      incr: vi.fn(() => new Promise(() => {})),
    };
    const request = await gateway({
      browseMax: 10,
      cacheStore: stalledCache,
      upstreamFetch: async () => Response.json({ ok: true }),
    });
    const startedAt = Date.now();

    await expect((await request('/api/v1/libraries/library-1/scenes')).json()).resolves.toEqual({
      ok: true,
    });
    expect(Date.now() - startedAt).toBeLessThan(1_000);
    expect(stalledCache.get).toHaveBeenCalledTimes(1);
    expect(stalledCache.set).not.toHaveBeenCalled();
  });

  it('bypasses cached generations when the strict Redis generation read fails', async () => {
    const cacheStore = {
      get: vi.fn(),
      getStrict: vi.fn(async () => {
        throw new Error('transient Redis read failure');
      }),
      set: vi.fn(),
      incr: vi.fn(),
    };
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 10,
      cacheStore,
      upstreamFetch: async () => Response.json({ read: ++upstreamReads }),
    });

    await expect((await request('/api/v1/libraries/library-1/scenes')).json()).resolves.toEqual({
      read: 1,
    });
    expect(cacheStore.getStrict).toHaveBeenCalledTimes(1);
    expect(cacheStore.set).not.toHaveBeenCalled();
  });

  it('does not cache playback, user-data, or binary media responses', async () => {
    const values = new Map();
    const cacheStore = {
      get: vi.fn(async (key) => values.get(key) ?? null),
      set: vi.fn(async (key, value) => values.set(key, value)),
      incr: vi.fn(),
    };
    let upstreamReads = 0;
    const request = await gateway({
      browseMax: 20,
      playbackMax: 20,
      cacheStore,
      upstreamFetch: async (upstreamRequest) => {
        upstreamReads += 1;
        if (upstreamRequest.method === 'HEAD') return new Response(null, { status: 200 });
        if (upstreamRequest.url.includes('/resources/')) {
          return new Response('media', { headers: { 'content-type': 'video/mp2t' } });
        }
        return Response.json({ read: upstreamReads });
      },
    });

    for (const path of [
      '/api/v1/playback-sessions/session-1',
      '/api/v1/playback-sessions/session-1/resources/segment-1',
      '/api/v1/extensions/app.velvetproject.user-data/resources/state',
      '/api/v1/continue',
      '/api/v1/favorites',
    ]) {
      expect((await request(path)).status).toBe(200);
      expect((await request(path)).status).toBe(200);
    }
    expect(upstreamReads).toBe(10);
    expect(cacheStore.set).not.toHaveBeenCalled();
  });

  it('recovers an SDK read through the authenticated gateway after upstream overload', async () => {
    const requests = [];
    const request = await gateway({
      upstreamFetch: async () => {
        requests.push(Date.now());
        return requests.length === 1
          ? Response.json(
              { error: { message: 'Busy' } },
              { status: 503, headers: { 'Retry-After': '1' } }
            )
          : Response.json({ id: 'scene-1', title: 'Recovered' });
      },
    });
    client.setConfig({ baseUrl: request.origin, headers: { cookie: request.cookie } });
    await expect(
      queryClient.fetchQuery({
        queryKey: ['overloaded-scene'],
        queryFn: () =>
          callVelvetSdk(() =>
            getCanonicalScene({
              path: { sceneId: 'scene-1' },
              throwOnError: true,
            })
          ),
      })
    ).resolves.toMatchObject({ id: 'scene-1', title: 'Recovered' });
    expect(requests).toHaveLength(2);
    expect(requests[1] - requests[0]).toBeGreaterThanOrEqual(1000);
  });
  it.each([
    ['Wed, 09 Sep 2026 23:59:00 GMT', 'Wed, 09 Sep 2026 23:59:00 GMT'],
    ['99999999999999999999999999999999', '99999999999999999999999999999999'],
    ['-1', null],
    ['1.5', null],
    ['tomorrow', null],
    ['Wed, 99 Sep 2026 23:59:00 GMT', null],
    ['2, 3', null],
  ])('validates upstream retry guidance %s', async (header, expected) => {
    const request = await gateway({
      upstreamFetch: async () =>
        new Response('busy', { status: 429, headers: { 'retry-after': header } }),
    });
    expect((await request('/api/v1/libraries/library-1/scenes')).headers.get('retry-after')).toBe(
      expected
    );
  });
  it('preserves safe upstream retry timing on JSON and media overload responses', async () => {
    const request = await gateway({
      upstreamFetch: async () =>
        Response.json(
          { error: { message: 'Busy' } },
          {
            status: 503,
            headers: {
              'retry-after': '2',
              'x-private-upstream': 'private',
              'set-cookie': 'private=1',
            },
          }
        ),
    });
    for (const [method, path] of [
      ['GET', '/api/v1/libraries/library-1/scenes'],
      ['GET', '/api/v1/playback-sessions/session-1/master.m3u8'],
      ['GET', '/api/v1/scenes/scene-1/renditions/rendition-1/original'],
      ['HEAD', '/api/v1/playback-sessions/session-1/resources/resource-1'],
    ]) {
      const response = await request(path, { method });
      expect(response.status).toBe(503);
      expect(response.headers.get('retry-after')).toBe('2');
      expect(response.headers.get('x-private-upstream')).toBeNull();
      expect(response.headers.get('set-cookie')).toBeNull();
    }
  });
  it('loads the VR/TV scene view through its real SDK after browse exhaustion', async () => {
    const request = await gateway({ browseMax: 1 });
    await request('/api/v1/libraries/library-1/scenes');
    expect((await request('/api/v1/libraries/library-1/scenes')).status).toBe(429);
    client.setConfig({ baseUrl: request.origin, headers: { cookie: request.cookie } });
    await expect(getSceneView('11111111-1111-1111-1111-111111111111')).resolves.toMatchObject({
      id: '11111111-1111-1111-1111-111111111111',
      title: 'Playable scene',
    });
  });
  it('keeps a bounded fragment burst separate from session control', async () => {
    const request = await gateway({ playbackMax: 2 });
    const path = '/api/v1/playback-sessions/session-1';
    await request(path + '/master.m3u8');
    await request(path + '/resources/segment-1');
    expect((await request(path + '/resources/segment-2')).status).toBe(429);
    expect((await request(path)).status).toBe(200);
  });

  it('bounds scene details without blocking a new plan or resume', async () => {
    const request = await gateway({ playbackMax: 2 });
    const path = '/api/v1/scenes/scene-1';
    expect((await request(path)).status).toBe(200);
    expect((await request(path + '/relationships/studio')).status).toBe(200);
    expect((await request(path + '/markers')).status).toBe(429);
    expect((await request(path + '/playback-plans', { method: 'POST' })).status).toBe(200);
    expect((await request('/api/v1/libraries/library-1/scenes/scene-1/resume')).status).toBe(200);
  });

  it('bounds playback independently and leaves browsing available when playback is exhausted', async () => {
    const request = await gateway({ playbackMax: 2 });
    const playback = '/api/v1/playback-sessions/session-1';
    expect((await request(playback)).status).toBe(200);
    expect((await request(playback)).status).toBe(200);
    const limited = await request(playback);
    expect(limited.status).toBe(429);
    expect(Number(limited.headers.get('retry-after'))).toBeGreaterThan(0);
    expect((await request('/api/v1/libraries/library-1/scenes')).status).toBe(200);
  });

  it('preserves authentication, upstream ownership, and supported method checks', async () => {
    const request = await gateway();
    expect(
      (
        await request('/api/v1/scenes/scene-1/playback-plans', {
          method: 'POST',
          headers: { cookie: '' },
        })
      ).status
    ).toBe(401);
    expect(
      (
        await request('/api/v1/scenes/forbidden-scene/playback-plans', {
          method: 'POST',
        })
      ).status
    ).toBe(403);
    expect((await request('/api/v1/playback-sessions/session-1/activity')).status).toBe(405);
  });

  it('bounds card artwork independently without exhausting the next browse page', async () => {
    const request = await gateway({ browseMax: 1, mediaMax: 2 });
    for (const [id, expected] of [
      ['one', 200],
      ['two', 200],
      ['three', 429],
    ]) {
      expect((await request(`/api/v1/libraries/library-1/artwork/scene/${id}/cover`)).status).toBe(
        expected
      );
    }
    expect((await request('/api/v1/libraries/library-1/scenes')).status).toBe(200);
    expect((await request('/api/v1/libraries/library-1/scenes')).status).toBe(429);
  });

  it('does not let priority headers, query parameters, or lookalike routes borrow playback capacity', async () => {
    const request = await gateway({ browseMax: 1, mediaMax: 1 });
    expect((await request('/api/v1/libraries/library-1/scenes')).status).toBe(200);
    expect(
      (await request('/api/v1/libraries/library-1/generated-assets/asset-1/content')).status
    ).toBe(200);
    for (const path of [
      '/api/v1/libraries/library-1/scenes?priority=playback',
      '/api/v1/libraries/library-1/generated-assets/asset-1/content',
      '/api/v1/libraries/library-1/generated-assets/asset-1/content?priority=playback',
      '/api/v1/libraries/library-1/metadata/providers',
      '/api/v1/playback-sessions/session-1/activity',
    ])
      expect(
        (
          await request(path, {
            headers: { priority: 'u=0', 'x-priority': 'playback', 'velvet-priority': 'playback' },
          })
        ).status,
        path
      ).toBe(429);
    expect(
      (await request('/api/v1/scenes/scene-1/playback-plans', { method: 'POST' })).status
    ).toBe(200);
  });

  it('keeps playback startup, seek, and history available after browsing is exhausted', async () => {
    const request = await gateway();
    const browse = '/api/v1/libraries/library-1/scenes';
    expect((await request(browse)).status).toBe(200);
    expect((await request(browse)).status).toBe(200);
    expect((await request(browse)).status).toBe(429);
    for (const [method, path] of [
      ['GET', '/api/v1/client-policy'],
      ['GET', '/api/v1/libraries'],
      ['GET', '/api/v1/libraries/library-1'],
      ['GET', '/api/v1/scenes/resolve?namespace=stash&externalId=1'],
      ['GET', '/api/v1/scenes/scene-1'],
      ['GET', '/api/v1/scenes/scene-1/relationships/performer'],
      ['GET', '/api/v1/scenes/scene-1/relationships/studio'],
      ['GET', '/api/v1/scenes/scene-1/relationships/tag'],
      ['POST', '/api/v1/scenes/scene-1/playback-plans'],
      ['GET', '/api/v1/playback-sessions/session-1'],
      ['HEAD', '/api/v1/playback-sessions/session-1/master.m3u8'],
      ['GET', '/api/v1/playback-sessions/session-1/master.m3u8'],
      ['HEAD', '/api/v1/playback-sessions/session-1/resources/resource-1'],
      ['GET', '/api/v1/playback-sessions/session-1/resources/resource-1'],
      ['HEAD', '/api/v1/scenes/scene-1/renditions/rendition-1/original'],
      ['GET', '/api/v1/libraries/library-1/renditions/rendition-1/timed-actions'],
      ['POST', '/api/v1/playback-sessions/session-1/activity'],
      ['GET', '/api/v1/extensions/app.velvetproject.user-data/resources/state'],
      ['PUT', '/api/v1/extensions/app.velvetproject.user-data/resources/state'],
      ['GET', '/api/v1/libraries/library-1/scenes/scene-1/resume'],
      ['PUT', '/api/v1/libraries/library-1/scenes/scene-1/resume'],
      ['DELETE', '/api/v1/libraries/library-1/scenes/scene-1/resume'],
      ['DELETE', '/api/v1/playback-sessions/session-1'],
    ])
      expect((await request(path, { method })).status, `${method} ${path}`).toBe(200);
    const range = await request('/api/v1/scenes/scene-1/renditions/rendition-1/original', {
      headers: { range: 'bytes=0-3' },
    });
    expect(range.status).toBe(206);
    expect(range.headers.get('content-range')).toBe('bytes 0-3/10');
  });
});
