// The Hub's JSON (/api/headset/v1) from Velvet's neutral headset library. It only formats.
import { deovrDeviceProfile, headsetDeviceForLimits } from './deovr-devices.js';
import { headsetMediaSources } from './headset-media.js';
import {
  availableRenditions,
  headsetDelivery,
  headsetDurationMs,
  headsetFormatProblem,
  headsetFrame,
  largestRendition,
  selectHeadsetPresentation,
} from './headset-presentation.js';
import { headsetResolutionClass } from './headset-quality.js';
import { headsetChapters, headsetSeekTimeline } from './headset-scene-extras.js';

// The Hub swaps eyes itself and draws no cubemaps in v1.
export const HUB_CAPABILITIES = Object.freeze({ cubemap: false, eyeOrder: true });
export const V1_PAGE_SIZE = 24;

const MAX_CARD_PERFORMERS = 5;

const lower = (value) =>
  String(value || '')
    .trim()
    .toLowerCase();

const named = (entry) => ({ id: entry.id, name: entry.name });

/** The first format problem, when none of the formats is free of problems; else ''. */
const listProblem = (formats) => {
  const problems = formats.map((format) => headsetFormatProblem(format, HUB_CAPABILITIES));
  return problems.every(Boolean) ? problems[0] || '' : '';
};

/** One scene as a list card. `item` is a Core scene summary (list item). */
export function toV1Card(item, { progress = null, favorite = null } = {}) {
  const formats = Array.isArray(item.presentationFormats) ? item.presentationFormats : [];
  const vr = item.isVr === true;
  return {
    id: item.id,
    title: item.title || '',
    durationMs: Math.max(0, Number(item.durationMs || 0)),
    image: item.artworkState === 'ready' && item.artworkUrl ? item.artworkUrl : null,
    releaseDate: item.releaseDate || '',
    studio: item.studios?.[0] ? named(item.studios[0]) : null,
    performers: (item.performers || []).slice(0, MAX_CARD_PERFORMERS).map(named),
    quality: headsetResolutionClass(Number(item.width || 0), Number(item.height || 0), vr),
    vr,
    progress,
    favorite,
    problem: formats.length > 0 ? listProblem(formats) : '',
  };
}

const v1Format = (delivery) => ({
  surface: delivery.surface,
  stereo: delivery.stereo,
  lens: delivery.lens,
  swapEyes: Boolean(delivery.rightFirst),
});

const isVrFrame = (presentation) => {
  const frame = headsetFrame(presentation);
  return frame.surface !== 'flat' || frame.stereo !== 'mono';
};

/**
 * The presentation the Hub plays: the first free of format problems (then the usual choice among
 * those). Without one, `problem` is the first presentation's problem; no presentation at all is
 * `no_file`.
 */
function chooseV1Presentation(scene) {
  const all = (scene?.editions || []).flatMap((edition) => edition.presentations || []);
  const clean = all.filter((presentation) => !headsetFormatProblem(presentation, HUB_CAPABILITIES));
  const presentation = selectHeadsetPresentation(
    { editions: [{ presentations: clean }] },
    HUB_CAPABILITIES
  );
  if (presentation) return { presentation, problem: '' };
  const problem = all.length ? headsetFormatProblem(all[0], HUB_CAPABILITIES) : 'no_file';
  return { presentation: null, problem };
}

// The edition that holds a presentation, whose marker timings the panel's chapters use.
const editionOf = (scene, presentation) =>
  (scene?.editions || []).find((edition) => (edition.presentations || []).includes(presentation));

/** The panel presentation's generated timeline (WebVTT) path; '' when it has none. */
export function v1SeekTimeline(details) {
  const { presentation } = chooseV1Presentation(details?.scene);
  return presentation ? headsetSeekTimeline(presentation) : '';
}

/** A rendition as the Hub names it: its id, resolution class and size. */
const qualityOf = (presentation, rendition) => ({
  id: rendition.id,
  label: headsetResolutionClass(
    Number(rendition.width || 0),
    Number(rendition.height || 0),
    isVrFrame(presentation)
  ),
  width: Number(rendition.width || 0),
  height: Number(rendition.height || 0),
});

