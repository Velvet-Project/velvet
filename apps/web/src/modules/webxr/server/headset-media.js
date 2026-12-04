// Player-neutral media for a headset scene: direct originals, the HLS ladder, seek assets,
// scripts, chapters and the cover. Encoders put the results in their own fields.
import {
  DEOVR_HLS_MAX_BITRATE,
  HEADSET_HLS_HDR_FORMATS,
  bitrateLimit,
  deovrDeviceProfile,
  directFrameRateFor,
  fitH264,
  fitsH264,
  frameRateFor,
  frameRateOf,
} from './deovr-devices.js';
import { conversionSize, derived2DFrameSize, derived2DOutputSize } from './derived-2d-size.js';
import {
  headsetDelivery,
  selectHeadsetPresentation,
  selectHeadsetRendition,
} from './headset-presentation.js';

const lower = (value) =>
  String(value || '')
    .trim()
    .toLowerCase();

// What headset players decode from a file (deovr.com/app/doc, "Supported local file formats and
// codecs", Quest/Pico): MP4, MKV and WebM; H.264, HEVC, VP9, and AV1 on Quest 3/3S.
const DIRECT_CONTAINERS = new Map([
  ['mp4', 'mp4'],
  ['m4v', 'mp4'],
  ['mov,mp4,m4a,3gp,3g2,mj2', 'mp4'],
  ['mkv', 'mkv'],
  ['matroska', 'mkv'],
  ['matroska,webm', 'mkv'],
  ['webm', 'webm'],
]);
const DIRECT_CODECS = new Map([
  ['h264', 'h264'],
  ['avc', 'h264'],
  ['avc1', 'h264'],
  ['hevc', 'h265'],
  ['h265', 'h265'],
  ['hvc1', 'h265'],
  ['av1', 'av1'],
  ['vp9', 'vp9'],
]);

const PROFILE_CODECS = { h264: 'h264', h265: 'hevc', vp9: 'vp9', av1: 'av1' };

// The same HEVC Main-tier limits as Core, in 8x8 blocks, ordered from highest level to lowest.
const HEVC_LIMITS = [
  [62, 8192, 557_056, 66_846_720],
  [61, 8192, 557_056, 33_423_360],
  [60, 8192, 557_056, 16_711_680],
  [52, 4096, 139_264, 16_711_680],
  [51, 4096, 139_264, 8_355_840],
  [50, 4096, 139_264, 4_177_920],
  [41, 4096, 34_816, 2_088_960],
  [40, 4096, 34_816, 1_044_480],
  [31, 2804, 15_360, 518_400],
  [30, 2103, 8640, 259_200],
  [21, 1402, 3840, 115_200],
  [20, 991, 1920, 57_600],
  [10, 543, 576, 8640],
];
const hevcLimits = (level) => HEVC_LIMITS.find(([key]) => key <= level);
const hevcBlocks = (width, height) => Math.ceil(width / 8) * Math.ceil(height / 8);

function hevcCopyFits(rendition, width, height, device) {
  const limits = hevcLimits(device.maxHevcLevel);
  if (!limits) return true;
  const [, side, frameBlocks, blocksPerSecond] = limits;
  const blocks = hevcBlocks(width, height);
  // Like Core, the higher of the average and nominal frame rates; zero checks size only.
  const rate = Math.max(frameRateOf(rendition.frameRate), frameRateOf(rendition.nominalFrameRate));
  return Math.max(width, height) <= side && blocks <= frameBlocks && blocks * rate <= blocksPerSecond;
}

/**
 * Whether the headset plays the original file as it is: a container and codec it decodes (its
 * profile, deovr-devices.js), within its size limits, and a delivery shown as it is. A `mono`
 * delivery needs Core's one-eye conversion, so it has no direct original.
 */
