// Scene extras for the Hub: chapters, the seek preview sheet and related-scene feedback order.
import {
  GENERATED_CONTENT_URL,
  parseGeneratedThumbnailTimeline,
} from '../../../platform/velvet/generatedAssetContent.ts';
import {
  applyRecommendationFeedback,
  feedbackMatches,
} from '../../recommendations/feedbackOrder.ts';
import { availableRenditions } from './headset-presentation.js';

// Sprite cues resolve against the timeline's path on a stand-in origin; only paths are kept.
const PARSE_ORIGIN = 'http://velvet.invalid';

/** A scene's chapters from Core's markers, as Web's player reads them (sceneChapters). */
export function headsetChapters(markers, editionId) {
  return (Array.isArray(markers) ? markers : [])
    .filter((marker) => marker?.id && typeof marker.title === 'string' && marker.title)
    .map((marker) => {
      const timing = (marker.editionTimings || []).find((item) => item?.editionId === editionId);
      const endMs = timing ? timing.endMs : marker.endMs;
      return {
        id: String(marker.id),
        startMs: Math.max(0, Number(timing?.startMs ?? marker.startMs) || 0),
        endMs: Number.isFinite(endMs) ? endMs : null,
        title: marker.title,
      };
    })
    .sort((left, right) => left.startMs - right.startMs || left.id.localeCompare(right.id))
    .map(({ startMs, endMs, title }) => ({ startMs, endMs, title }));
}

/** A presentation's generated timeline: its tallest available rendition's ready one; '' for none. */
export function headsetSeekTimeline(presentation) {
  const renditions = availableRenditions(presentation)
    .slice()
    .sort((left, right) => Number(right.height || 0) - Number(left.height || 0));
  for (const rendition of renditions) {
    const timeline = (rendition.seekAssets || []).find(
      (asset) =>
        asset?.type === 'vtt' &&
        asset.status === 'ready' &&
        GENERATED_CONTENT_URL.test(String(asset.url || ''))
    );
    if (timeline) return timeline.url;
  }
  return '';
}

/** A generated timeline as one evenly tiled seek sheet, or null when it is not one. */
export function headsetSeekSheet(source, timelineUrl) {
  let cues;
  try {
    cues = parseGeneratedThumbnailTimeline(
      String(source ?? ''),
      new URL(timelineUrl, PARSE_ORIGIN)
    );
  } catch {
    return null;
  }
  const [first] = cues;
  const intervalMs = first.end - first.start;
  const { url, width: tileWidth, height: tileHeight } = first;
  const columns = Math.max(...cues.map((cue) => cue.x)) / tileWidth + 1;
  const rows = Math.max(...cues.map((cue) => cue.y)) / tileHeight + 1;
  if (!Number.isInteger(columns) || !Number.isInteger(rows)) return null;
  const tiled = cues.every(
    (cue, index) =>
      cue.url === url &&
      cue.width === tileWidth &&
      cue.height === tileHeight &&
      cue.start === index * intervalMs &&
      cue.x === (index % columns) * tileWidth &&
      cue.y === Math.floor(index / columns) * tileHeight
  );
  return tiled ? { url, intervalMs, columns, rows, tileWidth, tileHeight } : null;
}

/** Whether recommendation feedback dismissed a scene (Web's feedbackOrder.ts). */
export const headsetFeedbackDismissed = (scene, feedback) =>
  (feedback || []).some((row) => row?.action === 'dismiss' && feedbackMatches(scene, row));

/** Scenes in feedback order, as Web's related scenes: "less" sinks, "more" rises. */
export const headsetFeedbackOrder = (scenes, feedback) =>
  applyRecommendationFeedback(scenes, feedback || []);
