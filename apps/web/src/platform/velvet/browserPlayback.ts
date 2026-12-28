import type { PlaybackPlanRequest } from './canonicalScenesSdk';
import { presentationPosture } from './canonicalPlaybackSelection';
import { randomUUID } from '../../utils/randomUUID';

/** The rendition and presentation fields the direct-play probe reads. */
export interface PlaybackProbeSource {
  rendition: {
    id: string;
    videoCodec: string;
    videoProfile?: string;
    videoLevel?: string;
    bitDepth?: number;
    width: number;
    height: number;
    frameRate?: string;
    bitrate?: number;
    hdrFormat?: string;
    dolbyVision?: { profile: number; level?: number; compatibility?: number };
    /** "420", "422", "444" or "400" from inspection. */
    chromaSubsampling?: string;
    /** Inspected color properties in FFprobe's names. */
    colour?: { primaries?: string; transfer?: string; matrix?: string; range?: string };
  };
  presentation: { kind: string; projection: string; stereoLayout?: string };
}

/**
 * What the browser says about decoding one source as it is. `smooth` comes
 * only from an exact codec string; an approximate string can prove a source
 * unplayable, never playable, so its positive answer is `unknown`.
 */
export type DirectPlayVerdict = 'smooth' | 'not_smooth' | 'unsupported' | 'unknown';

/** Whether the browser decodes the source's HDR (it tone-maps for an SDR display). */
export type HdrSupport = 'supported' | 'unsupported' | 'unknown';

/**
 * Why the player re-asks. `decode_error` and `stalled` (data buffered, no
 * frame decoded) are decoder failures the server remembers for the device;
 * `hdr_display` ("colors look wrong") is remembered for the device and HDR
 * format; `no_first_frame` (a slow start) and `not_smooth` (the viewer cannot
 * show the frame) change only this session.
 */
export type DirectPlayFailureReason =
  | 'decode_error'
  | 'stalled'
  | 'stalled_unverified'
  | 'no_first_frame'
  | 'not_smooth'
  | 'hdr_display';

// Chromium tone-maps HDR video for SDR displays reliably from 125 (the AMD
// 10-bit, Dolby Vision, Windows HDR, NVIDIA and Intel HDR10 MPO fixes landed
// in 119 to 125); Safari and every iOS browser (WebKit) use the system's EDR.
const HDR_TONE_MAPPING_CHROMIUM = 125;

/**
 * Whether this browser is known to show HDR video correctly on an SDR
 * display (by tone-mapping it itself). Elsewhere (Firefox, unknown browsers)
 * an HDR source whose display support is not proven is tone-mapped by the
 * server instead.
 */
export function browserToneMapsHdr(): boolean {
  if (typeof navigator === 'undefined') return false;
  const agent = navigator.userAgent || '';
  if (/\b(iPhone|iPad|iPod)\b/.test(agent)) return true;
  const brands = (
    navigator as Navigator & {
      userAgentData?: { brands?: Array<{ brand: string; version: string }> };
    }
  ).userAgentData?.brands;
  const chromiumBrand = brands?.find((entry) => entry.brand === 'Chromium');
  if (chromiumBrand) return Number.parseInt(chromiumBrand.version, 10) >= HDR_TONE_MAPPING_CHROMIUM;
  const chromium = agent.match(/\b(?:Chrome|Chromium)\/(\d+)/);
  if (chromium) return Number(chromium[1]) >= HDR_TONE_MAPPING_CHROMIUM;
  if (/Firefox\/|FxiOS/.test(agent)) return false;
  return /AppleWebKit\//.test(agent) && /Version\/\d+[.\d]* .*Safari\//.test(agent);
}

const displayIsHdr = (): boolean => {
  try {
    return (
      typeof window.matchMedia === 'function' && window.matchMedia('(dynamic-range: high)').matches
    );
  } catch {
    return false;
  }
};

// ISO/IEC 23091-2 code points for FFprobe's color property names.
const COLOUR_PRIMARIES: Record<string, number> = {
  bt709: 1,
  bt470m: 4,
  bt470bg: 5,
  smpte170m: 6,
  smpte240m: 7,
  film: 8,
  bt2020: 9,
  smpte428: 10,
  smpte431: 11,
  smpte432: 12,
  jedec_p22: 22,
  ebu3213: 22,
};
const COLOUR_TRANSFER: Record<string, number> = {
  bt709: 1,
  gamma22: 4,
  gamma28: 5,
  smpte170m: 6,
  smpte240m: 7,
  linear: 8,
  log100: 9,
  log316: 10,
  'iec61966-2-4': 11,
  bt1361e: 12,
  'iec61966-2-1': 13,
  'bt2020-10': 14,
  'bt2020-12': 15,
  smpte2084: 16,
  smpte428: 17,
  'arib-std-b67': 18,
};
const COLOUR_MATRIX: Record<string, number> = {
  gbr: 0,
  bt709: 1,
  fcc: 4,
  bt470bg: 5,
  smpte170m: 6,
  smpte240m: 7,
  ycgco: 8,
  bt2020nc: 9,
  bt2020c: 10,
  smpte2085: 11,
  'chroma-derived-nc': 12,
  'chroma-derived-c': 13,
  ictcp: 14,
};
const COLOUR_RANGE: Record<string, number> = { tv: 0, pc: 1 };

/**
 * The optional color fields of a VP9 or AV1 string (primaries, transfer,
 * matrix, full range), exact when inspection gave all four. Without them the
 * fields follow the HDR format (BT.709 for SDR, BT.2020 with PQ or HLG,
 * limited range) and the string is approximate.
 */