export function headsetDirectOriginal(delivery, rendition, device = deovrDeviceProfile('unknown')) {
  const container = DIRECT_CONTAINERS.get(lower(rendition?.container));
  const codec = DIRECT_CODECS.get(lower(rendition?.videoCodec));
  if (!container || !codec || !delivery?.showable || delivery.mode === 'mono') return null;
  if (!device.videoCodecs.includes(PROFILE_CODECS[codec])) return null;
  const width = Number(rendition?.width || 0);
  const height = Number(rendition?.height || 0);
  if (width > device.maxWidth || height > device.maxHeight) return null;
  // H.264 is held to level 5.2 (long side, macroblocks, and macroblocks a second at its frame
  // rate), so a tall, square or fast frame past it is no direct original. Without a recorded
  // nominal rate the original is checked at the unknown rate (directFrameRateFor): no Core frame
  // rate cap stands behind a direct file.
  if (codec === 'h264' && !fitsH264(width, height, directFrameRateFor(rendition, delivery.mode))) {
    return null;
  }
  if (codec === 'h265' && !hevcCopyFits(rendition, width, height, device)) return null;
  return { container, codec };
}

const VR_LADDER = [2880, 2160, 1440, 1080];
const FLAT_LADDER = [720, 480];

// A full-size copy rung needs a compatible source within the sealed size and bitrate.
const copiesSource = (rendition, mode, device, maxBitrate, hdrFormats = ['sdr']) => {
  const codec = DIRECT_CODECS.get(lower(rendition?.videoCodec));
  const width = Number(rendition?.width || 0);
  const height = Number(rendition?.height || 0);
  const bitrate = Number(rendition?.bitrate || 0);
  return (
    Boolean(codec) &&
    codec !== 'h264' &&
    mode !== 'mono' &&
    hdrFormats.includes(lower(rendition?.hdrFormat) || 'sdr') &&
    bitrate <= maxBitrate &&
    device.videoCodecs.includes(PROFILE_CODECS[codec]) &&
    width > 0 &&
    width <= device.maxWidth &&
    height <= device.maxHeight &&
    (codec !== 'h265' || hevcCopyFits(rendition, width, height, device))
  );
};

// Core counts 8x8 blocks for HEVC levels and bounds conversions by the GPU's proven size class.
function fitHevcRung(frame, device, fps) {
  const { width, height } = frame;
  const [, side, frameBlocks, blocksPerSecond] = hevcLimits(device.maxHevcLevel);
  const maxBlocks = Math.min(frameBlocks, blocksPerSecond / fps);
  const maxPixels = 8192 * 4096;
  const longSide = Math.max(width, height);
  let scale = Math.min(
    1,
    device.maxWidth / width,
    device.maxHeight / height,
    side / longSide,
    Math.sqrt(Math.min(maxPixels, maxBlocks * 64) / (width * height))
  );
  while (scale > 0) {
    const fitted = conversionSize(
      width,
      height,
      Math.floor(width * scale),
      Math.floor(height * scale)
    );
    if (fitted.width < 144 || fitted.height < 144 || fitsH264(fitted.width, fitted.height, fps)) {
      return null;
    }
    if (hevcBlocks(fitted.width, fitted.height) <= maxBlocks) return fitted;
    scale = (Math.floor(longSide * scale) - 2) / longSide;
  }
  return null;
}

/**
 * The HLS ladder. Each rung has the picture DeoVR is told about (`width`, `height`), the box Core
 * is held to (`maxWidth`, `maxHeight`, sealed in its grant), its bitrate, and the frame rate its
 * box was fitted for (`fps`, sealed too).
 *
 * Every ladder has an H.264 rung: the largest picture of the source within H.264 level 5.2 at its
 * frame rate (fitH264: a long side of at most 4096, at most 36,864 macroblocks, and at most
 * 2,073,600 macroblocks a second; the frame rate is kept and the picture shrinks), the headset's
 * frame, and the rung bitrate. Core copies the source on it when the headset decodes it as it is,
 * and converts it (to HEVC on a proven GPU or H.264 within level 5.2) when it must: a smaller picture or
 * bitrate, a one-eye picture, HDR, or the account's policy. So the ladder always has a rung that
 * plays. Core keeps the source frame rate. The rate is frameRateFor's: the higher of the average
 * and the nominal rate, an older standard average, or, when unknown, 120 (VR, one eye) or 60
 * (flat). An H.264 source, which Core may copy into a rung unchanged, is fitted at the direct
 * original's rate instead (directFrameRateFor).
 *
 * A one-eye (mono) ladder is fitted to the eye frame Core derives (derived-2d-size.js), and each
 * rung advertises exactly the picture Core produces and checks for it.
 *
 * A source the headset decodes that is past level 5.2 also gets a copy rung first, at its own
 * size. That rung is never offered H.264 (the HLS route leaves it out of the codecs for any rung
 * whose box allows a frame past level 5.2 at its frame rate). Core can copy it, convert to HEVC
 * on a proven GPU, or refuse. Then the H.264 ladder and its smaller standard steps.
 *
 * An 8K HEVC headset gets an HEVC-only conversion rung ahead of the fallback ladder when the source needs conversion.
 *
 * The rung bitrate is 80 Mbps, or less when the headset or the request asks for less.
 */
