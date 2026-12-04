import { describe, expect, it, vi } from 'vitest';

import { deovrNumericId } from './deovr-ids.js';
import { conversionSize } from './derived-2d-size.js';
import {
  DEOVR_DEVICE_PROFILES,
  bitrateLimit,
  deovrDeviceKey,
  directFrameRateFor,
  deovrDeviceProfile,
  fitH264,
  fitsH264,
  frameRateFor,
  frameRateOf,
} from './deovr-devices.js';
import {
  buildDeoVRLibrary,
  createDeoVRUrlAccess,
  deovrListable,
  deovrPlayback,
  deovrScreen,
  directOriginal,
  hlsRungs,
  selectDeoVRRendition,
  toDeoVRLazyEntry,
  toDeoVRVideo,
} from './deovr-transform.js';

const sceneId = '22222222-2222-4222-8222-222222222222';
const performerId = '33333333-3333-4333-8333-333333333333';
const studioId = '44444444-4444-4444-8444-444444444444';
const tagId = '55555555-5555-4555-8555-555555555555';
const libraryId = '11111111-1111-4111-8111-111111111111';

const rendition = (overrides = {}) => ({
  id: 'rendition-8k',
  container: 'mp4',
  videoCodec: 'hevc',
  audioCodec: 'aac',
  width: 8192,
  height: 4096,
  bitrate: 80_000_000,
  durationMs: 3_605_400,
  frameRate: '60/1',
  nominalFrameRate: '60/1',
  availability: [{ available: true }],
  seekAssets: [
    {
      type: 'preview',
      status: 'ready',
      url: `/api/v1/libraries/${libraryId}/generated-assets/p/content`,
    },
    {
      type: 'sprite',
      status: 'ready',
      url: `/api/v1/libraries/${libraryId}/generated-assets/s/content`,
    },
    {
      type: 'vtt',
      status: 'ready',
      url: `/api/v1/libraries/${libraryId}/generated-assets/v/content`,
    },
    { type: 'seek_video', status: 'missing', url: '' },
  ],
  timedActions: [
    { assetId: 'a1', axis: 'stroke', status: 'playable', enabled: true },
    { assetId: 'a2', axis: 'twist', status: 'playable', enabled: true },
    { assetId: 'a3', axis: 'roll', status: 'invalid', enabled: true },
    { assetId: 'a4', axis: 'surge', status: 'playable', enabled: false },
  ],
  ...overrides,
});

const presentation = (overrides = {}, renditionOverrides = {}) => ({
  id: 'presentation-1',
  kind: 'vr',
  projection: 'equirectangular_180',
  horizontalFov: 180,
  verticalFov: 180,
  stereoLayout: 'side_by_side',
  eyeOrder: 'left_first',
  lensProfile: '',
  renditions: [rendition(renditionOverrides)],
  ...overrides,
});

