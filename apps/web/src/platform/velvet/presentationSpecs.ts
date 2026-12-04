const FLAT_PROJECTIONS = new Set(['', 'flat', 'rectilinear', '2d']);
const MONO_LAYOUTS = new Set(['', 'mono', 'none', '2d']);

/** Core's VR rule (presentationIsVRSQL): a non-flat projection or a stereo layout. */
export const isVRPresentation = (presentation: {
  projection: string;
  stereoLayout: string;
}): boolean =>
  !FLAT_PROJECTIONS.has(presentation.projection.toLowerCase()) ||
  !MONO_LAYOUTS.has(presentation.stereoLayout.toLowerCase());

/** Whether the stream carries a VR frame, including when the client displays one eye. */
export const playsFullVRFrame = (presentation?: {
  projection?: string;
  stereoLayout?: string;
  viewMode?: string;
}): boolean => {
  if (presentation?.viewMode === 'immersive' || presentation?.viewMode === 'viewport_2d')
    return true;
  if (presentation?.viewMode === 'derived_2d') return false;
  return isVRPresentation({
    projection: presentation?.projection ?? '',
    stereoLayout: presentation?.stereoLayout ?? '',
  });
};

// Resolution classes, highest first. VR studios name versions by the frame's long edge in
// thousands of pixels (8K, 6K…); flat video by its short edge (2160p is 4K, then 1440p…). The
// floor of each class is about 95% of its nominal size, so 3840 and 4096 wide are both 4K.
const K_CLASSES: ReadonlyArray<[label: string, vrLongEdge: number, flatShortEdge: number]> = [
  ['8K', 7296, 4104],
  ['7K', 6800, 3825],
  ['6K', 5472, 3078],
  ['5K', 4864, 2736],
  ['4K', 3648, 2052],
];
const VR_LOW_CLASSES: ReadonlyArray<[label: string, minimumLongEdge: number]> = [
  ['3K', 2736],
  ['2K', 1824],
];
const FLAT_LOW_CLASSES: ReadonlyArray<[label: string, minimumShortEdge: number]> = [
  ['1440p', 1368],
  ['1080p', 1026],
  ['720p', 684],
  ['480p', 456],
];

/** The resolution class of one version, or '' when its size is unknown. */
export const resolutionClass = (width: number, height: number, vr: boolean): string => {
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

// Named classes in the order studios list them (8K … 2K, then 1440p …); any other `NNNp` class
// sorts by its line count below them.
const RANKED_CLASSES = [
  ...K_CLASSES.map(([label]) => label),
  ...VR_LOW_CLASSES.map(([label]) => label),
  ...FLAT_LOW_CLASSES.map(([label]) => label),
];
export const resolutionRank = (label: string): number => {
  const index = RANKED_CLASSES.indexOf(label);
  return index >= 0 ? 100_000 - index : Number.parseInt(label, 10) || 0;
};
