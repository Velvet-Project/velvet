import { describe, expect, it } from 'vitest';

import { bufferedGrowthKbps, hlsThroughputKbps, planStreamBitrate } from '../networkThroughput';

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
});