const details = (presentationOverrides = {}, renditionOverrides = {}, markers = []) => ({
  scene: {
    id: sceneId,
    numericId: 4021,
    title: 'Canonical VR scene',
    description: 'Detail description',
    releaseDate: '2024-02-03',
    artworkState: 'ready',
    artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/cover/content`,
    editions: [
      { id: 'edition-1', presentations: [presentation(presentationOverrides, renditionOverrides)] },
    ],
  },
  summary: {
    id: sceneId,
    title: 'Canonical VR scene',
    description: 'Scene description',
    releaseDate: '2024-02-03',
    performers: [{ id: performerId, name: 'Actor One' }],
    studios: [{ id: studioId, name: 'Studio One' }],
    tags: [{ id: tagId, name: 'Outdoor' }],
  },
  markers,
});

const access = createDeoVRUrlAccess({ baseUrl: 'https://velvet.example' });

describe('deovrScreen', () => {
  it.each([
    // [projection, stereo, eyeOrder, lens, hfov, expected]
    ['rectilinear', 'mono', 'not_applicable', '', 0, ['flat', 'off', false]],
    // A flat stereo film keeps its layout (review item 5).
    ['rectilinear', 'side_by_side', 'left_first', '', 0, ['flat', 'sbs', true]],
    ['rectilinear', 'top_bottom', 'unspecified', '', 0, ['flat', 'tb', true]],
    ['equirectangular_180', 'side_by_side', 'left_first', '', 180, ['dome', 'sbs', true]],
    ['equirectangular_180', 'top_bottom', 'unspecified', '', 180, ['dome', 'tb', true]],
    ['equirectangular_180', 'mono', 'not_applicable', '', 180, ['dome', 'off', false]],
    // 360 with FOV 0 is a sphere, never a dome.
    ['equirectangular_360', 'top_bottom', 'left_first', '', 0, ['sphere', 'tb', true]],
    ['equirectangular_360', 'mono', 'not_applicable', '', 360, ['sphere', 'off', false]],
    ['cubemap_360', 'mono', 'not_applicable', '', 360, ['sphere', 'off', false]],
    // Fisheye lenses are fisheye or their DeoVR lens type, never dome.
    ['fisheye_190', 'side_by_side', 'left_first', '', 190, ['fisheye', 'sbs', true]],
    ['fisheye_200', 'side_by_side', 'left_first', 'mkx200', 200, ['mkx200', 'sbs', true]],
    ['fisheye_220', 'side_by_side', 'left_first', 'MKX220', 220, ['mkx220', 'sbs', true]],
    ['fisheye_190', 'side_by_side', 'left_first', 'RF52', 190, ['rf52', 'sbs', true]],
    ['fisheye_220', 'side_by_side', 'left_first', 'vrca220', 220, ['vrca220', 'sbs', true]],
    // Legacy projection names keep working.
    ['equirectangular', 'side_by_side', 'left-first', '', 180, ['dome', 'sbs', true]],
    ['equirectangular', 'side_by_side', 'left-first', '', 360, ['sphere', 'sbs', true]],
  ])(
    'maps %s %s %s %s (fov %d)',
    (projection, stereoLayout, eyeOrder, lensProfile, fov, expected) => {
      const result = deovrScreen({
        projection,
        stereoLayout,
        eyeOrder,
        lensProfile,
        horizontalFov: fov,
      });
      expect([result.screenType, result.stereoMode, result.is3d]).toEqual(expected);
    }
  );

  it.each([
    // [projection, stereo, eyeOrder, lens, expected screen, Core mode, showable]
    ['rectilinear', 'side_by_side', 'left_first', '', ['flat', 'sbs', true], 'immersive', true],
    ['rectilinear', 'top_bottom', 'unspecified', '', ['flat', 'tb', true], 'immersive', true],
    ['rectilinear', 'mono', 'not_applicable', '', ['flat', 'off', false], 'flat', true],
    [
      'equirectangular_180',
      'side_by_side',
      'left_first',
      '',
      ['dome', 'sbs', true],
      'immersive',
      true,
    ],
    // Right-first plays one eye: Core derives 2D, so the JSON says flat and stereoMode off.
    ['rectilinear', 'top_bottom', 'right_first', '', ['flat', 'off', false], 'mono', true],
    ['rectilinear', 'side_by_side', 'right-first', '', ['flat', 'off', false], 'mono', true],
    [
      'equirectangular_180',
      'side_by_side',
      'right_first',
      '',
      ['flat', 'off', false],
      'mono',
      true,
    ],
    // Core cannot derive 2D from a fisheye lens, and DeoVR has no cubemap mesh.
    ['fisheye_200', 'side_by_side', 'right_first', 'mkx200', ['flat', 'off', false], 'mono', false],
    ['cubemap_360', 'mono', 'not_applicable', '', ['sphere', 'off', false], 'immersive', false],
  ])(
    'delivers %s %s %s %s the way the JSON describes it',
    (projection, stereoLayout, eyeOrder, lensProfile, screen, mode, showable) => {
      const result = deovrPlayback({ projection, stereoLayout, eyeOrder, lensProfile });
      expect([result.screenType, result.stereoMode, result.is3d]).toEqual(screen);
      expect(result.mode).toBe(mode);
      expect(result.showable).toBe(showable);
    }
  );
});

describe('DeoVR headset profiles', () => {
  it.each([
    ['Mozilla/5.0 (Linux; Android 12; Quest 3) AppleWebKit/537.36 OculusBrowser/35.0', 'quest3'],
    ['DeoVR/14.2 (Oculus Quest 3S; Android 14)', 'quest3'],
    ['DeoVR/13.9 (Linux; Android 12; Quest 2)', 'quest2'],
    ['DeoVR (Quest Pro)', 'questpro'],
    ['Mozilla/5.0 (Linux; Android 10; Pico 4) PicoBrowser', 'pico4'],
    ['DeoVR/1.0 (Apple Vision Pro; visionOS 2.1)', 'visionos'],
    ['DeoVR/14.0 (Windows NT 10.0; Win64; x64)', 'windows'],
    ['', 'unknown'],
    ['curl/8.0', 'unknown'],
  ])('maps %s to %s', (userAgent, key) => {
    expect(deovrDeviceKey(userAgent)).toBe(key);
  });

  it('offers AV1 originals only to headsets that decode AV1', () => {
    const av1 = details({}, { videoCodec: 'av1', width: 5760, height: 2880 });
    const names = (deviceKey: string) =>
      toDeoVRVideo(av1, { access, deviceKey }).encodings.map(
        (encoding: { name: string }) => encoding.name
      );
    expect(names('quest3')).toEqual(['av1', 'hls']);
    for (const deviceKey of ['quest2', 'questpro', 'pico4', 'visionos', 'windows', 'unknown']) {
      expect(names(deviceKey)).toEqual(['hls']);
    }
  });

  it('keeps an unknown headset to H.264 and HEVC within 5.7K', () => {
    const video = toDeoVRVideo(details(), { access });
    // The 8K HEVC original is too large for the conservative profile, so Core converts it, to
    // H.264, which DeoVR decodes only up to 4096 wide.
    expect(video.encodings.map((encoding: { name: string }) => encoding.name)).toEqual(['hls']);
    expect(
      video.encodings[0].videoSources.map((source: { height: number }) => source.height)
    ).toEqual([2048, 1440, 1080]);
    expect(video.encodings[0].videoSources[0].url).toContain('/immersive/unknown/master.m3u8');
    const wideH264 = toDeoVRVideo(details({}, { videoCodec: 'h264', width: 5760, height: 2880 }), {
      access,
      deviceKey: 'quest3',
    });
    expect(wideH264.encodings.map((encoding: { name: string }) => encoding.name)).toEqual(['hls']);
  });
});

describe('DeoVR H.264 fallback width', () => {
  const rungs = (renditionOverrides: object, deviceKey: string, presentationOverrides = {}) => {
    const streams: Array<{ height: number; maxWidth: number }> = [];
    const recording = {
      ...access,
      hls: (
        sceneId: string,
        renditionId: string,
        height: number,
        stream: {
          projection: string;
          mode: string;
          device: string;
          maxWidth: number;
          hevcOnly?: boolean;
        }
      ) => {
        if (!stream.hevcOnly) streams.push({ height, maxWidth: stream.maxWidth });
        return access.hls(sceneId, renditionId, height, stream);
      },
    };
    const video = toDeoVRVideo(details(presentationOverrides, renditionOverrides), {
      access: recording,
      deviceKey,
    });
    return { video, streams };
  };

  it('keeps the 4096-wide fallback for a 5760-wide H.264 source on Quest 3', () => {
    const { video, streams } = rungs({ videoCodec: 'h264', width: 5760, height: 2880 }, 'quest3');
    expect(video.encodings.map((encoding: { name: string }) => encoding.name)).toEqual(['hls']);
    expect(streams).toEqual([
      { height: 2048, maxWidth: 4096 },
      { height: 1440, maxWidth: 4096 },
      { height: 1080, maxWidth: 4096 },
    ]);
    expect(video.encodings[0].videoSources[0]).toMatchObject({ height: 2048, width: 4096 });
  });

  it('keeps the 4096-wide fallback for an 8192-wide AV1 source on Quest 2', () => {
    const { video, streams } = rungs({ videoCodec: 'av1', width: 8192, height: 4096 }, 'quest2');
    expect(video.encodings.map((encoding: { name: string }) => encoding.name)).toEqual(['hls']);
    expect(streams.every((stream) => stream.maxWidth === 4096)).toBe(true);
    expect(streams.map((stream) => stream.height)).toEqual([2048, 1440, 1080]);
  });

  it('keeps the 4096-wide fallback for an 8192-wide HEVC source above the rung bitrate', () => {
    const { video, streams } = rungs(
      {
        videoCodec: 'hevc',
        width: 8192,
        height: 4096,
        bitrate: 120_000_000,
        frameRate: '30/1',
        nominalFrameRate: '30/1',
      },
      'quest2'
    );
    // The direct original stays available alongside the conversion ladder.
    expect(video.encodings.map((encoding: { name: string }) => encoding.name)).toEqual([
      'h265',
      'hls',
    ]);
    expect(streams.every((stream) => stream.maxWidth === 4096)).toBe(true);
    expect(streams.map((stream) => stream.height)).toEqual([2048, 1440, 1080]);
  });

  it('keeps the full-width copy rung and the smaller one-eye and HDR fallbacks', () => {
    expect(rungs({}, 'quest3').streams[0]).toEqual({ height: 4096, maxWidth: 8192 });
    expect(rungs({ hdrFormat: 'hdr10' }, 'quest3').streams[0]).toEqual({
      height: 2048,
      maxWidth: 4096,
    });
    const oneEye = rungs({}, 'quest3', {
      projection: 'rectilinear',
      eyeOrder: 'right_first',
    }).streams;
    // One 4096 x 4096 eye of the 8192 x 4096 frame, fitted to H.264 level 5.2 (round 6).
    expect(oneEye.every((stream) => stream.maxWidth <= 3072)).toBe(true);
  });
});

const macroblocks = (width: number, height: number) =>
  Math.ceil(width / 16) * Math.ceil(height / 16);

const h264Rungs = (rungs: ReturnType<typeof hlsRungs>) =>
  rungs.filter((item) => fitsH264(item.maxWidth, item.maxHeight, item.fps));

describe('DeoVR H.264 level 5.2 and a fallback rung on every ladder', () => {
  const quest3 = deovrDeviceProfile('quest3');
  const quest2 = deovrDeviceProfile('quest2');
  const portrait = { container: 'mp4', width: 2160, height: 7680, bitrate: 60_000_000 };
  const flat = (overrides: object) =>
    presentation({ projection: 'rectilinear', stereoLayout: 'mono' }, overrides);
  // A rung: the picture (height, width), the box (maxWidth, maxHeight), bitrate and frame rate.
  // A source without a stated rate is a constant 60 fps file (30 for a flat film) here.
  const rungsOf = (source: object, options: { mode?: string } & Record<string, unknown> = {}) =>
    hlsRungs(
      {
        frameRate: options.mode === 'flat' ? '30' : '60',
        // A constant-rate file: its nominal rate is its rate.
        nominalFrameRate:
          (source as { frameRate?: string }).frameRate ?? (options.mode === 'flat' ? '30' : '60'),
        ...source,
      },
      options
    );
  const rung = (
    height: number,
    width: number,
    maxWidth: number,
    { maxHeight = height, fps = 60, maxBitrate = 80_000_000 } = {}
  ) => ({ height, width, maxHeight, maxWidth, maxBitrate, fps });

  it('fits H.264 by the long side, the macroblock count and the macroblock rate', () => {
    expect(fitH264(8192, 4096)).toEqual({ width: 4096, height: 2048 });
    expect(fitH264(2160, 7680)).toEqual({ width: 1152, height: 4096 });
    for (const side of [4320, 5760, 8192]) {
      expect(fitH264(side, side)).toEqual({ width: 3072, height: 3072 });
      expect(fitH264(side, side, { fps: 30 })).toEqual({ width: 3072, height: 3072 });
      // The frame rate is kept and the picture shrinks.
      expect(fitH264(side, side, { fps: 60 })).toEqual({ width: 2960, height: 2960 });
      expect(fitH264(side, side, { fps: 90 })).toEqual({ width: 2416, height: 2416 });
      expect(fitH264(side, side, { fps: 120 })).toEqual({ width: 2096, height: 2096 });
    }
    expect(fitH264(4096, 2160, { fps: 60 })).toEqual({ width: 4096, height: 2160 }); // at the cap
    expect(fitsH264(4096, 2304, 60)).toBe(false);
    expect(fitsH264(4096, 2048, 90)).toBe(false);
    expect(fitH264(8192, 4096, { fps: 90 })).toEqual({ width: 3426, height: 1712 });
    const nearSquare = fitH264(5000, 4800);
    expect(macroblocks(nearSquare.width, nearSquare.height)).toBeLessThanOrEqual(36_864);
    expect(nearSquare.width / nearSquare.height).toBeCloseTo(5000 / 4800, 2);
    expect(fitH264(1920, 1080)).toEqual({ width: 1920, height: 1080 });
    expect(fitsH264(4096, 4096)).toBe(false);
    expect(fitsH264(3072, 3072)).toBe(true);
    expect(fitsH264(3072, 3072, 60)).toBe(false);
    expect(fitsH264(4096, 2304)).toBe(true);
  });

  it("reads Core's frame rate; a timebase is not one", () => {
    expect(frameRateOf('30000/1001')).toBeCloseTo(29.97, 2);
    expect(frameRateOf('59.94')).toBeCloseTo(59.94, 2);
    expect(frameRateOf(90)).toBe(90);
    for (const unknown of ['', '0/0', 'nope', null, undefined, '-30', '90000/1', '1000/1']) {
      expect(frameRateOf(unknown)).toBe(0);
    }
  });

  it('fits for a rate frames never exceed: nominal, unknown and variable rates', () => {
    // Known constant rates are used as they are.
    expect(frameRateFor({ frameRate: '90/1', nominalFrameRate: '90/1' })).toBe(90);
    expect(frameRateFor({ frameRate: '90/1' })).toBe(90);
    expect(frameRateFor({ frameRate: '30000/1001' }, 'flat')).toBeCloseTo(29.97, 2);
    // A variable frame rate file: the higher of the average and the nominal rate.
    expect(frameRateFor({ frameRate: '181/4', nominalFrameRate: '90/1' })).toBe(90);
    // Unknown, a timebase, or a variable file inspected before the nominal rate was recorded:
    // 120 for VR and one eye, 60 for flat.
    for (const rendition of [
      {},
      { frameRate: '' },
      { frameRate: '0/0' },
      { frameRate: '90000/1' },
      { frameRate: '181/4' },
      { frameRate: '181/4', nominalFrameRate: '90000/1' },
    ]) {
      expect(frameRateFor(rendition, 'immersive'), JSON.stringify(rendition)).toBe(120);
      expect(frameRateFor(rendition, 'mono'), JSON.stringify(rendition)).toBe(120);
      expect(frameRateFor(rendition, 'flat'), JSON.stringify(rendition)).toBe(60);
    }
  });

  it('stays within level 5.2 at the real or nominal rate for unknown and variable rates (round 8)', () => {
    const quest3 = deovrDeviceProfile('quest3');
    // [stored rates, the rate frames really arrive at]
    const cases: Array<[Record<string, string>, number]> = [
      [{ frameRate: '' }, 120],
      [{ frameRate: '0/0' }, 120],
      [{ frameRate: '90000/1' }, 120],
      [{ frameRate: '181/4', nominalFrameRate: '90/1' }, 90],
      [{ frameRate: '181/4' }, 90],
      [{ frameRate: '90/1' }, 90],
    ];
    for (const [width, height] of [
      [4096, 2160],
      [3072, 3072],
      [8192, 4096],
    ]) {
      for (const [rates, real] of cases) {
        const source = { videoCodec: 'h264', width, height, bitrate: 60_000_000, ...rates };
        const label = `${width}x${height} ${JSON.stringify(rates)} at ${real} fps`;
        for (const item of h264Rungs(hlsRungs(source, { device: quest3 }))) {
          // Core encodes at the file's real rate: every H.264 rung box is within level 5.2 at it.
          expect(macroblocks(item.maxWidth, item.maxHeight) * real, label).toBeLessThanOrEqual(
            2_073_600
          );
        }
        const original = directOriginal(presentation({}, source), source, quest3);
        if (original) {
          expect(macroblocks(width, height) * real, label).toBeLessThanOrEqual(2_073_600);
        }
      }
    }
    // A known 90 fps source is fitted as before: an 8192 x 4096 box of 3426 x 1712, which Core
    // converts to 3424 x 1712 (its arithmetic).
    expect(
      hlsRungs(
        { videoCodec: 'hevc', width: 8192, height: 4096, bitrate: 60_000_000, frameRate: '90/1' },
        { device: quest3 }
      )[1]
    ).toMatchObject({ maxWidth: 3426, maxHeight: 1712, width: 3424, height: 1712, fps: 90 });
  });

  it('never offers an H.264 frame past level 5.2 direct: tall, square, near square or fast', () => {
    const h264 = { ...portrait, videoCodec: 'h264' };
    expect(directOriginal(flat(h264), h264, quest3)).toBeNull();
    for (const [width, height] of [
      [4096, 4096],
      [4320, 4320],
      [5000, 4800],
    ]) {
      const frame = { ...h264, width, height };
      expect(directOriginal(flat(frame), frame, quest3)).toBeNull();
    }
    // 4096 x 2304 fits at 30 fps but not at 60.
    const wide = { ...h264, width: 4096, height: 2304 };
    expect(
      directOriginal(flat(wide), { ...wide, frameRate: '30', nominalFrameRate: '30/1' }, quest3)
    ).toMatchObject({
      codec: 'h264',
    });
    expect(
      directOriginal(flat(wide), { ...wide, frameRate: '60', nominalFrameRate: '60/1' }, quest3)
    ).toBeNull();
    expect(h264Rungs(rungsOf(h264, { flat: true, mode: 'flat', device: quest3 }))[0]).toEqual(
      rung(4096, 1152, 1152, { fps: 30 })
    );
    const landscape = { ...h264, width: 3840, height: 2160, nominalFrameRate: '30/1' };
    expect(directOriginal(flat(landscape), landscape, quest3)).toMatchObject({ codec: 'h264' });
  });

  it('holds an older H.264 original to the unknown rate, and keeps its ladder', () => {
    // the reviewer's file: 3072 x 3072 H.264, average 30/1, really 90 fps; inspected before the nominal
    // rate was recorded, so the row has no nominalFrameRate.
    const older = {
      container: 'mp4',
      videoCodec: 'h264',
      width: 3072,
      height: 3072,
      bitrate: 40_000_000,
      frameRate: '30/1',
    };
    const vr = presentation({}, older);
    // The direct original is refused: no Core cap stands behind it.
    expect(directFrameRateFor(older, 'immersive')).toBe(120);
    expect(directOriginal(vr, older, quest3)).toBeNull();
    // Its H.264 rung is fitted at the same unknown rate: the box no longer holds the source, so
    // Core scales, and so re-encodes, rather than copying a level 6 stream.
    expect(h264Rungs(hlsRungs(older, { device: quest3 }))[0]).toEqual(
      rung(2096, 2096, 2096, { fps: 120 })
    );
    // Flat: the unknown flat rate, 60, is held for the original too.
    expect(directFrameRateFor(older, 'flat')).toBe(60);

    // A row with a recorded nominal rate is unaffected: 30 fps plays direct; 90 does not.
    const recorded = { ...older, nominalFrameRate: '30/1' };
    expect(directFrameRateFor(recorded, 'immersive')).toBe(30);
    expect(directOriginal(vr, recorded, quest3)).toMatchObject({ codec: 'h264' });
    const variable = { ...older, nominalFrameRate: '90/1' };
    expect(directOriginal(vr, variable, quest3)).toBeNull();
    expect(h264Rungs(hlsRungs(variable, { device: quest3 }))[0]).toEqual(
      rung(2416, 2416, 2416, { fps: 90 })
    );
  });

  it('never lets Core copy an older H.264 source past level 5.2 into a rung', () => {
    // the reviewer's file: 3072 x 3072 H.264, average 30/1, really 90 fps, no recorded nominal rate.
    const older = {
      container: 'mp4',
      videoCodec: 'h264',
      width: 3072,
      height: 3072,
      bitrate: 40_000_000,
      frameRate: '30/1',
    };
    const [top] = h264Rungs(hlsRungs(older, { device: quest3 }));
    // The box is smaller than the source, so Core scales and re-encodes it: no copy.
    expect(top.maxWidth).toBeLessThan(older.width);
    expect(top.maxHeight).toBeLessThan(older.height);
    // Even at its real 90 fps that picture is within level 5.2.
    expect(macroblocks(top.maxWidth, top.maxHeight) * 90).toBeLessThanOrEqual(2_073_600);
    // A recorded 30/1 nominal rate keeps the box at the source: Core still copies it.
    expect(hlsRungs({ ...older, nominalFrameRate: '30/1' }, { device: quest3 })[0]).toEqual(
      rung(3072, 3072, 3072, { fps: 30 })
    );
    // An HEVC source keeps using the recorded standard average.
    expect(
      hlsRungs({ ...older, videoCodec: 'hevc' }, { device: deovrDeviceProfile('quest2') })[0]
    ).toEqual(rung(3072, 3072, 3072, { fps: 30 }));
    // A one-eye picture is always encoded: round 8's rule too.
    expect(
      hlsRungs(
        { ...older, width: 6144 },
        { flat: true, mode: 'mono', layout: 'side_by_side', device: quest3 }
      )[0].fps
    ).toBe(30);
  });

  it('copies a tall HEVC frame the headset decodes, and converts it within level 5.2 otherwise', () => {
    const hevc = { ...portrait, videoCodec: 'hevc' };
    expect(rungsOf(hevc, { flat: true, mode: 'flat', device: quest3 }).slice(0, 2)).toEqual([
      rung(7680, 2160, 8192, { fps: 30 }),
      rung(4096, 1152, 1152, { fps: 30 }),
    ]);
    expect(h264Rungs(rungsOf(hevc, { flat: true, mode: 'flat', device: quest2 }))[0]).toEqual(
      rung(4096, 1152, 1152, { fps: 30 })
    );
  });

  it('converts squares within the frame and macroblock-rate limits', () => {
    // The box is the fit; the picture is what Core converts to in it (round 11).
    const squareRung = (side: number, fitted: number, fps: number) => {
      const picture = conversionSize(side, side, fitted, fitted);
      return rung(picture.height, picture.width, fitted, { maxHeight: fitted, fps });
    };
    for (const side of [4320, 5760, 8192]) {
      for (const [frameRate, fitted] of [
        ['30', 3072],
        ['60', 2960],
        ['90', 2416],
        ['120', 2096],
      ] as const) {
        const square = {
          videoCodec: 'hevc',
          width: side,
          height: side,
          bitrate: 60_000_000,
          frameRate,
        };
        // Quest 2: the square needs a conversion to fit its device box.
        expect(h264Rungs(rungsOf(square, { device: quest2 }))[0]).toEqual(
          squareRung(side, fitted, Number(frameRate))
        );
        // Quest 3, copy refused (HDR, over the bitrate): the H.264 rung is the same.
        for (const refused of [{ hdrFormat: 'hdr10' }, { bitrate: 120_000_000 }]) {
          expect(h264Rungs(rungsOf({ ...square, ...refused }, { device: quest3 }))[0]).toEqual(
            squareRung(side, fitted, Number(frameRate))
          );
        }
      }
    }
  });

  it('fits a one-eye ladder to the eye and advertises the picture Core produces (rounds 6, 7)', () => {
    // A right-first 4096 x 8192 top-bottom frame: each eye is 4096 x 4096, 60 fps assumed.
    const topBottom = { videoCodec: 'hevc', width: 4096, height: 8192, bitrate: 60_000_000 };
    const eye = rungsOf(topBottom, {
      flat: true,
      mode: 'mono',
      layout: 'top_bottom',
      device: quest3,
    });
    expect(h264Rungs(eye)[0]).toEqual(rung(2960, 2960, 2960));
    const video = toDeoVRVideo(
      details(
        { projection: 'rectilinear', stereoLayout: 'top_bottom', eyeOrder: 'right_first' },
        topBottom
      ),
      { access, deviceKey: 'quest3' }
    );
    const sources = video.encodings.find(
      (encoding: { name: string }) => encoding.name === 'hls'
    ).videoSources;
    expect(sources[0]).toMatchObject({ width: 2960, height: 2960, resolution: 2960 });
    // A stored eye region that is not a half is the eye Core crops.
    const custom = toDeoVRVideo(
      details(
        {
          projection: 'rectilinear',
          stereoLayout: 'side_by_side',
          eyeOrder: 'right_first',
          rendering: { leftEyeRegion: { u: 0.51, v: 0, width: 0.49, height: 1 } },
        },
        { videoCodec: 'hevc', width: 7680, height: 4320, frameRate: '30', nominalFrameRate: '30' }
      ),
      { access, deviceKey: 'quest3' }
    );
    expect(
      custom.encodings.find((encoding: { name: string }) => encoding.name === 'hls').videoSources[0]
    ).toMatchObject({ width: 2856, height: 3280 });
    // 7680 x 4320 side by side: the box is 2886 x 3248 and Core produces 2886 x 3246, so that is
    // what DeoVR is told (Core's rounding, not the box).
    const sideBySide = rungsOf(
      { videoCodec: 'hevc', width: 7680, height: 4320, bitrate: 60_000_000, frameRate: '30' },
      { flat: true, mode: 'mono', layout: 'side_by_side', device: quest3 }
    );
    expect(h264Rungs(sideBySide)[0]).toEqual(rung(3246, 2886, 2886, { maxHeight: 3248, fps: 30 }));
  });

  it('gives low-resolution, 8K and H.264-only ladders a rung Core may convert', () => {
    expect(
      rungsOf(
        { videoCodec: 'hevc', width: 1920, height: 1080, bitrate: 40_000_000 },
        { device: deovrDeviceProfile('unknown') }
      )
    ).toEqual([rung(1080, 1920, 1920)]);
    expect(
      rungsOf(
        { videoCodec: 'hevc', width: 8192, height: 4096, bitrate: 60_000_000 },
        { device: quest3 }
      )
    ).toEqual([rung(4096, 8192, 8192), rung(2048, 4096, 4096), rung(1440, 2880, 4096)]);
    const h264Only = { name: 'H.264 only', videoCodecs: ['h264'], maxWidth: 8192, maxHeight: 8192 };
    expect(
      rungsOf(
        { videoCodec: 'hevc', width: 8192, height: 4096, bitrate: 60_000_000 },
        { device: h264Only }
      )
    ).toEqual([rung(2048, 4096, 4096), rung(1440, 2880, 4096), rung(1080, 2160, 4096)]);
    // At 90 fps the H.264 rung's box shrinks to 3426 x 1712; Core converts to 3424 x 1712.
    expect(
      rungsOf(
        { videoCodec: 'hevc', width: 8192, height: 4096, bitrate: 60_000_000, frameRate: '90' },
        { device: quest3 }
      )[1]
    ).toEqual(rung(1712, 3424, 3426, { fps: 90 }));
  });

  it('seals a lower headset or request bitrate on every rung', () => {
    const source = { videoCodec: 'hevc', width: 8192, height: 4096, bitrate: 60_000_000 };
    const limited = { ...quest3, maxBitrate: 10_000_000 };
    expect(h264Rungs(rungsOf(source, { device: limited }))).toEqual([
      rung(2048, 4096, 4096, { maxBitrate: 10_000_000 }),
      rung(1440, 2880, 4096, { maxBitrate: 10_000_000 }),
      rung(1080, 2160, 4096, { maxBitrate: 10_000_000 }),
    ]);
    expect(
      rungsOf(source, { device: quest3, maxBitrate: 20_000_000 }).every(
        (item) => item.maxBitrate === 20_000_000
      )
    ).toBe(true);
    expect(
      rungsOf(source, { device: quest3, maxBitrate: 500_000_000 }).every(
        (item) => item.maxBitrate === 80_000_000
      )
    ).toBe(true);
  });

  it('seals only bitrates the HLS route serves: whole, as asked down to 1 (rounds 7, 8)', () => {
    const source = { videoCodec: 'hevc', width: 3840, height: 2160, bitrate: 60_000_000 };
    for (const [requested, sealed] of [
      [500_000, 500_000], // below 1 Mbps: kept as asked
      [10_000_000.5, 10_000_000], // a fraction: whole bits
      [0.4, 1000], // a positive fraction: the minimum, never unlimited (rounds 8, 9)
      [999, 1000], // below what libx264 encodes: the minimum
      [1000, 1000],
      [-5, 80_000_000], // not a positive number: the default
      [Number.NaN, 80_000_000],
    ]) {
      for (const item of rungsOf(source, { device: quest3, maxBitrate: requested })) {
        expect(item.maxBitrate, `${requested}`).toBe(sealed);
        expect(Number.isInteger(item.maxBitrate)).toBe(true);
      }
    }
    expect(bitrateLimit('10000000.5')).toBe(10_000_000);
    expect(bitrateLimit(500_000)).toBe(500_000);
    expect(bitrateLimit('0.5')).toBe(1000);
    expect(bitrateLimit(999)).toBe(1000);
    expect(bitrateLimit(1000)).toBe(1000);
    expect(bitrateLimit('')).toBe(Infinity);
    expect(bitrateLimit(900_000_000)).toBe(200_000_000);
  });

  it('always has a rung within H.264 level 5.2 for every source, layout, frame rate and headset', () => {
    const sources = [
      [1920, 1080],
      [3840, 2160],
      [5760, 2880],
      [8192, 4096],
      [2160, 7680],
      [4096, 4096],
      [7680, 2160],
      [4320, 4320],
      [5760, 5760],
      [8192, 8192],
      [5000, 4800],
      [4096, 8192],
      [7680, 4320],
      [3840, 8640],
    ];
    for (const [width, height] of sources) {
      for (const videoCodec of ['h264', 'hevc', 'av1']) {
        for (const frameRate of ['', '24', '30000/1001', '60', '90', '120']) {
          for (const key of Object.keys(DEOVR_DEVICE_PROFILES)) {
            for (const [mode, layout] of [
              ['immersive', 'side_by_side'],
              ['flat', 'mono'],
              ['mono', 'side_by_side'],
              ['mono', 'top_bottom'],
            ]) {
              const rungs = rungsOf(
                { videoCodec, width, height, bitrate: 60_000_000, frameRate },
                { mode, layout, device: deovrDeviceProfile(key) }
              );
              const label = `${videoCodec} ${width}x${height} ${frameRate} ${key} ${mode} ${layout}`;
              // The route offers H.264 only on a rung whose box is within level 5.2 at its frame
              // rate: there is always one, and its box and picture are within every limit.
              const fallbacks = h264Rungs(rungs);
              expect(fallbacks.length, label).toBeGreaterThan(0);
              for (const item of fallbacks) {
                const box = macroblocks(item.maxWidth, item.maxHeight);
                expect(box, label).toBeLessThanOrEqual(36_864);
                expect(box * item.fps, label).toBeLessThanOrEqual(2_073_600);
                expect(Math.max(item.maxWidth, item.maxHeight), label).toBeLessThanOrEqual(4096);
                expect(macroblocks(item.width, item.height) * item.fps, label).toBeLessThanOrEqual(
                  2_073_600
                );
                expect((item.width % 2) + (item.height % 2), label).toBe(0);
              }
              const profile = deovrDeviceProfile(key);
              for (const item of rungs.filter((entry) => entry.hevcOnly)) {
                const blockRate = profile.maxHevcLevel === 60 ? 16_711_680 : 33_423_360;
                const blockCap = Math.min(557_056, blockRate / item.fps);
                const box = Math.ceil(item.maxWidth / 8) * Math.ceil(item.maxHeight / 8);
                expect(box, label).toBeLessThanOrEqual(blockCap);
                expect(item.maxWidth, label).toBeLessThanOrEqual(profile.maxWidth);
                expect(item.maxHeight, label).toBeLessThanOrEqual(profile.maxHeight);
                expect(item.width, label).toBeLessThanOrEqual(item.maxWidth);
                expect(item.height, label).toBeLessThanOrEqual(item.maxHeight);
              }
              // A rung past level 5.2 without the HEVC-only restriction preserves the source codec.
              for (const item of rungs.filter(
                (entry) => !entry.hevcOnly && !fitsH264(entry.maxWidth, entry.maxHeight, entry.fps)
              )) {
                expect(videoCodec, label).not.toBe('h264');
                expect(mode, label).not.toBe('mono');
                expect(item.height, label).toBe(height);
              }
            }
          }
        }
      }
    }
  });
});

describe('toDeoVRVideo', () => {
  it('sends the stored Core scene number as the numeric id, never a hash', () => {
    expect(toDeoVRVideo(details(), { access }).id).toBe(4021);
    const older = details();
    delete (older.scene as { numericId?: number }).numericId;
    expect(toDeoVRVideo(older, { access })).not.toHaveProperty('id');
    // The UUIDs the review found colliding under the old 31-bit hash.
    expect(deovrNumericId('00000000-0000-4000-8000-000000000394')).toBe(
      deovrNumericId('00000000-0000-4000-8000-00000000226b')
    );
  });

  it('sends the original direct and an HLS ladder named hls with .m3u8 URLs', () => {
    const video = toDeoVRVideo(details(), { access, deviceKey: 'quest3' });
    expect(video.encodings).toEqual([
      {
        name: 'h265',
        videoSources: [
          {
            resolution: 4096,
            height: 4096,
            width: 8192,
            url: `https://velvet.example/deovr/original/${sceneId}/rendition-8k/video.mp4`,
          },
        ],
      },
      {
        name: 'hls',
        // The copied 8K HEVC rung, then H.264 rungs no wider than 4096.
        videoSources: [4096, 2048, 1440].map((height) => ({
          resolution: height,
          height,
          width: Math.round((height * 8192) / 4096),
          url: `https://velvet.example/deovr/hls/${sceneId}/rendition-8k/${height}/equirectangular_180/immersive/quest3/master.m3u8`,
        })),
      },
    ]);
    for (const source of video.encodings[1].videoSources) {
      expect(source.url.endsWith('.m3u8')).toBe(true);
    }
  });

  it('offers only HLS when DeoVR cannot decode the original', () => {
    for (const overrides of [{ container: 'avi' }, { videoCodec: 'mpeg2video' }]) {
      const video = toDeoVRVideo(details({}, overrides), { access, deviceKey: 'quest3' });
      expect(video.encodings.map((encoding: { name: string }) => encoding.name)).toEqual(['hls']);
    }
  });

  it('leaves out a scene DeoVR cannot show (a cubemap has no DeoVR mesh)', () => {
    expect(
      toDeoVRVideo(
        details({ projection: 'cubemap_360', stereoLayout: 'mono', eyeOrder: 'not_applicable' }),
        { access }
      )
    ).toBeNull();
  });

  it('gives scene media grants the scene duration (review item 10)', () => {
    const calls: Array<[string, unknown]> = [];
    const recording = {
      ...access,
      original: (sceneId: string, renditionId: string, extension: string, options: unknown) => {
        calls.push(['original', options]);
        return access.original(sceneId, renditionId, extension);
      },
      hls: (
        sceneId: string,
        renditionId: string,
        height: number,
        stream: { projection: string; mode: string; device: string },
        options: unknown
      ) => {
        calls.push(['hls', options]);
        return access.hls(sceneId, renditionId, height, stream);
      },
      funscript: (
        sceneId: string,
        renditionId: string,
        axis: string,
        stream: { projection: string; mode: string; device: string },
        options: unknown
      ) => {
        calls.push(['funscript', options]);
        return access.funscript(sceneId, renditionId, axis, stream);
      },
    };
    toDeoVRVideo(details(), { access: recording, deviceKey: 'quest3' });
    expect(calls.length).toBeGreaterThan(3);
    for (const [, options] of calls) expect(options).toEqual({ durationMs: 3_605_400 });
  });

  it('sends description, release date, studio, actors, categories and favorites', () => {
    const video = toDeoVRVideo(details(), { access, isFavorite: true });
    expect(video).toMatchObject({
      title: 'Canonical VR scene',
      description: 'Scene description',
      date: Date.UTC(2024, 1, 3) / 1000,
      videoLength: 3605,
      isFavorite: true,
      fullVideoReady: true,
      fullAccess: true,
      paysite: { id: deovrNumericId(studioId), name: 'Studio One', is3rdParty: true },
      actors: [{ id: deovrNumericId(performerId), name: 'Actor One' }],
      categories: [{ tag: { id: deovrNumericId(tagId), name: 'Outdoor' } }],
      screenType: 'dome',
      stereoMode: 'sbs',
      is3d: true,
    });
    // Fields DeoVR does not read are not sent.
    for (const field of ['siteUrl', 'releaseDate', 'scripts', 'eyeOrder', 'lensProfile']) {
      expect(video).not.toHaveProperty(field);
    }
  });

  it('sends every playable funscript of the scene, named by axis and index', () => {
    const base = details();
    base.scene.editions[0].presentations[0].renditions.push(
      rendition({
        id: 'rendition-4k',
        height: 2160,
        width: 4096,
        timedActions: [
          { assetId: 'a1', axis: 'stroke', status: 'playable', enabled: true },
          { assetId: 'alt', axis: 'stroke', status: 'playable', enabled: true },
        ],
      })
    );
    const all = toDeoVRVideo(base, { access });
    expect(all.fleshlight.map((script: { title: string }) => script.title)).toEqual([
      'Canonical VR scene.funscript',
      'Canonical VR scene.twist.funscript',
      'Canonical VR scene.2.funscript',
    ]);
    // Script sessions ask Core for the same projection and mode as the video.
    expect(all.fleshlight[2].url).toBe(
      `https://velvet.example/deovr/funscript/${sceneId}?renditionId=rendition-4k&axis=stroke&projection=equirectangular_180&mode=immersive`
    );
    const video = toDeoVRVideo(details(), { access });
    expect(video.isScripted).toBe(true);
    expect(video.fleshlight).toEqual([
      {
        title: 'Canonical VR scene.funscript',
        url: `https://velvet.example/deovr/funscript/${sceneId}?renditionId=rendition-8k&axis=stroke&projection=equirectangular_180&mode=immersive`,
      },
      {
        title: 'Canonical VR scene.twist.funscript',
        url: `https://velvet.example/deovr/funscript/${sceneId}?renditionId=rendition-8k&axis=twist&projection=equirectangular_180&mode=immersive`,
      },
    ]);
    const unscripted = toDeoVRVideo(details({}, { timedActions: [] }), { access });
    expect(unscripted.isScripted).toBe(false);
    expect(unscripted).not.toHaveProperty('fleshlight');
  });

  it('never sends the sprite image as the seek video', () => {
    const missing = toDeoVRVideo(details(), { access });
    expect(missing).not.toHaveProperty('videoThumbnail');
    expect(missing.videoPreview).toBe(
      `https://velvet.example/deovr/resource?path=${encodeURIComponent(
        `/api/v1/libraries/${libraryId}/generated-assets/p/content`
      )}&file=preview.mp4`
    );
    const seekVideoUrl = `/api/v1/libraries/${libraryId}/generated-assets/seek/content`;
    const ready = toDeoVRVideo(
      details(
        {},
        {
          seekAssets: [{ type: 'seek_video', status: 'ready', url: seekVideoUrl }],
        }
      ),
      { access }
    );
    expect(ready.videoThumbnail).toBe(
      `https://velvet.example/deovr/resource?path=${encodeURIComponent(seekVideoUrl)}&file=seek.mp4`
    );
  });

  it('sends no media links when no rendition is available, but keeps the length', () => {
    const video = toDeoVRVideo(details({}, { availability: [{ available: false }] }), {
      access,
      deviceKey: 'quest3',
    });
    expect(video.encodings).toEqual([]);
    expect(video).not.toHaveProperty('videoPreview');
    expect(video).not.toHaveProperty('videoThumbnail');
    expect(video.videoLength).toBe(3605);
    expect(selectDeoVRRendition(presentation({}, { availability: [] }))).toBeNull();
  });

  it('sends sorted chapters and skips a marked intro', () => {
    const video = toDeoVRVideo(
      details({}, {}, [
        { id: 'm2', title: 'Second', startMs: 30_800, endMs: null },
        { id: 'm1', title: 'Intro', startMs: 0, endMs: 45_500 },
        { id: 'm3', title: 'Third', startMs: 90_000, endMs: null },
      ]),
      { access }
    );
    expect(video.timeStamps).toEqual([
      { ts: 0, name: 'Intro' },
      { ts: 30, name: 'Second' },
      { ts: 90, name: 'Third' },
    ]);
    expect(video.skipIntro).toBe(45);
    const openIntro = toDeoVRVideo(
      details({}, {}, [
        { id: 'm1', title: 'intro', startMs: 0, endMs: null },
        { id: 'm2', title: 'Scene', startMs: 61_000, endMs: null },
      ]),
      { access }
    );
    expect(openIntro.skipIntro).toBe(61);
    expect(toDeoVRVideo(details(), { access })).not.toHaveProperty('skipIntro');
  });

  it('plays right-eye-first stereo as one eye rather than swapped', () => {
    const video = toDeoVRVideo(details({ eyeOrder: 'right_first' }), {
      access,
      deviceKey: 'quest3',
    });
    expect(video).toMatchObject({ screenType: 'flat', stereoMode: 'off', is3d: false });
    // No packed original: only Core's one-eye picture, which the JSON describes.
    expect(video.encodings.map((encoding: { name: string }) => encoding.name)).toEqual(['hls']);
    expect(video.encodings[0].videoSources[0].url).toContain('/equirectangular_180/mono/quest3/');
    expect(
      toDeoVRVideo(details({ eyeOrder: 'right_first', projection: 'fisheye_200' }), { access })
    ).toBeNull();
  });

  it('delivers a flat 3D film whole, never cropped to one eye', () => {
    const video = toDeoVRVideo(
      details(
        { kind: 'flat', projection: 'rectilinear', stereoLayout: 'side_by_side' },
        { width: 3840, height: 1080, videoCodec: 'hevc' }
      ),
      { access, deviceKey: 'quest3' }
    );
    expect(video).toMatchObject({ screenType: 'flat', stereoMode: 'sbs', is3d: true });
    expect(video.encodings[1].videoSources[0].url).toContain('/rectilinear/immersive/quest3/');
  });

  it('leaves right-eye-first fisheye scenes out of lists, as their link would 404', () => {
    const fisheye = {
      projection: 'fisheye_190',
      stereoLayout: 'side_by_side',
      eyeOrder: 'right_first',
    };
    expect(deovrListable({ projections: ['fisheye_190'], presentationFormats: [fisheye] })).toBe(
      false
    );
    expect(
      deovrListable({
        presentationFormats: [
          fisheye,
          { projection: 'cubemap_360', stereoLayout: 'mono', eyeOrder: 'not_applicable' },
        ],
      })
    ).toBe(false);
    expect(deovrListable({ presentationFormats: [{ ...fisheye, eyeOrder: 'left_first' }] })).toBe(
      true
    );
    // Right-first but not fisheye: Core derives one eye, so it plays.
    expect(
      deovrListable({ presentationFormats: [{ ...fisheye, projection: 'rectilinear' }] })
    ).toBe(true);
  });

  it('lists only scenes DeoVR can show', () => {
    expect(deovrListable({ projections: ['cubemap_360'] })).toBe(false);
    expect(deovrListable({ projections: ['cubemap_360', 'equirectangular_180'] })).toBe(true);
    expect(deovrListable({ projections: [] })).toBe(true);
    expect(deovrListable({})).toBe(true);
  });

  it('keeps flat scenes flat and monoscopic', () => {
    const video = toDeoVRVideo(
      details(
        {
          kind: 'flat',
          projection: 'rectilinear',
          stereoLayout: 'mono',
          eyeOrder: 'not_applicable',
        },
        { width: 1920, height: 1080, videoCodec: 'h264' }
      ),
      { access }
    );
    expect(video).toMatchObject({ screenType: 'flat', stereoMode: 'off', is3d: false });
    expect(video.encodings[1].videoSources[0].url).toContain('/rectilinear/flat/unknown/');
    expect(video.encodings[0].name).toBe('h264');
    expect(
      video.encodings[1].videoSources.map((source: { height: number }) => source.height)
    ).toEqual([1080, 720, 480]);
  });
});

