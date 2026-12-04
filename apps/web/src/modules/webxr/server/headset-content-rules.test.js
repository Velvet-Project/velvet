// @vitest-environment node
// Rules every headset encoder keeps, whatever its format (spec: content rules live in the neutral layer).
import { describe, expect, it } from 'vitest';

import { toDeoVRVideo } from './deovr-transform.js';
import { createFixtureMediaAccess, fixtureSceneDetails } from './headset-catalog.fixture.js';
import { toHereSphereVideo } from './heresphere-transform.js';
import { toV1Panel, toV1Play } from './headset-v1-transform.js';

const access = createFixtureMediaAccess();
const QUEST3_LIMITS = {
  maxWidth: 8192,
  maxHeight: 8192,
  videoCodecs: ['h264', 'hevc', 'vp9', 'av1'],
  maxHevcLevel: 61,
};
// `scripts`: whether the encoder links interactive scripts (the Hub does not yet).
const ENCODERS = [
  ['DeoVR', (details) => toDeoVRVideo(details, { access, deviceKey: 'quest3' }), true],
  ['HereSphere', (details) => toHereSphereVideo(details, { access, deviceKey: 'quest3' }), true],
  [
    'Hub v1',
    (details) => toV1Play(details, { access, limits: QUEST3_LIMITS }) ?? toV1Panel(details, {}),
    false,
  ],
];
const SCRIPTED = {
  timedActions: [{ assetId: 'a1', axis: 'stroke', status: 'playable', enabled: true }],
};
// Media links: originals, HLS rungs, scripts, previews and seek videos. Covers are not media.
const MEDIA = /\/deovr\/m\/[^/"]+\/(?:original|hls|funscript)\/|preview\.mp4|seek\.mp4/;

const CUBEMAP = {
  kind: 'vr360',
  projection: 'cubemap_360',
  horizontalFov: 360,
  stereoLayout: 'mono',
  eyeOrder: '',
};
const ORIGINAL = /\/deovr\/m\/[^/"]+\/original\//;
const HLS = /\/deovr\/m\/[^/"]+\/hls\//;
const FUNSCRIPT = /\/deovr\/m\/[^/"]+\/funscript\//;

describe.each(ENCODERS)('%s content rules', (_name, encode, scripts) => {
  it('links media for a scene with an available file', () => {
    const json = JSON.stringify(encode(fixtureSceneDetails({}, SCRIPTED)));
    expect(json).toMatch(ORIGINAL);
    expect(json).toMatch(HLS);
    if (scripts) expect(json).toMatch(FUNSCRIPT);
    expect(json).toMatch(MEDIA);
  });

  it('links no media for a scene with no available file, and still lists it', () => {
    const video = encode(
      fixtureSceneDetails({}, { ...SCRIPTED, availability: [{ available: false }] })
    );
    expect(video).not.toBeNull();
    expect(JSON.stringify(video)).not.toMatch(MEDIA);
  });
});

describe('cubemap-only scene', () => {
  it('DeoVR cannot show it', () => {
    expect(ENCODERS[0][1](fixtureSceneDetails(CUBEMAP))).toBeNull();
  });

  it('HereSphere plays it as a cubemap, with media', () => {
    const video = ENCODERS[1][1](fixtureSceneDetails(CUBEMAP));
    expect(video.projection).toBe('cubemap');
    expect(video.media.length).toBeGreaterThan(0);
  });
});

it('Hub v1 cannot play it, and says why', () => {
  const details = fixtureSceneDetails(CUBEMAP);
  expect(toV1Play(details, { access, limits: QUEST3_LIMITS })).toBeNull();
  expect(toV1Panel(details, {})).toMatchObject({
    playable: false,
    reason: 'format_unsupported',
  });
});
