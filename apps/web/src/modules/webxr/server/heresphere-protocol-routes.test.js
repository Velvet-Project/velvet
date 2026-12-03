// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { createDeviceIdentity } from '../../../server/device-identity.js';
import { createUnavailableDeviceCredentials } from '../../../server/core-device-credentials.js';
import { createFakeCoreDeviceCredentials } from '../../../test/fakeCoreDeviceCredentials.js';
import { createDeoVRMediaGrants, createDeoVRRouter } from './deovr-protocol-routes.js';
import { HEADSET_WRITE_GAP_MS } from './headset-playback-events.js';
import { createHereSphereRouter } from './heresphere-protocol-routes.js';
import { createFakeOwnerCore } from './headset-owner-core.fixture.js';
import { HERESPHERE_CUBEMAP_PROJECTION } from './heresphere-transform.js';

const GRANT_SECRET = 'heresphere-grant-secret-0123456789abcdef';
const BASE = 'https://velvet.example';
const sceneId = '22222222-2222-4222-8222-222222222222';
const cubeId = '33333333-3333-4333-8333-333333333333';
const offlineId = '66666666-6666-4666-8666-666666666666';
const missingId = '77777777-7777-4777-8777-777777777777';
const renditionId = '44444444-4444-4444-8444-444444444444';
const artwork = '/api/v1/libraries/lib/generated-assets/art/content';
const url = (id) => `${BASE}/heresphere/v/${id}`;

const FRAMES = {
  [sceneId]: {
    projection: 'equirectangular_180',
    horizontalFov: 180,
    stereoLayout: 'side_by_side',
    eyeOrder: 'left_first',
  },
  [cubeId]: {
    kind: 'vr360',
    projection: 'cubemap_360',
    horizontalFov: 360,
    stereoLayout: 'mono',
    eyeOrder: '',
  },
  [offlineId]: {
    projection: 'equirectangular_180',
    horizontalFov: 180,
    stereoLayout: 'side_by_side',
    eyeOrder: 'left_first',
  },
};
const TITLES = { [sceneId]: 'Dome scene', [cubeId]: 'Cube scene', [offlineId]: 'Offline scene' };
const sceneOf = (id) => ({
  id,
  title: TITLES[id],
  artworkState: 'ready',
  artworkUrl: artwork,
  editions: [
    {
      id: 'edition-1',
      presentations: [
        {
          id: 'presentation-1',
          ...FRAMES[id],
          renditions: [
            {
              id: renditionId,
              container: 'mp4',
              videoCodec: 'hevc',
              width: 3840,
              height: 2160,
              durationMs: 60_000,
              frameRate: '60/1',
              nominalFrameRate: '60/1',
              availability: [{ available: id !== offlineId }],
              seekAssets: [],
              timedActions: [{ assetId: 'a', axis: 'stroke', status: 'playable', enabled: true }],
            },
          ],
        },
      ],
    },
  ],
});
const summaryOf = (id) => ({
  id,
  title: TITLES[id],
  durationMs: 60_000,
  releaseDate: '2024-02-03',
  createdAt: '2025-01-02T03:04:05Z',
  artworkState: 'ready',
  artworkUrl: artwork,
  performers: [{ id: 'p1', name: 'Actor One' }],
  studios: [],
  tags: [],
  presentationFormats: [
    {
      projection: FRAMES[id].projection,
      stereoLayout: FRAMES[id].stereoLayout,
      eyeOrder: FRAMES[id].eyeOrder,
    },
  ],
});
const IDS = [sceneId, cubeId, offlineId];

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

