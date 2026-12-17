// Deterministic catalog fixtures for the React commit-count benchmarks. Responses are built
// from fixed ids and timestamps so every run renders exactly the same tree.

export const LIBRARY_ID = '00000000-0000-4000-8000-000000000001';
export const SCENE_ID = '00000000-0000-4000-8000-0000000000a1';
const CREATED_AT = '2026-08-11T00:00:00Z';
export const PAGE_SIZE = 24;

const uuid = (n: number) => `00000000-0000-4000-8000-${n.toString(16).padStart(12, '0')}`;

const sceneListItem = (index: number) => ({
  id: index === 0 ? SCENE_ID : uuid(0x1000 + index),
  libraryId: LIBRARY_ID,
  title: `Fixture scene ${index + 1}`,
  description: '',
  performers: [{ id: uuid(0x2000 + (index % 5)), name: `Performer ${(index % 5) + 1}` }],
  studios: [{ id: uuid(0x3000 + (index % 3)), name: `Studio ${(index % 3) + 1}` }],
  tags: [{ id: uuid(0x4000 + (index % 4)), name: `Tag ${(index % 4) + 1}` }],
  durationMs: 600_000 + index * 60_000,
  width: 1920,
  height: 1080,
  isVr: false,
  interactive: false,
  organized: true,
  createdAt: CREATED_AT,
  updatedAt: CREATED_AT,
  artworkState: 'missing',
  artworkUrl: '',
});

const scenePage = (offset: number, total: number) => {
  const end = Math.min(offset + PAGE_SIZE, total);
  return {
    items: Array.from({ length: end - offset }, (_, i) => sceneListItem(offset + i)),
    total,
    nextCursor: end < total ? `cursor-${end}` : null,
  };
};

const sceneDetail = {
  id: SCENE_ID,
  library: { id: LIBRARY_ID, name: 'Main library' },
  title: 'Fixture scene 1',
  createdAt: CREATED_AT,
  updatedAt: CREATED_AT,
  artworkState: 'missing',
  artworkUrl: '',
  externalAliases: [],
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
          projection: 'flat',
          horizontalFov: 0,
          verticalFov: 0,
          stereoLayout: 'mono',
          eyeOrder: '',
          lensProfile: '',
          flatViewMode: 'viewport',
          projectionEvidence: null,
          renditions: [
            {
              id: 'rendition-1',
              position: 0,
              label: '1080p',
              container: 'mov,mp4,m4a,3gp,3g2,mj2',
              videoCodec: 'h264',
              audioCodec: 'aac',
              width: 1920,
              height: 1080,
              bitrate: 8_000_000,
              frameRate: '30/1',
              durationMs: 600_000,
              blob: { id: 'blob-1', sha256: 'a'.repeat(64), sizeBytes: 42 },
              availability: [
                {
                  locationId: 'location-1',
                  libraryId: LIBRARY_ID,
                  sourceId: 'source-1',
                  source: { id: 'source-1', name: 'Primary', kind: 'filesystem', enabled: true },
                  available: true,
                  missingAt: null,
                },
              ],
              seekAssets: [],
            },
          ],
        },
      ],
    },
  ],
};

const clientPolicy = {
  version: 'v1',
  environment: 'production',
  revision: 1,
  expiresAt: '2099-01-01T00:00:00Z',
  cacheTtlSeconds: 60,
  appliedScopes: [`library:${LIBRARY_ID}`],
  rules: {
    imagesAllowed: true,
    galleriesAllowed: true,
    originalMediaAllowed: true,
    downloadsAllowed: false,
    maxDownloadBytes: 1,
    immersivePlaybackAllowed: true,
    offlineStorageAllowed: false,
    castingAllowed: false,
    externalPlaybackAllowed: false,
    passthroughAllowed: false,
    mixedRealityAllowed: false,
    spatialSensingAllowed: false,
    interactiveDevicesAllowed: false,
    maxDownloadItems: 1,
    downloadRetentionHours: 1,
    maxPlaybackWidth: 7680,
    maxPlaybackHeight: 4320,
    maxPlaybackBitrate: 100_000_000,
    allowedRenditionClasses: ['stream'],
  },
};

const entityDirectory = (kind: string) => ({
  items: Array.from({ length: 5 }, (_, i) => ({
    id: uuid((kind === 'studio' ? 0x3000 : 0x2000) + i),
    libraryId: LIBRARY_ID,
    kind,
    name: `${kind === 'studio' ? 'Studio' : 'Performer'} ${i + 1}`,
    description: '',
    sceneCount: 3,
    artworkState: 'missing',
    artworkUrl: '',
    parentId: null,
    createdAt: CREATED_AT,
    updatedAt: CREATED_AT,
  })),
  total: 5,
});

const playbackPlan = {
  sceneId: SCENE_ID,
  editionId: 'edition-1',
  presentation: {
    id: 'presentation-1',
    kind: 'flat',
    projection: 'flat',
    horizontalFov: 0,
    verticalFov: 0,
    stereoLayout: 'mono',
    eyeOrder: '',
    lensProfile: '',
    viewMode: 'viewport_2d',
  },
  rendition: {
    id: 'rendition-1',
    label: '1080p',
    container: 'mp4',
    videoCodec: 'h264',
    audioCodec: 'aac',
    width: 1920,
    height: 1080,
    bitrate: 8_000_000,
    durationMs: 600_000,
  },
  replica: {
    locationId: 'location-1',
    sourceId: 'source-1',
    sourceName: 'Primary',
    sourceKind: 'filesystem',
  },
  intent: 'direct',
  executorPlan: { preferred: 'none', hardwareCapabilityKey: null, fallback: 'software' },
  reasonCodes: ['source_container_supported'],
  fallbacks: [],
  sessionId: '00000000-0000-4000-8000-000000000099',
  masterManifestUrl: '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8',
};

