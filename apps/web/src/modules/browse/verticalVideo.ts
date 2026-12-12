import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

type VideoSummary = Pick<
  CanonicalSceneListItem,
  'id' | 'libraryId' | 'contentType' | 'isVr' | 'width' | 'height'
>;

// Only for already authorized, ranked summaries. The player still has to
// verify the selected version's display orientation and availability.
export function verticalVideoCandidates<T extends VideoSummary>(items: readonly T[]): T[] {
  const seen = new Set<string>();
  return items.filter(({ libraryId, id, contentType, isVr, width, height }) => {
    if (
      !libraryId ||
      !id ||
      contentType !== 'scene' ||
      isVr !== false ||
      !Number.isSafeInteger(width) ||
      !Number.isSafeInteger(height) ||
      width <= 0 ||
      height <= width
    )
      return false;
    const key = JSON.stringify([libraryId, id]);
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}