const colourFields = (
  rendition: PlaybackProbeSource['rendition']
): { primaries: number; transfer: number; matrix: number; fullRange: number; exact: boolean } => {
  const colour = rendition.colour ?? {};
  const primaries = COLOUR_PRIMARIES[normalized(colour.primaries)];
  const transfer = COLOUR_TRANSFER[normalized(colour.transfer)];
  const matrix = COLOUR_MATRIX[normalized(colour.matrix)];
  const fullRange = COLOUR_RANGE[normalized(colour.range)];
  if (
    primaries !== undefined &&
    transfer !== undefined &&
    matrix !== undefined &&
    fullRange !== undefined
  ) {
    return { primaries, transfer, matrix, fullRange, exact: true };
  }
  switch (normalized(rendition.hdrFormat)) {
    case 'hdr10':
    case 'dolby_vision':
      return { primaries: 9, transfer: 16, matrix: 9, fullRange: 0, exact: false };
    case 'hlg':
      return { primaries: 9, transfer: 18, matrix: 9, fullRange: 0, exact: false };
    default:
      return { primaries: 1, transfer: 1, matrix: 1, fullRange: 0, exact: false };
  }
};

interface DirectPlayProbe {
  verdict: DirectPlayVerdict;
  hdr: HdrSupport;
}

interface CodecDescriptor {
  codec: string;
  /** Every field of the string came from inspection, so a positive answer holds. */
  exact: boolean;
}

// Conversions stay inside the H.264 box unless the browser supports HEVC level 5.1 or higher.
const CONVERSION_MAX_WIDTH = 4096;
const CONVERSION_MAX_HEIGHT = 2160;
const BROWSER_H264_LEVEL = 52;
// Probe the HEVC Main tier from highest to lowest (general_level_idc is 30 times the level).
const BROWSER_HEVC_LEVELS: ReadonlyArray<readonly [number, string]> = [
  [61, 'video/mp4; codecs="hvc1.1.6.L183.B0"'],
  [51, 'video/mp4; codecs="hvc1.1.6.L153.B0"'],
  [41, 'video/mp4; codecs="hvc1.1.6.L123.B0"'],
  [31, 'video/mp4; codecs="hvc1.1.6.L93.B0"'],
];
// With HEVC the server's level fit bounds a conversion (H.264 still stops at 5.2).
const HEVC_CONVERSION_MAX = 8192;
const MAX_FRAME = 32768;
const INSTALLATION_KEY = 'velvet.playback.installationId';

const supportsCodec = (mime: string): boolean => {
  if (typeof document === 'undefined') return false;
  return document.createElement('video').canPlayType(mime) !== '';
};

const baseVideoCodecs = (maxHevcLevel: number): string[] => {
  const videoCodecs = ['h264'];
  if (maxHevcLevel > 0) videoCodecs.push('hevc');
  if (supportsCodec('video/mp4; codecs="av01.0.05M.08"')) videoCodecs.push('av1');
  if (supportsCodec('video/webm; codecs="vp9"')) videoCodecs.push('vp9');
  return videoCodecs;
};

const browserHevcLevel = (): number => {
  for (const [level, mime] of BROWSER_HEVC_LEVELS) if (supportsCodec(mime)) return level;
  return 0;
};

// The largest frame each probed HEVC level holds (its MaxLumaPs), asked as a decode at 30 fps.
const HEVC_LEVEL_FRAMES: Readonly<
  Record<number, { width: number; height: number; bitrate: number }>
> = {
  61: { width: 8192, height: 4320, bitrate: 60_000_000 },
  51: { width: 4096, height: 2176, bitrate: 25_000_000 },
  41: { width: 2048, height: 1080, bitrate: 12_000_000 },
  31: { width: 1280, height: 720, bitrate: 6_000_000 },
};
const HEVC_LEVEL_PIXELS = (level: number) =>
  HEVC_LEVEL_FRAMES[level].width * HEVC_LEVEL_FRAMES[level].height;
const FOUR_K_PIXELS = CONVERSION_MAX_WIDTH * CONVERSION_MAX_HEIGHT;

let hevcLevelProbe: Promise<number> | null = null;

/**
 * The highest HEVC Main-tier level this browser decodes, asked once per page. canPlayType
 * answers for the codec, not the frame: a decoder that tops out at 4K says yes to level 6.1.
 * MediaCapabilities is asked for each level's largest frame; a level above 5.1 also needs a
 * smooth, power-efficient (hardware) answer, since software HEVC at 8K is never smooth in a
 * browser.
 * Without an answer the level canPlayType names stands.
 */
export function probeHevcDecodeLevel(): Promise<number> {
  hevcLevelProbe ??= (async () => {
    const capabilities = decodingCapabilities();
    for (const [level, mime] of BROWSER_HEVC_LEVELS) {
      if (!supportsCodec(mime) || mseAnswer(mime) === false) continue;
      if (!capabilities) return level;
      const frame = HEVC_LEVEL_FRAMES[level];
      try {
        const info = await capabilities.decodingInfo({
          type: mediaSourceType() ? 'media-source' : 'file',
          video: { contentType: mime, ...frame, framerate: 30 },
        });
        if (!info || typeof info.supported !== 'boolean') return level;
        const largeFrameReady =
          level <= 51 || (info.smooth !== false && info.powerEfficient !== false);
        if (info.supported && largeFrameReady) return level;
      } catch {
        // A browser that cannot answer keeps canPlayType's level.
        return level;
      }
    }
    return 0;
  })();
  return hevcLevelProbe;
}

