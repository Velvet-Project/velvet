import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

type VideoSummary = Pick<
  CanonicalSceneListItem,
  'id' | 'libraryId' | 'contentType' | 'isVr' | 'width' | 'height'
>;

export function isVerticalScene(item: {
  contentType?: string;
  isVr?: boolean;
  width?: number;
  height?: number;
}): boolean {
  const { width = 0, height = 0 } = item;
  return (
    item.contentType === 'scene' &&
    item.isVr === false &&
    Number.isSafeInteger(width) &&
    Number.isSafeInteger(height) &&
    width > 0 &&
    height > width
  );
}

// Only for already authorized, ranked summaries. The player still has to
// verify the selected version's display orientation and availability.
export function verticalVideoCandidates<T extends VideoSummary>(items: readonly T[]): T[] {
  const seen = new Set<string>();
  return items.filter((item) => {
    const { libraryId, id } = item;
    if (!libraryId || !id || !isVerticalScene(item)) return false;
    const key = JSON.stringify([libraryId, id]);
    if (seen.has(key)) return false;
    seen.add(key);
    return true;
  });
}
