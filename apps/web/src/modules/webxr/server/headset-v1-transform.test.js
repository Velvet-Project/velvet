// @vitest-environment node
import { describe, expect, it } from 'vitest';

import { createFixtureMediaAccess, fixtureSceneDetails } from './headset-catalog.fixture.js';
import { toV1Card, toV1Panel, toV1Play, v1SeekTimeline } from './headset-v1-transform.js';

const access = createFixtureMediaAccess();
const QUEST3_LIMITS = {
  maxWidth: 8192,
  maxHeight: 8192,
  videoCodecs: ['h264', 'hevc', 'vp9', 'av1'],
  maxHevcLevel: 61,
};
const rendition = (id, width, height) => ({
  id,
  width,
  height,
  availability: [{ available: true }],
});
const withRenditions = (renditions) => {
  const details = fixtureSceneDetails();
  details.scene.editions[0].presentations[0].renditions = renditions.map((item) => ({
    ...fixtureSceneDetails().scene.editions[0].presentations[0].renditions[0],
    ...item,
  }));
  return details;
};

describe('toV1Card', () => {
  const item = {
    id: 'scene-1',
    title: 'Title',
    durationMs: 90_000,
    artworkState: 'ready',
    artworkUrl: '/api/v1/libraries/l/generated-assets/a/content',
    releaseDate: '2024-01-02',
    studios: [{ id: 's1', name: 'Studio', extra: 'x' }],
    performers: Array.from({ length: 7 }, (_, i) => ({ id: `p${i}`, name: `P${i}`, extra: 1 })),
    width: 7680,
    height: 3840,
    isVr: true,
    presentationFormats: [{ projection: 'equirectangular_180', stereoLayout: 'side_by_side' }],
  };

  it('has every field and never a url or path', () => {
    const card = toV1Card(item, { progress: 0.5, favorite: true });
    expect(Object.keys(card).sort()).toEqual(
      [
        'durationMs',
        'favorite',
        'id',
        'image',
        'performers',
        'problem',
        'progress',
        'quality',
        'releaseDate',
        'studio',
        'title',
        'vr',
      ].sort()
    );
    expect(card).toMatchObject({
      image: item.artworkUrl,
      studio: { id: 's1', name: 'Studio' },
      quality: '8K',
      vr: true,
      progress: 0.5,
      favorite: true,
      problem: '',
    });
    expect(card.performers).toHaveLength(5);
    expect(card.performers[0]).toEqual({ id: 'p0', name: 'P0' });
    expect(Object.keys(card)).not.toContain('url');
    expect(Object.keys(card)).not.toContain('path');
  });

  it('has no image until the cover is ready, and reports a format problem', () => {
    const card = toV1Card({
      ...item,
      artworkState: 'waiting',
      studios: [],
      presentationFormats: [{ projection: 'cubemap_360', stereoLayout: 'mono' }],
    });
    expect(card.image).toBeNull();
    expect(card.studio).toBeNull();
    expect(card.problem).toBe('format_unsupported');
  });

  it('reports no problem when one format is fine', () => {
    const card = toV1Card({
      ...item,
      presentationFormats: [
        { projection: 'panini', stereoLayout: 'mono' },
        { projection: 'equirectangular_180', stereoLayout: 'side_by_side' },
      ],
    });
    expect(card.problem).toBe('');
  });
});