export function hlsRungs(
  rendition,
  {
    flat = false,
    mode = 'immersive',
    layout = '',
    projection = 'rectilinear',
    eyeRegion = null,
    device = deovrDeviceProfile('unknown'),
    maxBitrate: requested = Infinity,
  } = {}
) {
  const maxBitrate = Math.min(
    DEOVR_HLS_MAX_BITRATE,
    bitrateLimit(device.maxBitrate),
    bitrateLimit(requested)
  );
  // A copied H.264 source needs the same conservative rate check as a direct original.
  const h264Copy = mode !== 'mono' && DIRECT_CODECS.get(lower(rendition?.videoCodec)) === 'h264';
  const fps = h264Copy ? directFrameRateFor(rendition, mode) : frameRateFor(rendition, mode);
  const sourceWidth = Number(rendition?.width || 0);
  const sourceHeight = Number(rendition?.height || 0);
  // One eye of a packed frame: the frame Core derives and encodes.
  const frame =
    mode === 'mono'
      ? derived2DFrameSize(sourceWidth, sourceHeight, layout, projection, eyeRegion)
      : sourceWidth > 0 && sourceHeight > 0
        ? { width: sourceWidth, height: sourceHeight }
        : null;
  const fitted =
    frame &&
    fitH264(frame.width, frame.height, {
      boxWidth: device.maxWidth,
      boxHeight: device.maxHeight,
      fps,
    });
  if (!fitted) {
    return [{ height: 1080, width: 1920, maxHeight: 1080, maxWidth: 1920, maxBitrate, fps }];
  }
  // The picture Core delivers in a box, exactly as Core computes it: for one eye what its filters
  // produce (Core boxes the whole source frame first); otherwise its conversion size, which is
  // not always the box (5760 x 2880 in 2960 x 1480 is 2958 x 1478).
  const picture = (boxWidth, boxHeight) =>
    mode === 'mono'
      ? derived2DOutputSize(
          frame.width,
          frame.height,
          Math.min(sourceWidth, boxWidth),
          Math.min(sourceHeight, boxHeight)
        )
      : conversionSize(frame.width, frame.height, boxWidth, boxHeight);
  const rung = (boxHeight) => ({
    ...picture(fitted.width, boxHeight),
    maxHeight: boxHeight,
    maxWidth: fitted.width,
    maxBitrate,
    fps,
  });
  const steps = (flat ? FLAT_LADDER : VR_LADDER).filter((step) => step < fitted.height).map(rung);
  const copy =
    !fitsH264(frame.width, frame.height, fps) && copiesSource(rendition, mode, device, maxBitrate)
      ? [
          {
            height: frame.height,
            width: frame.width,
            maxHeight: frame.height,
            maxWidth: device.maxWidth,
            maxBitrate,
            fps,
          },
        ]
      : [];
  const ladder = [...copy, rung(fitted.height), ...steps].slice(0, 3);
  if (
    copy.length ||
    !(device.maxHevcLevel >= 60) ||
    !device.videoCodecs.includes('hevc') ||
    fitsH264(frame.width, frame.height, fps) ||
    copiesSource(rendition, mode, device, maxBitrate, HEADSET_HLS_HDR_FORMATS)
  ) {
    return ladder;
  }
  const hevc = fitHevcRung(frame, device, fps);
  if (!hevc) return ladder;
  return [
    {
      ...picture(hevc.width, hevc.height),
      maxWidth: hevc.width,
      maxHeight: hevc.height,
      maxBitrate,
      fps,
      hevcOnly: true,
    },
    ...ladder,
  ];
}

