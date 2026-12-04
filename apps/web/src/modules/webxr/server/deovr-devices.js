export const HEADSET_HLS_HDR_FORMATS = Object.freeze(['sdr', 'hdr10', 'hlg']);

/**
 * What the headset running DeoVR decodes, from its User-Agent.
 *
 * DeoVR's documentation (deovr.com/documentation, "Supported local file formats and codecs")
 * lists H.264, HEVC, VP9 and, on Quest 3/3S only, AV1 for the Quest/Pico app; H.264 and HEVC
 * (no AV1 yet) for Windows; and gives no per-headset resolution limits and no User-Agent format.
 * The size limits below are the decoders' published ceilings (XR2 Gen 1 and Gen 2, Apple M2,
 * desktop GPUs). H.264 stays at 4096 wide everywhere (level 5.2).
 * HEVC levels times 10 bound Core's conversions to 8K60 (61), 8K30 (60), or the unknown profile (51).
 *
 * An unrecognized User-Agent gets the conservative profile: H.264 and HEVC, no AV1, 5.7K.
 * The profile decides which originals the video JSON offers and what each HLS rung asks Core
 * for.
 */
export const DEOVR_DEVICE_PROFILES = Object.freeze({
  quest3: {
    name: 'Quest 3/3S',
    videoCodecs: ['h264', 'hevc', 'vp9', 'av1'],
    maxWidth: 8192,
    maxHeight: 8192,
    maxHevcLevel: 61,
  },
  quest2: {
    name: 'Quest 2',
    videoCodecs: ['h264', 'hevc', 'vp9'],
    maxWidth: 8192,
    maxHeight: 4096,
    maxHevcLevel: 60,
  },
  questpro: {
    name: 'Quest Pro',
    videoCodecs: ['h264', 'hevc', 'vp9'],
    maxWidth: 8192,
    maxHeight: 4096,
    maxHevcLevel: 60,
  },
  pico4: {
    name: 'Pico 4',
    videoCodecs: ['h264', 'hevc', 'vp9'],
    maxWidth: 8192,
    maxHeight: 4096,
    maxHevcLevel: 60,
  },
  visionos: {
    name: 'Vision Pro',
    videoCodecs: ['h264', 'hevc'],
    maxWidth: 8192,
    maxHeight: 8192,
    maxHevcLevel: 61,
  },
  windows: {
    name: 'Windows PC',
    videoCodecs: ['h264', 'hevc'],
    maxWidth: 8192,
    maxHeight: 8192,
    maxHevcLevel: 61,
  },
  unknown: {
    name: 'Unknown',
    videoCodecs: ['h264', 'hevc'],
    maxWidth: 5760,
    maxHeight: 5760,
    maxHevcLevel: 51,
  },
});

// What every headset decodes of H.264: level 5.2. Its limits are a long side of at most 4096
// (landscape or portrait), at most 36,864 macroblocks a frame (MaxFS: 16 x 16 pixel blocks, so a
// square stops at 3072 x 3072), and at most 2,073,600 macroblocks a second (MaxMBPS, so the frame
// shrinks as the frame rate rises: 4096 x 2160 at 60 fps is exactly at it, a square at 60 fps stops
// at 2960 x 2960). A frame past any limit is level 6, which no headset decodes.
export const DEOVR_H264_LEVEL_52 = Object.freeze({
  maxSide: 4096,
  maxMacroblocks: 36_864,
  maxMacroblocksPerSecond: 2_073_600,
});

const macroblocks = (width, height) => Math.ceil(width / 16) * Math.ceil(height / 16);

/**
 * Whether a frame (or a box a frame may fill) at a frame rate is within H.264 level 5.2. Without a
 * frame rate (0) only the frame limits are checked.
 */
export const fitsH264 = (width, height, fps = 0) => {
  const { maxSide, maxMacroblocks, maxMacroblocksPerSecond } = DEOVR_H264_LEVEL_52;
  const blocks = macroblocks(width, height);
  return (
    Math.max(width, height) <= maxSide &&
    blocks <= maxMacroblocks &&
    (!(fps > 0) || blocks * fps <= maxMacroblocksPerSecond)
  );
};

