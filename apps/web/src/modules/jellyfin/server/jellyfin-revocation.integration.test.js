// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  FAKE_PROTOCOL_SERVICE_TOKEN,
  createFakeCoreDeviceCredentials,
} from '../../../test/fakeCoreDeviceCredentials.js';

const libraryId = '11111111-1111-4111-8111-111111111111';
const sceneId = '22222222-2222-4222-8222-222222222222';
const artwork = `/api/v1/libraries/${libraryId}/images/art-1/original`;

const canonicalScene = {
  id: sceneId,
  library: { id: libraryId, name: 'Movies' },
  title: 'Canonical scene',
  createdAt: '2026-01-02T03:04:05Z',
  updatedAt: '2026-01-02T03:04:05Z',
  artworkState: 'ready',
  artworkUrl: artwork,
  editions: [
    {
      id: 'edition-1',
      presentations: [
        {
          id: 'presentation-1',
          kind: 'flat',
          projection: 'rectilinear',
          stereoLayout: 'mono',
          renditions: [
            {
              id: 'rendition-1',
              container: 'mp4',
              videoCodec: 'h264',
              audioCodec: 'aac',
              width: 1920,
              height: 1080,
              durationMs: 90000,
              blob: { id: 'blob-1', size: 1234 },
              availability: [{ available: true }],
              seekAssets: [],
              timedActions: [],
            },
          ],
        },
      ],
    },
  ],
  externalAliases: [],
};

const catalog = (url) => {
  const { pathname } = new URL(String(url));
  const json = (body) =>
    new Response(JSON.stringify(body), { headers: { 'content-type': 'application/json' } });
  if (pathname === `/api/v1/scenes/${sceneId}`) return json(canonicalScene);
  if (pathname.startsWith(`/api/v1/scenes/${sceneId}/relationships/`)) return json({ items: [] });
  if (pathname.startsWith(`/api/v1/scenes/${sceneId}/markers`)) return json({ items: [] });
  return null;
};

