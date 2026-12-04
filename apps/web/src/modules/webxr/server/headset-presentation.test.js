import { describe, expect, it } from 'vitest';

import {
  availableRenditions,
  headsetDelivery,
  headsetDurationMs,
  headsetFormatProblem,
  headsetFrame,
  headsetListable,
  headsetShowable,
  largestRendition,
  selectHeadsetPresentation,
  selectHeadsetRendition,
} from './headset-presentation.js';

const p = (projection, stereoLayout = 'mono', extra = {}) => ({
  projection,
  stereoLayout,
  eyeOrder: 'left_first',
  ...extra,
});
const frame = (surface, stereo = 'mono', lens = '', rightFirst = false) => ({
  surface,
  lens,
  stereo,
  rightFirst,
});

describe('headsetFrame', () => {
  it.each([
    ['no projection', p(''), frame('flat')],
    ['flat 3D', p('rectilinear', 'side_by_side'), frame('flat', 'sbs')],
    ['180 SBS', p('equirectangular_180', 'side_by_side'), frame('hemisphere', 'sbs')],
    ['360 TB', p('equirectangular_360', 'top_bottom'), frame('sphere', 'tb')],
    ['cubemap', p('cubemap_360'), frame('cubemap')],
    [
      'named lens',
      p('fisheye_200', 'side_by_side', { lensProfile: 'MKX 200' }),
      frame('fisheye', 'sbs', 'mkx200'),
    ],
    [
      'RF5.2 lens',
      p('fisheye_190', 'side_by_side', { lensProfile: 'Canon RF5.2' }),
      frame('fisheye', 'sbs', 'rf52'),
    ],
    ['plain fisheye', p('fisheye_190', 'side_by_side'), frame('fisheye', 'sbs')],
    [
      'lens on 180',
      p('equirectangular_180', 'side_by_side', { lensProfile: 'MKX200' }),
      frame('hemisphere', 'sbs', 'mkx200'),
    ],
    ['equirect 360 by FOV', p('equirectangular', 'mono', { horizontalFov: 360 }), frame('sphere')],
    ['equirect 360 by kind', p('equirectangular', 'mono', { kind: 'VR360' }), frame('sphere')],
    [
      'equirect 180 by FOV',
      p('equirectangular', 'mono', { horizontalFov: 180 }),
      frame('hemisphere'),
    ],
    ['unknown projection', p('something_new'), frame('hemisphere')],
    [
      'right-first stereo',
      p('equirectangular_180', 'side_by_side', { eyeOrder: 'right-first' }),
      frame('hemisphere', 'sbs', '', true),
    ],
    [
      'right-first mono is not reversed',
      p('rectilinear', 'mono', { eyeOrder: 'right_first' }),
      frame('flat'),
    ],
  ])('%s', (_name, presentation, expected) => {
    expect(headsetFrame(presentation)).toEqual(expected);
  });
});

describe('headsetDelivery', () => {
  it('never shows a cubemap', () => {
    expect(headsetDelivery(p('cubemap_360'))).toEqual({
      ...frame('cubemap'),
      mode: 'immersive',
      showable: false,
    });
  });

  it('delivers right-first stereo as one flat eye', () => {
    expect(
      headsetDelivery(p('equirectangular_180', 'side_by_side', { eyeOrder: 'right_first' }))
    ).toEqual({
      ...frame('flat'),
      mode: 'mono',
      showable: true,
    });
  });

  it.each([
    ['fisheye', p('fisheye_200', 'side_by_side', { eyeOrder: 'right_first' })],
    [
      'named lens on 180',
      p('equirectangular_180', 'side_by_side', { eyeOrder: 'right_first', lensProfile: 'MKX200' }),
    ],
  ])('cannot derive one eye from right-first %s', (_name, presentation) => {
    expect(headsetDelivery(presentation)).toMatchObject({ mode: 'mono', showable: false });
  });

  it('plays flat mono as flat and everything else immersive', () => {
    expect(headsetDelivery(p('rectilinear'))).toMatchObject({ mode: 'flat', showable: true });
    expect(headsetDelivery(p('rectilinear', 'side_by_side'))).toMatchObject({
      mode: 'immersive',
      showable: true,
    });
    expect(headsetDelivery(p('equirectangular_180', 'side_by_side'))).toMatchObject({
      mode: 'immersive',
      showable: true,
    });
  });

  it('treats a missing presentation as flat', () => {
    expect(headsetShowable(undefined)).toBe(true);
  });
});

describe('headsetListable', () => {
  it.each([
    [
      'a showable format',
      { presentationFormats: [p('cubemap_360'), p('equirectangular_180', 'side_by_side')] },
      true,
    ],
    ['only cubemaps', { presentationFormats: [p('cubemap_360')] }, false],
    [
      'only a right-first fisheye',
      { presentationFormats: [p('fisheye_200', 'side_by_side', { eyeOrder: 'right_first' })] },
      false,
    ],
    ['older Core: only cubemap projections', { projections: ['cubemap_360'] }, false],
    [
      'older Core: mixed projections',
      { projections: ['CUBEMAP_360', 'equirectangular_180'] },
      true,
    ],
    ['neither formats nor projections', {}, true],
    ['no item', undefined, true],
  ])('%s', (_name, item, expected) => {
    expect(headsetListable(item)).toBe(expected);
  });
});

