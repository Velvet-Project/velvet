// Shared fakes and a listening server for the DeoVR and HereSphere headset routes.
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import session from 'express-session';
import { vi } from 'vitest';

import { SESSION_COOKIE_NAME } from '../../../server/browser-session.js';
import { createCrossSiteRequestGuard } from '../../../server/cross-site-request-guard.js';
import { createDeviceIdentity } from '../../../server/device-identity.js';
import { createFakeCoreDeviceCredentials } from '../../../test/fakeCoreDeviceCredentials.js';
import { createDeoVRMediaGrants, createDeoVRRouter } from './deovr-protocol-routes.js';
import { createHeadsetApiBodyParser, createHeadsetApiRouter } from './headset-api-routes.js';
import { SESSION_OWNER } from './headset-session-core.js';
import { createHereSphereRouter } from './heresphere-protocol-routes.js';
import { createFixtureCatalog, fixtureItem, fixtureUuid } from './headset-catalog.fixture.js';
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
    listScenePage: vi.fn(async ({ availableOnly } = {}) => {
      const items = IDS.filter((id) => !availableOnly || id !== offlineId).map(summaryOf);
      return { items, total: items.length, nextCursor: null };
    }),
    listScenesByIds: vi.fn(async (ids, { availableOnly } = {}) =>
      ids.filter((id) => FRAMES[id] && (!availableOnly || id !== offlineId)).map(summaryOf)
    ),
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
    fetchArtwork: vi.fn(async (_req, path, options) => catalog.fetchResource(path, options)),
    streamTimedAction: vi.fn(async (req, res) => res.json({ user: req.deovrUser.userId })),
    // Device owners only: the browser session's owner never reaches playback (service token).
    ownerRequest: vi.fn(async (headers, ...rest) => {
      if (headers === SESSION_OWNER) throw new Error('SESSION_OWNER passed to playback');
      return owner.request(headers, ...rest);
    }),
    ownerJson: vi.fn(async (headers, ...rest) => {
      if (headers === SESSION_OWNER) throw new Error('SESSION_OWNER passed to playback');
      return owner.json(headers, ...rest);
    }),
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

export const HEADSET_HUB_PLUGIN = Object.freeze({
  id: 'app.velvetproject.vr-hub',
  slug: 'vr-hub',
  contract: 'webxr-player-v1',
  apiVersion: 'v1',
});

// The session core as Task 2 builds it, over the fixture: the fake owner core as the session.
// Its owner is only ever SESSION_OWNER, never a device's Core headers.
export const sessionOwnerRequest = (owner) =>
  vi.fn(async (who, ...rest) => {
    if (who !== SESSION_OWNER) throw new Error('session ownerRequest needs SESSION_OWNER');
    return owner.request(who, ...rest);
  });

const FIXTURE_ITEM_ID = /^00000000-0000-4000-8000-(\d{12})$/;
// The fixed scenes' studio in the API fixture (the DeoVR and HereSphere fixture has none).
export const HEADSET_API_STUDIO = Object.freeze({
  id: '99999999-9999-4999-8999-999999999999',
  name: 'Dome Studio',
});
const apiSummaryOf = (id) => ({ ...summaryOf(id), studios: [{ ...HEADSET_API_STUDIO }] });
// Search results: 12 performers and studios, 3 tags and 10 scenes (fixture items 1 to 10).
const discovery = () => [
  ...Array.from({ length: 12 }, (_, index) => ({
    kind: 'performer',
    id: fixtureUuid(600 + index),
    title: `Star ${index}`,
    ...(index % 2 ? {} : { artworkUrl: `/api/v1/performers/${index}/art` }),
  })),
  ...Array.from({ length: 12 }, (_, index) => ({
    kind: 'studio',
    id: fixtureUuid(700 + index),
    title: `Studio ${index}`,
  })),
  ...Array.from({ length: 3 }, (_, index) => ({
    kind: 'tag',
    id: fixtureUuid(750 + index),
    title: `Style ${index}`,
  })),
  ...Array.from({ length: 10 }, (_, index) => ({
    kind: 'scene',
    id: fixtureUuid(index + 1),
    title: `Scene ${index + 1}`,
  })),
];

const apiCatalogs = new WeakMap();
/**
 * The catalog /api/headset/v1 reads in the fixture: the 150-scene paged list of
 * createFixtureCatalog, the three fixed scenes by id (sceneOf, summaryOf, with
 * HEADSET_API_STUDIO), a paged entity
 * directory, recommendations and search. One per fixture, so tests can read its calls.
 */
