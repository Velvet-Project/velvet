/**
 * DeoVR JSON from Velvet's canonical catalog.
 *
 * Field names follow DeoVR's published JSON API (https://deovr.com/app/doc, "DeoVR Classic App
 * documentation") and, where that page is silent, the JSON that XBVR serves DeoVR
 * (xbapps/xbvr pkg/api/deovr.go), which the DeoVR app reads. docs/deovr-api-reference.md lists
 * every field Velvet sends and where each was verified. Nothing else is sent.
 *
 * URLs come from an `access` object so credentials stay where they belong:
 * - `navigate(url)` builds navigation links (library -> video JSON). Only these may carry the
 *   DeoVR deep-link credential, because DeoVR fetches them as new top-level requests.
 * - The media builders (`resource`, `original`, `hls`, `funscript`, `icon`) build media links.
 *   The router signs them with short-lived, owner-bound grants; they never embed the credential.
 */
import { DEOVR_DEVICE_PROFILES, deovrDeviceProfile } from './deovr-devices.js';
import { deovrNumericId } from './deovr-ids.js';
import {
  headsetDelivery,
  headsetDurationMs,
  headsetFrame,
  headsetListable,
  headsetShowable,
  selectHeadsetPresentation,
  selectHeadsetRendition,
} from './headset-presentation.js';
import {
  chaptersOf,
  headsetCover,
  headsetDirectOriginal,
  hlsRungs,
  readySeekAssetUrl,
  sceneScripts,
  scriptTitle,
  seekVideoState,
} from './headset-media.js';

export { hlsRungs, seekVideoState };

export function withNavigationCredential(url, credential) {
  if (!credential) return url;
  const nextUrl = new URL(url);
  nextUrl.searchParams.set('token', credential);
  return nextUrl.toString();
}

/**
 * Credential-free URL access (tests and the in-app browser session). The router replaces the
 * media builders with grant-signed ones.
 */
export function createDeoVRUrlAccess({ baseUrl = '', navigationCredential = null } = {}) {
  const base = String(baseUrl || '').replace(/\/$/, '');
  const query = (values) => new URLSearchParams(values).toString();
  return {
    navigate: (url) => withNavigationCredential(url, navigationCredential),
    icon: () => `${base}/deovr/Icon`,
    resource: (path, file) => (path ? `${base}/deovr/resource?${query({ path, file })}` : null),
    original: (sceneId, renditionId, extension) =>
      `${base}/deovr/original/${sceneId}/${renditionId}/video.${extension}`,
    hls: (sceneId, renditionId, height, stream) =>
      `${base}/deovr/hls/${sceneId}/${renditionId}/${height}/${stream.projection}/${stream.mode}/${stream.device}/master.m3u8`,
    funscript: (sceneId, renditionId, axis, stream) =>
      `${base}/deovr/funscript/${sceneId}?${query({
        renditionId,
        axis,
        projection: stream.projection,
        mode: stream.mode,
      })}`,
  };
}

const lower = (value) =>
  String(value || '')
    .trim()
    .toLowerCase();

const DEOVR_SCREEN_TYPES = {
  flat: 'flat',
  sphere: 'sphere',
  cubemap: 'sphere',
  hemisphere: 'dome',
};

const toDeoVRScreen = ({ surface, lens, stereo }) => ({
  screenType: surface === 'fisheye' ? lens || 'fisheye' : DEOVR_SCREEN_TYPES[surface],
  stereoMode: stereo === 'mono' ? 'off' : stereo,
  is3d: stereo !== 'mono',
});

/**
 * How DeoVR plays a presentation: `screenType`, `stereoMode`, `is3d`, and the `mode` Core is asked
 * to deliver, which the JSON always agrees with:
 * - `immersive`: the full frame as it is (VR, and packed-stereo flat films), Core asked for
 *   immersive playback as a spatial VR player, so it never crops a packed frame.
 * - `flat`: a flat mono film, delivered natively.
 * - `mono`: right-eye-first stereo (one eye for now). DeoVR has no
 *   eye-order field, so Core is asked for a derived 2D picture of one eye and the JSON says flat
 *   and `stereoMode: off`. Core cannot derive 2D from a fisheye lens, so a right-first fisheye
 *   scene is not offered (`showable: false`).
 * A cubemap is never showable: DeoVR has no cubemap mesh and Core cannot convert one.
 */