describe('toV1Panel', () => {
  it('lists the whole cast on the panel, while a card keeps five', () => {
    const details = fixtureSceneDetails();
    details.summary.performers = Array.from({ length: 7 }, (_, i) => ({
      id: `p${i}`,
      name: `P${i}`,
      extra: 1,
    }));
    expect(toV1Panel(details, {}).scene.performers).toEqual(
      Array.from({ length: 7 }, (_, i) => ({ id: `p${i}`, name: `P${i}` }))
    );
    expect(toV1Card(details.summary).performers).toHaveLength(5);
  });

  it('swaps eyes for a right-first fisheye scene', () => {
    const panel = toV1Panel(
      fixtureSceneDetails({ projection: 'fisheye_200', eyeOrder: 'right_first' }),
      {}
    );
    expect(panel.format).toMatchObject({ surface: 'fisheye', swapEyes: true });
    expect(panel.playable).toBe(true);
    expect(panel.reason).toBeNull();
    expect(panel.preview).toBeNull();
  });

  it('says no_file and links no media when no file is available', () => {
    const details = fixtureSceneDetails({}, { availability: [{ available: false }] });
    const panel = toV1Panel(details, {});
    expect(panel).toMatchObject({ playable: false, reason: 'no_file' });
    expect(toV1Play(details, { access, limits: QUEST3_LIMITS })).toBeNull();
    expect(JSON.stringify(panel)).not.toContain('/deovr/m/');
  });

  it('says format_unsupported for a cubemap and format_unknown for panini', () => {
    const cube = toV1Panel(fixtureSceneDetails({ projection: 'cubemap_360' }), {});
    expect(cube).toMatchObject({ playable: false, reason: 'format_unsupported', format: null });
    const panini = toV1Panel(fixtureSceneDetails({ projection: 'panini' }), {});
    expect(panini).toMatchObject({ playable: false, reason: 'format_unknown' });
  });

  it('picks the first presentation without a format problem', () => {
    const details = fixtureSceneDetails({ projection: 'panini' });
    const good = {
      ...details.scene.editions[0].presentations[0],
      id: 'presentation-2',
      projection: 'equirectangular_180',
    };
    details.scene.editions[0].presentations.push(good);
    const panel = toV1Panel(details, {});
    expect(panel).toMatchObject({ playable: true, reason: null });
    expect(toV1Play(details, { access, limits: QUEST3_LIMITS })).not.toBeNull();
  });

  it('lists qualities tallest first, labeled by class, with rendition ids', () => {
    const details = withRenditions([
      rendition('r-4k', 3840, 1920),
      rendition('r-8k', 7680, 3840),
      { ...rendition('r-off', 5760, 2880), availability: [{ available: false }] },
    ]);
    const panel = toV1Panel(details, {});
    expect(panel.qualities).toEqual([
      { id: 'r-8k', label: '8K', width: 7680, height: 3840 },
      { id: 'r-4k', label: '4K', width: 3840, height: 1920 },
    ]);
  });

  it('passes personal fields through, null by default', () => {
    expect(toV1Panel(fixtureSceneDetails(), {})).toMatchObject({
      favorite: null,
      studioFollowed: null,
      resumeMs: null,
      personalization: null,
    });
    expect(
      toV1Panel(fixtureSceneDetails(), { favorite: true, studioFollowed: false, resumeMs: 5000 })
    ).toMatchObject({ favorite: true, studioFollowed: false, resumeMs: 5000 });
  });

  it('lists chapters by the played edition’s timing, ordered by start', () => {
    const details = fixtureSceneDetails();
    details.markers = [
      { id: 'm2', title: 'Second', startMs: 90_000, endMs: null, editionTimings: [] },
      {
        id: 'm1',
        title: 'Intro',
        startMs: 0,
        endMs: 45_500,
        editionTimings: [{ editionId: 'edition-1', startMs: 120_000, endMs: 130_000 }],
      },
    ];
    expect(toV1Panel(details, {}).chapters).toEqual([
      { startMs: 90_000, endMs: null, title: 'Second' },
      { startMs: 120_000, endMs: 130_000, title: 'Intro' },
    ]);
    expect(toV1Panel({ ...details, markers: undefined }, {}).chapters).toEqual([]);
  });

  it('passes the seek sheet through only for a playable scene', () => {
    const sheet = {
      url: '/s',
      intervalMs: 10_000,
      columns: 4,
      rows: 2,
      tileWidth: 160,
      tileHeight: 90,
    };
    expect(toV1Panel(fixtureSceneDetails(), {}).seek).toBeNull();
    expect(toV1Panel(fixtureSceneDetails(), { seek: sheet }).seek).toEqual(sheet);
    const offline = fixtureSceneDetails({}, { availability: [{ available: false }] });
    expect(toV1Panel(offline, { seek: sheet }).seek).toBeNull();
  });

  it('names the panel presentation’s generated timeline', () => {
    const timeline = '/api/v1/libraries/lib/generated-assets/vtt-4k/content';
    const details = withRenditions([
      { id: 'r-8k', width: 7680, height: 3840 },
      {
        id: 'r-4k',
        width: 3840,
        height: 1920,
        seekAssets: [{ type: 'vtt', status: 'ready', url: timeline }],
      },
    ]);
    expect(v1SeekTimeline(details)).toBe(timeline);
    expect(v1SeekTimeline(fixtureSceneDetails())).toBe('');
  });
});

describe('toV1Play', () => {
  it('gives HLS for Quest 3 and a direct original when the codec fits', () => {
    const play = toV1Play(fixtureSceneDetails(), { access, limits: QUEST3_LIMITS, resumeMs: 1234 });
    expect(play.resumeMs).toBe(1234);
    expect(play.sources[0].kind).toBe('original');
    const hls = play.sources.filter((source) => source.kind === 'hls');
    expect(hls.length).toBeGreaterThan(0);
    for (const source of hls) expect(source.url).toContain('/quest3/master.m3u8');
    expect(play.events).toContain('/heresphere/e/');
    expect(play.quality).toEqual(toV1Panel(fixtureSceneDetails(), {}).qualities[0]);
  });

  it('names the chosen rendition in every source url', () => {
    const details = withRenditions([
      rendition('r-big', 7680, 3840),
      rendition('r-small', 3840, 1920),
    ]);
    const play = toV1Play(details, { access, limits: QUEST3_LIMITS, qualityId: 'r-small' });
    expect(play.sources.length).toBeGreaterThan(0);
    for (const source of play.sources) expect(source.url).toContain('/r-small/');
    expect(play.quality).toEqual({ id: 'r-small', label: '4K', width: 3840, height: 1920 });
  });

  it('keeps the events URL it is given instead of making one', () => {
    const play = toV1Play(fixtureSceneDetails(), {
      access,
      limits: QUEST3_LIMITS,
      events: '/kept',
    });
    expect(play.events).toBe('/kept');
  });
});
