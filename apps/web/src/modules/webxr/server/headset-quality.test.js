// @vitest-environment node
import { describe, expect, it } from 'vitest';

import { resolutionClass } from '../../../platform/velvet/presentationSpecs';
import { headsetResolutionClass } from './headset-quality.js';

const SIZES = [
  [0, 0],
  [1920, 1080],
  [2560, 1440],
  [3840, 2160],
  [4096, 2048],
  [5760, 2880],
  [6144, 3072],
  [7680, 3840],
  [8192, 4096],
  [1280, 720],
  [854, 480],
  [2880, 1440],
];

describe('headsetResolutionClass', () => {
  it.each(SIZES)('%i x %i matches Web for flat and VR', (width, height) => {
    expect(headsetResolutionClass(width, height, false)).toBe(
      resolutionClass(width, height, false)
    );
    expect(headsetResolutionClass(width, height, true)).toBe(resolutionClass(width, height, true));
  });
});