export function headsetStreamOptions(projection, mode) {
  if (mode === 'immersive') {
    return { projection, xrMode: 'immersive', devicePresentationClass: 'spatial_vr' };
  }
  if (mode === 'mono') {
    return { projection, vrViewModes: ['derived_2d'], flatEyeMode: 'left' };
  }
  return { projection };
}

export function headsetRungOptions({
  renditionId,
  height,
  maxWidth,
  maxBitrate,
  fps,
  projection,
  mode,
  device,
  hevcOnly,
  maxHevcLevel,
}) {
  const profile = deovrDeviceProfile(device);
  const width = Math.min(maxWidth, profile.maxWidth);
  const rungHeight = Math.min(height, profile.maxHeight);
  const videoCodecs = hevcOnly
    ? ['hevc']
    : fitsH264(width, rungHeight, fps)
      ? profile.videoCodecs
      : profile.videoCodecs.filter((codec) => codec !== 'h264');
  return {
    renditionId,
    maxHeight: rungHeight,
    maxWidth: width,
    maxBitrate,
    maxFrameRate: fps,
    maxH264Level: videoCodecs.includes('h264') ? 52 : 0,
    maxHevcLevel: videoCodecs.includes('hevc') ? (maxHevcLevel ?? profile.maxHevcLevel) : 0,
    videoCodecs,
    ...headsetStreamOptions(projection, mode),
  };
}

export const headsetRungs = (rendition, presentation, delivery, device, maxBitrate) =>
  hlsRungs(rendition, {
    flat: delivery.surface === 'flat',
    mode: delivery.mode,
    layout: presentation.stereoLayout,
    projection: presentation.projection,
    eyeRegion: presentation.rendering?.leftEyeRegion,
    device,
    maxBitrate,
  });

// Offer the extra rung only when Core can deliver a larger HEVC conversion for this rendition.
export async function previewHeadsetRungs(scene, { deviceKey, maxBitrate, capabilities }, preview) {
  const presentation = selectHeadsetPresentation(scene, capabilities);
  const rendition = selectHeadsetRendition(presentation);
  if (!rendition) return [];
  const delivery = headsetDelivery(presentation, capabilities);
  const rungs = headsetRungs(
    rendition,
    presentation,
    delivery,
    deovrDeviceProfile(deviceKey),
    maxBitrate
  );
  if (!rungs[0]?.hevcOnly) return rungs;
  const [candidate, ...fallbacks] = rungs;
  const options = headsetRungOptions({
    ...candidate,
    renditionId: rendition.id,
    height: candidate.maxHeight,
    projection: lower(presentation.projection) || 'rectilinear',
    mode: delivery.mode,
    device: deviceKey,
  });
  let plan;
  try {
    plan = await preview(scene.id, options);
  } catch {
    return fallbacks;
  }
  const { sessionId, streamPlan, expectedWidth: width, expectedHeight: height } = plan || {};
  if (
    sessionId !== '' ||
    streamPlan?.video?.action !== 'transcode' ||
    streamPlan.video.outputCodec !== 'hevc' ||
    !Number.isInteger(width) ||
    !Number.isInteger(height) ||
    width > candidate.maxWidth ||
    height > candidate.maxHeight ||
    width < fallbacks[0].width ||
    height < fallbacks[0].height ||
    (width === fallbacks[0].width && height === fallbacks[0].height)
  ) {
    return fallbacks;
  }
  return [{ ...candidate, width, height }, ...fallbacks];
}

const seekAsset = (rendition, type) =>
  (rendition?.seekAssets || []).find((asset) => asset.type === type) || null;

/** A ready seek asset's Core URL ('preview', 'seek_video'), or null. */
export const readySeekAssetUrl = (rendition, type) => {
  const asset = seekAsset(rendition, type);
  return asset?.status === 'ready' && asset.url ? asset.url : null;
};

