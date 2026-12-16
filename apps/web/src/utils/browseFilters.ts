import { isVerticalScene } from '../modules/browse/verticalVideo.ts';
import type { ContentFilter, VRFilter } from '../types/filters';
import type { Scene, Performer, Studio } from './contentCategory.ts';

// Tag that indicates VR content (exact match, case-insensitive)
const VR_TAGS = [
  'vr',
  'virtual reality',
  'virtual-reality',
  'virtualreality',
  '180',
  '180°',
  '180 degrees',
  '180-degree',
  '360',
  '360°',
  '360 degrees',
  '360-degree',
  'oculus',
  'quest',
  'psvr',
  'vive',
  'rift',
  'stereoscopic',
  '3d vr',
  'vr porn',
  'vrporn',
];

/** The `category` request parameter for a content setting; 'all' sends none. */
export const contentCategoryParameter = (
  contentFilter: ContentFilter | null | undefined
): Exclude<ContentFilter, 'all'> | undefined =>
  contentFilter === 'straight' || contentFilter === 'gay' || contentFilter === 'trans'
    ? contentFilter
    : undefined;

/**
 * Checks if a scene has VR tags
 */
export function isVRContent(item: Scene | Performer | Studio): boolean {
  // The server decides VR from the file (projection, stereo layout, frame shape), so a flat file
  // tagged "Virtual Reality" by a metadata provider stays flat. Tags are only a fallback for an
  // item that carries no verdict, such as an old stored snapshot, and then a tag must be one of
  // the VR names as a whole, not merely contain one ("vr" is not "Overwatch", "180" not "1080p").
  if ('isVr' in item && typeof item.isVr === 'boolean') return item.isVr;
  return item.tags?.some((tag) => VR_TAGS.includes(tag.name.trim().toLowerCase())) ?? false;
}

export function filterVRContent<T extends Scene | Performer | Studio>(
  items: T[],
  vrFilter: VRFilter
): T[] {
  if (!Array.isArray(items)) return [];
  if (!vrFilter || vrFilter === 'all') return items;
  if (vrFilter === 'clips') return items.filter((item) => 'isVr' in item && isVerticalScene(item));
  return items.filter((item) => isVRContent(item) === (vrFilter === 'vr-only'));
}