export function deovrPlayback(presentation = {}) {
  const delivery = headsetDelivery(presentation);
  return { ...toDeoVRScreen(delivery), mode: delivery.mode, showable: delivery.showable };
}

/** DeoVR's screenType, stereoMode and is3d for a presentation's own frame. */
export function deovrScreen(presentation = {}) {
  return toDeoVRScreen(headsetFrame(presentation));
}

// Whether DeoVR can be given this presentation at all (see deovrPlayback).
export const deovrCanShow = (presentation) => headsetShowable(presentation);

/**
 * The presentation DeoVR plays: the first available VR one, else the first available one, among
 * those DeoVR can show; null when there is none.
 */
export const selectDeoVRPresentation = (scene) => selectHeadsetPresentation(scene);

/** The rendition DeoVR plays: the largest available one; null when none is available. */
export const selectDeoVRRendition = selectHeadsetRendition;

/** DeoVR's direct original for a presentation (headsetDirectOriginal on DeoVR's delivery). */
export const directOriginal = (presentation, rendition, device) =>
  headsetDirectOriginal(headsetDelivery(presentation || {}), rendition, device);

const RELEASE_DATE = /^(\d{4})-(\d{2})-(\d{2})$/;

const unixSeconds = (date) => {
  const match = String(date || '').match(RELEASE_DATE);
  if (!match) return null;
  return Date.UTC(Number(match[1]), Number(match[2]) - 1, Number(match[3])) / 1000;
};

// Markers become chapters. A marker titled "Intro" sets skipIntro (seconds DeoVR skips): its end,
// or failing that, the start of the next marker.
const skipIntroOf = (chapters) => {
  const index = chapters.findIndex((marker) => lower(marker.title) === 'intro');
  if (index < 0) return null;
  const intro = chapters[index];
  const end = Number(intro.endMs || 0) > Number(intro.startMs) ? Number(intro.endMs) : null;
  const next = chapters[index + 1] ? Number(chapters[index + 1].startMs) : null;
  const seconds = Math.floor((end ?? next ?? 0) / 1000);
  return seconds > 0 ? seconds : null;
};

/**
 * A scene's DeoVR thumbnail: its cover or backup still (headsetCover), through the same media
 * grant; otherwise the icon.
 */
export function deovrThumbnail(scene, access) {
  return headsetCover(scene, access) || access.icon();
}

/**
 * The full DeoVR video JSON for one scene.
 *
 * @param {{scene: object, summary?: object, markers?: object[]}} details Core's scene detail,
 *   its list summary (description, release date, performers, studios, tags) and its markers.
 */
