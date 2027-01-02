// @vitest-environment node
import crypto from 'node:crypto';
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { createDeviceIdentity } from '../../../server/device-identity.js';
import { createUnavailableDeviceCredentials } from '../../../server/core-device-credentials.js';
import {
  createFakeCoreDeviceCredentials,
  FAKE_OWNER_ACCOUNT,
} from '../../../test/fakeCoreDeviceCredentials.js';
import {
  createDeoVRMediaGrants,
  createDeoVRRouter,
  resolveDeoVRGrantKey,
} from './deovr-protocol-routes.js';

const GRANT_SECRET = 'deovr-grant-secret-0123456789abcdef';
const sceneId = '22222222-2222-4222-8222-222222222222';
const SESSION_ACCOUNT = '45945dcbdc05a69435ad1835b8ca551c55b08cb238737a0025ace544537ce64e';
const otherSceneId = '33333333-3333-4333-8333-333333333333';
const renditionId = '44444444-4444-4444-8444-444444444444';
const tagId = '55555555-5555-4555-8555-555555555555';
const artwork = '/api/v1/libraries/lib/generated-assets/art/content';
const scene = {
  id: sceneId,
  numericId: 77,
  title: 'VR Scene',
  artworkState: 'ready',
  artworkUrl: artwork,
  editions: [
    {
      id: 'edition-1',
      presentations: [
        {
          id: 'presentation-1',
          projection: 'equirectangular_180',
          horizontalFov: 180,
          stereoLayout: 'side_by_side',
          eyeOrder: 'left_first',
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
              availability: [{ available: true }],
              seekAssets: [{ type: 'seek_video', status: 'missing', url: '' }],
              timedActions: [{ assetId: 'a', axis: 'stroke', status: 'playable', enabled: true }],
            },
          ],
        },
      ],
    },
  ],
};
const summary = {
  id: sceneId,
  title: 'VR Scene',
  durationMs: 60_000,
  artworkState: 'ready',
  artworkUrl: artwork,
};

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