/**
 * The HEVC level below the one a failed frame needed: the highest probed level whose largest
 * frame is smaller than it, or 0 when none is.
 */
export function hevcLevelBelow(width: number, height: number): number {
  const pixels = Math.max(width, 0) * Math.max(height, 0);
  for (const [level] of BROWSER_HEVC_LEVELS) if (HEVC_LEVEL_PIXELS(level) < pixels) return level;
  return 0;
}

export function parseFrameRate(value?: string): number {
  if (!value) return 0;
  const [numerator, denominator] = value.split('/').map(Number);
  const rate = denominator === undefined ? numerator : numerator / denominator;
  return Number.isFinite(rate) && rate > 0 ? rate : 0;
}

const normalized = (value?: string) => (value ?? '').trim().toLowerCase();
const parsedLevel = (value?: string): number | undefined => {
  const level = Number.parseInt((value ?? '').trim(), 10);
  return Number.isFinite(level) && level > 0 ? level : undefined;
};
const hex2 = (value: number) => value.toString(16).padStart(2, '0');
const two = (value: number) => String(value).padStart(2, '0');

/**
 * The smallest level whose picture-size limit holds the frame, so an
 * estimate never describes a harder decoder than the file needs.
 */
const minimalLevel = (pixels: number, levels: Array<[number, number]>): number | undefined =>
  levels.find(([limit]) => pixels <= limit)?.[1];

// Older codecs the server can put into its MP4 pieces, where the browser's answer holds: WebKit says
// yes and plays them, Chromium says no. MPEG-4 Part 2 (DivX, Xvid) is not among them: WebKit says yes
// to its Advanced Simple Profile too, which most such files have, and cannot play it.
const OLDER_CODEC_STRINGS: Readonly<Record<string, string>> = {
  mpeg1video: 'mp4v.6a',
  mpeg2video: 'mp4v.61',
  mjpeg: 'mp4v.6c',
};
// The codecs videoCodecDescriptor builds a string for. They are tried as they are even when the
// browser cannot say, or the file's size or level is unknown.
const CURRENT_CODECS = new Set('h264 avc avc1 hevc h265 hvc1 hev1 av1 av01 vp9 vp09'.split(' '));

/**
 * Whether the browser may be sent this codec as it is. Any but the current ones needs its yes, for
 * MP4 pieces: VP8, which browsers play only in WebM, and codecs there is no such question for (WMV,
 * VC-1, ProRes, DV, H.263) are converted at once. That includes a MOV or MP4 original of those, which
 * the server could send untouched: the claim is for the codec, whatever file it is in.
 */
const mayPlayAsIs = (codec: string): boolean => {
  if (!codec || CURRENT_CODECS.has(codec)) return true;
  const older = OLDER_CODEC_STRINGS[codec];
  return older !== undefined && supportsCodec(`video/mp4; codecs="${older}"`);
};

/**
 * The RFC 6381 codec string for a rendition, from the inspected profile,
 * level and bit depth. A field inspection cannot give (HEVC and AV1 tier,
 * HEVC constraint flags, a missing level or bit depth) is filled with the
 * easier choice and the string is marked approximate.
 */
