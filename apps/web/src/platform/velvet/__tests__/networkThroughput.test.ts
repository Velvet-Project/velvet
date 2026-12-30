import { describe, expect, it } from 'vitest';

import { fakeMediaElement } from '../../../test/fakeMediaElement';
import {
  bufferedGrowthKbps,
  firstPieceSeconds,
  hlsThroughputKbps,
  planStreamBitrate,
} from '../networkThroughput';

describe('network throughput', () => {
  it('reads hls.js estimates in kbit/s', () => {
    expect(hlsThroughputKbps(6_000_000)).toBe(6000);
    expect(hlsThroughputKbps(0)).toBeUndefined();
    expect(hlsThroughputKbps(NaN)).toBeUndefined();
    expect(hlsThroughputKbps(undefined)).toBeUndefined();
  });

  it('turns buffered growth into throughput at the stream bitrate', () => {
    const samples = Array.from({ length: 10 }, (_, index) => ({
      at: (index + 1) * 1000,
      bufferedEnd: (index + 1) * 0.5,
    }));
    expect(bufferedGrowthKbps(samples, 8_000_000)).toBe(4000);
    expect(bufferedGrowthKbps(samples.slice(0, 3), 8_000_000)).toBeUndefined();
    expect(bufferedGrowthKbps(samples, 0)).toBeUndefined();
  });

  it('uses the network cap when present and falls back to the file bitrate', () => {
    expect(
      planStreamBitrate({ rendition: { bitrate: 40_000_000 }, networkCap: { bitrate: 8_000_000 } })
    ).toBe(8_000_000);
    expect(planStreamBitrate({ rendition: { bitrate: 40_000_000 } })).toBe(40_000_000);
    expect(planStreamBitrate(null)).toBe(0);
  });

  it.each([
    ['near the end of the piece', 48, 50, 49.923, 2],
    ['in a short piece', 46, 47, 46.5, 1],
    ['at the start of the piece, or of a range cut there', 49.923, 50, 49.923, 2],
    ['in a range cut a hair before it', 49.92299, 50, 49.923, 2],
    ['just before the range', 48, 50, 47.95, 2],
    ['outside of it', 48, 50, 60, 0],
    ['with no range at all, as in a seek that hangs', 0, 0, 48.929, 0],
  ])('takes the whole length of the first piece: %s', (_name, start, end, position, seconds) => {
    const { video, state } = fakeMediaElement();
    Object.assign(state, { bufferedStart: start, bufferedEnd: end, currentTime: position });
    expect(firstPieceSeconds(video)).toBeCloseTo(seconds);
  });
});
