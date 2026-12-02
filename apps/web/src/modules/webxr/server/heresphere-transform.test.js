// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import {
  FIXTURE_BASE,
  createFixtureMediaAccess,
  fixtureItem,
  fixtureSceneDetails,
  fixtureUuid,
} from './headset-catalog.fixture.js';
import { createHeadsetMediaAccess } from './headset-media-access.js';
import {
  HERESPHERE_CUBEMAP_PROJECTION,
  heresphereFrame,
  heresphereRatingEdit,
  heresphereSections,
  heresphereSignedOut,
  heresphereTags,
  heresphereVideoUrl,
  toHereSphereLibrary,
  toHereSphereScan,
  toHereSphereVideo,
} from './heresphere-transform.js';

const access = createFixtureMediaAccess();
const delivery = (surface, extra = {}) => ({
  surface,
  lens: '',
  stereo: 'mono',
  rightFirst: false,
  mode: 'immersive',
  showable: true,
  ...extra,
});
const sbs = (extra = {}) => ({ stereo: 'sbs', ...extra });
const shown = (fields) => ({ isEyeSwapped: false, ...fields });

describe('heresphereFrame', () => {
  it.each([
    [
      'flat',
      delivery('flat', { mode: 'flat' }),
      {},
      shown({ projection: 'perspective', stereo: 'mono', lens: 'Linear' }),
    ],
    [
      '180',
      delivery('hemisphere', sbs()),
      {},
      shown({ projection: 'equirectangular', stereo: 'sbs', fov: 180, lens: 'Linear' }),
    ],
    [
      '360',
      delivery('sphere', { stereo: 'tb' }),
      {},
      shown({ projection: 'equirectangular360', stereo: 'tb', fov: 360, lens: 'Linear' }),
    ],
    [
      'cubemap',
      delivery('cubemap'),
      {},
      shown({ projection: HERESPHERE_CUBEMAP_PROJECTION, stereo: 'mono', lens: 'Linear' }),
    ],
    [
      'plain fisheye',
      delivery('fisheye', sbs()),
      { horizontalFov: 190 },
      shown({ projection: 'fisheye', stereo: 'sbs', fov: 190, lens: 'Linear' }),
    ],
    [
      'fisheye without a field of view',
      delivery('fisheye', sbs()),
      {},
      shown({ projection: 'fisheye', stereo: 'sbs', fov: 180, lens: 'Linear' }),
    ],
    [
      'MKX200',
      delivery('fisheye', sbs({ lens: 'mkx200' })),
      { horizontalFov: 190 },
      shown({ projection: 'fisheye', stereo: 'sbs', fov: 200, lens: 'MKX200' }),
    ],
    [
      'MKX220',
      delivery('fisheye', sbs({ lens: 'mkx220' })),
      {},
      shown({ projection: 'fisheye', stereo: 'sbs', fov: 220, lens: 'MKX220' }),
    ],
    [
      'VRCA220',
      delivery('fisheye', sbs({ lens: 'vrca220' })),
      {},
      shown({ projection: 'fisheye', stereo: 'sbs', fov: 220, lens: 'VRCA220' }),
    ],
    [
      'RF5.2',
      delivery('fisheye', sbs({ lens: 'rf52' })),
      {},
      shown({ projection: 'fisheye', stereo: 'sbs', fov: 190, lens: 'Linear' }),
    ],
    [
      'right eye first',
      delivery('hemisphere', sbs({ rightFirst: true })),
      {},
      {
        projection: 'equirectangular',
        stereo: 'sbs',
        isEyeSwapped: true,
        fov: 180,
        lens: 'Linear',
      },
    ],
  ])('%s', (_name, given, presentation, expected) => {
    expect(heresphereFrame(given, presentation)).toEqual(expected);
  });
});