export function videoCodecDescriptor(
  rendition: PlaybackProbeSource['rendition']
): CodecDescriptor | null {
  const pixels = Math.max(rendition.width, 0) * Math.max(rendition.height, 0);
  const bitDepth = rendition.bitDepth && rendition.bitDepth > 0 ? rendition.bitDepth : undefined;
  const profile = normalized(rendition.videoProfile);
  const level = parsedLevel(rendition.videoLevel);
  switch (normalized(rendition.videoCodec)) {
    case 'h264':
    case 'avc':
    case 'avc1': {
      const profiles: Record<string, [number, number]> = {
        'constrained baseline': [0x42, 0x40],
        baseline: [0x42, 0x00],
        main: [0x4d, 0x00],
        extended: [0x58, 0x00],
        high: [0x64, 0x00],
        'high 10': [0x6e, 0x00],
        'high 4:2:2': [0x7a, 0x00],
        'high 4:4:4 predictive': [0xf4, 0x00],
      };
      const known = profiles[profile];
      const [profileIdc, constraints] = known ?? ((bitDepth ?? 8) > 8 ? [0x6e, 0] : [0x64, 0]);
      const estimated = minimalLevel(pixels, [
        [414_720, 30],
        [983_040, 31],
        [2_097_152, 40],
        [5_652_480, 50],
        [9_437_184, 51],
        [35_651_584, 60],
      ]);
      const value = level ?? estimated;
      if (value === undefined) return null;
      // Constraint flags 00 claim none, the hardest stream of the profile.
      return {
        codec: `avc1.${hex2(profileIdc)}${hex2(constraints)}${hex2(value)}`,
        exact: Boolean(known) && level !== undefined,
      };
    }
    case 'hevc':
    case 'h265':
    case 'hvc1':
    case 'hev1': {
      const profiles: Record<string, [number, string]> = {
        main: [1, '6'],
        'main 10': [2, '4'],
        'main still picture': [3, '8'],
        rext: [4, '10'],
      };
      const [profileIdc, compatibility] =
        profiles[profile] ?? ((bitDepth ?? 8) > 8 ? [2, '4'] : [1, '6']);
      const estimated = minimalLevel(pixels, [
        [983_040, 93],
        [2_228_224, 120],
        [8_912_896, 150],
        [35_651_584, 180],
      ]);
      const value = level ?? estimated;
      if (value === undefined) return null;
      // FFprobe gives neither tier nor constraint flags: Main tier with
      // progressive, frame-only constraints is the easier reading.
      return { codec: `hvc1.${profileIdc}.${compatibility}.L${value}.B0`, exact: false };
    }
    case 'av1':
    case 'av01': {
      const profiles: Record<string, number> = { main: 0, high: 1, professional: 2 };
      const profileNumber = profiles[profile] ?? 0;
      const estimated = minimalLevel(pixels, [
        [2_228_224, 8],
        [8_912_896, 12],
        [35_651_584, 16],
      ]);
      const value = level !== undefined && level < 32 ? level : estimated;
      if (value === undefined) return null;
      const chromaFields: Record<string, string> = {
        '420': '0.110',
        '422': '0.100',
        '444': '0.000',
        '400': '1.110',
      };
      const chroma = chromaFields[rendition.chromaSubsampling ?? ''] ?? '0.110';
      const colour = colourFields(rendition);
      // FFprobe gives no AV1 tier: Main is the easier reading.
      return {
        codec: `av01.${profileNumber}.${two(value)}M.${two(bitDepth ?? 8)}.${chroma}.${two(colour.primaries)}.${two(colour.transfer)}.${two(colour.matrix)}.${colour.fullRange}`,
        exact: false,
      };
    }
    case 'vp9':
    case 'vp09': {
      const named = profile.match(/^(?:profile\s*)?([0-3])$/);
      const profileNumber = named ? Number(named[1]) : (bitDepth ?? 8) > 8 ? 2 : 0;
      const estimated = minimalLevel(pixels, [
        [2_228_224, 40],
        [8_912_896, 50],
        [35_651_584, 60],
      ]);
      const value = level ?? estimated;
      if (value === undefined) return null;
      // Profiles 1 and 3 carry 4:2:2 or 4:4:4; an unknown chroma reads as
      // 4:2:0 (the easier decoder) and leaves the string approximate.
      const chromaFields: Record<string, string> = { '420': '01', '422': '02', '444': '03' };
      const chroma = chromaFields[rendition.chromaSubsampling ?? ''];
      const colour = colourFields(rendition);
      return {
        codec: `vp09.${two(profileNumber)}.${two(value)}.${two(bitDepth ?? 8)}.${chroma ?? '01'}.${two(colour.primaries)}.${two(colour.transfer)}.${two(colour.matrix)}.${two(colour.fullRange)}`,
        exact:
          Boolean(named) &&
          level !== undefined &&
          bitDepth !== undefined &&
          chroma !== undefined &&
          colour.exact,
      };
    }
    default: {
      const codec = OLDER_CODEC_STRINGS[normalized(rendition.videoCodec)];
      return codec ? { codec, exact: false } : null;
    }
  }
}

/** The codec string for a rendition (see videoCodecDescriptor). */
export function videoCodecString(rendition: PlaybackProbeSource['rendition']): string | null {
  return videoCodecDescriptor(rendition)?.codec ?? null;
}

// The Dolby Vision profiles a browser codec string names (single layer).
const DOLBY_VISION_FOURCC: Record<number, string> = { 5: 'dvh1', 8: 'dvh1', 9: 'dva1', 10: 'dav1' };

/** The Dolby Vision codec string for a profile the browser can test. */
export function dolbyVisionCodecString(
  dolbyVision?: PlaybackProbeSource['rendition']['dolbyVision']
): string | null {
  if (!dolbyVision || dolbyVision.level === undefined) return null;
  const code = DOLBY_VISION_FOURCC[dolbyVision.profile];
  return code ? `${code}.${two(dolbyVision.profile)}.${two(dolbyVision.level)}` : null;
}

let textureSize: number | null | undefined;

/**
 * The largest texture this device's WebGL can upload, read once. The VR
 * viewer projects the whole decoded frame from one texture, so this is its
 * real frame limit (often 8192 or 16384). A failed read is unknown (null),
 * never "no limit".
 */
export function webglMaxTextureSize(): number | null {
  if (textureSize !== undefined) return textureSize;
  textureSize = null;
  try {
    if (typeof document === 'undefined') return textureSize;
    const canvas = document.createElement('canvas');
    const gl = (canvas.getContext('webgl2') ??
      canvas.getContext('webgl')) as WebGLRenderingContext | null;
    if (!gl) return textureSize;
    const size = Number(gl.getParameter(gl.MAX_TEXTURE_SIZE));
    gl.getExtension('WEBGL_lose_context')?.loseContext();
    textureSize = Number.isFinite(size) && size > 0 ? size : null;
  } catch {
    textureSize = null;
  }
  return textureSize;
}

let memoryInstallationId: string | undefined;

/**
 * A random id for this browser, so the server remembers a direct-play failure
 * for this device only. It is not a hardware identifier; the server binds it
 * to the signed-in account.
 */
export function playbackInstallationId(): string | undefined {
  try {
    const stored = window.localStorage.getItem(INSTALLATION_KEY);
    if (stored && /^[0-9a-f-]{36}$/.test(stored)) return stored;
    const created = randomUUID();
    window.localStorage.setItem(INSTALLATION_KEY, created);
    return created;
  } catch {
    try {
      memoryInstallationId ??= randomUUID();
      return memoryInstallationId;
    } catch {
      return undefined;
    }
  }
}

const probes = new Map<string, Promise<DirectPlayProbe>>();

export function resetBrowserPlaybackProbesForTest(): void {
  probes.clear();
  hdrFormatsProbe = null;
  hevcLevelProbe = null;
  textureSize = undefined;
  memoryInstallationId = undefined;
}

