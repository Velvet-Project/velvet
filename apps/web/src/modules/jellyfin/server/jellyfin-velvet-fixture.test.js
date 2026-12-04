import http from 'node:http';

import express from 'express';
import { afterAll, afterEach, beforeAll, beforeEach, describe, expect, it, vi } from 'vitest';

import { GOLDEN_CASES } from './__tests__/jellyfin-golden-cases.js';
import {
  GOLDEN_CATALOG_TOKEN,
  GOLDEN_CORE_ORIGIN,
  GOLDEN_NOW,
  GOLDEN_PLAYER,
  GOLDEN_PROTOCOL_TOKEN,
  answeringRoute,
  createGoldenCore,
  datasetIds,
  goldenIndex,
  intendedProblems,
  loadGoldenDataset,
  pluginResponse,
  readGoldenFixture,
  recordGoldenCase,
  resolveGoldenRequest,
  servedRoutes,
  withMountPaths,
  writeGoldenFixture,
} from './__tests__/jellyfin-golden-harness.js';

const libraryId = '11111111-1111-4111-8111-111111111111';
const sceneId = '22222222-2222-4222-8222-222222222222';
const performerId = '33333333-3333-4333-8333-333333333333';
const studioId = '44444444-4444-4444-8444-444444444444';
const tagId = '55555555-5555-4555-8555-555555555555';

const jsonResponse = (body, status = 200) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });

const requestJSON = (server, path, { method = 'GET', body } = {}) =>
  new Promise((resolve, reject) => {
    const address = server.address();
    const payload = body === undefined ? null : JSON.stringify(body);
    const request = http.request(
      {
        hostname: '127.0.0.1',
        port: address.port,
        path,
        method,
        headers: {
          Accept: 'application/json',
          ...(payload
            ? { 'content-type': 'application/json', 'content-length': Buffer.byteLength(payload) }
            : {}),
        },
      },
      (response) => {
        let body = '';
        response.setEncoding('utf8');
        response.on('data', (chunk) => {
          body += chunk;
        });
        response.on('end', () => {
          try {
            resolve({ status: response.statusCode, body: body ? JSON.parse(body) : null });
          } catch (error) {
            reject(error);
          }
        });
      }
    );
    request.on('error', reject);
    if (payload) request.write(payload);
    request.end();
  });

const requestBytes = (server, path, { headers = {} } = {}) =>
  new Promise((resolve, reject) => {
    const address = server.address();
    const request = http.get(
      { hostname: '127.0.0.1', port: address.port, path, headers: { Accept: '*/*', ...headers } },
      (response) => {
        const chunks = [];
        response.on('data', (chunk) => chunks.push(chunk));
        response.on('end', () =>
          resolve({
            status: response.statusCode,
            body: Buffer.concat(chunks),
            headers: response.headers,
          })
        );
      }
    );
    request.on('error', reject);
  });