describe('DeoVR protocol routes', () => {
  let core;
  let store;
  let device;
  let playback;
  let catalog;
  let origin;
  let sessionUser;
  let sessionStore;

  const start = async (tokenStore = store, { authDisabled = false } = {}) => {
    const identity = createDeviceIdentity({ authDisabled, tokenStore });
    const app = express();
    app.use((req, _res, next) => {
      if (sessionUser) {
        req.session = { user: sessionUser, tokens: { access_token: 'session-access-token' } };
        req.sessionID = 'browser-session-1';
      }
      // express-session's store, read by id on every media request.
      req.sessionStore = {
        get: (id, callback) => callback(null, sessionStore.get(id) || null),
      };
      next();
    });
    app.use(
      '/deovr',
      createDeoVRRouter({
        catalog,
        playback,
        identity,
        grants: createDeoVRMediaGrants({ secret: GRANT_SECRET }),
        publicUrl: 'https://velvet.example',
        logger: { error: vi.fn() },
        loginRateLimiter: (_req, _res, next) => next(),
        // Core's principal digest for the browser session's access token.
        sessionAccounts: {
          accountIdFor: async (session) =>
            session?.tokens?.access_token === 'session-access-token' ? SESSION_ACCOUNT : null,
        },
        sessionMedia: {
          fetchResource: async (_session, _res, path, options) =>
            catalog.fetchResource(path, options),
        },
      })
    );
    const server = http.createServer(app);
    servers.push(server);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    origin = `http://127.0.0.1:${server.address().port}`;
  };

  const get = async (path, init = {}) => {
    const response = await fetch(`${origin}${path.replace('https://velvet.example', '')}`, init);
    const text = await response.text();
    let body = text;
    try {
      body = JSON.parse(text);
    } catch {
      // non-JSON body
    }
    return { status: response.status, body, text };
  };

  beforeEach(async () => {
    sessionUser = null;
    sessionStore = new Map();
    // Velvet Server verifies the credentials.
    core = createFakeCoreDeviceCredentials();
    store = core.verifier;
    device = core.create({ username: 'viewer', deviceName: 'Quest', purpose: 'deovr' });
    catalog = {
      getLibraryId: vi.fn(async () => 'lib'),
      getSceneDetails: vi.fn(async (id) =>
        id === sceneId ? { scene, summary, markers: [] } : { scene: null }
      ),
      listScenePage: vi.fn(async (params) => ({
        items: params.video === 'flat' && !params.studioId ? [] : [summary],
        total: 1,
        nextCursor: params.video === 'vr' && params.sort === 'created_at' ? 'page-2' : null,
      })),
      listScenesByIds: vi.fn(async () => []),
      listEntityDirectory: vi.fn(async (kind) =>
        kind === 'studio' ? [{ id: tagId, name: 'Mixed Studio', sceneCount: 4 }] : []
      ),
      listFeaturedCategories: vi.fn(async () => [{ tagId, name: 'VR180', sceneCount: 3 }]),
      resolveSceneNumber: vi.fn(async (number) => (number === '77' ? sceneId : null)),
      requestSeekVideo: vi.fn(async () => true),
      fetchResource: vi.fn(
        async () =>
          new Response(new Uint8Array([0xff, 0xd8]), {
            status: 200,
            headers: { 'content-type': 'image/jpeg' },
          })
      ),
    };
    playback = {
      previewScene: vi.fn(),
      streamScene: vi.fn(async (req, res) =>
        res.json({
          user: req.deovrUser.userId,
          grant: req.deovrMediaGrant,
          owner: req.deovrUser.coreHeaders || null,
          session: req.headsetSession?.sessionID || null,
        })
      ),
      streamResource: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
      streamTimedAction: vi.fn(async (req, res, _id, axis) =>
        res.json({ user: req.deovrUser.userId, axis })
      ),
      streamOriginal: vi.fn(async (req, res, id, rendition) =>
        res.json({ user: req.deovrUser.userId, id, rendition, range: req.headers.range || null })
      ),
      fetchOwnerJson: vi.fn(async () => ({ items: [], nextCursor: null })),
      requestSeekVideo: vi.fn(async () => ({ status: 202, retryAfter: 0 })),
      fetchArtwork: vi.fn(async (_req, path, options) => catalog.fetchResource(path, options)),
    };
    await start();
  });

  const credential = () => encodeURIComponent(`viewer:${device.code}`);

  it('keeps a requested video mode on every list and link and defaults to VR first', async () => {
    const all = await get(`/deovr?token=${credential()}`);
    expect(all.status).toBe(200);
    // VR first, with the flat scenes in their own 2D list.
    expect(catalog.listScenePage).toHaveBeenCalledWith(expect.objectContaining({ video: 'vr' }));
    expect(catalog.listScenePage).toHaveBeenCalledWith(expect.objectContaining({ video: 'flat' }));
    expect(catalog.listEntityDirectory.mock.calls.at(-1)[1]).toEqual({ video: '', limit: 8 });
    for (const video of ['vr', 'flat']) {
      const library = await get(`/deovr?token=${credential()}&video=${video}`);
      expect(library.status).toBe(200);
      const before = catalog.listScenePage.mock.calls.length;
      await get(`/deovr?token=${credential()}&video=${video}`);
      const lists = catalog.listScenePage.mock.calls.slice(before).map(([params]) => params);
      expect(lists.every((params) => params.video === video)).toBe(true);
      expect(catalog.listEntityDirectory.mock.calls.at(-1)[1]).toEqual({ video, limit: 8 });
      const studio = library.body.scenes.find((tab) => tab.name === 'Studio: Mixed Studio');
      expect(catalog.listScenePage).toHaveBeenCalledWith(
        expect.objectContaining({ studioId: tagId, video })
      );
      const link = studio.list[0].video_url;
      expect(new URL(link).searchParams.get('video')).toBe(video);
      const page = await get(`/deovr/studio/${tagId}/2?token=${credential()}&video=${video}`);
      expect(page.status).toBe(200);
      expect(catalog.listScenePage).toHaveBeenLastCalledWith(
        expect.objectContaining({ studioId: tagId, video })
      );
    }
  });

  it('answers a deep link with app-proxy media URLs that never contain the device code', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}&dpr=2`);

    expect(video.status).toBe(200);
    expect(video.body).toMatchObject({
      id: 77,
      screenType: 'dome',
      stereoMode: 'sbs',
      is3d: true,
    });
    expect(video.text).not.toContain(device.code);
    expect(video.text).not.toContain('viewer%3A');
    const [original, hls] = video.body.encodings;
    expect(original.name).toBe('h265');
    expect(original.videoSources[0].url).toMatch(
      new RegExp(
        `^https://velvet\\.example/deovr/m/[^/]+/original/${sceneId}/${renditionId}/video\\.mp4$`
      )
    );
    expect(hls.name).toBe('hls');
    const streamUrl = hls.videoSources[0].url;
    expect(streamUrl).toMatch(
      new RegExp(
        `^https://velvet\\.example/deovr/m/[^/]+/hls/${sceneId}/${renditionId}/2160/equirectangular_180/immersive/unknown/master\\.m3u8$`
      )
    );
    expect(video.body.thumbnailUrl).toMatch(
      /^https:\/\/velvet\.example\/deovr\/m\/[^/]+\/resource\/cover\.jpg$/
    );
    expect(video.body.fleshlight[0].url).toContain('/deovr/m/');

    const stream = await get(streamUrl);
    expect(stream.status).toBe(200);
    expect(stream.body.user).toBe(device.userId);
    expect(playback.streamScene.mock.calls[0][2]).toBe(sceneId);
    // The rung names the scene's projection and asks for immersive playback (review item 3).
    // A copy rung wider than 4096 is not offered H.264, its bitrate is sealed,
    // and its session is bound to the grant.
    expect(playback.streamScene.mock.calls[0][3]).toEqual({
      renditionId,
      maxHeight: 2160,
      // Within 4096 on both sides: one rung, which Core copies or converts.
      maxWidth: 3840,
      maxBitrate: 80_000_000,
      maxFrameRate: 60,
      maxH264Level: 52,
      maxHevcLevel: 0,
      videoCodecs: ['h264', 'hevc'],
      binding: expect.stringContaining(`deovr-v2\n${sceneId}\n`),
      projection: 'equirectangular_180',
      xrMode: 'immersive',
      devicePresentationClass: 'spatial_vr',
    });
    // The media request was verified through Core again and plays as the credential's owner.
    expect(stream.body.owner).toMatchObject({
      'Velvet-Device-Credential': Buffer.from(`viewer:${device.code}`).toString('base64'),
      'Velvet-Device-Protocol': 'deovr',
    });
    expect(core.calls.at(-1).headers['Velvet-Device-Protocol']).toBe('deovr');
    // The grant carries the credential sealed, never readable.
    const grant = new URL(streamUrl).pathname.split('/')[3];
    expect(Buffer.from(grant.split('.')[0], 'base64url').toString()).not.toContain(device.code);

    const thumbnail = await fetch(`${origin}${new URL(video.body.thumbnailUrl).pathname}`);
    expect(thumbnail.status).toBe(200);
    expect(catalog.fetchResource).toHaveBeenCalledWith(artwork, expect.any(Object));
  });

  it('reads a video detail for the credential owner, so Core counts the open against them', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    expect(video.status).toBe(200);
    const [, options] = catalog.getSceneDetails.mock.calls.at(-1);
    // The owner's full principal digest, as Core reported it for the credential.
    expect(options).toEqual({ actingAccount: expect.stringMatching(/^[0-9a-f]{64}$/) });
    expect(options.actingAccount.slice(0, 32)).toBe(device.userId);
  });

  it('opens for a browser-session user’s Core account and plays as the session', async () => {
    sessionUser = { id: 'session-user' };
    sessionStore.set('browser-session-1', { user: sessionUser });
    const video = await get(`/deovr/video/${sceneId}`);
    expect(video.status).toBe(200);
    expect(catalog.getSceneDetails.mock.calls.at(-1)[1]).toEqual({
      actingAccount: SESSION_ACCOUNT,
    });
    // The media grant carries the session to the stream, which sends no cookie.
    sessionUser = null;
    const stream = await get(
      video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources[0].url
    );
    expect(stream.status).toBe(200);
    expect(stream.body).toMatchObject({
      user: 'session-user',
      owner: null,
      session: 'browser-session-1',
    });
  });

  it('consumes one extra slash after the /deovr mount, as Express 4 did', async () => {
    const video = await get(`/deovr//video/${sceneId}?token=${credential()}`);
    expect(video.status).toBe(200);
    expect(video.body).toMatchObject({ id: 77 });
    expect((await get(`/deovr///video/${sceneId}?token=${credential()}`)).status).toBe(404);
  });

  it('keeps the query credential only on navigation links', async () => {
    const library = await get(`/deovr?token=${credential()}`);

    expect(library.body.authorized).toBe('1');
    const recent = library.body.scenes.find((tab) => tab.name === 'Recently Added').list[0];
    expect(recent.video_url).toBe(
      `https://velvet.example/deovr/video/${sceneId}?token=${credential()}`
    );
    expect(recent.thumbnailUrl).not.toContain('token=');
    const category = library.body.scenes.find((tab) => tab.name === 'Category: VR180').list[0];
    expect(category.video_url).toContain(`token=${credential()}`);
    expect(category.thumbnailUrl).not.toContain('token=');
  });

  it('supports the DeoVR login form without repeating the credential in links', async () => {
    const library = await get('/deovr', {
      method: 'POST',
      headers: { 'Content-Type': 'application/x-www-form-urlencoded' },
      body: `login=viewer&password=${encodeURIComponent(device.code)}`,
    });

    expect(library.body.authorized).toBe('1');
    expect(library.text).not.toContain(device.code);
    expect(library.text).not.toContain('token=');
  });

  it('reports DeoVR authorization states', async () => {
    expect((await get('/deovr')).body).toEqual({ authorized: '0', scenes: [] });
    expect((await get('/deovr?token=viewer:wrong-code')).body).toEqual({
      authorized: '-1',
      scenes: [],
    });
    expect((await get(`/deovr/video/${sceneId}`)).status).toBe(401);
  });

  it('does not let a path-only artwork grant open another scene', async () => {
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const grant = grants.issue({
      userId: device.userId,
      tokenId: device.id,
      credential: `viewer:${device.code}`,
      path: '/api/v1/libraries/lib/generated-assets/art/content',
    });

    expect((await get(`/deovr/m/${grant}/stream/${sceneId}`)).status).toBe(404);
    expect((await get(`/deovr/m/${grant}/funscript/${sceneId}`)).status).toBe(404);
    expect(
      (await get(`/deovr/m/${grant}/original/${sceneId}/${renditionId}/video.mp4`)).status
    ).toBe(404);
    expect(
      (
        await get(
          `/deovr/m/${grant}/hls/${sceneId}/${renditionId}/2160/rectilinear/flat/unknown/master.m3u8`
        )
      ).status
    ).toBe(404);
  });

  it('rejects tampered, expired-scope and cross-scene media grants', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    const streamPath = new URL(video.body.encodings[1].videoSources[0].url).pathname;
    const grant = streamPath.split('/')[3];

    expect((await get(streamPath.replace(grant, `${grant}x`))).status).toBe(404);
    expect((await get(`/deovr/m/${grant}/stream/${otherSceneId}`)).status).toBe(404);
    expect((await get(`/deovr/m/not-a-grant/resource`)).status).toBe(404);
  });

  it('stops media grants and navigation as soon as Core revokes the credential', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    const streamPath = new URL(video.body.encodings[1].videoSources[0].url).pathname;
    expect((await get(streamPath)).status).toBe(200);

    core.revoke(device.id);

    expect((await get(streamPath)).status).toBe(404);
    expect((await get(`/deovr/video/${sceneId}?token=${credential()}`)).status).toBe(401);
  });

  it('answers 429 once a client has presented too many invalid tokens', async () => {
    for (let attempt = 0; attempt < 20; attempt += 1) {
      const headers = { 'X-DeoVR-Token': `guess${attempt}:wrong-code` };
      expect((await get(`/deovr/video/${sceneId}`, { headers })).status).toBe(401);
    }

    const response = await fetch(`${origin}/deovr?token=${credential()}`);
    expect(response.status).toBe(429);
    expect(Number(response.headers.get('retry-after'))).toBeGreaterThan(0);
    expect(await response.json()).toMatchObject({ authorized: '-1', scenes: [] });
  });

  it('refuses a grant for another credential than the one it carries', async () => {
    const other = core.create({ username: 'viewer', purpose: 'deovr' });
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const issue = (credentialValue) =>
      grants.issue({
        userId: device.userId,
        tokenId: device.id,
        ...(credentialValue ? { credential: credentialValue } : {}),
        path: artwork,
      });
    expect(
      (await get(`/deovr/m/${issue(`viewer:${device.code}`)}/resource/cover.jpg`)).status
    ).toBe(200);
    expect((await get(`/deovr/m/${issue(`viewer:${other.code}`)}/resource/cover.jpg`)).status).toBe(
      404
    );
    expect((await get(`/deovr/m/${issue('')}/resource/cover.jpg`)).status).toBe(404);
  });

  it('fails closed with 503 when Velvet Server cannot verify credentials', async () => {
    await start(createUnavailableDeviceCredentials());

    expect((await get(`/deovr?token=${credential()}`)).status).toBe(503);
    expect((await get(`/deovr/video/${sceneId}?token=${credential()}`)).status).toBe(503);
  });

  it('reads a scene for its viewer, so two owners get two probe shares', async () => {
    await get(`/deovr/video/${sceneId}?token=${credential()}`);
    sessionUser = { id: 'session-user' };
    await get(`/deovr/video/${sceneId}`);
    const owners = catalog.getSceneDetails.mock.calls.map((call) => call[1]?.actingAccount);
    expect(owners).toEqual([FAKE_OWNER_ACCOUNT, SESSION_ACCOUNT]);
  });

  it('serves in-app funscripts to the signed-in browser session', async () => {
    expect((await get(`/deovr/funscript/${sceneId}`)).status).toBe(401);
    sessionUser = { id: 'session-user' };

    const script = await get(`/deovr/funscript/${sceneId}`);
    expect(script).toMatchObject({ status: 200, body: { user: 'session-user' } });
  });

  it('validates identifiers before reaching the catalog', async () => {
    expect((await get(`/deovr/video/..%2Fetc?token=${credential()}`)).status).toBe(400);
    expect((await get(`/deovr/studio/not-a-uuid?token=${credential()}`)).status).toBe(400);
    expect(catalog.getSceneDetails).not.toHaveBeenCalled();
  });

  it('streams the original file directly with byte ranges', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    const original = await get(video.body.encodings[0].videoSources[0].url, {
      headers: { Range: 'bytes=0-99' },
    });
    expect(original.body).toEqual({
      user: device.userId,
      id: sceneId,
      rendition: renditionId,
      range: 'bytes=0-99',
    });
    const path = new URL(video.body.encodings[0].videoSources[0].url).pathname;
    expect((await get(path.replace('video.mp4', 'video.exe'))).status).toBe(404);
  });

  it('links only videos and pages lists by numbered selection URLs (review item 6)', async () => {
    const library = await get(`/deovr?token=${credential()}`);
    for (const entry of library.body.scenes.flatMap((tab) => tab.list)) {
      expect(new URL(entry.video_url).pathname).toMatch(/^\/deovr\/video\//);
      expect(entry).toHaveProperty('videoLength');
    }
    const second = await get(`/deovr/browse/recent/2?token=${credential()}`);
    expect(second.status).toBe(200);
    expect(second.body.scenes[0].name).toBe('Recently Added (page 2)');
    expect(catalog.listScenePage).toHaveBeenLastCalledWith(
      expect.objectContaining({ cursor: 'page-2', video: 'vr' })
    );
    const tagPage = await get(`/deovr/tag/${tagId}?token=${credential()}&name=VR180`);
    expect(tagPage.body.scenes[0]).toMatchObject({ name: 'VR180' });
    expect(catalog.listScenePage).toHaveBeenLastCalledWith(expect.objectContaining({ tagId }));
    expect((await get(`/deovr/browse/nothing?token=${credential()}`)).status).toBe(404);
    expect((await get(`/deovr/browse/recent/0?token=${credential()}`)).status).toBe(404);
    expect(catalog.getSceneDetails).not.toHaveBeenCalled();
  });

  it("maps DeoVR's numeric id back to the scene through Core", async () => {
    const video = await get(`/deovr/number/77?token=${credential()}`);
    expect(video.status).toBe(200);
    expect(video.body).toMatchObject({ id: 77, title: 'VR Scene' });
    expect((await get(`/deovr/number/78?token=${credential()}`)).status).toBe(404);
    expect((await get(`/deovr/number/x7?token=${credential()}`)).status).toBe(400);
  });

  it('leaves out a scene DeoVR cannot show (review item 3)', async () => {
    const cubemap = structuredClone(scene);
    cubemap.editions[0].presentations[0].projection = 'cubemap_360';
    catalog.getSceneDetails.mockResolvedValue({ scene: cubemap, summary, markers: [] });
    expect((await get(`/deovr/video/${sceneId}?token=${credential()}`)).status).toBe(404);
  });

  it('asks Core for a missing or failed seek video as the owner, within its bounds', async () => {
    await get(`/deovr/video/${sceneId}?token=${credential()}`);
    await get(`/deovr/video/${sceneId}?token=${credential()}`);
    expect(playback.requestSeekVideo).toHaveBeenCalledTimes(1);
    expect(playback.requestSeekVideo.mock.calls[0][0].deovrUser.coreHeaders).toBeTruthy();
    expect(playback.requestSeekVideo.mock.calls[0].slice(1)).toEqual([sceneId, renditionId]);

    // A failed one is asked for again (Core retries it while attempts remain); over Core's bound
    // this credential stops asking.
    const failed = structuredClone(scene);
    failed.id = otherSceneId;
    failed.editions[0].presentations[0].renditions[0].seekAssets = [
      { type: 'seek_video', status: 'failed', url: '' },
    ];
    catalog.getSceneDetails.mockResolvedValue({ scene: failed, summary, markers: [] });
    playback.requestSeekVideo.mockResolvedValue({ status: 429, retryAfter: 600 });
    await get(`/deovr/video/${otherSceneId}?token=${credential()}`);
    expect(playback.requestSeekVideo).toHaveBeenCalledTimes(2);
    const third = structuredClone(failed);
    third.editions[0].presentations[0].renditions[0].id = '66666666-6666-4666-8666-666666666666';
    catalog.getSceneDetails.mockResolvedValue({ scene: third, summary, markers: [] });
    await get(`/deovr/video/${otherSceneId}?token=${credential()}`);
    expect(playback.requestSeekVideo).toHaveBeenCalledTimes(2);
  });

  it('checks every page of the owner favorites (review item 9)', async () => {
    playback.fetchOwnerJson.mockImplementation(async (_req, path) => {
      if (!path.includes('/favorites')) return null;
      const cursor = new URL(path, 'http://core').searchParams.get('cursor');
      return cursor
        ? { items: [{ scene: summary }], nextCursor: null }
        : { items: [{ scene: { id: otherSceneId } }], nextCursor: 'favorites-2' };
    });
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    expect(video.body.isFavorite).toBe(true);
  });

  it('gives scene media grants the scene duration plus 30 minutes (review item 10)', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    const grant = new URL(video.body.encodings[0].videoSources[0].url).pathname.split('/')[3];
    const claims = JSON.parse(Buffer.from(grant.split('.')[0], 'base64url').toString());
    const lifetime = claims.e * 1000 - Date.now();
    expect(lifetime).toBeGreaterThan(60_000 + 29 * 60_000);
    expect(lifetime).toBeLessThan(60_000 + 31 * 60_000);
  });

  it('reports the owner favorite and reads user data with the player credential', async () => {
    playback.fetchOwnerJson.mockImplementation(async (_req, path) =>
      path.includes('/favorites') ? { items: [{ scene: summary }], nextCursor: null } : null
    );
    // Favorites are read again through the browse read, which carries frame formats.
    catalog.listScenesByIds.mockImplementation(async (ids) =>
      ids.includes(sceneId) ? [summary] : []
    );
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    expect(video.body.isFavorite).toBe(true);
    const library = await get(`/deovr?token=${credential()}`);
    expect(library.body.scenes.map((tab) => tab.name)).toContain('Favorites');
    expect(playback.fetchOwnerJson.mock.calls[0][0].deovrUser.coreHeaders).toBeTruthy();
  });

  it('asks Core for the delivery the JSON describes, per headset', async () => {
    const quest3 = { headers: { 'User-Agent': 'DeoVR/14.2 (Oculus Quest 3; Android 14)' } };
    const cases = [
      // [presentation overrides, JSON, mode, Core options]
      [
        {},
        { screenType: 'dome', stereoMode: 'sbs', is3d: true },
        'immersive',
        { xrMode: 'immersive', devicePresentationClass: 'spatial_vr' },
      ],
      [
        { projection: 'rectilinear', stereoLayout: 'side_by_side' },
        { screenType: 'flat', stereoMode: 'sbs', is3d: true },
        'immersive',
        { xrMode: 'immersive', devicePresentationClass: 'spatial_vr' },
      ],
      [
        { projection: 'rectilinear', stereoLayout: 'top_bottom' },
        { screenType: 'flat', stereoMode: 'tb', is3d: true },
        'immersive',
        { xrMode: 'immersive', devicePresentationClass: 'spatial_vr' },
      ],
      [
        { projection: 'rectilinear', stereoLayout: 'side_by_side', eyeOrder: 'right_first' },
        { screenType: 'flat', stereoMode: 'off', is3d: false },
        'mono',
        { vrViewModes: ['derived_2d'], flatEyeMode: 'left' },
      ],
      [
        { projection: 'rectilinear', stereoLayout: 'mono', eyeOrder: 'not_applicable' },
        { screenType: 'flat', stereoMode: 'off', is3d: false },
        'flat',
        {},
      ],
    ];
    for (const [overrides, json, mode, options] of cases) {
      const variant = structuredClone(scene);
      Object.assign(variant.editions[0].presentations[0], overrides);
      catalog.getSceneDetails.mockResolvedValue({ scene: variant, summary, markers: [] });
      const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, quest3);
      expect(video.body).toMatchObject(json);
      const hls = video.body.encodings.find((encoding) => encoding.name === 'hls');
      const rung = hls.videoSources[0].url;
      expect(rung).toContain(`/${mode}/quest3/master.m3u8`);
      playback.streamScene.mockClear();
      await get(rung);
      expect(playback.streamScene.mock.calls[0][3]).toEqual({
        renditionId,
        maxHeight: 2160,
        // The 3840 x 2160 frame is within H.264 level 5.2: one rung at its own width, which
        // Core copies or converts; one eye (1920 x 2160) is fitted to the eye (round 6).
        maxWidth: mode === 'mono' ? 1920 : 3840,
        maxBitrate: 80_000_000,
        maxFrameRate: 60,
        maxH264Level: 52,
        maxHevcLevel: 61,
        videoCodecs: ['h264', 'hevc', 'vp9', 'av1'],
        binding: expect.any(String),
        projection: overrides.projection || 'equirectangular_180',
        ...options,
      });
      // The script session is planned the same way.
      playback.streamTimedAction.mockClear();
      await get(video.body.fleshlight[0].url);
      expect(playback.streamTimedAction.mock.calls[0][4]).toEqual({
        renditionId,
        maxWidth: 1280,
        maxHeight: 1280,
        maxBitrate: 8_000_000,
        projection: overrides.projection || 'equirectangular_180',
        ...options,
      });
      // A right-first scene has no packed original; the others do.
      expect(video.body.encodings.map((encoding) => encoding.name)).toEqual(
        mode === 'mono' ? ['hls'] : ['h265', 'hls']
      );
    }
  });

  const quest3 = { headers: { 'User-Agent': 'DeoVR/14.2 (Oculus Quest 3; Android 14)' } };
  const grantOf = (url) => new URL(url).pathname.split('/')[3];
  const pathOf = (url) => new URL(url).pathname;

  it('opens only the media a grant seals, whatever the URL says', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, quest3);
    const original = pathOf(video.body.encodings[0].videoSources[0].url);
    const rung = pathOf(video.body.encodings[1].videoSources[0].url);
    expect(rung).toContain('/2160/equirectangular_180/immersive/quest3/master.m3u8');

    // URL edit: an HLS grant (or a script's) on the original route, for a withheld original.
    expect(
      (await get(original.replace(grantOf(`https://x${original}`), grantOf(`https://x${rung}`))))
        .status
    ).toBe(404);
    const script = video.body.fleshlight[0].url;
    expect(
      (await get(original.replace(grantOf(`https://x${original}`), grantOf(script)))).status
    ).toBe(404);
    // The original grant for another rendition, or on the HLS route.
    expect((await get(original.replace(`/${renditionId}/`, `/${otherSceneId}/`))).status).toBe(404);
    expect(
      (await get(rung.replace(grantOf(`https://x${rung}`), grantOf(`https://x${original}`)))).status
    ).toBe(404);
    // Rewriting the rung's headset, mode, height or projection opens nothing.
    for (const [from, to] of [
      ['/quest3/', '/windows/'],
      ['/quest3/', '/unknown/'],
      ['/immersive/', '/flat/'],
      ['/2160/', '/1080/'],
      ['/equirectangular_180/', '/rectilinear/'],
    ]) {
      expect((await get(rung.replace(from, to))).status).toBe(404);
    }
    // An HLS grant never reaches Core's unconstrained stream.
    expect((await get(`/deovr/m/${grantOf(`https://x${rung}`)}/stream/${sceneId}`)).status).toBe(
      404
    );

    playback.streamScene.mockClear();
    expect((await get(rung)).status).toBe(200);
    expect(playback.streamScene.mock.calls[0][3]).toMatchObject({
      maxWidth: 3840,
      maxHeight: 2160,
    });
    expect((await get(original)).status).toBe(200);
  });

  it('refuses format 1 grants on every media route', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, quest3);
    const original = pathOf(video.body.encodings[0].videoSources[0].url);
    const rung = pathOf(video.body.encodings[1].videoSources[0].url);
    // A format 1 grant: the same claims, without a version or a sealed delivery.
    const current = grantOf(`https://x${rung}`);
    const claims = JSON.parse(Buffer.from(current.split('.')[0], 'base64url').toString('utf8'));
    expect(claims).toMatchObject({ v: 2, d: { kind: 'hls', device: 'quest3', maxWidth: 3840 } });
    delete claims.v;
    delete claims.d;
    const payload = Buffer.from(JSON.stringify(claims)).toString('base64url');
    const old = `${payload}.${crypto.createHmac('sha256', GRANT_SECRET).update(payload).digest('base64url')}`;

    expect((await get(original.replace(grantOf(`https://x${original}`), old))).status).toBe(404);
    expect((await get(rung.replace(current, old))).status).toBe(404);
    // The older stream route is gone, with its query-sized plans; scripts, segments and
    // artwork refuse a format 1 grant too.
    expect((await get(`/deovr/m/${old}/stream/${sceneId}?screenWidth=8192`)).status).toBe(404);
    expect((await get(`/deovr/m/${old}/funscript/${sceneId}`)).status).toBe(404);
    expect((await get(`/deovr/m/${old}/Playback/session-1/resources/seg`)).status).toBe(404);
    const artwork = grantOf(video.body.thumbnailUrl);
    const art = JSON.parse(Buffer.from(artwork.split('.')[0], 'base64url').toString('utf8'));
    delete art.v;
    const artPayload = Buffer.from(JSON.stringify(art)).toString('base64url');
    const oldArt = `${artPayload}.${crypto.createHmac('sha256', GRANT_SECRET).update(artPayload).digest('base64url')}`;
    expect((await get(video.body.thumbnailUrl)).status).toBe(200);
    expect((await get(video.body.thumbnailUrl.replace(artwork, oldArt))).status).toBe(404);
    expect(playback.streamScene).not.toHaveBeenCalled();
  });

  it('keeps the copy codecs on a full-width Quest 2 source and seals its bitrate', async () => {
    const variant = structuredClone(scene);
    Object.assign(variant.editions[0].presentations[0].renditions[0], {
      width: 8192,
      height: 4096,
      bitrate: 80_000_000,
      frameRate: '30/1',
      nominalFrameRate: '30/1',
    });
    catalog.getSceneDetails.mockResolvedValue({ scene: variant, summary, markers: [] });
    const headers = { 'User-Agent': 'DeoVR/13.9 (Linux; Android 12; Quest 2)' };
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, { headers });
    const rungs = video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources;
    for (const [index, source] of rungs.entries()) {
      const edited = new URL(source.url);
      edited.searchParams.set('maxBitrate', '200000000');
      expect((await get(edited.toString())).status).toBe(200);
      expect(playback.streamScene.mock.lastCall[3]).toMatchObject({
        maxBitrate: 80_000_000,
        maxWidth: index === 0 ? 8192 : 4096,
        maxHevcLevel: 60,
        videoCodecs: index === 0 ? ['hevc', 'vp9'] : ['h264', 'hevc', 'vp9'],
      });
    }
  });

  it.each(['no proof', 'output smaller than the first fallback'])(
    'keeps the fallback ladder in order with %s',
    async (condition) => {
      const variant = structuredClone(scene);
      Object.assign(variant.editions[0].presentations[0].renditions[0], {
        videoCodec: 'h264',
        width: 8192,
        height: 4096,
        frameRate: '60/1',
        nominalFrameRate: '60/1',
      });
      catalog.getSceneDetails.mockResolvedValue({ scene: variant, summary, markers: [] });
      if (condition === 'no proof') {
        playback.previewScene.mockRejectedValue(
          Object.assign(new Error('No plan'), { status: 409 })
        );
      } else {
        playback.previewScene.mockResolvedValue({
          sessionId: '',
          expectedWidth: 2974,
          expectedHeight: 1486,
          streamPlan: { video: { action: 'transcode', outputCodec: 'hevc' } },
        });
      }
      const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, {
        headers: { 'User-Agent': 'DeoVR/14.2 (Quest 3)' },
      });
      const rungs = video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources;
      expect(rungs.map(({ height }) => height)).toEqual([2048, 1440, 1080]);
      expect((await get(rungs[0].url)).status).toBe(200);
      expect(playback.streamScene.mock.lastCall[3].videoCodecs).toContain('h264');
    }
  );

  it.each([
    ['Quest 3', 61, '60/1', { hdrFormat: 'dolby_vision' }, {}, [8192, 4096]],
    ['Quest 2', 60, '30/1', { bitrate: 120_000_000 }, {}, [8192, 4096]],
    ['Quest 2', 60, '60/1', { videoCodec: 'av1' }, {}, null],
    [
      'Quest 3',
      61,
      '60/1',
      {},
      { projection: 'rectilinear', eyeOrder: 'right_first' },
      [4096, 4096],
    ],
    ['Unrecognized', 0, '60/1', { hdrFormat: 'dolby_vision' }, {}, null],
  ])(
    'fits the %s conversion ladder at HEVC level %i and %s fps',
    async (headset, level, frameRate, sourceOverrides, presentationOverrides, fullSize) => {
      const variant = structuredClone(scene);
      const presentation = variant.editions[0].presentations[0];
      Object.assign(presentation, presentationOverrides);
      Object.assign(presentation.renditions[0], {
        width: 8192,
        height: 4096,
        frameRate,
        nominalFrameRate: frameRate,
        ...sourceOverrides,
      });
      catalog.getSceneDetails.mockResolvedValue({ scene: variant, summary, markers: [] });
      const headers = { 'User-Agent': `DeoVR/14.2 (${headset})` };
      playback.previewScene.mockImplementation(async (_req, _scene, options) => ({
        sessionId: '',
        streamPlan: { video: { action: 'transcode', outputCodec: 'hevc' } },
        expectedWidth: options.maxWidth,
        expectedHeight: options.maxHeight,
      }));
      const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, { headers });
      const rungs = video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources;
      const fallbacks = [];
      const hevc = [];
      for (const source of rungs) {
        const edited = new URL(source.url);
        edited.searchParams.set('maxBitrate', '200000000');
        edited.searchParams.set('hevcOnly', 'false');
        expect((await get(edited.toString())).status).toBe(200);
        const options = playback.streamScene.mock.lastCall[3];
        expect(options).toMatchObject({ maxBitrate: 80_000_000, maxHevcLevel: level });
        const size = [source.width, source.height];
        if (options.videoCodecs.includes('h264')) {
          fallbacks.push(size);
        } else {
          expect(options).toMatchObject({
            maxWidth: source.width,
            maxHeight: source.height,
            maxH264Level: 0,
            videoCodecs: ['hevc'],
          });
          hevc.push(size);
        }
      }
      expect(fallbacks).toEqual(
        presentationOverrides.projection
          ? [
              [2960, 2960],
              [720, 720],
              [480, 480],
            ]
          : [
              [4096, 2048],
              [2880, 1440],
              [2160, 1080],
            ]
      );
      if (level === 0) {
        expect(hevc).toEqual([]);
        return;
      }
      expect(hevc).toHaveLength(1);
      expect([rungs[0].width, rungs[0].height]).toEqual(hevc[0]);
      if (fullSize) {
        expect(hevc[0]).toEqual(fullSize);
      } else {
        const [[width, height]] = hevc;
        expect(width).toBeGreaterThan(4096);
        expect(width).toBeLessThan(8192);
        expect(width / height).toBeCloseTo(2, 2);
        expect(Math.ceil(width / 8) * Math.ceil(height / 8) * 60).toBeLessThanOrEqual(16_711_680);
      }
    }
  );

  it("revokes a browser session's media grants when the session ends", async () => {
    sessionUser = { id: 'session-user' };
    sessionStore.set('browser-session-1', { user: { id: 'session-user' } });
    const video = await get(`/deovr/video/${sceneId}`);
    const rung = video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources[0]
      .url;
    const claims = JSON.parse(
      Buffer.from(grantOf(rung).split('.')[0], 'base64url').toString('utf8')
    );
    // The session id is sealed, never readable in the URL.
    expect(claims.x).toBeTruthy();
    expect(rung).not.toContain('browser-session-1');
    expect((await get(rung)).status).toBe(200);
    expect((await get(video.body.thumbnailUrl)).status).toBe(200);
    // Another user's session under the same id does not keep it.
    sessionStore.set('browser-session-1', { user: { id: 'someone-else' } });
    expect((await get(rung)).status).toBe(404);
    // Signing out destroys the session: every grant it got stops at once.
    sessionStore.delete('browser-session-1');
    sessionUser = null;
    expect((await get(rung)).status).toBe(404);
    expect((await get(video.body.thumbnailUrl)).status).toBe(404);
  });

  it('plans a script session small and sealed, never from the query', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, quest3);
    const url = new URL(video.body.fleshlight[0].url);
    url.searchParams.set('screenWidth', '8192');
    url.searchParams.set('screenHeight', '8192');
    url.searchParams.set('maxBitrate', '200000000');
    url.searchParams.set('width', '8192');
    playback.streamTimedAction.mockClear();
    expect((await get(url.toString())).status).toBe(200);
    expect(playback.streamTimedAction.mock.calls[0][4]).toMatchObject({
      renditionId,
      maxWidth: 1280,
      maxHeight: 1280,
      maxBitrate: 8_000_000,
    });
  });

  it('offers portrait conversion and copy rungs above the 4096-tall H.264 limit', async () => {
    playback.previewScene.mockResolvedValue({
      sessionId: '',
      streamPlan: { video: { action: 'transcode', outputCodec: 'hevc' } },
      expectedWidth: 2160,
      expectedHeight: 7680,
    });
    for (const [videoCodec, topCodecs] of [
      ['h264', ['hevc']],
      ['hevc', ['hevc', 'vp9', 'av1']],
    ]) {
      const variant = structuredClone(scene);
      Object.assign(variant.editions[0].presentations[0], {
        projection: 'rectilinear',
        stereoLayout: 'mono',
        eyeOrder: 'not_applicable',
      });
      Object.assign(variant.editions[0].presentations[0].renditions[0], {
        videoCodec,
        width: 2160,
        height: 7680,
        bitrate: 60_000_000,
      });
      catalog.getSceneDetails.mockResolvedValue({ scene: variant, summary, markers: [] });
      const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, quest3);
      // A tall H.264 original is never offered direct.
      if (videoCodec === 'h264') {
        expect(video.body.encodings.map((encoding) => encoding.name)).toEqual(['hls']);
      }
      const rungs = video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources;
      for (const [index, source] of rungs.entries()) {
        playback.streamScene.mockClear();
        expect((await get(source.url)).status).toBe(200);
        const options = playback.streamScene.mock.calls[0][3];
        const hasH264 = options.videoCodecs.includes('h264');
        if (index === 0) {
          expect(options.maxHeight).toBe(7680);
          expect(options.videoCodecs).toEqual(topCodecs);
        }
        // H.264 is offered only when both sides are within 4096.
        expect(hasH264).toBe(Math.max(options.maxWidth, options.maxHeight) <= 4096);
      }
      expect(rungs[1].height).toBe(4096);
    }
  });

  it('never offers H.264 on a rung with either side past 4096, whatever it seals', async () => {
    // The rung round 4 sealed for a 2160 x 7680 H.264 source: 4096 wide, 7680 tall.
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const tall = grants.issue({
      userId: device.userId,
      tokenId: device.id,
      credential: `viewer:${device.code}`,
      sceneId,
      lifetimeMs: 600_000,
      delivery: {
        kind: 'hls',
        renditionId,
        height: 7680,
        maxWidth: 4096,
        maxBitrate: 80_000_000,
        fps: 30,
        projection: 'rectilinear',
        mode: 'flat',
        device: 'quest3',
      },
    });
    playback.streamScene.mockClear();
    const url = `/deovr/m/${tall}/hls/${sceneId}/${renditionId}/7680/rectilinear/flat/quest3/master.m3u8`;
    expect((await get(url)).status).toBe(200);
    const options = playback.streamScene.mock.calls[0][3];
    expect(options).toMatchObject({ maxWidth: 4096, maxHeight: 7680 });
    expect(options.videoCodecs).not.toContain('h264');
  });

  it('refuses unbound grants once authentication is on', async () => {
    // Issued while authentication was off: bound to no credential and no session.
    await start(store, { authDisabled: true });
    const video = await get(`/deovr/video/${sceneId}`, quest3);
    expect(video.status).toBe(200);
    const rung = video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources[0]
      .url;
    expect((await get(rung)).status).toBe(200);
    const claims = JSON.parse(Buffer.from(grantOf(rung).split('.')[0], 'base64url').toString());
    expect(claims.t).toBe('');
    expect(claims.x).toBeUndefined();

    // Authentication turned on, same signing key: the JSON asks for a credential, and the old
    // media grant opens nothing.
    await start(store);
    expect((await get(`/deovr/video/${sceneId}`)).status).toBe(401);
    expect((await get(rung)).status).toBe(404);
    expect((await get(video.body.thumbnailUrl)).status).toBe(404);

    // A browser grant from before sessions were sealed (no session, no credential).
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const browserArt = grants.issue({ userId: 'session-user', path: artwork });
    expect((await get(`/deovr/m/${browserArt}/resource/cover.jpg`)).status).toBe(404);
    // While authentication is off, unbound grants still work.
    await start(store, { authDisabled: true });
    expect((await get(`/deovr/m/${browserArt}/resource/cover.jpg`)).status).toBe(200);
  });

  it('sends no Referer from any DeoVR response', async () => {
    const library = await fetch(`${origin}/deovr?token=${credential()}`);
    expect(library.headers.get('referrer-policy')).toBe('no-referrer');
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    for (const url of [
      video.body.encodings[1].videoSources[0].url,
      video.body.thumbnailUrl,
      video.body.fleshlight[0].url,
      `${origin}/deovr/m/not-a-grant/resource`,
    ]) {
      const response = await fetch(url.replace('https://velvet.example', origin));
      expect(response.headers.get('referrer-policy'), url).toBe('no-referrer');
    }
  });

  it('seals a lower request bitrate in every rung grant', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}&maxBitrate=10000000`);
    const rungs = video.body.encodings.find((encoding) => encoding.name === 'hls').videoSources;
    for (const source of rungs) {
      const claims = JSON.parse(
        Buffer.from(grantOf(source.url).split('.')[0], 'base64url').toString()
      );
      expect(claims.d.maxBitrate).toBe(10_000_000);
      playback.streamScene.mockClear();
      expect((await get(source.url)).status).toBe(200);
      expect(playback.streamScene.mock.calls[0][3].maxBitrate).toBe(10_000_000);
    }
    // A request cannot raise it.
    const raised = await get(`/deovr/video/${sceneId}?token=${credential()}&maxBitrate=900000000`);
    const top = raised.body.encodings.find((encoding) => encoding.name === 'hls').videoSources[0];
    expect(
      JSON.parse(Buffer.from(grantOf(top.url).split('.')[0], 'base64url').toString()).d.maxBitrate
    ).toBe(80_000_000);
  });

  it('never offers H.264 on a square box past 36,864 macroblocks', async () => {
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const rungWith = (height, maxWidth, fps = 30) =>
      grants.issue({
        userId: device.userId,
        tokenId: device.id,
        credential: `viewer:${device.code}`,
        sceneId,
        lifetimeMs: 600_000,
        delivery: {
          kind: 'hls',
          renditionId,
          height,
          maxWidth,
          maxBitrate: 80_000_000,
          fps,
          projection: 'rectilinear',
          mode: 'flat',
          device: 'quest3',
        },
      });
    for (const [side, h264] of [
      [4096, false], // 65,536 macroblocks: level 6
      [3200, false], // 40,000
      [3072, true], // 36,864: the level 5.2 limit
    ]) {
      playback.streamScene.mockClear();
      const url = `/deovr/m/${rungWith(side, side)}/hls/${sceneId}/${renditionId}/${side}/rectilinear/flat/quest3/master.m3u8`;
      expect((await get(url)).status).toBe(200);
      expect(playback.streamScene.mock.calls[0][3].videoCodecs.includes('h264'), `${side}`).toBe(
        h264
      );
    }
  });

  it('re-checks the H.264 macroblock rate with the sealed frame rate', async () => {
    const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
    const rung = (side, fps) => {
      const delivery = {
        kind: 'hls',
        renditionId,
        height: side,
        maxWidth: side,
        maxBitrate: 80_000_000,
        projection: 'rectilinear',
        mode: 'flat',
        device: 'quest3',
        ...(fps === undefined ? {} : { fps }),
      };
      const grant = grants.issue({
        userId: device.userId,
        tokenId: device.id,
        credential: `viewer:${device.code}`,
        sceneId,
        lifetimeMs: 600_000,
        delivery,
      });
      return `/deovr/m/${grant}/hls/${sceneId}/${renditionId}/${side}/rectilinear/flat/quest3/master.m3u8`;
    };
    for (const [side, fps, h264] of [
      [3072, 30, true], // 36,864 x 30
      [3072, 60, false], // 2,211,840 a second: level 6
      [2960, 60, true],
      [2960, 90, false],
    ]) {
      playback.streamScene.mockClear();
      expect((await get(rung(side, fps))).status).toBe(200);
      expect(
        playback.streamScene.mock.calls[0][3].videoCodecs.includes('h264'),
        `${side} at ${fps}`
      ).toBe(h264);
    }
    // A rung without a sealed frame rate (or a nonsense one) opens nothing.
    for (const fps of [undefined, 0, -1, 'sixty']) {
      expect((await get(rung(2960, fps))).status, `${fps}`).toBe(404);
    }
    // The JSON seals the rendition's frame rate in every rung.
    const variant = structuredClone(scene);
    variant.editions[0].presentations[0].renditions[0].frameRate = '90000/1000';
    catalog.getSceneDetails.mockResolvedValue({ scene: variant, summary, markers: [] });
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`, quest3);
    for (const source of video.body.encodings.find((encoding) => encoding.name === 'hls')
      .videoSources) {
      const claims = JSON.parse(
        Buffer.from(grantOf(source.url).split('.')[0], 'base64url').toString()
      );
      expect(claims.d.fps).toBe(90);
    }
  });

  it('seals only bitrates its rungs serve', async () => {
    // Reproductions: both returned 200 JSON whose every rung answered 404.
    for (const [query, sealed] of [
      ['500000', 500_000], // kept as asked
      ['10000000.5', 10_000_000],
      ['0.5', 1000], // a positive fraction: the minimum, never unlimited
      ['999', 1000],
      ['1000', 1000],
      ['nope', 80_000_000], // invalid: the default
    ]) {
      const video = await get(`/deovr/video/${sceneId}?token=${credential()}&maxBitrate=${query}`);
      expect(video.status).toBe(200);
      for (const source of video.body.encodings.find((encoding) => encoding.name === 'hls')
        .videoSources) {
        const claims = JSON.parse(
          Buffer.from(grantOf(source.url).split('.')[0], 'base64url').toString()
        );
        expect(claims.d.maxBitrate, query).toBe(sealed);
        playback.streamScene.mockClear();
        expect((await get(source.url)).status, query).toBe(200);
        expect(playback.streamScene.mock.calls[0][3].maxBitrate).toBe(sealed);
      }
    }
  });

  it('never asks for a seek video without a player credential', async () => {
    sessionUser = { id: 'session-user' };
    await get(`/deovr/video/${sceneId}`);
    expect(playback.requestSeekVideo).not.toHaveBeenCalled();
    expect(catalog.requestSeekVideo).not.toHaveBeenCalled();
  });

  it('serves the right funscript axis and refuses unknown ones', async () => {
    const video = await get(`/deovr/video/${sceneId}?token=${credential()}`);
    const script = await get(video.body.fleshlight[0].url);
    expect(script.body).toMatchObject({ axis: 'stroke' });
    // The axis and rendition are sealed: editing them opens nothing.
    for (const [name, value] of [
      ['axis', 'nope'],
      ['axis', 'twist'],
      ['renditionId', otherSceneId],
    ]) {
      const url = new URL(video.body.fleshlight[0].url);
      url.searchParams.set(name, value);
      expect((await get(url.toString())).status).toBe(404);
    }
    // The script session is planned for the sealed rendition, never the query's.
    playback.streamTimedAction.mockClear();
    const url = new URL(video.body.fleshlight[0].url);
    url.searchParams.delete('renditionId');
    url.searchParams.delete('axis');
    expect((await get(url.toString())).body).toMatchObject({ axis: 'stroke' });
    expect(playback.streamTimedAction.mock.calls[0][4]).toMatchObject({ renditionId });
  });
});