const even = (value) => Math.max(2, value - (value % 2));

/**
 * The largest picture of a width x height frame within H.264 level 5.2 at its frame rate and a
 * box: the frame rate is kept and the picture shrinks (VR smoothness matters more than size),
 * aspect kept, even sides, never larger than the frame. Null for a frame without a size.
 */
export function fitH264(
  width,
  height,
  { boxWidth = Infinity, boxHeight = Infinity, fps = 0 } = {}
) {
  if (!(width > 0 && height > 0)) return null;
  const { maxSide, maxMacroblocks, maxMacroblocksPerSecond } = DEOVR_H264_LEVEL_52;
  const blockBudget =
    fps > 0 ? Math.min(maxMacroblocks, maxMacroblocksPerSecond / fps) : maxMacroblocks;
  const long = Math.max(width, height);
  let scale = Math.min(
    1,
    maxSide / long,
    boxWidth / width,
    boxHeight / height,
    Math.sqrt((blockBudget * 256) / (width * height))
  );
  for (;;) {
    const fitted = {
      width: even(Math.floor(width * scale + 1e-9)),
      height: even(Math.floor(height * scale + 1e-9)),
    };
    if (fitsH264(fitted.width, fitted.height, fps)) return fitted;
    // Macroblocks round up, so a picture just at a limit can be a block over: take 2 pixels off
    // the long side and try again.
    scale = (Math.floor(long * scale + 1e-9) - 2) / long;
  }
}

/**
 * A frame rate from Core's rendition ("30000/1001", "59.94" or a number); 0 when it is unknown or
 * not a video frame rate. A rate past 240 fps is a stream timebase (FFprobe reports 90000/1 for
 * some variable frame rate files), not a frame rate.
 */
export function frameRateOf(value) {
  const text = String(value ?? '').trim();
  const fraction = text.match(/^(\d+(?:\.\d+)?)\s*\/\s*(\d+(?:\.\d+)?)$/);
  const rate = fraction ? Number(fraction[1]) / Number(fraction[2]) : Number(text);
  return Number.isFinite(rate) && rate > 0 && rate <= 240 ? rate : 0;
}

// The frame rate an H.264 picture is fitted for when the source's rate is not known for sure:
// 120 for VR and a one-eye picture of VR, 60 for a flat film. Core keeps the source frame rate, so
// fitting for a lower rate than frames really arrive at would give level 6 H.264; a high
// assumption costs only picture size, and only for sources without a usable rate.
export const DEOVR_UNKNOWN_FRAME_RATE = Object.freeze({ immersive: 120, mono: 120, flat: 60 });

// Constant frame rates a camera or an encoder produces. An average off these (45.25) is a
// variable frame rate file's average: its frames can arrive faster.
const STANDARD_FRAME_RATES = [
  24000 / 1001,
  24,
  25,
  30000 / 1001,
  30,
  48,
  50,
  60000 / 1001,
  60,
  72,
  90,
  100,
  120000 / 1001,
  120,
];
const isStandardFrameRate = (rate) =>
  STANDARD_FRAME_RATES.some((standard) => Math.abs(rate - standard) <= standard * 0.001);

/**
 * The frame rate an H.264 picture of a rendition is fitted for: never below the rate frames
 * really arrive at.
 * - Core recorded the nominal rate (`nominalFrameRate`, FFprobe r_frame_rate): the higher of it
 *   and the average (`frameRate`, avg_frame_rate). A nominal rate that is not a frame rate (a
 *   timebase) leaves the rate unknown.
 * - No nominal rate (inspected before it was recorded): the average, only when it is a standard
 *   constant rate; a variable frame rate file's average is not.
 * - Otherwise DEOVR_UNKNOWN_FRAME_RATE.
 */
export function frameRateFor(rendition, mode = 'immersive') {
  const unknown = DEOVR_UNKNOWN_FRAME_RATE[mode] || DEOVR_UNKNOWN_FRAME_RATE.immersive;
  const average = frameRateOf(rendition?.frameRate);
  if (String(rendition?.nominalFrameRate ?? '').trim()) {
    const nominal = frameRateOf(rendition.nominalFrameRate);
    return nominal ? Math.max(nominal, average) : unknown;
  }
  return average && isStandardFrameRate(average) ? average : unknown;
}

