// Player-neutral media for a headset scene: direct originals, the HLS ladder, seek assets,
// scripts, chapters and the cover. Encoders put the results in their own fields.
import {
  DEOVR_HLS_MAX_BITRATE,
  bitrateLimit,
  deovrDeviceProfile,
  directFrameRateFor,
  fitH264,
  fitsH264,
  frameRateFor,
} from './deovr-devices.js';
import { conversionSize, derived2DFrameSize, derived2DOutputSize } from './derived-2d-size.js';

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
  return { container, codec };
}

const VR_LADDER = [2880, 2160, 1440, 1080];
const FLAT_LADDER = [720, 480];

const isSDR = (rendition) => ['', 'sdr'].includes(lower(rendition?.hdrFormat));

/**
 * Whether Core hands this headset the source video as it is (a copy) at full size. Core copies a
 * codec the headset decodes within its size limits, and converts everything else (a smaller
 * rung, a one-eye picture, HDR, a codec the headset lacks) to H.264 only (transcode/plan.go,
 * preferredVideoCodec). An H.264 source counts as converted here: it is held to H.264 level 5.2
 * either way.
 */
const copiesSource = (rendition, mode, device, maxBitrate = DEOVR_HLS_MAX_BITRATE) => {
  const codec = DIRECT_CODECS.get(lower(rendition?.videoCodec));
  const width = Number(rendition?.width || 0);
  const height = Number(rendition?.height || 0);
  const bitrate = Number(rendition?.bitrate || 0);
  return (
    Boolean(codec) &&
    codec !== 'h264' &&
    mode !== 'mono' &&
    isSDR(rendition) &&
    bitrate <= maxBitrate &&
    device.videoCodecs.includes(PROFILE_CODECS[codec]) &&
    width > 0 &&
    width <= device.maxWidth &&
    height <= device.maxHeight
  );
};

/**
 * The HLS ladder. Each rung has the picture DeoVR is told about (`width`, `height`), the box Core
 * is held to (`maxWidth`, `maxHeight`, sealed in its grant), its bitrate, and the frame rate its
 * box was fitted for (`fps`, sealed too).
 *
 * Every ladder has an H.264 rung: the largest picture of the source within H.264 level 5.2 at its
 * frame rate (fitH264: a long side of at most 4096, at most 36,864 macroblocks, and at most
 * 2,073,600 macroblocks a second; the frame rate is kept and the picture shrinks), the headset's
 * frame, and the rung bitrate. Core copies the source on it when the headset decodes it as it is,
 * and converts it (to H.264, the only codec Core converts to) when it must: a smaller picture or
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
 * whose box allows a frame past level 5.2 at its frame rate), so Core copies it or refuses it, and
 * never converts it to H.264 the headset cannot decode. Then up to two smaller standard steps.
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
  // An H.264 source's rung box can let Core copy it unchanged, which, for level purposes, is
  // offering the original: fit it at the rate a direct original is checked at (no recorded nominal
  // rate: the unknown rate), so Core must scale, and so re-encode, whenever the source may be past
  // level 5.2. Other sources, and a one-eye picture, are always
  // encoded.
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
  const picture = (boxHeight) =>
    mode === 'mono'
      ? derived2DOutputSize(
          frame.width,
          frame.height,
          Math.min(sourceWidth, fitted.width),
          Math.min(sourceHeight, boxHeight)
        )
      : conversionSize(frame.width, frame.height, fitted.width, boxHeight);
  const rung = (boxHeight) => ({
    ...picture(boxHeight),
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
  return [...copy, rung(fitted.height), ...steps].slice(0, 3);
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