const listen = async (app) => {
  const server = http.createServer(app);
  servers.push(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return `http://127.0.0.1:${server.address().port}`;
};

const caller =
  (origin) =>
  async (path, { method = 'POST', body, headers = {} } = {}) => {
    const response = await fetch(`${origin}${path.replace(BASE, '')}`, {
      method,
      headers: body === undefined ? headers : { 'content-type': 'application/json', ...headers },
      body: body === undefined ? undefined : typeof body === 'string' ? body : JSON.stringify(body),
    });
    const text = await response.text();
    let json = null;
    try {
      json = JSON.parse(text);
    } catch {
      // HEAD and media answers have no JSON
    }
    return { status: response.status, headers: response.headers, body: json, text };
  };

const passThrough = (_req, _res, next) => next();

describe('HereSphere protocol routes', () => {
  let core;
  let device;
  let catalog;
  let playback;
  let call;
  let owner;
  let logger;
  let clock;

  const start = async ({ tokenStore = core.verifier } = {}) => {
    logger = { error: vi.fn(), warn: vi.fn() };
    const identity = createDeviceIdentity({ authDisabled: false, tokenStore });
    // One grant key for both routers, as server.js mounts them.
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const app = express();
    const shared = {
      catalog,
      playback,
      identity,
      grants,
      publicUrl: BASE,
      logger,
    };
    app.use('/deovr', createDeoVRRouter({ ...shared, loginRateLimiter: passThrough }));
    app.use(
      '/heresphere',
      createHereSphereRouter({ ...shared, loginRateLimiter: passThrough, now: () => clock })
    );
    call = caller(await listen(app));
  };

  const login = () => ({ username: 'viewer', password: device.code });

  beforeEach(async () => {
    core = createFakeCoreDeviceCredentials();
    device = core.create({ username: 'viewer', deviceName: 'Quest', purpose: 'deovr' });
    owner = createFakeOwnerCore({ favorites: [sceneId] });
    clock = 1_000_000;
    catalog = {
      getLibraryId: vi.fn(async () => 'lib'),
      getSceneDetails: vi.fn(async (id) =>
        FRAMES[id]
          ? {
              scene: sceneOf(id),
              summary: summaryOf(id),
              markers: [{ id: 'm1', title: 'Intro', startMs: 0, endMs: 5000 }],
            }
          : { scene: null }
      ),
      listScenePage: vi.fn(async () => ({ items: IDS.map(summaryOf), total: 3, nextCursor: null })),
      listScenesByIds: vi.fn(async (ids) => ids.filter((id) => FRAMES[id]).map(summaryOf)),
      listEntityDirectory: vi.fn(async () => []),
      listFeaturedCategories: vi.fn(async () => []),
      fetchResource: vi.fn(
        async () =>
          new Response(new Uint8Array([0xff, 0xd8]), {
            status: 200,
            headers: { 'content-type': 'image/jpeg' },
          })
      ),
    };
    playback = {
      streamScene: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
      streamOriginal: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
      streamResource: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
      streamTimedAction: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
      ownerRequest: owner.request,
      ownerJson: owner.json,
    };
    await start();
  });

  it('answers a signed-in POST with the library, the version header and no credential', async () => {
    const library = await call('/heresphere', { body: login() });
    expect(library.status).toBe(200);
    expect(library.headers.get('heresphere-json-version')).toBe('1');
    expect(library.headers.get('cache-control')).toBe('private, no-store');
    expect(library.headers.get('referrer-policy')).toBe('no-referrer');
    expect(library.body.access).toBe(1);
    const names = library.body.library.map((list) => list.name);
    expect(names[0]).toBe('Recently Added');
    expect(names).toContain('Favorites');
    expect(names.at(-1)).toBe('All Scenes');
    expect(library.body.library.at(-1).list).toEqual(IDS.map(url));
    // HereSphere lists the cubemap DeoVR leaves out.
    expect(library.body.library[0].list).toContain(url(cubeId));
    expect(library.text).not.toContain(device.code);
  });

  it('signs in through /auth and then with the auth-token header alone', async () => {
    const auth = await call('/heresphere/auth', { body: login() });
    expect(auth.headers.get('heresphere-json-version')).toBe('1');
    expect(auth.body).toEqual({ 'auth-token': `viewer:${device.code}`, access: 1 });
    const headers = { 'auth-token': auth.body['auth-token'] };
    expect((await call('/heresphere', { body: {}, headers })).body.access).toBe(1);
    expect((await call('/heresphere', { method: 'GET', headers })).body.access).toBe(1);
    const head = await call('/heresphere', { method: 'HEAD', headers });
    expect(head.status).toBe(200);
    expect(head.headers.get('heresphere-json-version')).toBe('1');
  });

  it('answers HEAD with headers only and reads no catalog data', async () => {
    const head = await call('/heresphere', {
      method: 'HEAD',
      headers: { 'auth-token': `viewer:${device.code}` },
    });
    expect(head.status).toBe(200);
    expect(head.headers.get('heresphere-json-version')).toBe('1');
    expect(head.headers.get('cache-control')).toBe('private, no-store');
    expect(head.headers.get('content-type')).toContain('application/json');
    expect(head.text).toBe('');
    for (const method of Object.values(catalog)) expect(method).not.toHaveBeenCalled();
    expect(playback.ownerJson).not.toHaveBeenCalled();
  });

  it('reports HereSphere access states with HTTP 200', async () => {
    const none = await call('/heresphere', { body: {} });
    expect(none.status).toBe(200);
    expect(none.body).toEqual({
      access: 0,
      library: [{ name: 'Sign in with a media player code', list: [] }],
    });
    expect(
      (await call('/heresphere', { body: { username: 'viewer', password: 'wrong' } })).body
    ).toEqual({
      access: -1,
      library: [{ name: 'Sign-in failed', list: [] }],
    });
    expect(
      (await call('/heresphere/auth', { body: { username: 'viewer', password: 'wrong' } })).body
    ).toEqual({ 'auth-token': '', access: -1 });
    expect((await call(`/heresphere/v/${sceneId}`, { method: 'GET' })).body).toEqual({ access: 0 });
    expect((await call('/heresphere/scan', { body: {} })).body).toEqual({
      access: 0,
      scanData: [],
    });
  });

  it('names the heresphere protocol to Core and accepts general and DeoVR credentials', async () => {
    await call('/heresphere', { body: login() });
    const verify = core.calls.find(
      (entry) => entry.path === '/api/v1/account/device-credentials/current'
    );
    expect(verify.headers['Velvet-Device-Protocol']).toBe('heresphere');
    expect(playback.ownerJson.mock.calls[0][0]['Velvet-Device-Protocol']).toBe('heresphere');
    const tv = core.create({ username: 'tv', purpose: 'general' });
    expect(
      (await call('/heresphere', { body: { username: 'tv', password: tv.code } })).body.access
    ).toBe(1);
  });

  it('links media on the DeoVR routes, only when the app is playing', async () => {
    const play = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), needsMediaSource: true },
    });
    expect(play.status).toBe(200);
    expect(play.body).toMatchObject({
      access: 1,
      title: 'Dome scene',
      projection: 'equirectangular',
      stereo: 'sbs',
      isEyeSwapped: false,
      fov: 180,
      lens: 'Linear',
      isFavorite: true,
      writeFavorite: true,
      writeRating: true,
      writeTags: false,
      writeHSP: false,
    });
    expect(play.body.eventServer).toMatch(/^https:\/\/velvet\.example\/heresphere\/e\/[^/]+$/);
    expect(play.text).not.toContain(device.code);
    const [original, hls] = play.body.media;
    expect(original.name).toBe('h265');
    expect(original.sources[0].url).toMatch(
      new RegExp(
        `^https://velvet\\.example/deovr/m/[^/]+/original/${sceneId}/${renditionId}/video\\.mp4$`
      )
    );
    expect(hls.name).toBe('hls');
    expect(hls.sources[0].url).toMatch(
      new RegExp(
        `^https://velvet\\.example/deovr/m/[^/]+/hls/${sceneId}/${renditionId}/2160/equirectangular_180/immersive/unknown/master\\.m3u8$`
      )
    );
    expect(play.body.scripts[0].url).toContain('/deovr/m/');
    const stream = await call(hls.sources[0].url, { method: 'GET' });
    expect(stream.status).toBe(200);
    expect(stream.body.user).toBe(device.userId);

    const ui = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), needsMediaSource: false },
    });
    expect(ui.body).not.toHaveProperty('media');
    expect((await call(`/heresphere/v/${sceneId}`, { body: login() })).body).toHaveProperty(
      'media'
    );
    const scanGet = await call(`/heresphere/v/${sceneId}`, {
      method: 'GET',
      headers: { 'auth-token': `viewer:${device.code}` },
    });
    expect(scanGet.body.access).toBe(1);
    expect(scanGet.body).not.toHaveProperty('media');
  });

  it('seals the HereSphere HEVC-only rung for the shared media route', async () => {
    const scene = sceneOf(sceneId);
    Object.assign(scene.editions[0].presentations[0].renditions[0], {
      videoCodec: 'h264',
      width: 8192,
      height: 4096,
    });
    catalog.getSceneDetails.mockResolvedValue({ scene, summary: summaryOf(sceneId), markers: [] });
    const play = await call(`/heresphere/v/${sceneId}`, {
      body: login(),
      headers: { 'User-Agent': 'HereSphere (Quest 3)' },
    });
    const [top, fallback] = play.body.media.find((entry) => entry.name === 'hls').sources;
    expect(top).toMatchObject({ width: 8192, height: 4096 });
    expect((await call(top.url, { method: 'GET' })).status).toBe(200);
    expect(playback.streamScene.mock.lastCall[3]).toMatchObject({
      maxHevcLevel: 61,
      videoCodecs: ['hevc'],
    });
    expect((await call(fallback.url, { method: 'GET' })).status).toBe(200);
    expect(playback.streamScene.mock.lastCall[3].videoCodecs).toContain('h264');
  });

  it('plays a cubemap natively while DeoVR still leaves it out', async () => {
    const cube = await call(`/heresphere/v/${cubeId}`, { body: login() });
    expect(cube.body).toMatchObject({
      projection: HERESPHERE_CUBEMAP_PROJECTION,
      stereo: 'mono',
      lens: 'Linear',
    });
    expect(cube.body).not.toHaveProperty('fov');
    const hls = cube.body.media.find((entry) => entry.name === 'hls').sources[0].url;
    expect(hls).toContain('/cubemap_360/immersive/');
    expect((await call(hls, { method: 'GET' })).status).toBe(200);
    expect(playback.streamScene.mock.calls.at(-1)[3]).toMatchObject({
      projection: 'cubemap_360',
      xrMode: 'immersive',
    });
    const token = encodeURIComponent(`viewer:${device.code}`);
    expect((await call(`/deovr/video/${cubeId}?token=${token}`, { method: 'GET' })).status).toBe(
      404
    );
  });

  it('links no media, preview or script for a scene with no available file', async () => {
    const offline = await call(`/heresphere/v/${offlineId}`, { body: login() });
    expect(offline.status).toBe(200);
    expect(offline.body.duration).toBe(60_000);
    expect(offline.body).not.toHaveProperty('media');
    expect(offline.body).not.toHaveProperty('scripts');
    expect(offline.body).not.toHaveProperty('thumbnailVideo');
  });

  it('serves scan data for every listed video once, with the owner’s favorite', async () => {
    const scan = await call('/heresphere/scan', { body: login() });
    expect(scan.headers.get('heresphere-json-version')).toBe('1');
    expect(scan.body.scanData.map((entry) => entry.link)).toEqual(IDS.map(url));
    expect(scan.body.scanData[0]).toEqual({
      link: url(sceneId),
      title: 'Dome scene',
      dateReleased: '2024-02-03',
      dateAdded: '2025-01-02',
      duration: 60_000,
      isFavorite: true,
      tags: [{ name: 'Talent:Actor One', start: 0, end: 0, track: 1 }],
    });
    expect(scan.body.scanData[1].isFavorite).toBe(false);
  });

  it('adds and removes the owner’s favorite through Core with the clear generation', async () => {
    const removed = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), isFavorite: false, needsMediaSource: false },
    });
    expect(removed.status).toBe(200);
    expect(removed.body.isFavorite).toBe(false);
    expect(owner.state.favorites.has(sceneId)).toBe(false);
    const added = await call(`/heresphere/v/${cubeId}`, {
      body: { ...login(), isFavorite: true, needsMediaSource: false },
    });
    expect(added.body.isFavorite).toBe(true);
    expect(owner.state.favorites.has(cubeId)).toBe(true);
    expect(
      owner
        .writes()
        .map(([headers, path, options]) => [
          headers['Velvet-Device-Protocol'],
          options.method,
          path,
        ])
    ).toEqual([
      [
        'heresphere',
        'DELETE',
        `/api/v1/libraries/lib/scenes/${sceneId}/favorite?clearGeneration=0`,
      ],
      ['heresphere', 'PUT', `/api/v1/libraries/lib/scenes/${cubeId}/favorite?clearGeneration=0`],
    ]);
  });

  it('writes nothing when the favorite already matches, and ignores every other edit', async () => {
    const answer = await call(`/heresphere/v/${sceneId}`, {
      body: {
        ...login(),
        isFavorite: true,
        tags: [{ name: 'Talent:Someone' }],
        hsp: 'AAAA',
        deleteFile: true,
        needsMediaSource: false,
      },
    });
    expect(answer.status).toBe(200);
    expect(answer.body).toMatchObject({
      isFavorite: true,
      writeFavorite: true,
      writeRating: true,
      writeTags: false,
      writeHSP: false,
    });
    expect(answer.body).not.toHaveProperty('rating');
    expect(owner.writes()).toEqual([]);
  });

  it('reads the owner’s favorites only as far as the scene', async () => {
    owner = createFakeOwnerCore({ favorites: [sceneId, cubeId], pageSize: 1 });
    playback.ownerRequest = owner.request;
    playback.ownerJson = owner.json;
    await call(`/heresphere/v/${sceneId}`, { body: { ...login(), needsMediaSource: false } });
    expect(owner.json.mock.calls.filter(([, path]) => path.includes('/favorites'))).toHaveLength(1);
  });

  it('answers the favorite as Core holds it when a write fails, and logs why', async () => {
    owner.state.refuseWrites = 503;
    const answer = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), isFavorite: false, needsMediaSource: false },
    });
    expect(answer.status).toBe(200);
    expect(answer.body.isFavorite).toBe(true);
    expect(logger.warn).toHaveBeenCalledWith('HereSphere favorite not saved:', 'unavailable');
  });

  it('sends the owner’s rating in video and scan data, and offers rating writes', async () => {
    owner.state.ratings.set(cubeId, 4);
    const rated = await call(`/heresphere/v/${cubeId}`, {
      body: { ...login(), needsMediaSource: false },
    });
    expect(rated.body).toMatchObject({ rating: 4, writeRating: true });
    const unrated = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), needsMediaSource: false },
    });
    expect(unrated.body).not.toHaveProperty('rating');
    expect(unrated.body.writeRating).toBe(true);
    const scan = await call('/heresphere/scan', { body: login() });
    expect(scan.body.scanData.map((entry) => entry.rating)).toEqual([undefined, 4, undefined]);
    expect(owner.writes()).toEqual([]);
  });

  it('writes a rating edit through Core as a half star, clears it at 0, and ignores repeats', async () => {
    const edit = (rating) =>
      call(`/heresphere/v/${sceneId}`, { body: { ...login(), rating, needsMediaSource: false } });
    expect((await edit(3.7)).body.rating).toBe(3.5);
    expect(owner.state.ratings.get(sceneId)).toBe(3.5);
    expect((await edit(3.5)).body.rating).toBe(3.5);
    const cleared = await edit(0);
    expect(cleared.status).toBe(200);
    expect(cleared.body).not.toHaveProperty('rating');
    expect(owner.state.ratings.has(sceneId)).toBe(false);
    await edit(null);
    await edit(9);
    expect(
      owner
        .writes()
        .map(([headers, path, options]) => [
          headers['Velvet-Device-Protocol'],
          options.method,
          path,
          options.body,
        ])
    ).toEqual([
      [
        'heresphere',
        'PUT',
        `/api/v1/libraries/lib/scenes/${sceneId}/rating?clearGeneration=0`,
        { rating: 3.5 },
      ],
      [
        'heresphere',
        'DELETE',
        `/api/v1/libraries/lib/scenes/${sceneId}/rating?clearGeneration=0`,
        undefined,
      ],
    ]);
  });

  it('offers no rating writes when user data has no ratings, and ignores the edit', async () => {
    owner.state.ratingsServed = false;
    const answer = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), rating: 4, needsMediaSource: false },
    });
    expect(answer.status).toBe(200);
    expect(answer.body).not.toHaveProperty('rating');
    expect(answer.body).toMatchObject({ writeFavorite: true, writeRating: false });
    expect(owner.writes()).toEqual([]);
    const scan = await call('/heresphere/scan', { body: login() });
    expect(scan.body.scanData.some((entry) => 'rating' in entry)).toBe(false);
  });

  it('answers the rating as Core holds it when a write fails, and logs why', async () => {
    owner.state.ratings.set(sceneId, 2);
    owner.state.refuseWrites = 503;
    const answer = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), rating: 5, needsMediaSource: false },
    });
    expect(answer.status).toBe(200);
    expect(answer.body.rating).toBe(2);
    expect(logger.warn).toHaveBeenCalledWith('HereSphere rating not saved:', 'unavailable');
  });

  const eventServerOf = async (id = sceneId) =>
    (await call(`/heresphere/v/${id}`, { body: login() })).body.eventServer;
  const send = (server, event, time) =>
    call(server, {
      body: {
        username: 'viewer',
        id: url(sceneId),
        title: 'Dome scene',
        event,
        time,
        speed: 1,
        utc: 0,
        connectionKey: '',
      },
    });

  it('names an event server only while playing an available scene', async () => {
    const server = await eventServerOf();
    expect(server).toMatch(/^https:\/\/velvet\.example\/heresphere\/e\/[^/]+$/);
    expect(server).not.toContain(device.code);
    const ui = await call(`/heresphere/v/${sceneId}`, {
      body: { ...login(), needsMediaSource: false },
    });
    expect(ui.body).not.toHaveProperty('eventServer');
    expect(await eventServerOf(offlineId)).toBeUndefined();
  });

  it('records a play on the first play, and the resume point on pause and close', async () => {
    const server = await eventServerOf();
    const open = await send(server, 0, 0);
    expect(open.status).toBe(200);
    expect(open.text).toBe('');
    expect(open.headers.get('heresphere-json-version')).toBe('1');
    expect((await send(server, 1, 0)).status).toBe(200);
    clock += 20_000;
    await send(server, 2, 20_000);
    clock += 20_000;
    await send(server, 3, 45_500);

    expect(owner.state.history).toEqual([
      { sceneId, plays: 1, watchedSeconds: 0, durationSeconds: 60 },
      { sceneId, plays: 0, watchedSeconds: 45.5, durationSeconds: 60 },
    ]);
    expect(owner.state.resume.get(sceneId)).toEqual({ positionMs: 45_500, durationMs: 60_000 });
    expect(owner.writes().map(([, path]) => path.split('?')[0])).toEqual([
      `/api/v1/history/${sceneId}`,
      `/api/v1/libraries/lib/scenes/${sceneId}/resume`,
      `/api/v1/history/${sceneId}`,
      `/api/v1/libraries/lib/scenes/${sceneId}/resume`,
    ]);
    expect(
      owner.writes().every(([headers]) => headers['Velvet-Device-Protocol'] === 'heresphere')
    ).toBe(true);
  });

  it('saves a seek at most every 30 seconds and never a point under 10 seconds', async () => {
    const server = await eventServerOf();
    await send(server, 1, 0);
    clock += 5_000;
    await send(server, 1, 30_000);
    clock += 5_000;
    await send(server, 1, 40_000);
    clock += 30_000;
    await send(server, 1, 50_000);
    clock += 5_000;
    await send(server, 2, 5_000);
    expect(
      owner
        .writes()
        .filter(([, path]) => path.includes('/resume'))
        .map(([, , options]) => options.body.positionMs)
    ).toEqual([30_000, 50_000]);
    expect(owner.state.history).toHaveLength(1);
  });

  it('takes the scene’s length from Core, whatever the app says', async () => {
    const server = await eventServerOf();
    await send(server, 1, 0);
    clock += 10_000;
    await send(server, 3, 90_000);
    // Under 5 s remaining, Core treats the point as finished and leaves it out of Continue.
    expect(owner.state.resume.get(sceneId)).toEqual({ positionMs: 60_000, durationMs: 60_000 });
    expect(owner.state.history.at(-1)).toMatchObject({ plays: 0, watchedSeconds: 60 });
    // A duration in the body is never read; past the write gap the pause is saved, clamped.
    clock += HEADSET_WRITE_GAP_MS;
    const forged = await call(server, { body: { event: 2, time: 90_000, durationMs: 1e9 } });
    expect(forged.status).toBe(200);
    const [forgedResume] = owner
      .writes()
      .filter(([, path]) => path.includes('/resume'))
      .slice(-1);
    expect(forgedResume[2].body).toEqual({ positionMs: 60_000, durationMs: 60_000 });
  });

  it('answers an unknown event code with 200 and writes nothing', async () => {
    const server = await eventServerOf();
    const before = owner.request.mock.calls.length;
    const unknown = await call(server, { body: { event: 7, time: 1000 } });
    expect(unknown.status).toBe(200);
    expect(unknown.text).toBe('');
    expect(owner.request.mock.calls).toHaveLength(before);
    expect((await call(server, { body: { event: 'x' } })).status).toBe(400);
  });

  it('records nothing while the owner has personalization off', async () => {
    owner.state.mode = 'off';
    const server = await eventServerOf();
    for (const [event, time] of [
      [1, 0],
      [2, 30_000],
      [3, 40_000],
    ]) {
      clock += 20_000;
      expect((await send(server, event, time)).status).toBe(200);
    }
    expect(owner.writes()).toEqual([]);
  });

  it('drops resume and history writes a clear refused, and still answers 200', async () => {
    const server = await eventServerOf();
    // A clear lands after the client reads the generations, so the write is refused (409).
    const read = owner.request.getMockImplementation();
    owner.request.mockImplementation(async (headers, path, options) => {
      const reply = await read(headers, path, options);
      if (path === '/api/v1/user-data') {
        owner.clear('resume');
        owner.clear('history');
      }
      return reply;
    });
    const answer = await send(server, 1, 20_000);
    expect(answer.status).toBe(200);
    expect(answer.text).toBe('');
    expect(owner.state.resume.size).toBe(0);
    expect(owner.state.history).toEqual([]);
    expect(logger.warn).toHaveBeenCalledWith('HereSphere playback not saved:', 'dropped, dropped');
  });

  it('answers 200 even when Core fails', async () => {
    const server = await eventServerOf();
    owner.state.refuseWrites = 503;
    const answer = await send(server, 1, 20_000);
    expect(answer.status).toBe(200);
    expect(answer.text).toBe('');
  });

  it('keeps event grants and media grants apart', async () => {
    const play = await call(`/heresphere/v/${sceneId}`, { body: login() });
    const grantOf = (link) => new URL(link).pathname.split('/')[3];
    const events = grantOf(play.body.eventServer);
    for (const path of [
      `/deovr/m/${events}/original/${sceneId}/${renditionId}/video.mp4`,
      `/deovr/m/${events}/hls/${sceneId}/${renditionId}/2160/equirectangular_180/immersive/unknown/master.m3u8`,
      `/deovr/m/${events}/funscript/${sceneId}`,
      `/deovr/m/${events}/resource/cover.jpg`,
    ]) {
      expect((await call(path, { method: 'GET' })).status, path).toBe(404);
    }
    const hls = grantOf(play.body.media.find((entry) => entry.name === 'hls').sources[0].url);
    const cover = grantOf(play.body.thumbnailImage);
    for (const grant of [hls, cover, `${events}x`]) {
      const answer = await call(`/heresphere/e/${grant}`, { body: { event: 1, time: 0 } });
      expect(answer.status).toBe(404);
      expect(answer.headers.get('heresphere-json-version')).toBe('1');
    }
    expect(owner.writes()).toEqual([]);
  });

  it('stops events as soon as Core revokes the credential, and refuses a malformed one', async () => {
    const server = await eventServerOf();
    expect((await call(server, { body: { event: 'x', time: 0 } })).status).toBe(400);
    expect((await call(server, { body: { event: 1, time: -1 } })).status).toBe(400);
    core.revoke(device.id);
    expect((await send(server, 1, 0)).status).toBe(404);
    expect(owner.writes()).toEqual([]);
  });

  it('stops sign-in and media as soon as Core revokes the credential', async () => {
    const play = await call(`/heresphere/v/${sceneId}`, { body: login() });
    const hls = play.body.media.find((entry) => entry.name === 'hls').sources[0].url;
    expect((await call(hls, { method: 'GET' })).status).toBe(200);
    core.revoke(device.id);
    expect((await call(hls, { method: 'GET' })).status).toBe(404);
    expect((await call('/heresphere', { body: login() })).body.access).toBe(-1);
  });

  it('answers errors in JSON with the version header', async () => {
    const answers = [
      await call('/heresphere/v/not-a-scene', { body: login() }),
      await call(`/heresphere/v/${missingId}`, { body: login() }),
      await call('/heresphere', { body: '{not json' }),
      await call('/heresphere/nowhere', { method: 'GET' }),
    ];
    expect(answers.map((answer) => answer.status)).toEqual([400, 404, 400, 404]);
    for (const answer of answers) {
      expect(answer.headers.get('heresphere-json-version')).toBe('1');
      expect(answer.body).toHaveProperty('error');
    }
  });

  it('fails closed with 503 when Velvet Server cannot verify credentials', async () => {
    await start({ tokenStore: createUnavailableDeviceCredentials() });
    const library = await call('/heresphere', { body: login() });
    expect(library.status).toBe(503);
    expect(library.headers.get('heresphere-json-version')).toBe('1');
    expect(library.body.access).toBe(-1);
  });
});