describe('DeoVR lazy library entries', () => {
  it('sends only the documented short fields and navigation credentials only on video_url', () => {
    const navigate = vi.fn((url: string) => `${url}?token=nav`);
    const media = createDeoVRUrlAccess({ baseUrl: 'https://velvet.example' });
    const entry = toDeoVRLazyEntry(
      {
        id: sceneId,
        title: 'Lazy',
        durationMs: 61_900,
        artworkState: 'ready',
        artworkUrl: '/api/v1/libraries/lib/generated-assets/cover/content',
      },
      { access: { ...media, navigate }, baseUrl: 'https://velvet.example' }
    );
    expect(Object.keys(entry).sort()).toEqual([
      'thumbnailUrl',
      'title',
      'videoLength',
      'video_url',
    ]);
    expect(entry).toMatchObject({
      title: 'Lazy',
      videoLength: 61,
      video_url: `https://velvet.example/deovr/video/${sceneId}?token=nav`,
    });
    expect(entry.thumbnailUrl).not.toContain('token=');
  });

  it('builds the DeoVR library shape', () => {
    expect(buildDeoVRLibrary([{ name: 'Recently Added', list: [] }])).toEqual({
      authorized: '1',
      scenes: [{ name: 'Recently Added', list: [] }],
    });
  });
});

