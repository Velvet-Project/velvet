import { vi } from 'vitest';

import { createHeadsetMediaAccess } from './headset-media-access.js';

export const FIXTURE_BASE = 'https://velvet.example';
export const FIXTURE_LIBRARY_ID = '11111111-1111-4111-8111-111111111111';
export const fixtureUuid = (index) => `00000000-0000-4000-8000-${String(index).padStart(12, '0')}`;
const vttStamp = (ms) => new Date(ms).toISOString().slice(11, 23);
/** A generated timeline as Core writes it (renderVTT): one cue per tile of one sprite. */
export const fixtureSeekTimeline = (
  count,
  columns,
  { intervalMs = 10_000, width = 160, height = 90, sprite = 'sprite-1', lastEndMs } = {}
) =>
  `WEBVTT\n\n${Array.from({ length: count }, (_, index) => {
    const end = index === count - 1 && lastEndMs ? lastEndMs : (index + 1) * intervalMs;
    const x = (index % columns) * width;
    const y = Math.floor(index / columns) * height;
    return `${vttStamp(index * intervalMs)} --> ${vttStamp(end)}\n../${sprite}/content#xywh=${x},${y},${width},${height}`;
  }).join('\n\n')}\n`;
const RATED_AT = '2026-12-02T12:00:00Z';

// One frame format per item, by index % 5. Indexes 2 and 3 are never listable.
const FORMATS = [
  { projection: 'equirectangular_180', stereoLayout: 'side_by_side', eyeOrder: 'left_first' },
  { projection: 'rectilinear', stereoLayout: 'mono' },
  { projection: 'cubemap_360', stereoLayout: 'mono' },
  { projection: 'fisheye_200', stereoLayout: 'side_by_side', eyeOrder: 'right_first' },
  { projection: 'equirectangular_360', stereoLayout: 'top_bottom', eyeOrder: 'left_first' },
];

export const fixtureItem = (index) => ({
  id: fixtureUuid(index),
  title: `Scene ${index}`,
  durationMs: 60_000 + index * 1000,
  artworkState: index % 7 === 0 ? 'waiting' : 'ready',
  artworkUrl: `/api/v1/libraries/${FIXTURE_LIBRARY_ID}/generated-assets/art-${index}/content`,
  presentationFormats: [FORMATS[index % FORMATS.length]],
  releaseDate: `2024-${String((index % 12) + 1).padStart(2, '0')}-15`,
  createdAt: `2025-06-${String((index % 28) + 1).padStart(2, '0')}T12:00:00Z`,
  performers: [{ id: fixtureUuid(800 + (index % 3)), name: `Performer ${index % 3}` }],
  studios: [{ id: fixtureUuid(850 + (index % 2)), name: `Studio ${index % 2}` }],
  tags: index % 4 === 0 ? [{ id: fixtureUuid(870), name: 'Outdoor' }] : [],
});

// Each filter gets its own scene range, so groups differ in the goldens.
const OFFSETS = { studioId: 1000, performerId: 2000, tagId: 3000, featuredCategory: 4000 };

export function createFixtureCatalog({ featured = true } = {}) {
  return {
    getLibraryId: vi.fn(async () => FIXTURE_LIBRARY_ID),
    listScenePage: vi.fn(async (params) => {
      const filter = Object.keys(OFFSETS).find((name) => params[name]);
      const offset =
        (filter ? OFFSETS[filter] : 0) +
        (params.video === 'flat' ? 500 : 0) +
        (params.sort === 'release_date' ? 200 : 0);
      const total = filter ? 45 : 150;
      const page = params.cursor ? Number(params.cursor.split('-')[1]) : 1;
      const start = (page - 1) * params.limit;
      const count = Math.max(0, Math.min(total - start, params.limit));
      return {
        items: Array.from({ length: count }, (_, index) => fixtureItem(offset + start + index)),
        total,
        nextCursor: start + count < total ? `cursor-${page + 1}` : null,
      };
    }),
    listScenesByIds: vi.fn(async (ids) => ids.map((id) => fixtureItem(Number(id.slice(-12))))),
    listEntityDirectory: vi.fn(async (kind) => [
      { id: fixtureUuid(900), name: `${kind} one`, sceneCount: 9 },
      { id: fixtureUuid(901), name: `${kind} two`, sceneCount: 3 },
      { id: fixtureUuid(902), name: `${kind} empty`, sceneCount: 0 },
    ]),
    listFeaturedCategories: vi.fn(async () =>
      featured ? [{ tagId: fixtureUuid(950), name: 'Outdoor', sceneCount: 5 }] : []
    ),
  };
}

export function createFixtureOwner({ mode = 'account' } = {}) {
  const library = `/api/v1/libraries/${FIXTURE_LIBRARY_ID}`;
  return {
    json: vi.fn(async (path) => {
      if (path === '/api/v1/user-settings/preferences') {
        return { value: { recommendationMode: mode } };
      }
      if (path.startsWith(`${library}/favorites`)) {
        const cursor = new URLSearchParams(path.split('?')[1]).get('cursor');
        return cursor
          ? { items: [{ scene: fixtureItem(15) }], nextCursor: null }
          : {
              items: [{ scene: fixtureItem(5) }, { scene: fixtureItem(12) }, { scene: { id: '' } }],
              nextCursor: 'fav-2',
            };
      }
      if (path.startsWith(`${library}/continue`)) {
        return {
          items: [{ positionMs: 1000, durationMs: 60_000, scene: fixtureItem(6) }],
          nextCursor: null,
        };
      }
      if (path === '/api/v1/history') {
        return {
          items: [
            { sceneId: fixtureUuid(7), playCount: 1 },
            { sceneId: fixtureUuid(8), playCount: 9 },
            { sceneId: fixtureUuid(13), playCount: 4 },
            { sceneId: fixtureUuid(9), playCount: 2 },
          ],
        };
      }
      if (path === '/api/v1/playlists') {
        return {
          items: [
            { id: 'list-1', name: 'Mine' },
            { id: 'list-2', name: 'Empty' },
          ],
        };
      }
      if (path === '/api/v1/playlists/list-1') {
        return {
          id: 'list-1',
          name: 'Mine',
          items: [
            { id: 'e1', sceneId: fixtureUuid(9) },
            { id: 'e2', unavailable: true },
            { id: 'e3', sceneId: fixtureUuid(10) },
            { id: 'e4', sceneId: fixtureUuid(22) },
          ],
        };
      }
      if (path === '/api/v1/playlists/list-2') return { id: 'list-2', name: 'Empty', items: [] };
      if (path.startsWith(`${library}/ratings`)) {
        const cursor = new URLSearchParams(path.split('?')[1]).get('cursor');
        return cursor
          ? {
              items: [{ sceneId: fixtureUuid(15), rating: 0.5, updatedAt: RATED_AT }],
              nextCursor: null,
            }
          : {
              items: [
                { sceneId: fixtureUuid(5), rating: 4.5, updatedAt: RATED_AT },
                { sceneId: fixtureUuid(12), rating: 3, updatedAt: RATED_AT },
                { sceneId: '', rating: 2, updatedAt: RATED_AT },
                { sceneId: fixtureUuid(13), rating: 7, updatedAt: RATED_AT },
              ],
              nextCursor: 'rate-2',
            };
      }
      if (path === `${library}/scenes/${FIXTURE_SCENE_ID}/rating`) {
        return { rating: 3.5, updatedAt: RATED_AT };
      }
      if (path.startsWith(`${library}/scenes/`) && path.endsWith('/rating')) {
        return { rating: null, updatedAt: null };
      }
      const error = new Error(`not found: ${path}`);
      error.status = 404;
      throw error;
    }),
  };
}

export const FIXTURE_SCENE_ID = '22222222-2222-4222-8222-222222222222';
const asset = (name) => `/api/v1/libraries/${FIXTURE_LIBRARY_ID}/generated-assets/${name}/content`;

const fixtureRendition = (overrides = {}) => ({
  id: '44444444-4444-4444-8444-444444444444',
  container: 'mp4',
  videoCodec: 'hevc',
  audioCodec: 'aac',
  width: 5760,
  height: 2880,
  durationMs: 1_800_000,
  bitrate: 60_000_000,
  frameRate: '60/1',
  nominalFrameRate: '60/1',
  blob: {
    id: '88888888-8888-4888-8888-888888888888',
    sha256: 'a'.repeat(64),
    sizeBytes: 9_876_543_210,
  },
  availability: [{ available: true }],
  seekAssets: [
    { type: 'preview', status: 'ready', url: asset('preview') },
    { type: 'seek_video', status: 'missing', url: '' },
  ],
  timedActions: [],
  ...overrides,
});

/** One scene's Core detail, list summary and markers, as the video goldens read them. */
export const fixtureSceneDetails = (presentationOverrides = {}, renditionOverrides = {}) => ({
  scene: {
    id: FIXTURE_SCENE_ID,
    numericId: 4021,
    title: 'Golden scene',
    description: 'Detail description',
    releaseDate: '2024-02-03',
    artworkState: 'ready',
    artworkUrl: asset('cover'),
    editions: [
      {
        id: 'edition-1',
        presentations: [
          {
            id: 'presentation-1',
            kind: 'vr',
            projection: 'equirectangular_180',
            horizontalFov: 180,
            verticalFov: 180,
            stereoLayout: 'side_by_side',
            eyeOrder: 'left_first',
            lensProfile: '',
            renditions: [fixtureRendition(renditionOverrides)],
            ...presentationOverrides,
          },
        ],
      },
    ],
  },
  summary: {
    id: FIXTURE_SCENE_ID,
    title: 'Golden scene',
    description: 'Scene description',
    releaseDate: '2024-02-03',
    createdAt: '2025-01-02T03:04:05Z',
    performers: [{ id: '66666666-6666-4666-8666-666666666666', name: 'Actor One' }],
    studios: [{ id: '77777777-7777-4777-8777-777777777777', name: 'Studio One' }],
    tags: [{ id: '55555555-5555-4555-8555-555555555555', name: 'Outdoor' }],
  },
  markers: [
    { id: 'm1', title: 'Intro', startMs: 0, endMs: 45_500 },
    { id: 'm2', title: 'Second', startMs: 90_000, endMs: null },
  ],
});

// Real media URL shapes with a stand-in grant (the delivery kind), so goldens stay stable. DeoVR
// never asks for the event server.
export const createFixtureMediaAccess = () =>
  createHeadsetMediaAccess({
    grants: { issue: ({ delivery, path }) => delivery?.kind || (path ? 'resource' : 'scene') },
    baseUrl: FIXTURE_BASE,
    user: { userId: 'fixture-user', tokenId: 'fixture-token' },
    eventsPath: '/heresphere/e',
  });
