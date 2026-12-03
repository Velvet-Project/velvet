/**
 * HereSphere JSON (API version 1) from the headset library and Core's scene detail. Field names
 * and meanings are in docs/heresphere-api-reference.md. This module only formats: the router
 * reads Core, and the neutral layer decides what is listed, shown and linked.
 */
import { DEOVR_DEVICE_PROFILES, deovrDeviceProfile } from './deovr-devices.js';
import {
  chaptersOf,
  headsetCover,
  headsetDirectOriginal,
  hlsRungs,
  readySeekAssetUrl,
  sceneScripts,
  scriptTitle,
} from './headset-media.js';
import {
  headsetDelivery,
  headsetDurationMs,
  headsetListable,
  selectHeadsetPresentation,
  selectHeadsetRendition,
} from './headset-presentation.js';
import { headsetSectionName } from './headset-section-names.js';

export const HERESPHERE_JSON_VERSION = '1';
// HereSphere draws cubemaps and swaps eyes itself, so Core sends those frames as they are.
export const HERESPHERE_CAPABILITIES = Object.freeze({ cubemap: true, eyeOrder: true });
// Core's cubemap_360 comes from a plain cubemap box or a file name; a Quest test may flip this.
export const HERESPHERE_CUBEMAP_PROJECTION = 'cubemap';

const lower = (value) =>
  String(value || '')
    .trim()
    .toLowerCase();

const DATE = /^\d{4}-\d{2}-\d{2}$/;
const dateOf = (value) => {
  const day = String(value || '').slice(0, 10);
  return DATE.test(day) ? day : null;
};

// HereSphere's lens name and field of view per named lens; RF5.2 has no name of its own.
const LENSES = {
  mkx200: ['MKX200', 200],
  mkx220: ['MKX220', 220],
  vrca220: ['VRCA220', 220],
  rf52: ['Linear', 190],
};
const DEFAULT_FISHEYE_FOV = 180;
// Tag tracks: markers above the seek bar, then cast, studios and plain tags.
const TRACKS = { marker: 0, talent: 1, studio: 2, tag: 3 };
const SIGNED_OUT = { [-1]: 'Sign-in failed', 0: 'Sign in with a media player code' };

export const heresphereListable = (item) => headsetListable(item, HERESPHERE_CAPABILITIES);

/** HereSphere's lists: the home sections, then All Scenes. */
export const heresphereSections = async (library) => {
  const [home, all] = await Promise.all([library.home(), library.allScenes()]);
  return [...home, all];
};

export const heresphereVideoUrl = (baseUrl, sceneId) =>
  `${String(baseUrl || '').replace(/\/$/, '')}/heresphere/v/${encodeURIComponent(sceneId)}`;

/** HereSphere's projection, stereo, eye order, field of view and lens for a delivery. */
export function heresphereFrame(delivery, presentation = {}) {
  const shown = { stereo: delivery.stereo, isEyeSwapped: Boolean(delivery.rightFirst) };
  if (delivery.surface === 'flat') return { projection: 'perspective', ...shown, lens: 'Linear' };
  if (delivery.surface === 'sphere') {
    return { projection: 'equirectangular360', ...shown, fov: 360, lens: 'Linear' };
  }
  if (delivery.surface === 'cubemap') {
    return { projection: HERESPHERE_CUBEMAP_PROJECTION, ...shown, lens: 'Linear' };
  }
  if (delivery.surface === 'fisheye') {
    const fov = Number(presentation.horizontalFov || 0);
    const [lens, lensFov] = LENSES[delivery.lens] || [
      'Linear',
      fov > 0 ? fov : DEFAULT_FISHEYE_FOV,
    ];
    return { projection: 'fisheye', ...shown, fov: lensFov, lens };
  }
  return { projection: 'equirectangular', ...shown, fov: 180, lens: 'Linear' };
}

const wholeVideo = (name, track) => ({ name, start: 0, end: 0, track });
const named = (list) => (list || []).filter((entry) => entry?.name);

/** Markers as timed tags on track 0, then cast, studios and tags for the whole video. */
export function heresphereTags(summary = {}, markers = []) {
  const chapters = chaptersOf(markers);
  const timed = chapters.map((marker, index) => {
    const start = Math.max(0, Number(marker.startMs));
    const own = Number(marker.endMs || 0);
    const next = index + 1 < chapters.length ? Number(chapters[index + 1].startMs) : 0;
    // An end of 0 runs to the end of the video.
    const end = own > start ? own : next > start ? next : 0;
    return { name: `Marker:${marker.title || 'Chapter'}`, start, end, track: TRACKS.marker };
  });
  return [
    ...timed,
    ...named(summary.performers).map((entry) => wholeVideo(`Talent:${entry.name}`, TRACKS.talent)),
    ...named(summary.studios).map((entry) => wholeVideo(`Studio:${entry.name}`, TRACKS.studio)),
    ...named(summary.tags).map((entry) => wholeVideo(entry.name, TRACKS.tag)),
  ];
}

export function toHereSphereLibrary(sections, { baseUrl }) {
  return {
    access: 1,
    library: sections.map((section) => ({
      name: headsetSectionName(section),
      list: section.items.map((item) => heresphereVideoUrl(baseUrl, item.id)),
    })),
  };
}

/** A signed-out library: one empty list whose name says why. */
export const heresphereSignedOut = (access) => ({
  access,
  library: [{ name: SIGNED_OUT[access], list: [] }],
});

/**
 * A rating edit in a HereSphere POST body: undefined for none (absent, null, not a number, or over
 * 5), null to clear it (0 or less, as XBVR reads it), else the nearest half star from 0.5 to 5.
 */