const mediaSourceType = (): { isTypeSupported?: (type: string) => boolean } | undefined => {
  const scope = globalThis as unknown as {
    MediaSource?: { isTypeSupported?: (type: string) => boolean };
    ManagedMediaSource?: { isTypeSupported?: (type: string) => boolean };
  };
  return scope.ManagedMediaSource ?? scope.MediaSource;
};

const mseAnswer = (contentType: string): boolean | undefined => {
  const mediaSource = mediaSourceType();
  try {
    if (typeof mediaSource?.isTypeSupported === 'function') {
      return mediaSource.isTypeSupported(contentType);
    }
  } catch {
    return undefined;
  }
  return undefined;
};

// Surround audio the server copies when listed: its codec name and the MP4 codec string browsers answer for.
const SURROUND_AUDIO: ReadonlyArray<readonly [string, string]> = [
  ['ac3', 'ac-3'],
  ['eac3', 'ec-3'],
];

/**
 * Audio codecs this browser plays as copied: AAC always, Opus, and AC-3 or
 * E-AC-3 when the element (direct files and native HLS) and, where it exists,
 * MSE (hls.js) both play them. Elsewhere they convert to AAC.
 */
export const browserAudioCodecs = (): string[] => {
  const audioCodecs = ['aac'];
  if (supportsCodec('video/webm; codecs="opus"')) audioCodecs.push('opus');
  const mediaSource = mediaSourceType();
  // MSE that cannot answer may still carry the stream, so it is a no.
  const mseSays = (contentType: string): boolean => {
    if (typeof mediaSource?.isTypeSupported !== 'function') return true;
    try {
      return mediaSource.isTypeSupported(contentType);
    } catch {
      return false;
    }
  };
  for (const [name, codec] of SURROUND_AUDIO) {
    const contentType = `audio/mp4; codecs="${codec}"`;
    if (supportsCodec(contentType) && mseSays(contentType)) audioCodecs.push(name);
  }
  return audioCodecs;
};

const decodingCapabilities = (): MediaCapabilities | undefined => {
  const capabilities = typeof navigator === 'undefined' ? undefined : navigator.mediaCapabilities;
  return capabilities && typeof capabilities.decodingInfo === 'function' ? capabilities : undefined;
};

type HdrConfiguration = Pick<
  VideoConfiguration,
  'transferFunction' | 'colorGamut' | 'hdrMetadataType'
>;

const HDR_CONFIGURATIONS: Record<string, HdrConfiguration> = {
  hdr10: { transferFunction: 'pq', colorGamut: 'rec2020', hdrMetadataType: 'smpteSt2086' },
  hlg: { transferFunction: 'hlg', colorGamut: 'rec2020' },
};

async function hdrAnswer(
  capabilities: MediaCapabilities,
  type: MediaDecodingType,
  video: VideoConfiguration,
  hdr: HdrConfiguration
): Promise<HdrSupport> {
  try {
    // An HDR configuration the browser decodes but not smoothly does not count.
    const info = await capabilities.decodingInfo({ type, video: { ...video, ...hdr } });
    return info.supported && info.smooth ? 'supported' : 'unsupported';
  } catch {
    // An older browser rejects HDR fields it does not know: unknown, try direct.
    return 'unknown';
  }
}

/** Whether the browser decodes the source's HDR as is (it tone-maps for SDR itself); the server owns base layers. */
async function probeHdr(
  rendition: PlaybackProbeSource['rendition'],
  capabilities: MediaCapabilities | undefined,
  type: MediaDecodingType,
  video: VideoConfiguration
): Promise<HdrSupport> {
  const format = normalized(rendition.hdrFormat);
  if (!format || format === 'sdr') return 'supported';
  if (!capabilities) return 'unknown';
  if (format !== 'dolby_vision') {
    const configuration = HDR_CONFIGURATIONS[format];
    return configuration ? hdrAnswer(capabilities, type, video, configuration) : 'unknown';
  }
  const dolbyVision = rendition.dolbyVision;
  if (!dolbyVision) return 'unknown';
  // Dual-layer profile 7 is never offered as is; the server sends its HDR10 base layer or tone-maps.
  if (dolbyVision.profile === 7) return 'unsupported';
  const dvCodec = dolbyVisionCodecString(dolbyVision);
  // A profile no browser codec string names (7, dual layer) cannot play as
  // Dolby Vision; only a missing level leaves the answer unknown.
  const nameable = DOLBY_VISION_FOURCC[dolbyVision.profile] !== undefined;
  const dvAnswer: HdrSupport = dvCodec
    ? await hdrAnswer(
        capabilities,
        type,
        { ...video, contentType: `video/mp4; codecs="${dvCodec}"` },
        HDR_CONFIGURATIONS.hdr10
      )
    : nameable
      ? 'unknown'
      : 'unsupported';
  return dvAnswer;
}

// Each HDR format probed once per page, at 4K30, as the codec strings a server sends it.
const HDR_FORMAT_PROBES: Record<string, { codecs: string[]; hdr: HdrConfiguration }> = {
  hdr10: { codecs: ['hvc1.2.4.L153.B0', 'av01.0.13M.10'], hdr: HDR_CONFIGURATIONS.hdr10 },
  hlg: { codecs: ['hvc1.2.4.L153.B0', 'av01.0.13M.10'], hdr: HDR_CONFIGURATIONS.hlg },
  dolby_vision_5: { codecs: ['dvh1.05.06'], hdr: HDR_CONFIGURATIONS.hdr10 },
  dolby_vision_8: { codecs: ['dvh1.08.06'], hdr: HDR_CONFIGURATIONS.hdr10 },
  dolby_vision_10: { codecs: ['dav1.10.06'], hdr: HDR_CONFIGURATIONS.hdr10 },
};

