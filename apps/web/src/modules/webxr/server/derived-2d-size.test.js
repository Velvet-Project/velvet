import { describe, expect, it } from 'vitest';

import { hlsRungs } from './deovr-transform.js';
import { deovrDeviceProfile } from './deovr-devices.js';
import {
  conversionSize,
  derived2DFrameSize,
  derived2DOutputSize,
  scaleDecreaseSize,
} from './derived-2d-size.js';

// The same table as Core's derivedSizeContract
// (apps/server/internal/transcode/derived_size_test.go), row for row: source, layout, projection,
// the box Core is given, then the frame Core's filters derive and the picture they produce. Core
// checks each row against real FFmpeg; the gateway's port must agree with every row, so the
// DeoVR JSON advertises exactly the picture Core produces and checks.
const CORE_CONTRACT = [
  [7680, 4320, 'side_by_side', 'rectilinear', 2884, 3244, 3840, 4320, 2884, 3244],
  [3840, 8640, 'top_bottom', 'rectilinear', 2884, 3244, 3840, 4320, 2884, 3244],
  [5000, 4800, 'side_by_side', 'rectilinear', 2500, 4096, 2500, 4800, 2134, 4096],
  [5000, 4800, 'top_bottom', 'rectilinear', 3134, 2400, 5000, 2400, 3134, 1504],
  [5002, 4800, 'side_by_side', 'rectilinear', 2500, 4096, 2500, 4800, 2134, 4096],
  [8192, 4096, 'side_by_side', 'rectilinear', 3072, 3072, 4096, 4096, 3072, 3072],
  [4096, 8192, 'top_bottom', 'rectilinear', 3072, 3072, 4096, 4096, 3072, 3072],
  [3840, 2160, 'side_by_side', 'rectilinear', 1920, 2160, 1920, 2160, 1920, 2160],
  [3840, 2160, 'side_by_side', 'rectilinear', 1920, 1080, 1920, 2160, 960, 1080],
  [5760, 2880, 'side_by_side', 'equirectangular_180', 4096, 2048, 5760, 2880, 4096, 2048],
  [4096, 2048, 'side_by_side', 'equirectangular_180', 2048, 1024, 4096, 2048, 2048, 1024],
  [4096, 4096, 'top_bottom', 'equirectangular', 4096, 2048, 4096, 2048, 4096, 2048],
  [6000, 3000, 'side_by_side', 'rectilinear', 2960, 2960, 3000, 3000, 2960, 2960],
  [7200, 3600, 'side_by_side', 'rectilinear', 2900, 2902, 3600, 3600, 2900, 2900],
  [7680, 4320, 'side_by_side', 'rectilinear', 2886, 3248, 3840, 4320, 2886, 3246],
  [7680, 4320, 'side_by_side', 'rectilinear', 2886, 720, 3840, 4320, 640, 720],
  [7680, 4320, 'side_by_side', 'rectilinear', 2886, 480, 3840, 4320, 426, 480],
  [7680, 4320, 'side_by_side', 'rectilinear', 2800, 3152, 3840, 4320, 2800, 3150],
  [7680, 4320, 'side_by_side', 'rectilinear', 2800, 720, 3840, 4320, 640, 720],
  [3840, 8640, 'top_bottom', 'rectilinear', 2886, 3248, 3840, 4320, 2886, 3246],
  [3840, 8640, 'top_bottom', 'rectilinear', 2800, 3152, 3840, 4320, 2800, 3150],
  [5000, 4800, 'side_by_side', 'rectilinear', 2132, 4096, 2500, 4800, 2132, 4094],
  [5000, 4800, 'side_by_side', 'rectilinear', 2132, 720, 2500, 4800, 376, 720],
  [5000, 4800, 'top_bottom', 'rectilinear', 4096, 1966, 5000, 2400, 4096, 1966],
  [5000, 4800, 'top_bottom', 'rectilinear', 4096, 720, 5000, 2400, 1500, 720],
  [7680, 4320, 'side_by_side', 'rectilinear', 2800, 480, 3840, 4320, 426, 480],
  [3840, 8640, 'top_bottom', 'rectilinear', 2886, 720, 3840, 4320, 640, 720],
  [3840, 8640, 'top_bottom', 'rectilinear', 2886, 480, 3840, 4320, 426, 480],
  [3840, 8640, 'top_bottom', 'rectilinear', 2800, 720, 3840, 4320, 640, 720],
  [3840, 8640, 'top_bottom', 'rectilinear', 2800, 480, 3840, 4320, 426, 480],
  [5000, 4800, 'side_by_side', 'rectilinear', 2132, 480, 2500, 4800, 250, 480],
  [5000, 4800, 'top_bottom', 'rectilinear', 4096, 480, 5000, 2400, 1000, 480],
];