export function heresphereRatingEdit(body) {
  const value = body?.rating;
  if (typeof value !== 'number' || !Number.isFinite(value) || value > 5) return undefined;
  if (value <= 0) return null;
  return Math.max(0.5, Math.round(value * 2) / 2);
}

/** Scan data for every listed video, once, in list order, with the owner's favorites and ratings. */
export function toHereSphereScan(
  sections,
  { baseUrl, favorites = new Set(), ratings = new Map() }
) {
  const seen = new Set();
  const scanData = [];
  for (const item of sections.flatMap((section) => section.items)) {
    if (!item?.id || seen.has(item.id)) continue;
    seen.add(item.id);
    const entry = {
      link: heresphereVideoUrl(baseUrl, item.id),
      title: item.title || `Scene ${item.id}`,
    };
    const released = dateOf(item.releaseDate);
    if (released) entry.dateReleased = released;
    const added = dateOf(item.createdAt);
    if (added) entry.dateAdded = added;
    entry.duration = Math.max(0, Number(item.durationMs || 0));
    // The owner's own rating, in HereSphere's order (after the duration); omitted when unrated.
    const rating = ratings.get(item.id);
    if (rating !== undefined) entry.rating = rating;
    entry.isFavorite = favorites.has(item.id);
    entry.tags = heresphereTags(item);
    scanData.push(entry);
  }
  return { scanData };
}

// The original file when the headset decodes it, then Core's HLS rungs.
function heresphereMedia(
  scene,
  presentation,
  rendition,
  delivery,
  { access, device, stream, grant }
) {
  // HereSphere classes a top-bottom frame by its height per eye.
  const resolutionOf = (height) => (delivery.stereo === 'tb' ? Math.round(height / 2) : height);
  const media = [];
  const direct = headsetDirectOriginal(delivery, rendition, device);
  if (direct) {
    const height = Number(rendition.height || 0);
    const size = Number(rendition.blob?.sizeBytes || 0);
    media.push({
      name: direct.codec,
      sources: [
        {
          resolution: resolutionOf(height),
          height,
          width: Number(rendition.width || 0),
          ...(size > 0 ? { size } : {}),
          url: access.original(scene.id, rendition.id, direct.container, grant),
        },
      ],
    });
  }
  const rungs = hlsRungs(rendition, {
    flat: delivery.surface === 'flat',
    mode: delivery.mode,
    layout: presentation.stereoLayout,
    projection: presentation.projection,
    eyeRegion: presentation.rendering?.leftEyeRegion,
    device,
  });
  media.push({
    name: 'hls',
    sources: rungs.map((rung) => ({
      resolution: resolutionOf(rung.height),
      height: rung.height,
      width: rung.width,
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
  });
  return media;
}

/**
 * HereSphere's video data for one scene; null when HereSphere cannot show any presentation.
 * `needsMedia` false (a library scan) leaves out `media`, `scripts` and `eventServer`.
 * `rating` is the owner's own rating (left out when null). `writeFavorite` and `writeRating` let
 * the app post favorite and rating edits; tags and HSP are never accepted.
 */
export function toHereSphereVideo(
  details,
  {
    access,
    isFavorite = false,
    deviceKey = 'unknown',
    needsMedia = true,
    writeFavorite = false,
    rating = null,
    writeRating = false,
  } = {}
) {
  const { scene, summary = {}, markers = [] } = details;
  const presentation = selectHeadsetPresentation(scene, HERESPHERE_CAPABILITIES);
  if (!presentation) return null;
  const delivery = headsetDelivery(presentation, HERESPHERE_CAPABILITIES);
  // No available file: no media, preview or script links.
  const rendition = selectHeadsetRendition(presentation);
  const durationMs = headsetDurationMs(presentation, rendition);
  const grant = { durationMs };
  const title = summary.title || scene.title || `Scene ${scene.id}`;
  const video = { access: 1, title };
  const description = summary.description || scene.description || '';
  if (description) video.description = description;
  const cover = headsetCover(scene, access);
  if (cover) video.thumbnailImage = cover;
  const preview = rendition ? readySeekAssetUrl(rendition, 'preview') : null;
  if (preview) video.thumbnailVideo = access.resource(preview, 'preview.mp4');
  const released = dateOf(summary.releaseDate || scene.releaseDate);
  if (released) video.dateReleased = released;
  const added = dateOf(summary.createdAt || scene.createdAt);
  if (added) video.dateAdded = added;
  video.duration = durationMs;
  if (rating !== null) video.rating = rating;
  video.isFavorite = Boolean(isFavorite);
  Object.assign(video, heresphereFrame(delivery, presentation));
  video.tags = heresphereTags(summary, markers);
  if (rendition) {
    const device = deovrDeviceProfile(deviceKey);
    // What every rung and script session asks Core for, so delivery matches the JSON.
    const stream = {
      projection: lower(presentation.projection) || 'rectilinear',
      mode: delivery.mode,
      device: Object.hasOwn(DEOVR_DEVICE_PROFILES, deviceKey) ? deviceKey : 'unknown',
    };
    if (needsMedia) {
      const scripts = sceneScripts(presentation, rendition);
      if (scripts.length > 0) {
        video.scripts = scripts.map((script) => ({
          name: scriptTitle(title, script.axis, script.index),
          url: access.funscript(scene.id, script.rendition.id, script.axis, stream, grant),
        }));
      }
      video.media = heresphereMedia(scene, presentation, rendition, delivery, {
        access,
        device,
        stream,
        grant,
      });
      // Where the app posts playback events; only for a viewer whose events are saved.
      const events = access.playbackEvents?.(scene.id, grant);
      if (events) video.eventServer = events;
    }
  }
  return {
    ...video,
    writeFavorite: Boolean(writeFavorite),
    writeRating: Boolean(writeRating),
    writeTags: false,
    writeHSP: false,
  };
}
