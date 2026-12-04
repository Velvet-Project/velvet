// @vitest-environment node
import { describe, expect, it } from 'vitest';

import { headsetDeviceForLimits } from './deovr-devices.js';

describe('headsetDeviceForLimits', () => {
  it('picks Quest 3 for 8K limits with AV1', () => {
    expect(
      headsetDeviceForLimits({
        maxWidth: 8192,
        maxHeight: 8192,
        videoCodecs: ['h264', 'hevc', 'vp9', 'av1'],
        maxHevcLevel: 61,
      })
    ).toBe('quest3');
  });

  it('picks Quest 2 without AV1 and with a 4096 height', () => {
    expect(
      headsetDeviceForLimits({
        maxWidth: 8192,
        maxHeight: 4096,
        videoCodecs: ['h264', 'hevc', 'vp9'],
        maxHevcLevel: 61,
      })
    ).toBe('quest2');
  });

  it('falls back to unknown when no profile fits', () => {
    expect(headsetDeviceForLimits({ maxWidth: 3840, maxHeight: 2160, videoCodecs: ['h264'] })).toBe(
      'unknown'
    );
  });
});