const emptyRecommendations = {
  items: [],
  nextCursor: null,
  revision: 'fixture',
  algorithmVersion: 'fixture',
  diagnostics: {
    sourceFailures: 0,
    candidates: 0,
    sourceCounts: {},
    selected: 0,
    distinctStudios: 0,
    distinctPerformers: 0,
    fallback: false,
    durationMs: 0,
  },
};

export interface FixtureNetwork {
  fetch: typeof fetch;
  unhandled: string[];
}

/** A fetch implementation serving the fixture catalog; unknown routes return 404. */
export const createFixtureNetwork = (): FixtureNetwork => {
  const unhandled: string[] = [];
  let backgroundCPUPercent = 50;
  const respond = async (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
    const path = url.pathname;
    const method = input instanceof Request ? input.method : (init?.method ?? 'GET');
    const total = url.searchParams.has('durationMinMs') ? PAGE_SIZE + 6 : PAGE_SIZE * 3;
    if (path === '/api/v1/processing' && (method === 'GET' || method === 'PATCH')) {
      if (method === 'PATCH') {
        const body = input instanceof Request ? await input.json() : JSON.parse(String(init?.body));
        backgroundCPUPercent = body.backgroundCPUPercent;
      }
      return Response.json({
        paused: false,
        mode: 'standard',
        queued: 70,
        running: 1,
        failed: 0,
        activeJobs: [],
        backgroundCPUPercent,
        heavyBackground: { mode: 'slow', queued: 20 },
      });
    }
    if (path === '/api/v1/libraries') {
      return Response.json({ items: [{ id: LIBRARY_ID, name: 'Main library' }], nextCursor: null });
    }
    if (path === `/api/v1/libraries/${LIBRARY_ID}/scenes`) {
      const cursor = url.searchParams.get('cursor');
      const offset = cursor ? Number(cursor.replace('cursor-', '')) : 0;
      return Response.json(scenePage(offset, total));
    }
    if (path === `/api/v1/scenes/${SCENE_ID}`) return Response.json(sceneDetail);
    if (path.startsWith(`/api/v1/scenes/${SCENE_ID}/relationships/`)) {
      return Response.json({ items: [] });
    }
    if (path === `/api/v1/scenes/${SCENE_ID}/playback-plans` && method === 'POST') {
      return Response.json(playbackPlan);
    }
    if (path.endsWith('/master.m3u8') && method === 'GET') return new Response('#EXTM3U');
    if (path.startsWith('/api/v1/client-policy')) return Response.json(clientPolicy);
    // Signed out: user details such as favorites stay in the browser.
    if (path === '/auth/user') return Response.json({ authenticated: false });
    if (
      path === `/api/v1/libraries/${LIBRARY_ID}/entity-directory` ||
      path === `/api/v1/libraries/${LIBRARY_ID}/entity-directory/summary`
    ) {
      return Response.json(entityDirectory(url.searchParams.get('kind') ?? 'performer'));
    }
    // What the surfaces read beside the catalog, answered as a library with none of it: no PIN
    // configured, no recommendations, subtitles or markers, and no cover artwork.
    if (path === '/api/v1/account/personalization-pin') return Response.json({ required: false });
    // No user-data capability: user data stays in the browser, as it does signed out.
    if (path === '/api/v1/system/info') return Response.json({ name: 'Velvet' });
    if (
      path === `/api/v1/libraries/${LIBRARY_ID}/recommendations` ||
      path === `/api/v1/libraries/${LIBRARY_ID}/scenes/${SCENE_ID}/recommendations`
    ) {
      return Response.json(emptyRecommendations);
    }
    if (path === `/api/v1/libraries/${LIBRARY_ID}/scenes/${SCENE_ID}/subtitles`) {
      return Response.json({ items: [] });
    }
    // No pending scrubber work.
    if (path === `/api/v1/libraries/${LIBRARY_ID}/scrubber-priority` && method === 'POST') {
      return Response.json({ prioritized: 0 }, { status: 202 });
    }
    if (path === `/api/v1/scenes/${SCENE_ID}/markers`) {
      return Response.json({ items: [], targets: [], total: 0, nextCursor: null });
    }
    if (path === `/api/v1/libraries/${LIBRARY_ID}/artwork/scene/${SCENE_ID}/cover`) {
      return Response.json({
        libraryId: LIBRARY_ID,
        targetKind: 'scene',
        targetId: SCENE_ID,
        role: 'cover',
        assetId: '',
        recipeVersion: '',
        status: 'missing',
        url: '',
      });
    }
    unhandled.push(`${method} ${path}${url.search}`);
    return new Response(null, { status: 404 });
  };
  // Commit counts depend on whether React batches responses into one commit or several. Release
  // responses one per macrotask, in request order, with the body already read, so the batching is
  // the same on every run instead of following undici's internal body-stream timing.
  let queue: Promise<unknown> = Promise.resolve();
  const sequenced = (input: RequestInfo | URL, init?: RequestInit): Promise<Response> => {
    const next = queue.then(async () => {
      const response = await respond(input, init);
      const body = response.status === 204 || response.body === null ? null : await response.text();
      await new Promise((resolve) => setTimeout(resolve, 0));
      return new Response(body, {
        status: response.status,
        statusText: response.statusText,
        headers: response.headers,
      });
    });
    queue = next.catch(() => undefined);
    return next;
  };
  return { fetch: sequenced as typeof fetch, unhandled };
};
