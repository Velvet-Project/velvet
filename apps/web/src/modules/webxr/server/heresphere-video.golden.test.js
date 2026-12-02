// @vitest-environment node
// Frozen HereSphere video data per projection case. Fix the code, never the golden.
import { describe, expect, it } from 'vitest';

import { createFixtureMediaAccess, fixtureSceneDetails } from './headset-catalog.fixture.js';
import { toHereSphereVideo } from './heresphere-transform.js';

const access = createFixtureMediaAccess();

const CASES = [
  ['vr180-sbs', {}, {}],
  [
    'vr360-tb',
    {
      kind: 'vr360',
      projection: 'equirectangular_360',
      horizontalFov: 360,
      stereoLayout: 'top_bottom',
    },
    {},
  ],
  ['equirect-fov180', { projection: 'equirectangular', horizontalFov: 180 }, {}],
  ['fisheye-mkx200', { projection: 'fisheye_200', horizontalFov: 200, lensProfile: 'MKX200' }, {}],
  ['fisheye-mkx220', { projection: 'fisheye_220', horizontalFov: 220, lensProfile: 'MKX220' }, {}],
  [
    'fisheye-vrca220',
    { projection: 'fisheye_220', horizontalFov: 220, lensProfile: 'VRCA220' },
    {},
  ],
  [
    'fisheye-rf52',
    { projection: 'fisheye_190', horizontalFov: 190, lensProfile: 'Canon RF5.2' },
    {},
  ],
  ['fisheye-generic', { projection: 'fisheye_190', horizontalFov: 190 }, {}],
  [
    'flat-mono',
    {
      kind: 'flat',
      projection: 'rectilinear',
      horizontalFov: 0,
      verticalFov: 0,
      stereoLayout: 'mono',
      eyeOrder: '',
    },
    {
      videoCodec: 'h264',
      width: 1920,
      height: 1080,
      frameRate: '30000/1001',
      nominalFrameRate: '30000/1001',
      bitrate: 8_000_000,
    },
  ],
  [
    'flat-sbs',
    { kind: 'flat', projection: 'rectilinear', horizontalFov: 0, verticalFov: 0 },
    { width: 3840, height: 1080 },
  ],
  ['right-first-dome', { eyeOrder: 'right_first' }, {}],
  [
    'right-first-fisheye',
    { projection: 'fisheye_200', lensProfile: 'MKX200', eyeOrder: 'right_first' },
    {},
  ],
  [
    'cubemap',
    {
      kind: 'vr360',
      projection: 'cubemap_360',
      horizontalFov: 360,
      stereoLayout: 'mono',
      eyeOrder: '',
    },
    {},
  ],
  ['h264-8k', {}, { videoCodec: 'h264', width: 8192, height: 4096 }],
  ['unavailable', {}, { availability: [{ available: false }] }],
  [
    'scripted',
    {},
    {
      timedActions: [
        { assetId: 'a1', axis: 'stroke', status: 'playable', enabled: true },
        { assetId: 'a2', axis: 'twist', status: 'playable', enabled: true },
      ],
    },
  ],
];

const golden = (name) => `./__golden__/heresphere/video-${name}.json`;
const json = (value) => `${JSON.stringify(value, null, 2)}\n`;

describe('HereSphere video golden output', () => {
  it.each(CASES)('%s', async (name, presentationOverrides, renditionOverrides) => {
    const details = () => fixtureSceneDetails(presentationOverrides, renditionOverrides);
    const variants = {
      play: toHereSphereVideo(details(), { access, deviceKey: 'unknown', writeFavorite: true }),
      ui: toHereSphereVideo(details(), {
        access,
        deviceKey: 'unknown',
        needsMedia: false,
        writeFavorite: true,
      }),
      'quest3+favorite': toHereSphereVideo(details(), {
        access,
        deviceKey: 'quest3',
        isFavorite: true,
        writeFavorite: true,
      }),
    };
    await expect(json(variants)).toMatchFileSnapshot(golden(name));
  });

  it('rated', async () => {
    const options = { access, writeFavorite: true, rating: 4.5, writeRating: true };
    const variants = {
      play: toHereSphereVideo(fixtureSceneDetails(), { ...options, deviceKey: 'unknown' }),
      ui: toHereSphereVideo(fixtureSceneDetails(), {
        ...options,
        deviceKey: 'unknown',
        needsMedia: false,
      }),
    };
    await expect(json(variants)).toMatchFileSnapshot(golden('rated'));
  });
});