/**
 * The frame rate a direct H.264 original is checked at. No Core frame
 * rate cap stands behind a direct file, so a rendition without a recorded nominal rate (inspected
 * before it was recorded) is held to the unknown rate, whatever its average says: a variable
 * frame rate file can average 30 fps and run at 90. A recorded nominal rate is used as the HLS
 * ladder uses it (frameRateFor). The nominal rate backfill records it for older inspections.
 */
export function directFrameRateFor(rendition, mode = 'immersive') {
  if (String(rendition?.nominalFrameRate ?? '').trim()) return frameRateFor(rendition, mode);
  return DEOVR_UNKNOWN_FRAME_RATE[mode] || DEOVR_UNKNOWN_FRAME_RATE.immersive;
}

// The bitrates a rung may be sealed with: what the HLS route accepts and an encoder can be asked
// for. libx264 takes its bitrate in whole kbit/s, so 1000 bit/s is the smallest that encodes; up
// to the gateway's 200 Mbps ceiling.
export const DEOVR_BITRATE_RANGE = Object.freeze({ min: 1000, max: 200_000_000 });

/**
 * A bitrate limit from a headset profile or a request: a whole number of bits a second within
 * DEOVR_BITRATE_RANGE, so a sealed rung is always one the HLS route serves and the encoder can
 * meet. A limit below 1 Mbps is kept as asked down to 1000 bit/s; a smaller positive value (999,
 * 0.5) is raised to 1000, never unlimited. Anything that is not a positive number is no limit
 * (Infinity: the 80 Mbps default applies).
 */
export const bitrateLimit = (value) => {
  const number = Number(value);
  if (!Number.isFinite(number) || number <= 0) return Infinity;
  return Math.min(Math.max(Math.floor(number), DEOVR_BITRATE_RANGE.min), DEOVR_BITRATE_RANGE.max);
};

// The bitrate every HLS rung asks Core for at most (sealed in its grant). A source above it is
// converted, so it is never a copy rung.
export const DEOVR_HLS_MAX_BITRATE = 80_000_000;

// First match wins: the 3S before the 3, Pro before 2.
const DEVICE_PATTERNS = [
  ['quest3', /quest\s*3s?\b|eureka|panther/i],
  ['questpro', /quest\s*pro|seacliff/i],
  ['quest2', /quest\s*2|hollywood/i],
  ['pico4', /pico\s*4|a8150|a8110/i],
  ['visionos', /vision\s*pro|visionos|apple\s*vision/i],
  ['windows', /windows nt|win64/i],
];

/** The profile key for a User-Agent. */
export function deovrDeviceKey(userAgent) {
  const value = String(userAgent || '');
  return DEVICE_PATTERNS.find(([, pattern]) => pattern.test(value))?.[0] || 'unknown';
}

/** The profile for a key (from deovrDeviceKey or a URL), the unknown one otherwise. */
export function deovrDeviceProfile(key) {
  return DEOVR_DEVICE_PROFILES[key] || DEOVR_DEVICE_PROFILES.unknown;
}

const LIMIT_DEVICES = ['quest3', 'quest2', 'windows', 'visionos'];

/** The first profile a client's measured limits cover; 'unknown' when none. */
export function headsetDeviceForLimits({ maxWidth, maxHeight, videoCodecs, maxHevcLevel } = {}) {
  const codecs = Array.isArray(videoCodecs) ? videoCodecs : [];
  return (
    LIMIT_DEVICES.find((key) => {
      const profile = DEOVR_DEVICE_PROFILES[key];
      return (
        profile.videoCodecs.every((codec) => codecs.includes(codec)) &&
        profile.maxWidth <= maxWidth &&
        profile.maxHeight <= maxHeight &&
        (!maxHevcLevel || profile.maxHevcLevel <= maxHevcLevel)
      );
    }) || 'unknown'
  );
}