/** The seek video state of a rendition: 'ready', 'missing', 'pending', ... */
export const seekVideoState = (rendition) =>
  seekAsset(rendition, 'seek_video')?.status || 'missing';

const isPlayable = (track) => track.enabled && track.status === 'playable';

// Every playable script of the presentation: the played rendition's first, then the other
// renditions' scripts that are different assets. Core binds one script per axis to each rendition
// and keeps no script label, so a script is named by its axis and, from the second script of an
// axis on, an index: "<scene>.funscript", "<scene>.twist.funscript", "<scene>.2.funscript".
// No available file, no scripts: a script plays against its video.
export const sceneScripts = (presentation, rendition) => {
  if (!rendition) return [];
  const seen = new Set();
  const counts = new Map();
  const renditions = [
    rendition,
    ...(presentation?.renditions || []).filter((item) => item.id !== rendition.id),
  ];
  const scripts = [];
  for (const item of renditions) {
    for (const track of (item.timedActions || []).filter(isPlayable)) {
      if (seen.has(track.assetId)) continue;
      seen.add(track.assetId);
      const index = (counts.get(track.axis) || 0) + 1;
      counts.set(track.axis, index);
      scripts.push({ rendition: item, axis: track.axis, index });
    }
  }
  return scripts;
};

export const scriptTitle = (title, axis, index) =>
  `${axis === 'stroke' ? title : `${title}.${axis}`}${index > 1 ? `.${index}` : ''}.funscript`;

/** Markers with a start, in time order: chapters, or timed tags. */
export const chaptersOf = (markers) =>
  (markers || [])
    .filter((marker) => Number.isFinite(Number(marker?.startMs)))
    .slice()
    .sort((left, right) => Number(left.startMs) - Number(right.startMs));

// Only Core's own versioned backup-still route stands in for a cover.
const BACKUP_STILL_PATH =
  /^\/api\/v1\/libraries\/[a-zA-Z0-9-]+\/generated-assets\/[a-zA-Z0-9-]+\/backup-still(\?v=[A-Za-z0-9%._-]{1,128})?$/;

/**
 * A scene's cover through a media grant: its ready cover; while Core holds the cover for a
 * metadata agent's, the backup still Core picked from the scene's sprite; otherwise null.
 */
export function headsetCover(scene, access) {
  if (scene.artworkState === 'ready' && scene.artworkUrl) {
    return access.resource(scene.artworkUrl, 'cover.jpg');
  }
  const backupUrl = scene.artworkWaiting?.backupUrl || '';
  return BACKUP_STILL_PATH.test(backupUrl) ? access.resource(backupUrl, 'cover.jpg') : null;
}

/**
 * The direct original (or null) and the HLS rungs of a scene's played rendition, with their URLs.
 * `rungs` replaces the default ladder (HereSphere's preview rungs).
 */
export function headsetMediaSources(
  scene,
  presentation,
  rendition,
  delivery,
  { access, device, stream, grant, rungs }
) {
  let direct = null;
  const original = headsetDirectOriginal(delivery, rendition, device);
  if (original) {
    direct = {
      codec: original.codec,
      container: original.container,
      width: Number(rendition.width || 0),
      height: Number(rendition.height || 0),
      sizeBytes: Number(rendition.blob?.sizeBytes || 0),
      url: access.original(scene.id, rendition.id, original.container, grant),
    };
  }
  const ladder =
    rungs ??
    headsetRungs(rendition, presentation, delivery, device).filter((rung) => !rung.hevcOnly);
  return {
    direct,
    rungs: ladder.map((rung) => ({
      width: rung.width,
      height: rung.height,
      url: access.hls(
        scene.id,
        rendition.id,
        rung.maxHeight,
        {
          ...stream,
          maxWidth: rung.maxWidth,
          maxBitrate: rung.maxBitrate,
          fps: rung.fps,
          ...(rung.hevcOnly ? { hevcOnly: true } : {}),
        },
        grant
      ),
    })),
  };
}