describe('heresphereTags', () => {
  it('puts markers on track 0, then cast, studio and tags for the whole video', () => {
    expect(
      heresphereTags(
        {
          performers: [{ name: 'Actor One' }, { name: '' }],
          studios: [{ name: 'Studio One' }],
          tags: [{ name: 'Outdoor' }],
        },
        [
          { title: 'Second', startMs: 90_000, endMs: null },
          { title: 'Intro', startMs: 0, endMs: 45_500 },
          { title: '', startMs: 50_000 },
        ]
      )
    ).toEqual([
      { name: 'Marker:Intro', start: 0, end: 45_500, track: 0 },
      { name: 'Marker:Chapter', start: 50_000, end: 90_000, track: 0 },
      { name: 'Marker:Second', start: 90_000, end: 0, track: 0 },
      { name: 'Talent:Actor One', start: 0, end: 0, track: 1 },
      { name: 'Studio:Studio One', start: 0, end: 0, track: 2 },
      { name: 'Outdoor', start: 0, end: 0, track: 3 },
    ]);
  });
});

describe('heresphereSections', () => {
  it('reads the home sections and All Scenes at the same time', async () => {
    const started = [];
    const library = {
      home: vi.fn(async () => {
        started.push('home');
        await new Promise((resolve) => setTimeout(resolve, 20));
        return [{ key: 'recent', items: [] }];
      }),
      allScenes: vi.fn(async () => {
        started.push('all');
        return { key: 'all', items: [] };
      }),
    };
    const pending = heresphereSections(library);
    expect(started).toEqual(['home', 'all']);
    expect((await pending).map((section) => section.key)).toEqual(['recent', 'all']);
  });
});

describe('library and scan', () => {
  const item = (id, extra = {}) => ({ id, title: `T${id}`, durationMs: 1000, ...extra });
  const url = (id) => heresphereVideoUrl(FIXTURE_BASE, id);

  it('lists named sections of video-data URLs', () => {
    expect(
      toHereSphereLibrary(
        [
          { key: 'recent', items: [item('a'), item('b')] },
          { key: 'all', items: [item('a')] },
          { key: 'group', group: 'studio', name: 'S', items: [] },
        ],
        { baseUrl: `${FIXTURE_BASE}/` }
      )
    ).toEqual({
      access: 1,
      library: [
        { name: 'Recently Added', list: [url('a'), url('b')] },
        { name: 'All Scenes', list: [url('a')] },
        { name: 'Studio: S', list: [] },
      ],
    });
    expect(url('a')).toBe(`${FIXTURE_BASE}/heresphere/v/a`);
  });

  it('answers signed-out states with one empty, named list', () => {
    expect(heresphereSignedOut(-1)).toEqual({
      access: -1,
      library: [{ name: 'Sign-in failed', list: [] }],
    });
    expect(heresphereSignedOut(0)).toEqual({
      access: 0,
      library: [{ name: 'Sign in with a media player code', list: [] }],
    });
  });

  it('scans each listed video once, with dates, length, favorite and tags', () => {
    const scan = toHereSphereScan(
      [
        {
          key: 'recent',
          items: [
            item('a', {
              releaseDate: '2024-02-03',
              createdAt: '2025-01-02T03:04:05Z',
              studios: [{ name: 'S' }],
            }),
            item('b', { releaseDate: '' }),
          ],
        },
        { key: 'all', items: [item('a'), item('c')] },
      ],
      { baseUrl: FIXTURE_BASE, favorites: new Set(['b']) }
    );
    expect(scan.scanData.map((entry) => entry.link)).toEqual([url('a'), url('b'), url('c')]);
    expect(scan.scanData[0]).toEqual({
      link: url('a'),
      title: 'Ta',
      dateReleased: '2024-02-03',
      dateAdded: '2025-01-02',
      duration: 1000,
      isFavorite: false,
      tags: [{ name: 'Studio:S', start: 0, end: 0, track: 2 }],
    });
    expect(scan.scanData[1]).toEqual({
      link: url('b'),
      title: 'Tb',
      duration: 1000,
      isFavorite: true,
      tags: [],
    });
  });
});

