// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import {
  decodeV1Cursor,
  encodeV1Cursor,
  filteredPage,
  headsetProjectionClass,
  v1SceneAccepts,
} from './headset-v1-browse.js';

const format = (projection, horizontalFov) => ({
  projection,
  stereoLayout: 'side_by_side',
  ...(horizontalFov ? { horizontalFov } : {}),
});
const PROJECTIONS = ['equirectangular_180', 'rectilinear', 'fisheye_200', 'equirectangular_360'];
const item = (index) => ({
  id: `scene-${index}`,
  presentationFormats: [format(PROJECTIONS[index % PROJECTIONS.length])],
});

// Three Core pages of 30 scenes, with cursors "p2" and "p3".
const PAGES = { '': [0, 30, 'p2'], p2: [30, 60, 'p3'], p3: [60, 90, null] };
const coreRead = () =>
  vi.fn(async (cursor) => {
    const [from, to, nextCursor] = PAGES[cursor];
    return {
      items: Array.from({ length: to - from }, (_, index) => item(from + index)),
      nextCursor,
    };
  });

describe('v1 cursors', () => {
  it('round-trips a Core cursor and offset, and answers null for bad input', () => {
    const text = encodeV1Cursor({ c: 'core/cursor+1', s: 7 });
    expect(text).toMatch(/^[A-Za-z0-9_-]+$/);
    expect(decodeV1Cursor(text)).toEqual({ c: 'core/cursor+1', s: 7 });
    expect(decodeV1Cursor(encodeV1Cursor({ c: '', s: 0 }))).toEqual({ c: '', s: 0 });
    expect(decodeV1Cursor('%%%')).toBeNull();
    expect(decodeV1Cursor('')).toBeNull();
    expect(decodeV1Cursor(Buffer.from('[1]').toString('base64url'))).toBeNull();
    expect(decodeV1Cursor(Buffer.from('{"c":1,"s":0}').toString('base64url'))).toBeNull();
    expect(decodeV1Cursor(Buffer.from('{"c":"","s":-1}').toString('base64url'))).toBeNull();
    expect(decodeV1Cursor(Buffer.from('{"c":"","s":1.5}').toString('base64url'))).toBeNull();
    expect(decodeV1Cursor('x'.repeat(5000))).toBeNull();
  });
});

describe('filteredPage', () => {
  const is180 = (scene) => v1SceneAccepts(scene, { projection: '180' });

  it('fills 24 over Core pages and resumes with no duplicates and no gaps', async () => {
    const read = coreRead();
    const first = await filteredPage({ read, accept: is180 });
    expect(first.items).toHaveLength(24);
    expect(first.nextCursor).not.toBeNull();
    const pages = [first];
    while (pages.at(-1).nextCursor) {
      pages.push(await filteredPage({ read, accept: is180, cursor: pages.at(-1).nextCursor }));
    }
    const listed = pages.flatMap((page) => page.items.map((scene) => scene.id));
    const expected = Array.from({ length: 90 }, (_, index) => item(index))
      .filter(is180)
      .map((scene) => scene.id);
    expect(listed).toEqual(expected);
    expect(pages.map((page) => page.items.length)).toEqual([24, 21]);
  });

  it('ends with a null cursor when the last page fills exactly', async () => {
    const read = vi.fn(async () => ({ items: [item(0), item(2)], nextCursor: null }));
    const page = await filteredPage({ read, accept: is180, pageSize: 2 });
    expect(page.items.map((scene) => scene.id)).toEqual(['scene-0', 'scene-2']);
    expect(page.nextCursor).toBeNull();
  });

  it('moves to the next Core page when a page fills on its last item', async () => {
    const read = coreRead();
    const page = await filteredPage({ read, pageSize: 30 });
    expect(page.nextCursor).toEqual({ c: 'p2', s: 0 });
  });

  it('stops after maxReads with fewer than 24 items and a cursor to go on', async () => {
    let calls = 0;
    const read = vi.fn(async () => {
      calls += 1;
      return { items: [item(1)], nextCursor: `c${calls}` };
    });
    const page = await filteredPage({ read, accept: () => false, maxReads: 3 });
    expect(page.items.length).toBeLessThan(24);
    expect(page.nextCursor).toEqual({ c: 'c3', s: 0 });
    expect(read).toHaveBeenCalledTimes(3);
  });
});

describe('v1 scene filters', () => {
  it.each([
    ['equirectangular_180', undefined, '180'],
    ['fisheye_190', undefined, '180'],
    ['equirectangular', undefined, '180'],
    ['equirectangular', 200, '180'],
    ['equirectangular', 360, '360'],
    ['equirectangular_360', undefined, '360'],
    ['cubemap_360', undefined, ''],
    ['rectilinear', undefined, ''],
  ])('classes %s (FOV %s) as %j', (projection, fov, expected) => {
    expect(headsetProjectionClass(format(projection, fov))).toBe(expected);
  });

  it('keeps a scene when any format matches, and filters video and tag for owner lists', () => {
    const mixed = {
      id: 'mixed',
      isVr: true,
      presentationFormats: [format('rectilinear'), format('equirectangular_360')],
      tags: [{ id: 't1' }],
    };
    expect(v1SceneAccepts(mixed, { projection: '360' })).toBe(true);
    expect(v1SceneAccepts(mixed, { projection: '180' })).toBe(false);
    expect(v1SceneAccepts(mixed, { video: 'vr', tagId: 't1' })).toBe(true);
    expect(v1SceneAccepts(mixed, { video: 'flat' })).toBe(true);
    expect(v1SceneAccepts(mixed, { tagId: 't2' })).toBe(false);
    const flat = { id: 'flat', isVr: false, presentationFormats: [format('rectilinear')] };
    expect(v1SceneAccepts(flat, { video: 'vr' })).toBe(false);
    expect(v1SceneAccepts({ id: 'bare', isVr: false }, { video: 'flat' })).toBe(true);
    expect(v1SceneAccepts(null, {})).toBe(false);
  });
});