describe('the HereSphere failed-login budget', () => {
  it('answers 429 after 20 refused sign-ins from one address, with the version header', async () => {
    const app = express();
    app.use(
      '/heresphere',
      createHereSphereRouter({
        catalog: {},
        playback: null,
        identity: { authDisabled: false, resolveHereSphere: async () => ({ status: 'invalid' }) },
        grants: createDeoVRMediaGrants({ secret: GRANT_SECRET }),
        publicUrl: BASE,
        logger: { error: vi.fn() },
      })
    );
    const call = caller(await listen(app));
    for (let attempt = 0; attempt < 20; attempt += 1) {
      const refused = await call('/heresphere', { body: { username: 'guess', password: 'wrong' } });
      expect(refused.status).toBe(200);
      expect(refused.body.access).toBe(-1);
    }
    const limited = await call('/heresphere', { body: { username: 'guess', password: 'wrong' } });
    expect(limited.status).toBe(429);
    expect(limited.headers.get('heresphere-json-version')).toBe('1');
  });

  const budgetApp = (resolveHereSphere) => {
    const app = express();
    app.use(
      '/heresphere',
      createHereSphereRouter({
        catalog: {},
        playback: null,
        identity: { authDisabled: false, resolveHereSphere },
        grants: createDeoVRMediaGrants({ secret: GRANT_SECRET }),
        publicUrl: BASE,
        logger: { error: vi.fn() },
      })
    );
    return app;
  };

  it('never refuses signed-in requests because others are still in flight', async () => {
    const slow = async () => {
      await new Promise((resolve) => setTimeout(resolve, 50));
      return {
        status: 'authenticated',
        actor: { userId: 'u', accountId: 'a', tokenId: 't', coreHeaders: null },
        credential: { username: 'viewer', code: 'code' },
      };
    };
    const call = caller(await listen(budgetApp(slow)));
    const answers = await Promise.all(
      Array.from({ length: 40 }, () => call('/heresphere/auth', { body: {} }))
    );
    expect(answers.map((answer) => answer.status)).toEqual(Array(40).fill(200));
  });

  it('never counts a missing credential', async () => {
    const none = async () => ({ status: 'missing' });
    const call = caller(await listen(budgetApp(none)));
    for (let attempt = 0; attempt < 30; attempt += 1) {
      const answer = await call('/heresphere', { body: {} });
      expect(answer.status).toBe(200);
      expect(answer.body.access).toBe(0);
    }
  });

  it('never counts an outage or an identity throttle against the address', async () => {
    let status = 'unavailable';
    const resolve = async () =>
      status === 'throttled' ? { status, retryAfterSeconds: 7 } : { status };
    const call = caller(await listen(budgetApp(resolve)));
    for (let attempt = 0; attempt < 25; attempt += 1) {
      expect((await call('/heresphere', { body: {} })).status).toBe(503);
    }
    status = 'throttled';
    for (let attempt = 0; attempt < 25; attempt += 1) {
      const answer = await call('/heresphere', { body: {} });
      expect(answer.status).toBe(429);
      expect(answer.headers.get('retry-after')).toBe('7');
    }
    status = 'missing';
    expect((await call('/heresphere', { body: {} })).status).toBe(200);
  });
});