describe('toHereSphereVideo', () => {
  const hlsOf = (video) => video.media.find((entry) => entry.name === 'hls').sources[0].url;

  it('accepts favorite edits when asked, never ratings, tags or HSP, and names the event server while playing', () => {
    const video = toHereSphereVideo(fixtureSceneDetails(), { access, writeFavorite: true });
    expect(video).toMatchObject({
      access: 1,
      title: 'Golden scene',
      dateReleased: '2024-02-03',
      dateAdded: '2025-01-02',
      duration: 1_800_000,
      isFavorite: false,
      eventServer: `${FIXTURE_BASE}/heresphere/e/events`,
      writeFavorite: true,
      writeRating: false,
      writeTags: false,
      writeHSP: false,
    });
    expect(video).not.toHaveProperty('rating');
    expect(toHereSphereVideo(fixtureSceneDetails(), { access }).writeFavorite).toBe(false);
    const ui = toHereSphereVideo(fixtureSceneDetails(), { access, needsMedia: false });
    expect(ui).not.toHaveProperty('eventServer');
    const offline = toHereSphereVideo(
      fixtureSceneDetails({}, { availability: [{ available: false }] }),
      { access }
    );
    expect(offline).not.toHaveProperty('eventServer');
    const noEvents = createHeadsetMediaAccess({
      grants: { issue: () => 'grant' },
      baseUrl: FIXTURE_BASE,
      user: { userId: 'u' },
    });
    expect(toHereSphereVideo(fixtureSceneDetails(), { access: noEvents })).not.toHaveProperty(
      'eventServer'
    );
  });

  it('sends media only when the app is playing, and keeps the UI fields', () => {
    const play = toHereSphereVideo(fixtureSceneDetails(), { access });
    expect(play.media.map((entry) => entry.name)).toEqual(['h265', 'hls']);
    expect(play.media[0].sources[0]).toMatchObject({
      resolution: 2880,
      height: 2880,
      width: 5760,
      size: 9_876_543_210,
    });
    const ui = toHereSphereVideo(fixtureSceneDetails(), { access, needsMedia: false });
    expect(ui).not.toHaveProperty('media');
    expect(ui.thumbnailImage).toMatch(/\/deovr\/m\/resource\/resource\/cover\.jpg$/);
    expect(ui.thumbnailVideo).toMatch(/\/resource\/preview\.mp4$/);
  });

  it('plays a right-eye-first scene whole, with its eyes swapped', () => {
    const video = toHereSphereVideo(fixtureSceneDetails({ eyeOrder: 'right_first' }), { access });
    expect(video).toMatchObject({
      projection: 'equirectangular',
      stereo: 'sbs',
      isEyeSwapped: true,
    });
    expect(hlsOf(video)).toContain('/equirectangular_180/immersive/unknown/master.m3u8');
  });

  it('plays a cubemap as it is', () => {
    const video = toHereSphereVideo(
      fixtureSceneDetails({
        kind: 'vr360',
        projection: 'cubemap_360',
        horizontalFov: 360,
        stereoLayout: 'mono',
        eyeOrder: '',
      }),
      { access }
    );
    expect(video.projection).toBe(HERESPHERE_CUBEMAP_PROJECTION);
    expect(video).not.toHaveProperty('fov');
    expect(hlsOf(video)).toContain('/cubemap_360/immersive/unknown/master.m3u8');
  });

  it('classes a top-bottom source by its height per eye', () => {
    const video = toHereSphereVideo(
      fixtureSceneDetails(
        {
          kind: 'vr360',
          projection: 'equirectangular_360',
          horizontalFov: 360,
          stereoLayout: 'top_bottom',
        },
        { width: 4096, height: 4096 }
      ),
      { access }
    );
    expect(video.media[0].sources[0]).toMatchObject({
      resolution: 2048,
      height: 4096,
      width: 4096,
    });
  });

  it('asks Core for the headset’s decoders, and the unknown profile for an unknown key', () => {
    expect(
      hlsOf(toHereSphereVideo(fixtureSceneDetails(), { access, deviceKey: 'quest3' }))
    ).toContain('/immersive/quest3/master.m3u8');
    expect(
      hlsOf(toHereSphereVideo(fixtureSceneDetails(), { access, deviceKey: 'not-a-device' }))
    ).toContain('/immersive/unknown/master.m3u8');
  });

  it('mints no script grants and sends no scripts when the app is not playing', () => {
    const scripted = {
      timedActions: [{ assetId: 'a1', axis: 'stroke', status: 'playable', enabled: true }],
    };
    const funscript = vi.fn(access.funscript);
    const spied = { ...access, funscript };
    const ui = toHereSphereVideo(fixtureSceneDetails({}, scripted), {
      access: spied,
      needsMedia: false,
    });
    expect(ui).not.toHaveProperty('scripts');
    expect(funscript).not.toHaveBeenCalled();
    const play = toHereSphereVideo(fixtureSceneDetails({}, scripted), { access: spied });
    expect(play.scripts).toHaveLength(1);
    expect(funscript).toHaveBeenCalledTimes(1);
  });

  it('sends no media, preview or script links for a scene with no available file', () => {
    const video = toHereSphereVideo(
      fixtureSceneDetails(
        {},
        {
          availability: [{ available: false }],
          timedActions: [{ assetId: 'a1', axis: 'stroke', status: 'playable', enabled: true }],
        }
      ),
      { access }
    );
    expect(video.duration).toBe(1_800_000);
    expect(video).not.toHaveProperty('media');
    expect(video).not.toHaveProperty('scripts');
    expect(video).not.toHaveProperty('thumbnailVideo');
  });
});