// While the server holds a scene's cover, DeoVR's list and
// scene JSON show the backup still as the thumbnail, through the same media grant as a cover;
// the cover replaces it once it is ready, and without either DeoVR gets the icon.
describe('DeoVR backup still', () => {
  const backupUrl = '/api/v1/libraries/lib/generated-assets/sprite/backup-still?v=abc123';
  const media = createDeoVRUrlAccess({ baseUrl: 'https://velvet.example' });
  const held = { artworkState: 'missing', artworkUrl: '', artworkWaiting: { backupUrl } };

  it('uses the backup still in a list entry while the cover is held', () => {
    const entry = toDeoVRLazyEntry(
      { id: sceneId, title: 'Held', durationMs: 1000, ...held },
      { access: media }
    );
    expect(entry.thumbnailUrl).toBe(media.resource(backupUrl, 'cover.jpg'));
  });

  it('uses the backup still in the scene JSON while the cover is held', () => {
    const base = details();
    const video = toDeoVRVideo({ ...base, scene: { ...base.scene, ...held } }, { access: media });
    expect(video?.thumbnailUrl).toBe(media.resource(backupUrl, 'cover.jpg'));
  });

  it('uses the cover once it is ready, and the icon without a backup still', () => {
    const cover = '/api/v1/libraries/lib/generated-assets/cover/content';
    expect(
      toDeoVRLazyEntry(
        { id: sceneId, artworkState: 'ready', artworkUrl: cover, artworkWaiting: { backupUrl } },
        { access: media }
      ).thumbnailUrl
    ).toBe(media.resource(cover, 'cover.jpg'));
    expect(
      toDeoVRLazyEntry(
        { id: sceneId, artworkState: 'missing', artworkUrl: '', artworkWaiting: { backupUrl: '' } },
        { access: media }
      ).thumbnailUrl
    ).toBe(media.icon());
    expect(
      toDeoVRLazyEntry(
        {
          id: sceneId,
          artworkState: 'missing',
          artworkWaiting: { backupUrl: 'https://elsewhere/still.jpg' },
        },
        { access: media }
      ).thumbnailUrl
    ).toBe(media.icon());
  });
});