// Rows whose stored eye region is not a standard half, as Core's derivedSizeCustomEyeContract:
// source, layout, the stored region (rendering.leftEyeRegion), the box, the frame and the picture.
const SBS_49 = { u: 0.51, v: 0, width: 0.49, height: 1 };
const TB_48 = { u: 0, v: 0.52, width: 1, height: 0.48 };
const THIRD = { u: 0, v: 0, width: 1 / 3, height: 1 };
const CORE_CUSTOM_EYE_CONTRACT = [
  [7680, 4320, 'side_by_side', SBS_49, 2856, 3280, 3762, 4320, 2856, 3280],
  [7680, 4320, 'side_by_side', SBS_49, 2856, 720, 3762, 4320, 628, 720],
  [7680, 4320, 'side_by_side', SBS_49, 2856, 480, 3762, 4320, 418, 480],
  [3840, 8640, 'top_bottom', TB_48, 2948, 3184, 3840, 4146, 2948, 3182],
  [3840, 8640, 'top_bottom', TB_48, 2948, 720, 3840, 4146, 666, 720],
  [3840, 8640, 'top_bottom', TB_48, 2948, 480, 3840, 4146, 444, 480],
  [5000, 4800, 'side_by_side', THIRD, 1420, 4096, 1666, 4800, 1420, 4092],
  [5000, 4800, 'side_by_side', THIRD, 1420, 720, 1666, 4800, 250, 720],
  [5000, 4800, 'side_by_side', THIRD, 1420, 480, 1666, 4800, 166, 478],
];

function expectHEVCRungWithinBox(rung, device) {
  const box = Math.ceil(rung.maxWidth / 8) * Math.ceil(rung.maxHeight / 8);
  const blockRate = device.maxHevcLevel === 60 ? 16_711_680 : 33_423_360;
  expect(box).toBeLessThanOrEqual(Math.min(557_056, blockRate / rung.fps));
  expect(rung.maxWidth).toBeLessThanOrEqual(device.maxWidth);
  expect(rung.maxHeight).toBeLessThanOrEqual(device.maxHeight);
  expect(rung.width).toBeLessThanOrEqual(rung.maxWidth);
  expect(rung.height).toBeLessThanOrEqual(rung.maxHeight);
}

describe('derived 2D picture with a stored eye region, ported from Core', () => {
  it.each(CORE_CUSTOM_EYE_CONTRACT)(
    '%i x %i %s %o in %i x %i',
    (width, height, layout, region, boxW, boxH, frameW, frameH, pictureW, pictureH) => {
      expect(derived2DFrameSize(width, height, layout, 'rectilinear', region)).toEqual({
        width: frameW,
        height: frameH,
      });
      expect(
        derived2DOutputSize(frameW, frameH, Math.min(width, boxW), Math.min(height, boxH))
      ).toEqual({ width: pictureW, height: pictureH });
    }
  );

  it('advertises the stored eye in fallback rungs: a 0.49-wide eye is 2856 x 3280', () => {
    const quest3 = deovrDeviceProfile('quest3');
    for (const [width, height, layout, region] of [
      [7680, 4320, 'side_by_side', SBS_49],
      [3840, 8640, 'top_bottom', TB_48],
      [5000, 4800, 'side_by_side', THIRD],
    ]) {
      const rungs = hlsRungs(
        { videoCodec: 'hevc', width, height, bitrate: 60_000_000, frameRate: '30' },
        { flat: true, mode: 'mono', layout, eyeRegion: region, device: quest3 }
      );
      for (const rung of rungs) {
        if (rung.hevcOnly) {
          expectHEVCRungWithinBox(rung, quest3);
          continue;
        }
        const row = CORE_CUSTOM_EYE_CONTRACT.find(
          (entry) =>
            entry[0] === width &&
            entry[3] === region &&
            entry[4] === Math.min(width, rung.maxWidth) &&
            entry[5] === Math.min(height, rung.maxHeight)
        );
        expect(
          row,
          `${width}x${height} ${layout} in ${rung.maxWidth}x${rung.maxHeight}`
        ).toBeTruthy();
        expect([rung.width, rung.height]).toEqual([row[8], row[9]]);
      }
    }
    // An invalid region is cropped as a standard half, as Core does.
    expect(
      derived2DFrameSize(7680, 4320, 'side_by_side', 'rectilinear', {
        u: 0.8,
        v: 0,
        width: 0.5,
        height: 1,
      })
    ).toEqual({ width: 3840, height: 4320 });
  });
});

