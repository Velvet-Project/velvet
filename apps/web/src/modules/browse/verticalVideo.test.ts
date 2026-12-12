import { expect, it } from 'vitest';
import { verticalVideoCandidates } from './verticalVideo';

const scene = {
  libraryId: 'a',
  id: '1',
  contentType: 'scene',
  isVr: false,
  width: 1080,
  height: 1920,
} as const;
it('keeps ranked portrait scenes once per library even with several versions', () => {
  const second = { ...scene, libraryId: 'b' };
  expect(verticalVideoCandidates([scene, { ...scene, width: 720 }, second])).toEqual([
    scene,
    second,
  ]);
});
it('does not infer Clips from posters, square video, unknown dimensions, VR or film records', () => {
  for (const change of [
    { width: 1920 },
    { width: 0 },
    { height: NaN },
    { width: 3840 },
    { isVr: true },
    { contentType: 'film' },
    { contentType: 'conflict' },
    { contentType: 'unclassified' },
    { contentType: undefined },
  ] as const) {
    expect(verticalVideoCandidates([{ ...scene, ...change }])).toEqual([]);
  }
});