const canonicalScene = {
  id: sceneId,
  library: { id: libraryId, name: 'Movies' },
  title: 'Canonical scene',
  createdAt: '2026-01-02T03:04:05Z',
  updatedAt: '2026-01-02T03:04:05Z',
  editions: [
    {
      id: 'edition-1',
      name: 'Main',
      position: 0,
      presentations: [
        {
          id: 'presentation-1',
          position: 0,
          kind: 'flat',
          projection: 'rectilinear',
          horizontalFov: 0,
          verticalFov: 0,
          stereoLayout: 'mono',
          eyeOrder: 'left-first',
          lensProfile: '',
          flatViewMode: 'native',
          projectionEvidence: null,
          renditions: [
            {
              id: '66666666-6666-4666-8666-666666666666',
              position: 0,
              label: 'Original',
              container: 'mp4',
              videoCodec: 'h264',
              audioCodec: 'aac',
              subtitleCodec: '',
              hdrFormat: '',
              bitDepth: 8,
              width: 1920,
              height: 1080,
              bitrate: 8000000,
              durationMs: 90000,
              blob: { id: 'blob-1', sha256: 'a'.repeat(64), size: 1234 },
              availability: [],
              seekAssets: [],
              timedActions: [],
            },
          ],
        },
      ],
    },
  ],
  externalAliases: [],
  artworkState: 'ready',
  artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/asset-1/content`,
};

describe('Jellyfin/Emby Velvet catalog fixture', () => {
  let originalFetch;
  let server;
  let upstreamFetch;

  beforeEach(async () => {
    vi.resetModules();
    originalFetch = globalThis.fetch;
    process.env.STASH_API_URL = 'http://disabled.invalid/graphql';
    delete process.env.STASH_API_KEY;

    upstreamFetch = vi.fn(async (url, init) => {
      const parsed = new URL(String(url));
      const isPlayback =
        parsed.pathname.includes('/playback-plans') ||
        parsed.pathname.includes('/playback-sessions/') ||
        parsed.pathname.includes('/renditions/');
      expect(init.headers.Authorization).toBe(
        isPlayback ? 'Bearer protocol-secret-abcdef0123456789' : 'Bearer catalog-secret'
      );
      if (parsed.pathname === `/api/v1/scenes/${sceneId}/playback-plans`) {
        const request = JSON.parse(init.body);
        // Core's answer when the copied audio cannot fit and AAC is not offered.
        if (!request.capabilities.audioCodecs.includes('aac')) {
          return jsonResponse(
            { error: { code: 'bitrate_exceeds_policy', message: 'No rendition fits.' } },
            409
          );
        }
        const intent = request.capabilities.containers.includes('mp4')
          ? 'direct'
          : request.capabilities.containers.includes('mkv')
            ? 'remux'
            : 'transcode';
        return jsonResponse({
          sceneId,
          editionId: 'edition-1',
          presentation: { id: 'presentation-1' },
          rendition: { id: '66666666-6666-4666-8666-666666666666' },
          replica: { locationId: 'location-1' },
          intent,
          executorPlan: { preferred: 'software', hardwareCapabilityKey: null, fallback: '' },
          streamPlan: {},
          reasonCodes: [],
          fallbacks: [],
          sessionId: `77777777-7777-4777-8777-77777777777${intent === 'direct' ? '1' : intent === 'remux' ? '2' : '3'}`,
          masterManifestUrl: '/api/v1/playback-sessions/session/master.m3u8',
        });
      }
      const master = /^\/api\/v1\/playback-sessions\/([^/]+)\/master\.m3u8$/.exec(parsed.pathname);
      if (master) {
        const resourceId = '88888888-8888-4888-8888-888888888888';
        return new Response(
          `#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000\n/api/v1/playback-sessions/${master[1]}/resources/${resourceId}\n`,
          { status: 200, headers: { 'content-type': 'application/vnd.apple.mpegurl' } }
        );
      }
      const resource = /^\/api\/v1\/playback-sessions\/([^/]+)\/resources\/([^/]+)$/.exec(
        parsed.pathname
      );
      if (resource) {
        return new Response(new Uint8Array([1, 2, 3, 4]), {
          status: init.headers.range ? 206 : 200,
          headers: {
            'content-type': 'video/iso.segment',
            'content-length': '4',
            ...(init.headers.range ? { 'content-range': 'bytes 0-3/4' } : {}),
          },
        });
      }
      if (init.method === 'DELETE' && parsed.pathname.startsWith('/api/v1/playback-sessions/')) {
        return new Response(null, { status: 204 });
      }
      if (parsed.pathname.includes('/renditions/') && parsed.pathname.endsWith('/original')) {
        return new Response(new Uint8Array([9, 8, 7, 6]), {
          status: init.headers.range ? 206 : 200,
          headers: {
            'content-type': 'video/mp4',
            'content-length': '4',
            ...(init.headers.range ? { 'content-range': 'bytes 0-3/4' } : {}),
          },
        });
      }
      if (parsed.pathname === `/api/v1/libraries/${libraryId}/scenes`) {
        return jsonResponse({
          items: [
            {
              id: sceneId,
              libraryId,
              title: canonicalScene.title,
              createdAt: canonicalScene.createdAt,
              updatedAt: canonicalScene.updatedAt,
              artworkState: 'ready',
              artworkUrl: canonicalScene.artworkUrl,
            },
          ],
          total: 1,
          targets: [],
          nextCursor: null,
        });
      }
      if (parsed.pathname === `/api/v1/scenes/${sceneId}`) return jsonResponse(canonicalScene);
      if (parsed.pathname === canonicalScene.artworkUrl) {
        return new Response(new Uint8Array([0xff, 0xd8, 0xff, 0xd9]), {
          status: 200,
          headers: { 'content-type': 'image/jpeg', 'cache-control': 'private, max-age=300' },
        });
      }
      const relationship = new RegExp(
        `/api/v1/scenes/${sceneId}/relationships/(performer|studio|tag)`
      ).exec(parsed.pathname);
      if (relationship) {
        const values = {
          performer: [{ id: performerId, libraryId, kind: 'performer', name: 'Actor One' }],
          studio: [{ id: studioId, libraryId, kind: 'studio', name: 'Studio One' }],
          tag: [{ id: tagId, libraryId, kind: 'tag', name: 'Drama' }],
        };
        return jsonResponse({ items: values[relationship[1]] });
      }
      // Protocol lists read the entity directory's summary rows a page at a time.
      if (parsed.pathname === `/api/v1/libraries/${libraryId}/entity-directory/summary`) {
        const kind = parsed.searchParams.get('kind');
        const values = {
          performer: [{ id: performerId, name: 'Actor One', sceneCount: 1, artworkUrl: '' }],
          studio: [{ id: studioId, name: 'Studio One', sceneCount: 1, artworkUrl: '' }],
          tag: [{ id: tagId, name: 'Drama', sceneCount: 1, artworkUrl: '' }],
        };
        return jsonResponse({ items: values[kind], total: 1 });
      }
      if (parsed.pathname === `/api/v1/libraries/${libraryId}/entities`) {
        const kind = parsed.searchParams.get('kind');
        const values = {
          performer: [{ id: performerId, libraryId, kind, name: 'Actor One' }],
          studio: [{ id: studioId, libraryId, kind, name: 'Studio One' }],
          tag: [{ id: tagId, libraryId, kind, name: 'Drama' }],
        };
        return jsonResponse({ items: values[kind], targets: [], total: 1, nextCursor: null });
      }
      throw new Error(`unexpected Velvet request ${parsed.pathname}${parsed.search}`);
    });
    globalThis.fetch = upstreamFetch;

    const {
      default: router,
      configureJellyfinIdentity,
      configureJellyfinUpstream,
    } = await import('./jellyfin-routes.js');
    configureJellyfinUpstream({
      baseUrl: 'http://velvet-server:8080',
      catalogToken: 'catalog-secret',
      protocolServiceToken: 'protocol-secret-abcdef0123456789',
      libraryId,
      downloadsEnabled: true,
    });
    configureJellyfinIdentity({
      authMode: { authDisabled: true, startupError: null, warning: null },
    });
    const app = express();
    app.use('/jellyfin', router);
    server = http.createServer(app);
    await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
  });

  afterEach(async () => {
    globalThis.fetch = originalFetch;
    if (server) await new Promise((resolve) => server.close(resolve));
    vi.restoreAllMocks();
  });

  it('pins discovery, authentication, browse, search, detail, and relational catalog shapes', async () => {
    const discovery = await requestJSON(server, '/jellyfin/System/Info/Public');
    expect(discovery.status).toBe(200);
    expect(discovery.body.ProductName).toBe('Jellyfin Server');
    const authenticatedUser = await requestJSON(server, '/jellyfin/Users/Me');
    expect(authenticatedUser).toMatchObject({ status: 200, body: { Name: 'User' } });

    const browse = await requestJSON(server, '/jellyfin/Users/viewer/Items?Limit=20');
    expect(browse.status).toBe(200);
    expect(browse.body.Items[0]).toMatchObject({ Id: sceneId, Name: 'Canonical scene' });

    const search = await requestJSON(server, '/jellyfin/Search/Hints?SearchTerm=Canonical');
    expect(search.status).toBe(200);
    expect(search.body.SearchHints[0]).toMatchObject({ ItemId: sceneId, Name: 'Canonical scene' });

    const detail = await requestJSON(server, `/jellyfin/Items/${sceneId}`);
    expect(detail.status).toBe(200);
    expect(detail.body).toMatchObject({
      Id: sceneId,
      People: [{ Id: `performer-${performerId}`, Name: 'Actor One' }],
      Studios: [{ Id: `studio-${studioId}`, Name: 'Studio One' }],
      Genres: ['Drama'],
    });

    const [people, studios, tags, playlists] = await Promise.all([
      requestJSON(server, '/jellyfin/Persons'),
      requestJSON(server, '/jellyfin/Studios'),
      requestJSON(server, '/jellyfin/Genres'),
      requestJSON(server, '/jellyfin/Users/viewer/Playlists'),
    ]);
    expect(people.body.Items[0].Id).toBe(`performer-${performerId}`);
    expect(studios.body.Items[0].Id).toBe(`studio-${studioId}`);
    expect(tags.body.Items[0].Id).toBe(`tag-${tagId}`);
    expect(playlists.body).toMatchObject({ Items: [], TotalRecordCount: 0 });

    const image = await requestBytes(server, `/jellyfin/Items/${sceneId}/Images/Primary`);
    expect(image).toMatchObject({ status: 200, headers: { 'content-type': 'image/jpeg' } });
    expect(image.body).toEqual(Buffer.from([0xff, 0xd8, 0xff, 0xd9]));

    expect(upstreamFetch.mock.calls.every(([url]) => !String(url).includes('graphql'))).toBe(true);
  });

  it('accepts a version 7 item id in the path instead of refusing it as invalid', async () => {
    const v7Id = '0195f3a2-1111-7000-8000-000000000001';
    for (const id of [v7Id, `performer-${v7Id}`, `tag-${v7Id}`]) {
      const response = await requestJSON(server, `/jellyfin/Items/${id}`);
      expect(response.status, id).not.toBe(400);
    }
  });

  it.each([
    ['direct', { Container: 'mp4', VideoCodec: 'h264', AudioCodec: 'aac' }],
    ['remux', { Container: 'mkv', VideoCodec: 'h264', AudioCodec: 'aac' }],
    ['transcode', { Container: 'avi', VideoCodec: 'mpeg2video', AudioCodec: 'mp3' }],
  ])('negotiates the %s HLS intent from a real device profile', async (intent, directProfile) => {
    const response = await requestJSON(server, `/jellyfin/Items/${sceneId}/PlaybackInfo`, {
      method: 'POST',
      body: {
        DeviceProfile: {
          DirectPlayProfiles: [directProfile],
          TranscodingProfiles: [
            { Container: 'mp4', VideoCodec: 'h264', AudioCodec: 'aac', Protocol: 'hls' },
          ],
        },
      },
    });
    expect(response.status).toBe(200);
    expect(response.body.PlaySessionId).toContain('77777777-7777-4777-8777-');
    expect(response.body.MediaSources[0]).toMatchObject({
      Container: 'hls',
      SupportsDirectPlay: intent === 'direct',
      SupportsTranscoding: intent === 'transcode',
    });
    expect(response.body.MediaSources[0].DirectStreamUrl).toContain('.m3u8?playSessionId=');
  });

  it('answers a profile with only AC3 and no rendition that fits with a Jellyfin reason, not a 500', async () => {
    const response = await requestJSON(server, `/jellyfin/Items/${sceneId}/PlaybackInfo`, {
      method: 'POST',
      body: {
        DeviceProfile: {
          DirectPlayProfiles: [{ Container: 'mkv', VideoCodec: 'hevc', AudioCodec: 'ac3' }],
        },
      },
    });
    // Jellyfin's own shape: HTTP 200, no sources, the reason in ErrorCode.
    expect(response.status).toBe(200);
    expect(response.body).toEqual({
      MediaSources: [],
      PlaySessionId: null,
      ErrorCode: 'NoCompatibleStream',
    });
  });

  it('keeps a plan for an AC3-only direct profile whose transcoding profile takes AAC', async () => {
    const response = await requestJSON(server, `/jellyfin/Items/${sceneId}/PlaybackInfo`, {
      method: 'POST',
      body: {
        DeviceProfile: {
          DirectPlayProfiles: [{ Container: 'mkv', VideoCodec: 'hevc', AudioCodec: 'ac3' }],
          TranscodingProfiles: [
            { Container: 'ts', VideoCodec: 'h264', AudioCodec: 'aac', Protocol: 'hls' },
          ],
        },
      },
    });
    expect(response.status).toBe(200);
    expect(response.body.MediaSources).toHaveLength(1);
  });

  it('proxies opaque HLS resources, ranges, revocation, and authorized downloads', async () => {
    const playbackInfo = await requestJSON(server, `/jellyfin/Items/${sceneId}/PlaybackInfo`, {
      method: 'POST',
      body: { DeviceProfile: { DirectPlayProfiles: [{ Container: 'mp4' }] } },
    });
    const playSessionId = playbackInfo.body.PlaySessionId;
    const master = await requestBytes(server, playbackInfo.body.MediaSources[0].DirectStreamUrl);
    expect(master.status).toBe(200);
    const rewritten = master.body.toString('utf8');
    expect(rewritten).toContain('/jellyfin/Playback/');
    expect(rewritten).not.toContain('/api/v1/playback-sessions/');
    const resourcePath = rewritten
      .split('\n')
      .find((line) => line.startsWith('/jellyfin/Playback/'));
    const resource = await requestBytes(server, resourcePath, { headers: { range: 'bytes=0-3' } });
    expect(resource).toMatchObject({ status: 206, headers: { 'content-range': 'bytes 0-3/4' } });
    expect(resource.body).toEqual(Buffer.from([1, 2, 3, 4]));

    const tamperedResource = await requestBytes(
      server,
      resourcePath.replace(/playSessionId=[^&]+/, 'playSessionId=invalid')
    );
    expect(tamperedResource.status).toBe(404);

    const download = await requestBytes(server, `/jellyfin/Items/${sceneId}/Download`, {
      headers: { range: 'bytes=0-3' },
    });
    expect(download).toMatchObject({ status: 206, headers: { 'content-range': 'bytes 0-3/4' } });

    const stopped = await requestJSON(server, '/jellyfin/Sessions/Playing/Stopped', {
      method: 'POST',
      body: { ItemId: sceneId, PlaySessionId: playSessionId, RunTimeTicks: 900000000 },
    });
    expect(stopped.status).toBe(204);
    expect(
      upstreamFetch.mock.calls.some(
        ([url, init]) =>
          init.method === 'DELETE' && String(url).includes(playSessionId.split('.')[0])
      )
    ).toBe(true);
  });
});