describe('derived 2D picture, ported from Core', () => {
  it.each(CORE_CONTRACT)(
    '%i x %i %s %s in %i x %i',
    (width, height, layout, projection, boxW, boxH, frameW, frameH, pictureW, pictureH) => {
      expect(derived2DFrameSize(width, height, layout, projection)).toEqual({
        width: frameW,
        height: frameH,
      });
      expect(
        derived2DOutputSize(frameW, frameH, Math.min(width, boxW), Math.min(height, boxH))
      ).toEqual({ width: pictureW, height: pictureH });
    }
  );

  it("is FFmpeg's scale arithmetic, including the step the old envelope missed", () => {
    expect(scaleDecreaseSize(3840, 4320, 2882, 3244)).toEqual({ width: 2882, height: 3242 });
    expect(scaleDecreaseSize(3840, 4320, 2884, 3244)).toEqual({ width: 2884, height: 3244 });
    expect(scaleDecreaseSize(2500, 4800, 1600, 3000)).toEqual({ width: 1562, height: 3000 });
  });

  it('advertises for each one-eye fallback the picture Core produces in its sealed box', () => {
    const quest3 = deovrDeviceProfile('quest3');
    for (const [width, height, layout] of [
      [7680, 4320, 'side_by_side'],
      [3840, 8640, 'top_bottom'],
      [5000, 4800, 'side_by_side'],
      [5000, 4800, 'top_bottom'],
    ]) {
      for (const frameRate of ['30', '60']) {
        const rungs = hlsRungs(
          { videoCodec: 'hevc', width, height, bitrate: 60_000_000, frameRate },
          { flat: true, mode: 'mono', layout, device: quest3 }
        );
        for (const rung of rungs) {
          if (rung.hevcOnly) {
            expectHEVCRungWithinBox(rung, quest3);
            continue;
          }
          const row = CORE_CONTRACT.find(
            (entry) =>
              entry[0] === width &&
              entry[1] === height &&
              entry[2] === layout &&
              entry[4] === Math.min(width, rung.maxWidth) &&
              entry[5] === Math.min(height, rung.maxHeight)
          );
          expect(
            row,
            `${width}x${height} ${layout} ${frameRate} fps in ${rung.maxWidth}x${rung.maxHeight}`
          ).toBeTruthy();
          expect([rung.width, rung.height]).toEqual([row[8], row[9]]);
        }
      }
    }
  });
});

// Core's conversionSizeContract
// (apps/server/internal/transcode/conversion_size_test.go), row for row: source, box, picture.
const CORE_CONVERSION_CONTRACT = [
  [5760, 2880, 2960, 1480, 2958, 1478],
  [8192, 4096, 4096, 2048, 4096, 2048],
  [3840, 2160, 3840, 2160, 3840, 2160],
  [5000, 4800, 3024, 2904, 3024, 2902],
  [5760, 2880, 4096, 2048, 4096, 2048],
  [8192, 4096, 3426, 1712, 3424, 1712],
  [3072, 3072, 2096, 2096, 2096, 2096],
  [4096, 2048, 2960, 1480, 2960, 1480],
  [2160, 7680, 1152, 4096, 1152, 4096],
  [5760, 2880, 2160, 1080, 2160, 1080],
  [8192, 4096, 2880, 1440, 2880, 1440],
];

describe("an ordinary conversion's picture, ported from Core", () => {
  it.each(CORE_CONVERSION_CONTRACT)(
    '%i x %i in %i x %i',
    (width, height, boxW, boxH, pictureW, pictureH) => {
      expect(conversionSize(width, height, boxW, boxH)).toEqual({
        width: pictureW,
        height: pictureH,
      });
    }
  );

  it('advertises the picture Core converts to, not the box', () => {
    const quest3 = deovrDeviceProfile('quest3');
    // 5760 x 2880 H.264 without a recorded nominal rate: the box is 2960 x 1480 (120 fps), and
    // Core produces 2958 x 1478.
    const [, top] = hlsRungs(
      { videoCodec: 'h264', width: 5760, height: 2880, bitrate: 40_000_000, frameRate: '60/1' },
      { device: quest3 }
    );
    expect(top).toMatchObject({ maxWidth: 2960, maxHeight: 1480, width: 2958, height: 1478 });
    for (const rung of hlsRungs(
      { videoCodec: 'hevc', width: 8192, height: 4096, bitrate: 40_000_000, frameRate: '90/1' },
      { device: quest3 }
    )) {
      const row = CORE_CONVERSION_CONTRACT.find(
        (entry) => entry[0] === 8192 && entry[2] === rung.maxWidth && entry[3] === rung.maxHeight
      );
      if (row) expect([rung.width, rung.height]).toEqual([row[4], row[5]]);
    }
  });
});
