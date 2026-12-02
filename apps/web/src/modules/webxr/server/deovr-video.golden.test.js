// @vitest-environment node
// Frozen DeoVR video JSON per projection case and device. Fix the code, never the golden.
import { describe, expect, it } from 'vitest';

import { createDeoVRUrlAccess, toDeoVRVideo } from './deovr-transform.js';

const libraryId = '11111111-1111-4111-8111-111111111111';
const sceneId = '22222222-2222-4222-8222-222222222222';
const asset = (name) => `/api/v1/libraries/${libraryId}/generated-assets/${name}/content`;
const access = createDeoVRUrlAccess({ baseUrl: 'https://velvet.example' });

const rendition = (overrides = {}) => ({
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
  availability: [{ available: true }],
  seekAssets: [
    { type: 'preview', status: 'ready', url: asset('preview') },
    { type: 'seek_video', status: 'missing', url: '' },
  ],
  timedActions: [],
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

const details = (presentationOverrides, renditionOverrides) => ({
  scene: {
    id: sceneId,
    numericId: 4021,
    title: 'Golden scene',
    description: 'Detail description',
    releaseDate: '2024-02-03',
    artworkState: 'ready',
    artworkUrl: asset('cover'),
    editions: [
      { id: 'edition-1', presentations: [presentation(presentationOverrides, renditionOverrides)] },
    ],
  },
  summary: {
    id: sceneId,
    title: 'Golden scene',
    description: 'Scene description',
    releaseDate: '2024-02-03',
    performers: [{ id: '66666666-6666-4666-8666-666666666666', name: 'Actor One' }],
    studios: [{ id: '77777777-7777-4777-8777-777777777777', name: 'Studio One' }],
    tags: [{ id: '55555555-5555-4555-8555-555555555555', name: 'Outdoor' }],
  },
  markers: [
    { id: 'm1', title: 'Intro', startMs: 0, endMs: 45_500 },
    { id: 'm2', title: 'Second', startMs: 90_000, endMs: null },
  ],
});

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
  ['equirect-fov360', { projection: 'equirectangular', horizontalFov: 360 }, {}],
  ['equirect-fov180', { projection: 'equirectangular', horizontalFov: 180 }, {}],
  ['fisheye-mkx200', { projection: 'fisheye_200', horizontalFov: 200, lensProfile: 'MKX200' }, {}],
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
  ['cubemap', { kind: 'vr360', projection: 'cubemap_360', horizontalFov: 360 }, {}],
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

const DEVICES = [
  'quest3',
  'quest2',
  'questpro',
  'pico4',
  'visionos',
  'windows',
  'unknown',
  'not-a-device',
];

const golden = (name) => `./__golden__/deovr/video-${name}.json`;
const json = (value) => `${JSON.stringify(value, null, 2)}\n`;

describe('DeoVR video JSON golden output', () => {
  it.each(CASES)('%s', async (name, presentationOverrides, renditionOverrides) => {
    const byDevice = Object.fromEntries(
      DEVICES.map((deviceKey) => [
        deviceKey,
        toDeoVRVideo(details(presentationOverrides, renditionOverrides), { access, deviceKey }),
      ])
    );
    byDevice['quest3+favorite+20mbps'] = toDeoVRVideo(
      details(presentationOverrides, renditionOverrides),
      { access, deviceKey: 'quest3', isFavorite: true, maxBitrate: 20_000_000 }
    );
    await expect(json(byDevice)).toMatchFileSnapshot(golden(name));
  });
});
