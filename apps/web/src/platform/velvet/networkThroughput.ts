/** Minimum observation time for buffered growth, in seconds. */
const MIN_GROWTH_SECONDS = 4;

/** Converts hls.js's bandwidth estimate from bits/s to kbit/s. */
export function hlsThroughputKbps(estimate: number | undefined): number | undefined {
  return estimate && Number.isFinite(estimate) && estimate > 0
    ? Math.round(estimate / 1000)
    : undefined;
}

/** The network cap or file bitrate in bits/s, with 0 for an unknown bitrate. */
export function planStreamBitrate(
  plan: { rendition?: { bitrate?: number }; networkCap?: { bitrate: number } } | null | undefined
): number {
  return plan?.networkCap?.bitrate ?? plan?.rendition?.bitrate ?? 0;
}

export interface BufferedSample {
  /** Wall time in milliseconds. */
  at: number;
  /** End of the buffered range holding the play position, in seconds of media. */
  bufferedEnd: number;
}

/** Returns the end of the buffered range around the play position, or the position itself. */
export function bufferedEndAt(video: HTMLMediaElement): number {
  const ranges = video.buffered;
  const time = video.currentTime;
  for (let index = 0; index < ranges.length; index += 1) {
    const end = ranges.end(index);
    if (ranges.start(index) <= time + 0.1 && end >= time) return end;
  }
  return time;
}

/** Estimates kbit/s from buffered media seconds gained per second and the stream bitrate. */
export function bufferedGrowthKbps(
  samples: readonly BufferedSample[],
  bitrate: number
): number | undefined {
  if (bitrate <= 0 || samples.length < 2) return undefined;
  const first = samples[0];
  const last = samples[samples.length - 1];
  const seconds = (last.at - first.at) / 1000;
  if (seconds < MIN_GROWTH_SECONDS) return undefined;
  const growth = Math.max(0, last.bufferedEnd - first.bufferedEnd) / seconds;
  return Math.round((growth * bitrate) / 1000);
}