const qualitiesOf = (presentation) =>
  availableRenditions(presentation)
    .slice()
    .sort((left, right) => Number(right.height || 0) - Number(left.height || 0))
    .map((rendition) => qualityOf(presentation, rendition));

/** One scene's panel; says why it cannot be played and never carries a media URL. */
export function toV1Panel(
  details,
  {
    favorite = null,
    studioFollowed = null,
    resumeMs = null,
    personalization = null,
    seek = null,
  } = {}
) {
  const { scene, summary = {} } = details;
  const { presentation, problem } = chooseV1Presentation(scene);
  const best = presentation ? largestRendition(availableRenditions(presentation)) : null;
  const card = toV1Card(
    {
      ...scene,
      ...summary,
      artworkState: summary.artworkState ?? scene.artworkState,
      artworkUrl: summary.artworkUrl ?? scene.artworkUrl,
      width: best?.width,
      height: best?.height,
      isVr: presentation ? isVrFrame(presentation) : false,
      durationMs: presentation ? headsetDurationMs(presentation, best) : summary.durationMs,
      presentationFormats: undefined,
    },
    { favorite }
  );
  const playable = Boolean(best);
  return {
    scene: {
      ...card,
      // The panel lists the whole cast; cards keep five.
      performers: (summary.performers ?? scene.performers ?? []).map(named),
      problem: playable ? '' : problem || 'no_file',
      description: summary.description || scene.description || '',
      tags: (summary.tags || []).map(named),
    },
    favorite,
    studioFollowed,
    resumeMs,
    personalization,
    playable,
    reason: playable ? null : problem || 'no_file',
    format: presentation ? v1Format(headsetDelivery(presentation, HUB_CAPABILITIES)) : null,
    qualities: presentation ? qualitiesOf(presentation) : [],
    chapters: headsetChapters(details.markers, editionOf(scene, presentation)?.id),
    // The timeline preview sheet (headset-scene-extras.js); none for a scene that cannot play.
    seek: playable ? seek : null,
    preview: null,
  };
}

/**
 * What the Hub plays and which rendition: the original when its device decodes it, then HLS; null
 * when unplayable. An events URL passed in is kept.
 */
export function toV1Play(
  details,
  { access, limits = {}, qualityId = '', resumeMs = null, events = '' } = {}
) {
  const { scene } = details;
  const { presentation } = chooseV1Presentation(scene);
  if (!presentation) return null;
  const renditions = availableRenditions(presentation);
  const rendition =
    renditions.find((item) => item.id === qualityId) || largestRendition(renditions);
  if (!rendition) return null;
  const delivery = headsetDelivery(presentation, HUB_CAPABILITIES);
  const durationMs = headsetDurationMs(presentation, rendition);
  const grant = { durationMs };
  const deviceKey = headsetDeviceForLimits(limits);
  const profile = deovrDeviceProfile(deviceKey);
  const maxHevcLevel =
    deviceKey === 'unknown' && limits.maxHevcLevel >= 10
      ? Math.min(limits.maxHevcLevel, 62)
      : undefined;
  const stream = {
    projection: lower(presentation.projection) || 'rectilinear',
    mode: delivery.mode,
    device: deviceKey,
    maxHevcLevel,
  };
  const { direct, rungs } = headsetMediaSources(scene, presentation, rendition, delivery, {
    access,
    device: maxHevcLevel === undefined ? profile : { ...profile, maxHevcLevel },
    stream,
    grant,
  });
  return {
    format: v1Format(delivery),
    durationMs,
    resumeMs,
    quality: qualityOf(presentation, rendition),
    sources: [
      ...(direct
        ? [
            {
              kind: 'original',
              codec: direct.codec,
              width: direct.width,
              height: direct.height,
              url: direct.url,
            },
          ]
        : []),
      ...rungs.map((rung) => ({
        kind: 'hls',
        width: rung.width,
        height: rung.height,
        url: rung.url,
      })),
    ],
    events: events || access.playbackEvents?.(scene.id, grant) || null,
  };
}
