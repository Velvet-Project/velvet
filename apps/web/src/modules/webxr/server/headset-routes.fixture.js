// Shared fakes and a listening server for the DeoVR and HereSphere headset routes.
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import { vi } from 'vitest';

import { createDeviceIdentity } from '../../../server/device-identity.js';
import { createFakeCoreDeviceCredentials } from '../../../test/fakeCoreDeviceCredentials.js';
import { createDeoVRMediaGrants, createDeoVRRouter } from './deovr-protocol-routes.js';
import { createHereSphereRouter } from './heresphere-protocol-routes.js';
import { createFakeOwnerCore } from './headset-owner-core.fixture.js';

export const HEADSET_FIXTURE_BASE = 'https://velvet.example';
export const HEADSET_FIXTURE_IDS = {
  sceneId: '22222222-2222-4222-8222-222222222222',
  cubeId: '33333333-3333-4333-8333-333333333333',
  offlineId: '66666666-6666-4666-8666-666666666666',
  missingId: '77777777-7777-4777-8777-777777777777',
  renditionId: '44444444-4444-4444-8444-444444444444',
};

const { sceneId, cubeId, offlineId, renditionId } = HEADSET_FIXTURE_IDS;
const GRANT_SECRET = 'heresphere-grant-secret-0123456789abcdef';
const artwork = '/api/v1/libraries/lib/generated-assets/art/content';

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

export const sceneOf = (id, { width = 3840 } = {}) => ({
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
              width,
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

export const summaryOf = (id) => ({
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

// 4096 bytes with byte ranges, enough for a client's range probe.
const MEDIA = Buffer.alloc(4096, 7);
const serveBytes = (req, res) => {
  const match = String(req.headers.range || '').match(/^bytes=(\d+)-(\d*)$/);
  res.setHeader('accept-ranges', 'bytes');
  res.setHeader('content-type', 'video/mp4');
  if (!match) return res.status(200).end(MEDIA);
  const start = Number(match[1]);
  const end = Math.min(match[2] ? Number(match[2]) : MEDIA.length - 1, MEDIA.length - 1);
  res.setHeader('content-range', `bytes ${start}-${end}/${MEDIA.length}`);
  return res.status(206).end(MEDIA.subarray(start, end + 1));
};

const passThrough = (_req, _res, next) => next();

// renditionWidth above the unknown device's limit leaves only an hls entry.
export function createHeadsetFixture({
  favorites = [],
  mediaBytes = false,
  renditionWidth,
  logger,
} = {}) {
  const core = createFakeCoreDeviceCredentials();
  const device = core.create({ username: 'viewer', deviceName: 'Quest', purpose: 'deovr' });
  const owner = createFakeOwnerCore({ favorites });
  const catalog = {
    getLibraryId: vi.fn(async () => 'lib'),
    getSceneDetails: vi.fn(async (id) =>
      FRAMES[id]
        ? {
            scene: sceneOf(id, renditionWidth ? { width: renditionWidth } : undefined),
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
  const playback = {
    previewScene: vi.fn(),
    streamScene: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
    streamOriginal: vi.fn(async (req, res) =>
      mediaBytes ? serveBytes(req, res) : res.json({ user: req.deovrUser.userId })
    ),
    streamResource: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
    streamTimedAction: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
    ownerRequest: owner.request,
    ownerJson: owner.json,
  };
  return {
    core,
    device,
    owner,
    catalog,
    playback,
    logger: logger ?? { error() {}, warn() {} },
  };
}

export async function startHeadsetServer(fixture, { publicUrl, tokenStore, now } = {}) {
  const { core, catalog, playback, logger } = fixture;
  const identity = createDeviceIdentity({
    authDisabled: false,
    tokenStore: tokenStore ?? core.verifier,
  });
  // One grant key for both routers, as server.js mounts them.
  const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
  const app = express();
  const server = http.createServer(app);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const origin = `http://127.0.0.1:${server.address().port}`;
  const shared = {
    catalog,
    playback,
    identity,
    grants,
    publicUrl: publicUrl ?? origin,
    logger,
    loginRateLimiter: passThrough,
  };
  app.use('/deovr', createDeoVRRouter(shared));
  app.use('/heresphere', createHereSphereRouter({ ...shared, ...(now ? { now } : {}) }));
  const close = () =>
    new Promise((resolve) => {
      server.closeAllConnections();
      server.close(resolve);
    });
  return { origin, close };
}