describe('resolveDeoVRGrantKey', () => {
  it('refuses to start the adapter in production without the secret', () => {
    const logger = { error: vi.fn(), warn: vi.fn() };
    expect(resolveDeoVRGrantKey({ secret: '', production: true, logger })).toBeNull();
    expect(logger.error).toHaveBeenCalledWith(
      expect.stringContaining('VELVET_DEVICE_TOKEN_SECRET')
    );
  });

  it('derives a stable key from the secret and warns about a random key elsewhere', () => {
    const logger = { error: vi.fn(), warn: vi.fn() };
    const first = resolveDeoVRGrantKey({ secret: 'stable-secret', production: true, logger });
    const second = resolveDeoVRGrantKey({ secret: 'stable-secret', production: true, logger });
    expect(first.equals(second)).toBe(true);
    const random = resolveDeoVRGrantKey({ secret: '', production: false, logger });
    expect(random).toHaveLength(32);
    expect(logger.warn).toHaveBeenCalled();
    expect(logger.error).not.toHaveBeenCalled();
  });
});

describe('createDeoVRMediaGrants', () => {
  it('expires grants', () => {
    let now = 1_000_000;
    const grants = createDeoVRMediaGrants({ secret: 's'.repeat(32), now: () => now, ttlMs: 1000 });
    const grant = grants.issue({ userId: 'u', sceneId: 'x', credential: 'viewer:abcd' });
    expect(grants.verify(grant)).toMatchObject({
      userId: 'u',
      sceneId: 'x',
      credential: 'viewer:abcd',
    });
    expect(
      createDeoVRMediaGrants({ secret: 't'.repeat(32), now: () => now }).verify(grant)
    ).toBeNull();
    now += 1001;
    expect(grants.verify(grant)).toBeNull();
  });
});
