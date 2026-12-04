/** A short name for a decoded frame: flat video by height (1080p), VR by its K name (5.7K). */
export function qualityLabel(width: number, height: number, vr: boolean): string {
  if (!width || !height) return '';
  if (vr) {
    if (width >= 7680) return '8K';
    if (width >= 5760) return '5.7K';
    if (width >= 3840) return '4K';
  }
  return `${height}p`;
}