export function headsetApiCatalog(fixture) {
  if (apiCatalogs.has(fixture)) return apiCatalogs.get(fixture);
  const paged = createFixtureCatalog();
  const catalog = {
    ...fixture.catalog,
    getSceneDetails: vi.fn(async (id, options) => {
      const details = await fixture.catalog.getSceneDetails(id, options);
      return details.scene ? { ...details, summary: apiSummaryOf(id) } : details;
    }),
    listScenePage: paged.listScenePage,
    listScenesByIds: vi.fn(async (ids) =>
      ids.flatMap((id) => {
        if (FRAMES[id]) return [apiSummaryOf(id)];
        const item = String(id).match(FIXTURE_ITEM_ID);
        return item ? [fixtureItem(Number(item[1]))] : [];
      })
    ),
    // 30 entities per kind, newest first, paged by index cursors.
    listEntityDirectoryPage: vi.fn(async (kind, { cursor = '', limit = 24 } = {}) => {
      const start = Number(cursor.replace('core-c', '') || 0);
      const end = Math.min(start + limit, 30);
      return {
        items: Array.from({ length: end - start }, (_, index) => ({
          id: fixtureUuid(900 + start + index),
          name: `${kind} ${start + index}`,
          sceneCount: start + index,
          artworkState: index % 2 ? 'ready' : 'missing',
          artworkUrl: `/api/v1/entities/${start + index}/art`,
        })),
        total: 30,
        nextCursor: end < 30 ? `core-c${end}` : null,
      };
    }),
    listRecommendationPage: vi.fn(async () => ({
      items: [1, 4, 9].map((index) => ({
        scene: fixtureItem(index),
        score: 1,
        reasons: [{ code: 'discovery', entities: [] }],
        sources: ['exploration'],
      })),
      nextCursor: null,
    })),
    // 30 related scenes in pages of the asked limit, by index cursors; each names the library.
    listRelatedScenePage: vi.fn(async (_sceneId, { cursor = '', limit = 60 } = {}) => {
      const start = Number(cursor.replace('rel-', '') || 0);
      const end = Math.min(start + limit, 30);
      return {
        items: Array.from({ length: end - start }, (_, index) => ({
          ...fixtureItem(start + index + 1),
          libraryId: 'lib',
        })),
        nextCursor: end < 30 ? `rel-${end}` : null,
      };
    }),
    searchDiscovery: vi.fn(async () => discovery()),
  };
  apiCatalogs.set(fixture, catalog);
  return catalog;
}

const fixtureSessionCore = (fixture, authDisabled) => {
  const { owner } = fixture;
  const catalog = headsetApiCatalog(fixture);
  const ownerRequest = sessionOwnerRequest(owner);
  return {
    forRequest: vi.fn(async () =>
      authDisabled
        ? { catalog, owner: null, ownerRequest: null, accountId: '' }
        : {
            catalog,
            owner: { json: (path) => owner.json(SESSION_OWNER, path) },
            ownerRequest,
            accountId: 'acct-1',
          }
    ),
  };
};

// /api/headset/v1 and /deovr (media grants) behind a MemoryStore browser session and the real
// cross-site guard, with the API's own body parser mounted ahead of it as server.js does. `plugins` is the client plugin listing, or a function that answers it.
export async function startHeadsetApiServer(
  fixture,
  { authDisabled = false, plugins = [HEADSET_HUB_PLUGIN], sessionCore, now } = {}
) {
  const { core, catalog, playback, logger } = fixture;
  const identity = createDeviceIdentity({ authDisabled, tokenStore: core.verifier });
  const grants = createDeoVRMediaGrants({ secret: GRANT_SECRET });
  const clientPluginHost = {
    apps: vi.fn(async () => (typeof plugins === 'function' ? plugins() : plugins)),
  };
  const api = sessionCore ?? fixtureSessionCore(fixture, authDisabled);
  const app = express();
  const server = http.createServer(app);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const origin = `http://127.0.0.1:${server.address().port}`;
  app.use(
    session({
      store: new session.MemoryStore(),
      secret: 'headset-api-fixture-secret',
      name: SESSION_COOKIE_NAME,
      resave: false,
      saveUninitialized: false,
    })
  );
  app.use(
    createCrossSiteRequestGuard({
      cookieName: SESSION_COOKIE_NAME,
      requireSessionCookie: !authDisabled,
      isExempt: (req) => /^\/(?:jellyfin|emby|deovr|heresphere)(?:\/|$)/.test(req.path),
    })
  );
  app.post('/test/login', express.json(), (req, res) => {
    req.session.user = { id: req.body?.id || 'user-1', name: req.body?.name || 'Viewer' };
    req.session.tokens = { access_token: 'session-token', refresh_token: 'refresh-token' };
    res.status(204).end();
  });
  // Sign-out: destroys the session in the store.
  app.post('/test/logout', (req, res) => req.session.destroy(() => res.status(204).end()));
  app.use(
    '/deovr',
    createDeoVRRouter({
      catalog,
      playback,
      identity,
      grants,
      publicUrl: origin,
      logger,
      loginRateLimiter: passThrough,
    })
  );
  app.use('/api/headset/v1', ...createHeadsetApiBodyParser());
  app.use(
    '/api/headset/v1',
    createHeadsetApiRouter({
      sessionCore: api,
      clientPluginHost,
      grants,
      identity,
      logger,
      ...(now ? { now } : {}),
    })
  );
  // A session cookie for `user` ({ id, name }); user-1 "Viewer" by default.
  const login = async (user = {}) => {
    const response = await fetch(`${origin}/test/login`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(user),
    });
    return String(response.headers.get('set-cookie') || '').split(';')[0];
  };
  const close = () =>
    new Promise((resolve) => {
      server.closeAllConnections();
      server.close(resolve);
    });
  return {
    origin,
    login,
    close,
    clientPluginHost,
    sessionCore: api,
    grants,
    identity,
    catalog: headsetApiCatalog(fixture),
  };
}