// The HEVC Main10 HDR10 decode a Main10 re-encode needs; not an hdrFormats value.
const HEVC_HDR_PROBE = { codecs: ['hvc1.2.4.L153.B0'], hdr: HDR_CONFIGURATIONS.hdr10 };
const HEVC_HDR_KEY = 'hevc_hdr';

let hdrFormatsProbe: Promise<Record<string, HdrSupport>> | null = null;

/** What the browser answers for each HDR format; asked once per page. */
export function probeHdrFormats(): Promise<Record<string, HdrSupport>> {
  hdrFormatsProbe ??= (async () => {
    const capabilities = decodingCapabilities();
    const answers: Record<string, HdrSupport> = {};
    const type: MediaDecodingType = mediaSourceType() ? 'media-source' : 'file';
    await Promise.all(
      Object.entries({ ...HDR_FORMAT_PROBES, [HEVC_HDR_KEY]: HEVC_HDR_PROBE }).map(
        async ([format, probe]) => {
          if (!capabilities) {
            answers[format] = 'unknown';
            return;
          }
          const results = await Promise.all(
            probe.codecs.map((codec) =>
              hdrAnswer(
                capabilities,
                type,
                {
                  contentType: `video/mp4; codecs="${codec}"`,
                  width: 3840,
                  height: 2160,
                  bitrate: 40_000_000,
                  framerate: 30,
                },
                probe.hdr
              )
            )
          );
          answers[format] = results.includes('supported')
            ? 'supported'
            : results.includes('unknown')
              ? 'unknown'
              : 'unsupported';
        }
      )
    );
    return answers;
  })();
  return hdrFormatsProbe;
}

/** The hdrFormats value a rendition plays as when sent as is; null for SDR or unknown profiles. */
export function sourceHdrKey(rendition: PlaybackProbeSource['rendition']): string | null {
  const format = normalized(rendition.hdrFormat);
  if (!format || format === 'sdr') return null;
  if (format !== 'dolby_vision') return format;
  const profile = rendition.dolbyVision?.profile;
  return profile && profile > 0 ? `dolby_vision_${profile}` : null;
}

async function runProbe(source: PlaybackProbeSource): Promise<DirectPlayProbe> {
  const { rendition } = source;
  if (!mayPlayAsIs(normalized(rendition.videoCodec)))
    return { verdict: 'unsupported', hdr: 'unknown' };
  const descriptor = videoCodecDescriptor(rendition);
  if (!descriptor || rendition.width < 1 || rendition.height < 1) {
    return { verdict: 'unknown', hdr: 'unknown' };
  }
  const contentType = `video/mp4; codecs="${descriptor.codec}"`;
  const mseSupported = mseAnswer(contentType);
  // An approximate string describes an easier decoder, so a "no" holds.
  if (mseSupported === false) return { verdict: 'unsupported', hdr: 'unknown' };
  const capabilities = decodingCapabilities();
  // Unknown means try direct; the player re-asks if it fails.
  if (!capabilities) return { verdict: 'unknown', hdr: 'unknown' };
  const type: MediaDecodingType = mseSupported === undefined ? 'file' : 'media-source';
  const frameRate = parseFrameRate(rendition.frameRate);
  const video: VideoConfiguration = {
    contentType,
    width: rendition.width,
    height: rendition.height,
    bitrate: rendition.bitrate && rendition.bitrate > 0 ? rendition.bitrate : 20_000_000,
    framerate: frameRate > 0 ? frameRate : 30,
  };
  let verdict: DirectPlayVerdict;
  try {
    const info = await capabilities.decodingInfo({ type, video });
    if (!info.supported) verdict = 'unsupported';
    else if (!info.smooth) verdict = 'not_smooth';
    else verdict = descriptor.exact ? 'smooth' : 'unknown';
  } catch {
    verdict = 'unknown';
  }
  if (verdict === 'unsupported' || verdict === 'not_smooth') return { verdict, hdr: 'unknown' };
  return { verdict, hdr: await probeHdr(rendition, capabilities, type, video) };
}

/** Probes one source once; repeated asks reuse the answer. */
export function probeDirectPlay(source: PlaybackProbeSource): Promise<DirectPlayProbe> {
  const { rendition } = source;
  const key = JSON.stringify([
    rendition.id,
    rendition.videoCodec,
    rendition.videoProfile ?? '',
    rendition.videoLevel ?? '',
    rendition.bitDepth ?? 0,
    rendition.width,
    rendition.height,
    rendition.frameRate ?? '',
    rendition.bitrate ?? 0,
    rendition.hdrFormat ?? '',
    rendition.dolbyVision ?? null,
    rendition.chromaSubsampling ?? '',
    rendition.colour ?? null,
  ]);
  let probe = probes.get(key);
  if (!probe) {
    probe = runProbe(source);
    probes.set(key, probe);
  }
  return probe;
}