// Golden fixtures: the recorded contract for the protocol-jellyfin plugin
// (../__fixtures__/golden/README.md). `JELLYFIN_GOLDEN_UPDATE=1` rewrites them from this
// implementation; otherwise any difference fails. A difference is a bug unless it fixes a case
// marked `knownBroken`.
const UPDATE_GOLDEN = process.env.JELLYFIN_GOLDEN_UPDATE === '1';
// A stack frame: a JavaScript or TypeScript file and a line, with or without a column, or a Node
// internal module.
const STACK_FRAME = /\.(?:[cm]?[jt]s|[jt]sx)(?::\d+){1,2}(?!\d)|\bnode:internal\//;
// Cases labeled with a route an earlier route shadows: the route the case is labeled with,
// and the route that answers instead. The case records the shadowing (see its knownBroken reason
// and its intended answer).
const SHADOWED_ROUTE_CASES = {
  'playlists/image': {
    route: 'GET /Items/playlist-:playlistId/Images/:imageType',
    answeredBy: 'GET /Items/:itemId/Images/:imageType',
  },
};
// Server identity and URLs the transform reads from the environment; unset for stable fixtures.
const GOLDEN_ENV_KEYS = [
  'PUBLIC_URL',
  'LOCAL_ADDRESS',
  'JELLYFIN_SERVER_ID',
  'JELLYFIN_SERVER_NAME',
  'VITE_CUSTOM_APP_NAME',
];