describe('HereSphere writes with authentication off', () => {
  const openApp = async (ownerRequest) => {
    const app = express();
    app.use(
      '/heresphere',
      createHereSphereRouter({
        catalog: {
          getLibraryId: vi.fn(async () => 'lib'),
          getSceneDetails: vi.fn(async (id) => ({
            scene: sceneOf(id),
            summary: summaryOf(id),
            markers: [],
          })),
        },
        playback: { ownerRequest, ownerJson: vi.fn(async () => null) },
        identity: createDeviceIdentity({ authDisabled: true, tokenStore: null }),
        grants: createDeoVRMediaGrants({ secret: GRANT_SECRET }),
        publicUrl: BASE,
        logger: { error: vi.fn(), warn: vi.fn() },
      })
    );
    return caller(await listen(app));
  };

  it('refuses a favorite edit and offers no writes, since any site could post them', async () => {
    const ownerRequest = vi.fn();
    const call = await openApp(ownerRequest);
    const write = await call(`/heresphere/v/${sceneId}`, { body: { isFavorite: true } });
    expect(write.status).toBe(403);
    expect(write.headers.get('heresphere-json-version')).toBe('1');
    expect(write.body).toEqual({ error: 'HereSphere writes need a media player code' });
    const read = await call(`/heresphere/v/${sceneId}`, { body: { needsMediaSource: true } });
    expect(read.status).toBe(200);
    expect(read.body.writeFavorite).toBe(false);
    expect(read.body).not.toHaveProperty('eventServer');
    // deleteFile is never a write: ignored, not refused.
    expect((await call(`/heresphere/v/${sceneId}`, { body: { deleteFile: true } })).status).toBe(
      200
    );
    expect(ownerRequest).not.toHaveBeenCalled();
  });

  it('refuses a rating edit too, and offers no rating writes', async () => {
    const ownerRequest = vi.fn();
    const call = await openApp(ownerRequest);
    const write = await call(`/heresphere/v/${sceneId}`, { body: { rating: 4 } });
    expect(write.status).toBe(403);
    expect(write.body).toEqual({ error: 'HereSphere writes need a media player code' });
    const read = await call(`/heresphere/v/${sceneId}`, {
      body: { rating: null, needsMediaSource: false },
    });
    expect(read.status).toBe(200);
    expect(read.body.writeRating).toBe(false);
    expect(ownerRequest).not.toHaveBeenCalled();
  });

  it('refuses events first, even for a validly sealed events grant', async () => {
    const ownerRequest = vi.fn();
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const app = express();
    app.use(
      '/heresphere',
      createHereSphereRouter({
        catalog: { getLibraryId: vi.fn(async () => 'lib') },
        playback: { ownerRequest, ownerJson: vi.fn(async () => null) },
        identity: createDeviceIdentity({ authDisabled: true, tokenStore: null }),
        grants,
        publicUrl: BASE,
        logger: { error: vi.fn(), warn: vi.fn() },
      })
    );
    const call = caller(await listen(app));
    const grant = grants.issue({
      userId: 'dev',
      sceneId,
      delivery: { kind: 'events', durationMs: 60_000 },
      lifetimeMs: 60_000,
    });
    const event = await call(`/heresphere/e/${grant}`, { body: { event: 1, time: 20_000 } });
    expect(event.status).toBe(403);
    expect(event.headers.get('heresphere-json-version')).toBe('1');
    expect(event.body).toEqual({ error: 'HereSphere writes need a media player code' });
    // Even a malformed body is a 403 first.
    expect((await call('/heresphere/e/any-grant', { body: { event: 9 } })).status).toBe(403);
    expect(ownerRequest).not.toHaveBeenCalled();
  });
});