interface BrowserPlaybackOptions {
  source?: PlaybackProbeSource;
  probe?: DirectPlayProbe;
  directPlayFailed?: DirectPlayFailureReason;
  /**
   * The decoder failed on the frame, though the reason does not say so (it is not to be remembered
   * for the device): the new request has the limits of a `decode_error`.
   */
  decoderFailed?: boolean;
  /** The rendition that failed; defaults to the source's, then the request's. */
  failedRenditionId?: string;
  /** Where the viewer starts (resume, restart or seek), in ms; a transcode starts there. */
  startPositionMs?: number;
  /** A buffering report or step-up ask about the session playing now. */
  network?: PlaybackPlanRequest['network'];
  /** The source audio stream the viewer picked; the file's first when absent or 0. */
  audioStreamIndex?: number;
  /** Per-format HDR answers (probeHdrFormats); the request lists what this browser presents. */
  hdrAnswers?: Record<string, HdrSupport>;
  /** The HEVC level this browser decodes (probeHevcDecodeLevel); canPlayType's when absent. */
  hevcLevel?: number;
  /**
   * The viewer's "Play at lower quality" after a failed decode: an HEVC level (51, 41 or 31)
   * whose frame bounds every codec, copies included, for this session.
   */
  decodeCeiling?: number;
}

// A re-ask after these failures never asks for a Main10 re-encode of what just failed to decode.
// `unsupported` is not one: it is the exact-source probe, and the browser may still decode Main10 smaller.
const DECODE_FAILURES: ReadonlySet<string> = new Set(['decode_error', 'no_first_frame']);

// After these the decoder failed on the frame it was sent: the re-ask claims no HEVC level that
// holds that frame, and a frame above 4K converts inside the 4K box. A slow start (no first
// frame) counts only above 4K, where the frame itself is the likeliest cause.
const FRAME_FAILURES: ReadonlySet<string> = new Set(['decode_error', 'stalled']);
const LARGE_FRAME_FAILURES: ReadonlySet<string> = new Set(['no_first_frame']);

// The frame and H.264 level that bound each decode ceiling.
const DECODE_CEILING_BOXES: Readonly<
  Record<number, { width: number; height: number; h264: number }>
> = {
  51: { width: CONVERSION_MAX_WIDTH, height: CONVERSION_MAX_HEIGHT, h264: BROWSER_H264_LEVEL },
  41: { width: 1920, height: 1080, h264: 41 },
  31: { width: 1280, height: 720, h264: 31 },
};

/**
 * The decode ceiling one step below a frame: the highest of 51, 41 and 31 whose box is smaller
 * than the frame, or below the current ceiling. Undefined when there is no lower step.
 */
export function nextDecodeCeiling(
  frame: { width: number; height: number } | undefined,
  current?: number
): number | undefined {
  const pixels = frame ? Math.max(frame.width, 0) * Math.max(frame.height, 0) : 0;
  for (const level of [51, 41, 31]) {
    if (current !== undefined && level >= current) continue;
    const box = DECODE_CEILING_BOXES[level];
    if (current !== undefined || pixels <= 0 || box.width * box.height < pixels) return level;
  }
  return undefined;
}

// Every non-flat posture is shown through the WebGL viewer's one texture.
const usesVRViewer = (presentation: PlaybackProbeSource['presentation']) =>
  presentationPosture(presentation) !== 'flat';

/**
 * The plan request for this browser. Without a source it keeps the
 * conservative limits. With a probed source it asks for direct play when the
 * browser decodes the source smoothly or cannot say, and for a
 * conversion with the reason when it cannot.
 */