describe('client capabilities', () => {
  it('shows a cubemap immersive to a client that draws cubemaps', () => {
    expect(headsetDelivery(p('cubemap_360'), { cubemap: true })).toEqual({
      ...frame('cubemap'),
      mode: 'immersive',
      showable: true,
    });
    expect(headsetShowable(p('cubemap_360'), { eyeOrder: true })).toBe(false);
  });

  it('keeps right-first stereo whole for a client that swaps eyes, fisheye included', () => {
    expect(
      headsetDelivery(p('equirectangular_180', 'side_by_side', { eyeOrder: 'right_first' }), {
        eyeOrder: true,
      })
    ).toEqual({ ...frame('hemisphere', 'sbs', '', true), mode: 'immersive', showable: true });
    expect(
      headsetDelivery(
        p('fisheye_200', 'side_by_side', { eyeOrder: 'right_first', lensProfile: 'MKX200' }),
        { eyeOrder: true }
      )
    ).toEqual({ ...frame('fisheye', 'sbs', 'mkx200', true), mode: 'immersive', showable: true });
  });

  it('needs both capabilities for a right-first stereo cubemap', () => {
    const cube = p('cubemap_360', 'side_by_side', { eyeOrder: 'right_first' });
    expect(headsetShowable(cube, { cubemap: true })).toBe(false);
    expect(headsetShowable(cube, { cubemap: true, eyeOrder: true })).toBe(true);
  });

  it('lists by the client capabilities, formats first, then projections', () => {
    const both = { cubemap: true, eyeOrder: true };
    expect(headsetListable({ presentationFormats: [p('cubemap_360')] }, both)).toBe(true);
    expect(
      headsetListable(
        { presentationFormats: [p('fisheye_200', 'side_by_side', { eyeOrder: 'right_first' })] },
        both
      )
    ).toBe(true);
    expect(headsetListable({ projections: ['cubemap_360'] }, both)).toBe(true);
  });

  it('treats a second argument that is not an object as no capabilities', () => {
    expect([p('cubemap_360')].filter(headsetShowable)).toEqual([]);
    expect(headsetDelivery(p('cubemap_360'), 1).showable).toBe(false);
  });
});

describe('availability and selection', () => {
  const rendition = (id, height, available = true) => ({
    id,
    height,
    bitrate: 1,
    durationMs: height * 1000,
    availability: [{ available }],
  });
  const dome = (id, renditions) => ({
    ...p('equirectangular_180', 'side_by_side'),
    id,
    renditions,
  });
  const scene = (...presentations) => ({ editions: [{ presentations }] });

  it('plays the largest available rendition, and none when no file is available', () => {
    const presentation = dome('d', [
      rendition('a', 1080),
      rendition('b', 2160),
      rendition('c', 4320, false),
    ]);
    expect(selectHeadsetRendition(presentation).id).toBe('b');
    expect(availableRenditions(presentation).map((item) => item.id)).toEqual(['a', 'b']);
    expect(selectHeadsetRendition(dome('d', [rendition('c', 4320, false)]))).toBeNull();
    expect(largestRendition([])).toBeNull();
  });

  it('keeps an unavailable scene’s length from its largest rendition', () => {
    const offline = dome('d', [rendition('a', 1080, false), rendition('b', 2160, false)]);
    expect(headsetDurationMs(offline, null)).toBe(2_160_000);
    expect(headsetDurationMs(offline, rendition('a', 1080))).toBe(1_080_000);
    expect(headsetDurationMs(undefined, null)).toBe(0);
  });

  it('picks an available immersive presentation first, among those the client shows', () => {
    const flat = { ...p('rectilinear'), id: 'flat', renditions: [rendition('f', 1080)] };
    const cube = { ...p('cubemap_360'), id: 'cube', renditions: [rendition('c', 2160)] };
    const offline = dome('dome', [rendition('d', 2160, false)]);
    expect(selectHeadsetPresentation(scene(flat, cube, offline)).id).toBe('flat');
    expect(selectHeadsetPresentation(scene(flat, cube, offline), { cubemap: true }).id).toBe(
      'cube'
    );
    expect(selectHeadsetPresentation(scene(offline)).id).toBe('dome');
    expect(selectHeadsetPresentation(scene(cube))).toBeNull();
    expect(selectHeadsetPresentation(null)).toBeNull();
  });
});

describe('headsetFormatProblem', () => {
  it.each([
    ['a known format', p('equirectangular_180', 'side_by_side'), {}, ''],
    ['an unknown projection', { projection: 'panini' }, {}, 'format_unknown'],
    ['an unknown stereo layout', p('equirectangular_180', 'checkerboard'), {}, 'format_unknown'],
    [
      'a cubemap without the capability',
      { projection: 'cubemap_360' },
      { cubemap: false, eyeOrder: true },
      'format_unsupported',
    ],
    [
      'right-first fisheye with eye order',
      p('fisheye_200', 'side_by_side', { eyeOrder: 'right_first' }),
      { eyeOrder: true },
      '',
    ],
  ])('%s', (_name, presentation, capabilities, expected) => {
    expect(headsetFormatProblem(presentation, capabilities)).toBe(expected);
  });
});