describe('Jellyfin/Emby golden fixtures (the protocol-jellyfin contract)', () => {
  const dataset = loadGoldenDataset();

  describe.each(['player', 'development'])('%s profile', (profileName) => {
    const cases = GOLDEN_CASES.filter((goldenCase) => goldenCase.profile === profileName);
    let server;
    let core;
    let context;
    let originalFetch;
    let savedEnv;
    // The gateway key-value store (Valkey in production), emptied before every case.
    const values = new Map();

    beforeAll(async () => {
      vi.resetModules();
      vi.useFakeTimers({ toFake: ['Date'], now: GOLDEN_NOW });
      savedEnv = Object.fromEntries(GOLDEN_ENV_KEYS.map((key) => [key, process.env[key]]));
      for (const key of GOLDEN_ENV_KEYS) delete process.env[key];
      originalFetch = globalThis.fetch;
      core = createGoldenCore(dataset);
      // The catalog and playback clients capture `fetch` when configured.
      globalThis.fetch = core.fetch;

      // Production keeps the key-value role in Valkey and leaves the user-data roles no-op.
      const { configureServerStorage } = await import('../../../server/storage-boundary.js');
      configureServerStorage({
        keyValueStore: {
          get: async (key) => values.get(key) ?? null,
          set: async (key, value) => (values.set(key, value), true),
        },
      });
      const { readJellyfinIdentityInput } = await import('../../../server/device-identity.js');
      const routes = await import('./jellyfin-routes.js');
      routes.configureJellyfinUpstream({
        baseUrl: GOLDEN_CORE_ORIGIN,
        catalogToken: GOLDEN_CATALOG_TOKEN,
        protocolServiceToken: GOLDEN_PROTOCOL_TOKEN,
        libraryId: dataset.libraryId,
        downloadsEnabled: true,
      });

      const isPlayer = (credential) =>
        credential?.username?.toLowerCase() === GOLDEN_PLAYER.username &&
        credential.code === GOLDEN_PLAYER.code;
      const playerActor = (client) => ({
        kind: 'device',
        userId: GOLDEN_PLAYER.userId,
        accountId: GOLDEN_PLAYER.accountId,
        tokenId: GOLDEN_PLAYER.tokenId,
        deviceName: 'Golden TV',
        client,
        coreHeaders: {
          'Velvet-Device-Credential': Buffer.from(GOLDEN_PLAYER.token).toString('base64'),
          'Velvet-Device-Protocol': 'jellyfin',
          'Velvet-Device-Source': '127.0.0.1',
        },
      });
      // A signed-in player as Core's device credentials verify it (core-device-credentials.js).
      const playerIdentity = {
        resolveJellyfin: async (req) => {
          const input = readJellyfinIdentityInput(req);
          if (!input.rawToken) return { status: 'missing' };
          return isPlayer(input.credential)
            ? { status: 'authenticated', actor: playerActor(input.client) }
            : { status: 'invalid' };
        },
        resolveCredential: async (credential) =>
          isPlayer(credential)
            ? { status: 'authenticated', actor: playerActor(null) }
            : { status: 'invalid' },
      };
      routes.configureJellyfinIdentity({
        authMode: {
          authDisabled: profileName === 'development',
          startupError: null,
          warning: null,
        },
        ...(profileName === 'player' ? { identity: playerIdentity } : {}),
      });

      const app = express();
      app.use('/jellyfin', routes.default);
      app.use('/emby', routes.default);
      server = http.createServer(app);
      await new Promise((resolve) => server.listen(0, '127.0.0.1', resolve));
      context = { raw: {}, knownIds: [...datasetIds(dataset), GOLDEN_PLAYER.userId] };
    });

    afterAll(async () => {
      globalThis.fetch = originalFetch;
      vi.useRealTimers();
      for (const [key, value] of Object.entries(savedEnv)) {
        if (value === undefined) delete process.env[key];
        else process.env[key] = value;
      }
      const { configureServerStorage } = await import('../../../server/storage-boundary.js');
      configureServerStorage();
      if (server) await new Promise((resolve) => server.close(resolve));
    });

    it.each(cases.map((goldenCase) => [goldenCase.id, goldenCase]))(
      '%s',
      async (caseId, goldenCase) => {
        // Each case replays in isolation, as the plugin's replay runs it (README, Replay order):
        // the gateway key-value store (display preferences, playback lifecycle tails) and the
        // dependency answers are emptied, then the cases it depends on run, then the case. Not
        // reset: the router's configuration, its connected-client counters (/_stats), and the
        // in-memory playback lifecycle sequences and queues in protocol-playback.js. Every case
        // replays identically alone or in order, so none of them reaches a recorded answer. The
        // fake Core keeps no state between calls.
        values.clear();
        context.raw = {};
        for (const dependencyId of goldenCase.dependsOn ?? []) {
          const dependency = cases.find((item) => item.id === dependencyId);
          expect(dependency, `${caseId} depends on an unknown case`).toBeDefined();
          await recordGoldenCase(server, core, dependency, context);
        }
        const { record, sentRequest, unexpected } = await recordGoldenCase(
          server,
          core,
          goldenCase,
          context
        );
        expect(unexpected, 'Core calls the golden dataset does not serve').toEqual([]);
        // A stack trace carries checkout paths and line numbers, so no other checkout could replay it.
        expect(JSON.stringify(record), 'a recorded stack trace').not.toMatch(STACK_FRAME);
        if (UPDATE_GOLDEN) {
          await writeGoldenFixture(caseId, record);
          return;
        }
        const expected = readGoldenFixture(caseId);
        expect(
          expected,
          `missing fixture ${caseId}.json; record with JELLYFIN_GOLDEN_UPDATE=1`
        ).not.toBeNull();
        expect(record).toEqual(expected);
        // The fixtures alone give the request: its bindings, filled from the recorded answers of
        // its dependencies, reproduce what this run sent.
        const recordedAnswers = Object.fromEntries(
          (expected.dependsOn ?? []).map((id) => [id, readGoldenFixture(id).response])
        );
        // (A recorded answer holds `<proof>`, which a uriComponent binding percent-encodes.)
        const fromFixtures = JSON.parse(
          JSON.stringify(resolveGoldenRequest(expected, recordedAnswers)).replaceAll(
            encodeURIComponent('<proof>'),
            '<proof>'
          )
        );
        expect(fromFixtures).toEqual(sentRequest);
      }
    );
  });

  it('reads routes through mounted routers and refuses all() mixed with other methods', async () => {
    const ok = (req, res) => res.end();
    const { router, mixed } = await withMountPaths(express.Router, () => {
      const outer = express.Router();
      const inner = express.Router();
      inner.get(['/a', '/b/:id'], ok);
      outer.use('/inner/', inner);
      outer.use(express.Router().post('/root-mounted', ok));
      outer.all('/anything', ok);
      const withAll = express.Router();
      withAll.route('/both').all(ok).get(ok);
      return { router: outer, mixed: withAll };
    });
    expect(servedRoutes(router).map((entry) => entry.label)).toEqual([
      'GET /inner/a',
      'GET /inner/b/:id',
      'POST /root-mounted',
      'ALL /anything',
    ]);
    expect(answeringRoute(router, 'HEAD', '/jellyfin/inner/b/7')?.label).toBe('GET /inner/b/:id');
    expect(answeringRoute(router, 'POST', '/emby/root-mounted')?.label).toBe('POST /root-mounted');
    expect(answeringRoute(router, 'DELETE', '/jellyfin/anything')?.label).toBe('ALL /anything');
    expect(answeringRoute(router, 'GET', '/jellyfin/elsewhere')).toBeNull();
    expect(() => servedRoutes(mixed)).toThrow(/all\(\) alongside get/);
    // A router mounted at a path nobody recorded cannot be labeled.
    const unrecorded = express.Router();
    unrecorded.use('/sub', express.Router().get('/x', ok));
    expect(() => servedRoutes(unrecorded)).toThrow(/withMountPaths/);
  });

  it('recognizes stack frames of every kind', () => {
    for (const frame of [
      'at handler (/checkout/jellyfin-routes.js:24:7)',
      'at handler (/checkout/jellyfin-routes.js:24)',
      'at load (/checkout/module.mjs:3:1)',
      'at load (/checkout/module.cjs:3)',
      'at run (/checkout/source.ts:10:2)',
      'at run (/checkout/source.tsx:10)',
      'at process.processTicksAndRejections (node:internal/process/task_queues:105:5)',
    ]) {
      expect(frame).toMatch(STACK_FRAME);
    }
    expect('segment-000000.m4s, /Playback/x/resources/y?playSessionId=a.b').not.toMatch(
      STACK_FRAME
    );
  });

  it('refuses a binding that cannot be filled as written', () => {
    const answers = { dependency: { status: 200, body: { Id: 'value' } } };
    const goldenCase = (overrides) => ({
      id: 'case',
      dependsOn: ['dependency'],
      bindings: [{ from: 'dependency', extract: { jsonPointer: '/Id' }, into: '{{id}}' }],
      request: { method: 'GET', path: '/jellyfin/Items/{{id}}' },
      ...overrides,
    });
    expect(resolveGoldenRequest(goldenCase({}), answers).path).toBe('/jellyfin/Items/value');
    expect(() => resolveGoldenRequest(goldenCase({ dependsOn: [] }), answers)).toThrow(
      /not in dependsOn/
    );
    expect(() =>
      resolveGoldenRequest(
        goldenCase({ request: { method: 'GET', path: '/x/{{other}}' } }),
        answers
      )
    ).toThrow(/no binding fills \{\{other\}\}/);
    expect(() =>
      resolveGoldenRequest(goldenCase({ request: { method: 'GET', path: '/x' } }), answers)
    ).toThrow(/unused bindings/);
    expect(() =>
      resolveGoldenRequest(
        goldenCase({
          bindings: [{ from: 'dependency', extract: { jsonPointer: '/Missing' }, into: '{{id}}' }],
        }),
        answers
      )
    ).toThrow(/nothing to extract/);
  });

  it('lists intended differences in the documented format, every rewritten master among them', () => {
    const fixtures = GOLDEN_CASES.map((goldenCase) => readGoldenFixture(goldenCase.id));
    expect(
      fixtures.flatMap((fixture) =>
        intendedProblems(fixture).map((problem) => `${fixture.id}: ${problem}`)
      )
    ).toEqual([]);

    // An intended value replaces exactly its own field.
    const unknownRoute = fixtures.find((fixture) => fixture.id === 'system/unknown-route');
    expect(pluginResponse(unknownRoute)).toEqual({
      status: 404,
      headers: unknownRoute.response.headers,
      body: {},
    });

    // Every HLS master the adapter answers is rewritten, so its length and ETag are the
    // plugin's own: the rewritten bytes' (a play-session proof is 43 characters).
    const rewrittenLength = (fixture) =>
      String(Buffer.byteLength(fixture.response.bodyText.replaceAll('<proof>', 'p'.repeat(43))));
    const masters = fixtures.filter(
      (fixture) =>
        fixture.response.status === 200 &&
        /mpegurl/.test(fixture.response.headers['content-type'] ?? '')
    );
    expect(masters.map((fixture) => fixture.id).sort()).toEqual(
      [
        'hls/direct-play-url-head-with-format',
        'hls/direct-play-url-with-format',
        'hls/master-emby',
        'hls/master-from-play-session',
        'hls/master-head',
        'hls/master-with-play-session',
        'hls/master-without-play-session',
      ].sort()
    );
    for (const fixture of masters) {
      const { headers } = pluginResponse(fixture);
      if (fixture.request.method === 'GET') {
        expect(headers.etag, fixture.id).toBe('"<sha256:body>"');
        expect(headers['content-length'], fixture.id).toBe(rewrittenLength(fixture));
        continue;
      }
      // HEAD: the length and ETag of what the same request answers as GET.
      const twin = masters.find(
        (other) =>
          other.request.method === 'GET' &&
          other.request.path === fixture.request.path &&
          JSON.stringify(other.request.headers) === JSON.stringify(fixture.request.headers)
      );
      expect(twin, `${fixture.id} has a GET twin`).toBeDefined();
      expect(headers.etag, fixture.id).toBe('"<sha256:get-body>"');
      expect(headers['content-length'], fixture.id).toBe(rewrittenLength(twin));
    }
  });

  it('indexes every case in run order', async () => {
    const index = goldenIndex(GOLDEN_CASES);
    if (UPDATE_GOLDEN) {
      await writeGoldenFixture('index', index);
      return;
    }
    expect(readGoldenFixture('index')).toEqual(index);
  });

  it('covers every route the router serves except /_stats, and labels each case with one', async () => {
    vi.resetModules();
    const { default: router } = await withMountPaths(
      express.Router,
      () => import('./jellyfin-routes.js')
    );
    const served = servedRoutes(router);
    // Root-level dispatch (server.js) sits outside this router; /_stats is not carried over. It is
    // excluded as the route object that answers it, which must be a route of its own.
    const stats = answeringRoute(router, 'GET', '/jellyfin/_stats');
    expect(stats.route.methods).toEqual(expect.objectContaining({ get: true }));
    expect(stats.route.methods._all).toBeUndefined();
    expect(answeringRoute(router, 'GET', '/jellyfin/_stats/elsewhere')?.route).not.toBe(
      stats.route
    );
    expect(served.filter((entry) => entry.route === stats.route)).toHaveLength(1);
    const recorded = new Set(GOLDEN_CASES.map((goldenCase) => goldenCase.route));
    expect(
      served
        .filter((entry) => entry.route !== stats.route && !recorded.has(entry.label))
        .map((entry) => entry.label)
    ).toEqual([]);
    // Each case's label is the route that answered its recorded request.
    const mislabelled = GOLDEN_CASES.flatMap((goldenCase) => {
      // Placeholders filled from the dependencies' recorded answers, as a replay fills them.
      const fixture = readGoldenFixture(goldenCase.id);
      const recordedAnswers = Object.fromEntries(
        (fixture.dependsOn ?? []).map((id) => [id, readGoldenFixture(id).response])
      );
      const request = resolveGoldenRequest(fixture, recordedAnswers);
      const answered = answeringRoute(router, request.method, request.path)?.label;
      const shadowed = SHADOWED_ROUTE_CASES[goldenCase.id];
      if (shadowed && goldenCase.route !== shadowed.route) {
        return [`${goldenCase.id}: labeled ${goldenCase.route}, not ${shadowed.route}`];
      }
      const expected = shadowed?.answeredBy ?? goldenCase.route;
      return answered === expected ? [] : [`${goldenCase.id}: ${goldenCase.route} (${answered})`];
    });
    expect(mislabelled).toEqual([]);
  });
});