export const browserPlaybackRequest = (
  editionId?: string,
  presentationId?: string,
  renditionId?: string,
  options: BrowserPlaybackOptions = {}
): PlaybackPlanRequest => {
  const { source, probe, startPositionMs } = options;
  let maxHevcLevel = options.hevcLevel ?? browserHevcLevel();
  const failedRenditionId = options.failedRenditionId ?? source?.rendition.id ?? renditionId;
  // The frame the decoder just failed on, when it is the probed source's.
  const failedSource =
    options.directPlayFailed && source && failedRenditionId === source.rendition.id
      ? source.rendition
      : undefined;
  const limitedAs = options.decoderFailed ? 'decode_error' : (options.directPlayFailed ?? '');
  const sourceAbove4K = failedSource
    ? failedSource.width * failedSource.height > FOUR_K_PIXELS
    : false;
  const failedFrame =
    failedSource &&
    (FRAME_FAILURES.has(limitedAs) || (sourceAbove4K && LARGE_FRAME_FAILURES.has(limitedAs)))
      ? failedSource
      : undefined;
  const frameAbove4K = Boolean(failedFrame) && sourceAbove4K;
  if (failedFrame && maxHevcLevel > 0) {
    maxHevcLevel = Math.min(maxHevcLevel, hevcLevelBelow(failedFrame.width, failedFrame.height));
  }
  const ceiling =
    options.decodeCeiling !== undefined ? DECODE_CEILING_BOXES[options.decodeCeiling] : undefined;
  if (ceiling && maxHevcLevel > 0)
    maxHevcLevel = Math.min(maxHevcLevel, options.decodeCeiling ?? 0);
  const videoCodecs = baseVideoCodecs(maxHevcLevel);
  const audioCodecs = browserAudioCodecs();
  const vrViewer = source ? usesVRViewer(source.presentation) : false;
  // Only a VR-viewer source needs the WebGL limit; null is unknown.
  const texture = vrViewer ? webglMaxTextureSize() : null;
  const largeHEVCBox = maxHevcLevel >= 51;
  let maxWidth = largeHEVCBox ? HEVC_CONVERSION_MAX : CONVERSION_MAX_WIDTH;
  let maxHeight = largeHEVCBox ? HEVC_CONVERSION_MAX : CONVERSION_MAX_HEIGHT;
  // A picture the browser cannot keep up with converts no larger than H.264's box.
  const smallerBox = () => {
    maxWidth = CONVERSION_MAX_WIDTH;
    maxHeight = CONVERSION_MAX_HEIGHT;
  };
  // A format goes as is when the browser decodes it and shows HDR or tone-maps it itself.
  const toneMaps = browserToneMapsHdr();
  const showsHdr = toneMaps || displayIsHdr();
  // An unknown answer may list HDR10 or HLG, never a Dolby Vision profile.
  let hdrFormats = Object.entries(options.hdrAnswers ?? {})
    .filter(
      ([format, answer]) =>
        format !== HEVC_HDR_KEY &&
        ((answer === 'supported' && showsHdr) ||
          (answer === 'unknown' && toneMaps && !format.startsWith('dolby_vision')))
    )
    .map(([format]) => format);
  let directPlayFailed: PlaybackPlanRequest['directPlayFailed'];
  let directFirst = false;
  if (options.directPlayFailed && failedRenditionId) {
    if (options.directPlayFailed === 'not_smooth' || frameAbove4K) smallerBox();
    directPlayFailed = { reason: options.directPlayFailed, renditionId: failedRenditionId };
  } else if (source && probe) {
    const codec = normalized(source.rendition.videoCodec);
    if (probe.verdict === 'smooth' || probe.verdict === 'unknown') {
      directFirst = true;
      if (codec && !videoCodecs.includes(codec)) videoCodecs.push(codec);
      if (vrViewer) {
        // An unknown texture limit is unknown (0), never "no limit": the
        // viewer re-asks if it cannot upload the frame.
        maxWidth = maxHeight = texture ? Math.min(texture, MAX_FRAME) : 0;
      } else {
        maxWidth = Math.min(Math.max(source.rendition.width, maxWidth), MAX_FRAME);
        maxHeight = Math.min(Math.max(source.rendition.height, maxHeight), MAX_FRAME);
      }
    } else if (probe.verdict === 'not_smooth') {
      smallerBox();
      directPlayFailed = { reason: 'not_smooth', renditionId: source.rendition.id };
    } else if (videoCodecs.includes(codec)) {
      // The codec plays here, but not this profile, level, or size.
      directPlayFailed = { reason: 'unsupported', renditionId: source.rendition.id };
    }
  }
  // An unknown decoder answer never claims Main10 decode; nor does a re-ask after a failed decode
  // or a viewer's step-down.
  const hevcHdr =
    options.hdrAnswers?.[HEVC_HDR_KEY] === 'supported' &&
    showsHdr &&
    !ceiling &&
    !DECODE_FAILURES.has(limitedAs);
  if (source && probe) {
    // The current file's exact level can fail where the generic probe passed.
    const ownKey = sourceHdrKey(source.rendition);
    if (ownKey && probe.hdr === 'unsupported') {
      hdrFormats = hdrFormats.filter((format) => format !== ownKey);
    }
  }
  if (!directFirst && texture) {
    maxWidth = Math.min(maxWidth, texture);
    maxHeight = Math.min(maxHeight, texture);
  }
  // A viewer's step-down bounds every frame, a copy's too: the decoder failed above it.
  let maxH264Level = BROWSER_H264_LEVEL;
  if (ceiling) {
    maxWidth = maxWidth > 0 ? Math.min(maxWidth, ceiling.width) : ceiling.width;
    maxHeight = maxHeight > 0 ? Math.min(maxHeight, ceiling.height) : ceiling.height;
    maxH264Level = ceiling.h264;
  }
  const installationId = playbackInstallationId();
  return {
    ...(editionId ? { editionId } : {}),
    ...(presentationId ? { presentationId } : {}),
    ...(renditionId ? { renditionId } : {}),
    ...(installationId ? { installationId } : {}),
    ...(directPlayFailed ? { directPlayFailed } : {}),
    ...(options.network ? { network: options.network } : {}),
    ...(startPositionMs && startPositionMs > 0
      ? { startPositionMs: Math.floor(startPositionMs) }
      : {}),
    ...(options.audioStreamIndex && options.audioStreamIndex > 0
      ? { audioStreamIndex: options.audioStreamIndex }
      : {}),
    capabilities: {
      containers: ['mp4', 'mov', 'hls', 'fmp4'],
      videoCodecs,
      audioCodecs,
      subtitleFormats: ['webvtt'],
      hdrFormats,
      hevcHdr,
      maxWidth,
      maxHeight,
      maxBitrate: 200_000_000,
      maxH264Level,
      ...(maxHevcLevel ? { maxHevcLevel } : {}),
      projections: ['rectilinear', 'equirectangular_180', 'equirectangular_360', 'equirectangular'],
      stereoLayouts: ['mono', 'side_by_side', 'top_bottom'],
      vrViewModes: ['viewport_2d'],
      preferredSourceIds: [],
      allowRemux: true,
      allowTranscode: true,
    },
  };
};

/** Probes the source (when known) and builds its plan request. */
export async function prepareBrowserPlaybackRequest(
  editionId?: string,
  presentationId?: string,
  renditionId?: string,
  options: Omit<BrowserPlaybackOptions, 'probe' | 'hevcLevel'> = {}
): Promise<PlaybackPlanRequest> {
  const [probe, hdrAnswers, hevcLevel] = await Promise.all([
    options.source ? probeDirectPlay(options.source) : Promise.resolve(undefined),
    probeHdrFormats(),
    probeHevcDecodeLevel(),
  ]);
  return browserPlaybackRequest(editionId, presentationId, renditionId, {
    ...options,
    probe,
    hdrAnswers,
    hevcLevel,
  });
}