// The real Core client with its production cache, the Jellyfin adapter and its playback client,
// against a Core double that checks the player's credential on every owner call.
describe('Jellyfin playback after Core revokes the player (production cache)', () => {
  let server;
  let origin;
  let core;
  let originalFetch;
  let jellyfinRoutes;

  beforeEach(async () => {
    vi.resetModules();
    originalFetch = globalThis.fetch;
    origin = null;
    core = createFakeCoreDeviceCredentials({ cacheTtlMs: 10_000 });
    globalThis.fetch = async (url, init) => {
      if (origin && String(url).startsWith(origin)) return originalFetch(url, init);
      return catalog(url) || core.fetchImpl(url, init);
    };
    const { configureServerStorage } = await import('../../../server/storage-boundary.js');
    configureServerStorage({ keyValueStore: { get: async () => null, set: async () => true } });
    jellyfinRoutes = await import('./jellyfin-routes.js');
    jellyfinRoutes.configureJellyfinUpstream({
      baseUrl: 'http://velvet-server:8080',
      catalogToken: 'catalog-secret',
      protocolServiceToken: FAKE_PROTOCOL_SERVICE_TOKEN,
      libraryId,
      downloadsEnabled: true,
    });
    jellyfinRoutes.configureJellyfinIdentity({
      authMode: { authDisabled: false, startupError: null, warning: null },
      deviceTokenStore: core.verifier,
    });
    jellyfinRoutes.configureJellyfinUserData({
      getFavoriteSceneIds: async () => new Set(),
      getFavoriteScenes: async () => [],
      getContinueWatching: () => [],
      getPlaybackProgress: () => null,
      updatePlaybackProgress: () => true,
    });
    const app = express();
    app.use('/jellyfin', jellyfinRoutes.default);
    server = http.createServer(app);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    origin = `http://127.0.0.1:${server.address().port}`;
  });

  afterEach(async () => {
    globalThis.fetch = originalFetch;
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  });

  it('stops the stream, its segments and its artwork on the next call, and never serves originals', async () => {
    const device = core.create();
    const headers = { 'X-Emby-Token': `${device.username}:${device.code}` };
    const get = (path, init = {}) =>
      originalFetch(`${origin}/jellyfin${path}`, {
        ...init,
        headers: { ...headers, ...init.headers },
      });

    const info = await (
      await get(`/Items/${sceneId}/PlaybackInfo`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: '{}',
      })
    ).json();
    const streamPath = new URL(info.MediaSources[0].DirectStreamUrl, origin).pathname;
    const playSessionId = new URL(info.MediaSources[0].DirectStreamUrl, origin).searchParams.get(
      'playSessionId'
    );
    const stream = `${streamPath.replace('/jellyfin', '')}?playSessionId=${encodeURIComponent(playSessionId)}`;
    const segment = `/Playback/session-1/resources/segment-1?playSessionId=${encodeURIComponent(playSessionId)}`;

    expect((await get(stream)).status).toBe(200);
    expect((await get(segment)).status).toBe(200);
    expect((await get(`/Items/${sceneId}/Images/Primary`)).status).toBe(200);
    expect(core.ownerCalls.map((call) => call.path)).toEqual(
      expect.arrayContaining([
        `/api/v1/scenes/${sceneId}/playback-plans`,
        '/api/v1/playback-sessions/session-1/master.m3u8',
        '/api/v1/playback-sessions/session-1/resources/segment-1',
        artwork,
      ])
    );

    // A player never downloads originals with the adapter's service token.
    expect((await get(`/Items/${sceneId}/Download`)).status).toBe(403);
    expect(
      core.calls.some(
        (call) => call.path.endsWith('/original') && call.path.includes('/renditions/')
      )
    ).toBe(false);

    core.revoke(device.id);
    const verifications = () =>
      core.calls.filter((call) => call.path.endsWith('/device-credentials/current')).length;
    const before = verifications();

    expect((await get(stream)).status).not.toBe(200);
    expect((await get(segment)).status).not.toBe(200);
    expect((await get(`/Items/${sceneId}/Images/Primary`)).status).not.toBe(200);
    expect(
      (
        await get(`/Items/${sceneId}/PlaybackInfo`, {
          method: 'POST',
          headers: { 'Content-Type': 'application/json' },
          body: '{}',
        })
      ).status
    ).not.toBe(200);
    // Still inside the gateway's 10-second cache: Core's own check stopped them.
    expect(verifications()).toBe(before);
  });

  it('lets a sibling player through after fifty retries of a revoked one from the same address', async () => {
    const revoked = core.create({ username: 'velvet-k7m2qp', deviceName: 'Old TV' });
    const sibling = core.create({ username: 'velvet-k7m2qp', deviceName: 'New TV' });
    core.revoke(revoked.id);
    const me = (credential) =>
      originalFetch(`${origin}/jellyfin/Users/Me`, {
        headers: { 'X-Emby-Token': `${credential.username}:${credential.code}` },
      });
    for (let attempt = 0; attempt < 50; attempt += 1) {
      const response = await me(revoked);
      expect(response.status).toBe(401);
      // Players get the same generic refusal as for a wrong code.
      expect(await response.json()).toMatchObject({ error: 'Unauthorized' });
    }
    expect((await me(sibling)).status).toBe(200);
  });

  it('answers 503 during a Core outage and does not count it against the address', async () => {
    const device = core.create();
    core.setUnavailable(true);
    for (let attempt = 0; attempt < 30; attempt += 1) {
      const response = await originalFetch(`${origin}/jellyfin/Users/Me`, {
        headers: { 'X-Emby-Token': `${device.username}:${device.code}` },
      });
      expect(response.status).toBe(503);
    }
    core.setUnavailable(false);
    expect(
      (
        await originalFetch(`${origin}/jellyfin/Users/Me`, {
          headers: { 'X-Emby-Token': `${device.username}:${device.code}` },
        })
      ).status
    ).toBe(200);
  });

  it('waits for the first playlist of a stream in one session, also for a HEAD before it', async () => {
    const device = core.create();
    const from = (player, name) => ({
      Authorization: `MediaBrowser Client="App", Device="TV", DeviceId="${name}", Version="1", Token="${player.username}:${player.code}"`,
    });
    const headers = from(device, 'tv-1');
    const plans = () => core.ownerCalls.filter(({ path }) => path.endsWith('/playback-plans'));
    const fromCore = core.fetchImpl;
    const masters = [];
    core.fetchImpl = async (url, init) => {
      if (!String(url).includes('/master.m3u8')) return fromCore(url, init);
      masters.push(new URL(String(url)).search);
      return masters.length < 3 ? new Response('{}', { status: 425 }) : fromCore(url, init);
    };
    const stream = `${origin}/jellyfin/Videos/${sceneId}/stream.m3u8`;
    expect((await originalFetch(stream, { method: 'HEAD', headers })).status).toBe(200);
    const [first, second] = await Promise.all([
      originalFetch(stream, { headers }),
      originalFetch(stream, { headers }),
    ]);
    expect([first.status, second.status]).toEqual([200, 200]);
    expect(await first.text()).toContain('/Playback/session-1/resources/segment-1?playSessionId=');
    expect(plans()).toHaveLength(1);
    expect(masters).toEqual(Array(5).fill('?wait=1'));
    // Another player code never gets this session.
    const other = core.create({ username: 'velvet-other1' });
    expect((await originalFetch(stream, { headers: from(other, 'tv-1') })).status).toBe(200);
    expect(plans()).toHaveLength(2);
    // Nor does another device with the same code, or one that names none.
    expect((await originalFetch(stream, { headers: from(device, 'tv-2') })).status).toBe(200);
    expect(plans()).toHaveLength(3);
    const unnamed = { 'X-Emby-Token': `${device.username}:${device.code}` };
    for (const count of [4, 5]) {
      expect((await originalFetch(stream, { headers: unnamed })).status).toBe(200);
      expect(plans()).toHaveLength(count);
    }
  });
});