describe('ratings', () => {
  it('sends the owner’s rating after the duration, and accepts rating edits only when asked', () => {
    const rated = toHereSphereVideo(fixtureSceneDetails(), {
      access,
      rating: 4.5,
      writeRating: true,
    });
    expect(rated).toMatchObject({ rating: 4.5, writeRating: true });
    const keys = Object.keys(rated);
    expect(keys.indexOf('rating')).toBe(keys.indexOf('duration') + 1);
    expect(toHereSphereVideo(fixtureSceneDetails(), { access, rating: 4.5 }).writeRating).toBe(
      false
    );
    expect(toHereSphereVideo(fixtureSceneDetails(), { access })).not.toHaveProperty('rating');
  });

  it('puts the owner’s rating in scan data, only for rated scenes', () => {
    const sections = [{ key: 'all', items: [fixtureItem(1), fixtureItem(2)] }];
    const scan = toHereSphereScan(sections, {
      baseUrl: FIXTURE_BASE,
      ratings: new Map([[fixtureUuid(2), 3.5]]),
    });
    expect(scan.scanData[0]).not.toHaveProperty('rating');
    expect(scan.scanData[1].rating).toBe(3.5);
    const keys = Object.keys(scan.scanData[1]);
    expect(keys.indexOf('rating')).toBe(keys.indexOf('duration') + 1);
  });

  it('reads a rating edit: none when absent, 0 clears, others become a half star', () => {
    expect(heresphereRatingEdit(undefined)).toBeUndefined();
    expect(heresphereRatingEdit({})).toBeUndefined();
    expect(
      [null, '4', Number.NaN, Number.POSITIVE_INFINITY, 5.5].map((rating) =>
        heresphereRatingEdit({ rating })
      )
    ).toEqual([undefined, undefined, undefined, undefined, undefined]);
    expect([0, -1].map((rating) => heresphereRatingEdit({ rating }))).toEqual([null, null]);
    expect([0.1, 0.5, 2.2, 3.75, 4.5, 5].map((rating) => heresphereRatingEdit({ rating }))).toEqual(
      [0.5, 0.5, 2, 4, 4.5, 5]
    );
  });
});