export function toDeoVRVideo(
  details,
  { access, isFavorite = false, deviceKey = 'unknown', maxBitrate = Infinity } = {}
) {
  const { scene, summary = {}, markers = [] } = details;
  const presentation = selectDeoVRPresentation(scene);
  if (!presentation) return null;
  const rendition = selectDeoVRRendition(presentation);
  // An unavailable scene keeps its length but gets no media links.
  const durationMs = headsetDurationMs(presentation, rendition);
  const device = deovrDeviceProfile(deviceKey);
  // Scene media grants last the scene's duration plus 30 minutes (the router caps them at 6 h).
  const grant = { durationMs };
  const screen = deovrPlayback(presentation);
  // What every HLS rung and script session asks Core for, so delivery matches the JSON.
  const stream = {
    projection: lower(presentation.projection) || 'rectilinear',
    mode: screen.mode,
    device: Object.hasOwn(DEOVR_DEVICE_PROFILES, deviceKey) ? deviceKey : 'unknown',
  };
  const title = summary.title || scene.title || `Scene ${scene.id}`;
  const video = {
    title,
    videoLength: Math.floor(durationMs / 1000),
    thumbnailUrl: deovrThumbnail(scene, access),
    screenType: screen.screenType,
    stereoMode: screen.stereoMode,
    is3d: screen.is3d,
    isFavorite: Boolean(isFavorite),
    fullVideoReady: true,
    fullAccess: true,
    encodings: [],
  };

  // DeoVR's numeric id is Core's stable scene number (assigned on first read, never reused or
  // shared). An older Core without one gets no id rather than a guessed one.
  if (Number.isSafeInteger(scene.numericId) && scene.numericId > 0) video.id = scene.numericId;
  const description = summary.description || scene.description || '';
  if (description) video.description = description;
  const date = unixSeconds(summary.releaseDate || scene.releaseDate);
  if (date !== null) video.date = date;

  if (rendition) {
    const direct = directOriginal(presentation, rendition, device);
    if (direct) {
      video.encodings.push({
        name: direct.codec,
        videoSources: [
          {
            resolution: Number(rendition.height || 0),
            height: Number(rendition.height || 0),
            width: Number(rendition.width || 0),
            url: access.original(scene.id, rendition.id, direct.container, grant),
          },
        ],
      });
    }
    const rungs = hlsRungs(rendition, {
      flat: screen.screenType === 'flat',
      mode: screen.mode,
      layout: presentation.stereoLayout,
      projection: presentation.projection,
      // The eye Core crops for DeoVR's one-eye picture (flatEyeMode left): its stored region.
      eyeRegion: presentation.rendering?.leftEyeRegion,
      device,
      maxBitrate,
    });
    video.encodings.push({
      name: 'hls',
      // Each rung advertises the picture it delivers (one eye for a mono rung).
      videoSources: rungs.map((rung) => ({
        resolution: rung.height,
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
    const preview = readySeekAssetUrl(rendition, 'preview');
    if (preview) video.videoPreview = access.resource(preview, 'preview.mp4');
    // videoThumbnail is DeoVR's low-resolution seek video. The sprite image is never sent here.
    const seekVideo = readySeekAssetUrl(rendition, 'seek_video');
    if (seekVideo) video.videoThumbnail = access.resource(seekVideo, 'seek.mp4');
  }

  const chapters = chaptersOf(markers);
  if (chapters.length > 0) {
    video.timeStamps = chapters.map((marker) => ({
      ts: Math.max(0, Math.floor(Number(marker.startMs) / 1000)),
      name: marker.title || 'Chapter',
    }));
    const skipIntro = skipIntroOf(chapters);
    if (skipIntro !== null) video.skipIntro = skipIntro;
  }

  const studio = (summary.studios || [])[0];
  if (studio?.id && studio.name) {
    video.paysite = { id: deovrNumericId(studio.id), name: studio.name, is3rdParty: true };
  }
  if (summary.performers?.length) {
    video.actors = summary.performers.map((performer) => ({
      id: deovrNumericId(performer.id),
      name: performer.name,
    }));
  }
  if (summary.tags?.length) {
    video.categories = summary.tags.map((tag) => ({
      tag: { id: deovrNumericId(tag.id), name: tag.name },
    }));
  }

  const scripts = sceneScripts(presentation, rendition);
  video.isScripted = scripts.length > 0;
  if (scripts.length > 0) {
    video.fleshlight = scripts.map((script) => ({
      title: scriptTitle(title, script.axis, script.index),
      url: access.funscript(scene.id, script.rendition.id, script.axis, stream, grant),
    }));
  }
  return video;
}

/**
 * Whether a Core scene list item may be listed for DeoVR: not when every presentation it has is
 * one DeoVR cannot show (a cubemap, or a right-eye-first fisheye frame; see deovrPlayback), so a
 * list never offers a scene that then answers 404. Core's frame formats decide; an item with only
 * projections (an older Core) is judged by them; an item with neither is listed.
 */
export const deovrListable = (item) => headsetListable(item);

/**
 * DeoVR's short library entry for a Core scene list item: the four fields DeoVR documents for
 * large lists (thumbnailUrl, title, videoLength, video_url). DeoVR fetches video_url when the
 * scene is opened.
 */
export function toDeoVRLazyEntry(item, { access, baseUrl = '' } = {}) {
  const base = String(baseUrl || '').replace(/\/$/, '');
  return {
    title: item.title || `Scene ${item.id}`,
    videoLength: Math.floor(Number(item.durationMs || 0) / 1000),
    thumbnailUrl: deovrThumbnail(item, access),
    video_url: access.navigate(`${base}/deovr/video/${item.id}`),
  };
}

/** A library entry that opens another DeoVR list (a studio, a tag, the next page). */
export function toDeoVRListEntry({ title, url, image = null, access }) {
  return {
    title,
    thumbnailUrl: (image && access.resource(image, 'cover.jpg')) || access.icon(),
    video_url: access.navigate(url),
  };
}

/** DeoVR's multi-list JSON: named tabs of entries. */
export function buildDeoVRLibrary(tabs, authorized = '1') {
  return {
    authorized,
    scenes: tabs.map((tab) => ({ name: tab.name, list: tab.list })),
  };
}
