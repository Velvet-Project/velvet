// The resolution class of a version, as Web names it (platform/velvet/presentationSpecs.ts).
// Highest first; VR classes by the long edge, flat ones by the short edge.
const K_CLASSES = [
  ['8K', 7296, 4104],
  ['7K', 6800, 3825],
  ['6K', 5472, 3078],
  ['5K', 4864, 2736],
  ['4K', 3648, 2052],
];
const VR_LOW_CLASSES = [
  ['3K', 2736],
  ['2K', 1824],
];
const FLAT_LOW_CLASSES = [
  ['1440p', 1368],
  ['1080p', 1026],
  ['720p', 684],
  ['480p', 456],
];

/** The resolution class of one version, or '' when its size is unknown. */
export const headsetResolutionClass = (width, height, vr) => {
  if (!(width > 0) || !(height > 0)) return '';
  const longEdge = Math.max(width, height);
  const shortEdge = Math.min(width, height);
  const k = K_CLASSES.find(([, vrMinimum, flatMinimum]) =>
    vr ? longEdge >= vrMinimum : shortEdge >= flatMinimum
  );
  if (k) return k[0];
  if (vr) {
    const low = VR_LOW_CLASSES.find(([, minimum]) => longEdge >= minimum);
    return low ? low[0] : `${shortEdge}p`;
  }
  const low = FLAT_LOW_CLASSES.find(([, minimum]) => shortEdge >= minimum);
  return low ? low[0] : `${shortEdge}p`;
};
