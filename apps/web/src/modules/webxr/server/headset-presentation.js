// How a headset shows a Core presentation, in names no player owns; encoders map them.
const lower = (value) =>
  String(value || '')
    .trim()
    .toLowerCase();

export const isRightFirst = (eyeOrder) => lower(eyeOrder).replace(/-/g, '_') === 'right_first';

// Named fisheye lens profiles; other fisheye footage uses the generic lens.
const NAMED_LENSES = [
  ['mkx200', /mkx[\s_-]*200/],
  ['mkx220', /mkx[\s_-]*220/],
  ['rf52', /rf[\s_-]*5\.?2/],
  ['vrca220', /vrca[\s_-]*220/],
];

export const namedLens = (lensProfile) => {
  const value = lower(lensProfile);
  return NAMED_LENSES.find(([, pattern]) => pattern.test(value))?.[0] || '';
};

const surfaceOf = (presentation, projection, lens) => {
  if (!projection || projection === 'rectilinear' || projection === 'flat') return 'flat';
  if (projection === 'cubemap_360') return 'cubemap';
  if (projection === 'equirectangular_360') return 'sphere';
  if (projection === 'equirectangular_180') return 'hemisphere';
  if (projection.startsWith('fisheye') || lens) return 'fisheye';
  if (projection === 'equirectangular') {
    const wide =
      Number(presentation.horizontalFov || 0) >= 300 || lower(presentation.kind) === 'vr360';
    return wide ? 'sphere' : 'hemisphere';
  }
  return 'hemisphere';
};

/** The presentation's own frame. */
export function headsetFrame(presentation = {}) {
  const projection = lower(presentation.projection);
  const lens = namedLens(presentation.lensProfile);
  const layout = lower(presentation.stereoLayout);
  const stereo = layout === 'side_by_side' ? 'sbs' : layout === 'top_bottom' ? 'tb' : 'mono';
  return {
    surface: surfaceOf(presentation, projection, lens),
    lens,
    stereo,
    rightFirst: stereo !== 'mono' && isRightFirst(presentation.eyeOrder),
  };
}

// What a client draws itself: cubemaps, and stereo with the right eye first. Default: neither.
const capabilitiesOf = (value) => (value && typeof value === 'object' ? value : {});

/**
 * What Core delivers. Without the client capability, right-first stereo becomes one flat eye
 * and a cubemap is never showable.
 */
export function headsetDelivery(presentation = {}, capabilities = {}) {
  const { cubemap = false, eyeOrder = false } = capabilitiesOf(capabilities);
  const frame = headsetFrame(presentation);
  if (frame.surface === 'cubemap') {
    const showable = Boolean(cubemap) && (!frame.rightFirst || Boolean(eyeOrder));
    return { ...frame, mode: 'immersive', showable };
  }
  if (frame.rightFirst && !eyeOrder) {
    // Core cannot derive a flat eye from a fisheye lens.
    const fisheye = frame.surface === 'fisheye' || Boolean(frame.lens);
    return {
      surface: 'flat',
      lens: '',
      stereo: 'mono',
      rightFirst: false,
      mode: 'mono',
      showable: !fisheye,
    };
  }
  const flatMono = frame.surface === 'flat' && frame.stereo === 'mono';
  return { ...frame, mode: flatMono ? 'flat' : 'immersive', showable: true };
}

export const headsetShowable = (presentation, capabilities) =>
  headsetDelivery(presentation || {}, capabilities).showable;

const KNOWN_PROJECTIONS = new Set([
  '',
  'flat',
  'rectilinear',
  'equirectangular',
  'equirectangular_180',
  'equirectangular_360',
  'cubemap_360',
]);
const KNOWN_LAYOUTS = new Set(['', 'mono', 'side_by_side', 'top_bottom']);

/** Why a presentation is not shown: '' (none), 'format_unknown' or 'format_unsupported'. */
export function headsetFormatProblem(presentation, capabilities) {
  const projection = lower(presentation?.projection);
  const known =
    (KNOWN_PROJECTIONS.has(projection) || projection.startsWith('fisheye')) &&
    KNOWN_LAYOUTS.has(lower(presentation?.stereoLayout));
  if (!known) return 'format_unknown';
  return headsetShowable(presentation, capabilities) ? '' : 'format_unsupported';
}

/** Whether a Core list item may be listed: frame formats decide, else projections, else yes. */
export function headsetListable(item, capabilities) {
  const formats = Array.isArray(item?.presentationFormats) ? item.presentationFormats : [];
  if (formats.length > 0) return formats.some((format) => headsetShowable(format, capabilities));
  const { cubemap = false } = capabilitiesOf(capabilities);
  const projections = Array.isArray(item?.projections) ? item.projections : [];
  return (
    projections.length === 0 ||
    projections.some((projection) => cubemap || lower(projection) !== 'cubemap_360')
  );
}

/** A presentation's renditions with a file available now. */
export const availableRenditions = (presentation) =>
  (presentation?.renditions || []).filter((rendition) =>
    (rendition.availability || []).some(
      (location) => location.available && location.source?.enabled !== false
    )
  );

/** The tallest rendition, then the highest bitrate; null for none. */
export const largestRendition = (renditions) =>
  renditions
    .slice()
    .sort(
      (left, right) =>
        Number(right.height || 0) - Number(left.height || 0) ||
        Number(right.bitrate || 0) - Number(left.bitrate || 0)
    )[0] || null;

/**
 * The presentation a client plays: the first available immersive one, else the first available
 * one, among those it can show; null when there is none.
 */
export function selectHeadsetPresentation(scene, capabilities) {
  const presentations = (scene?.editions || [])
    .flatMap((edition) => edition.presentations || [])
    .filter((presentation) => headsetShowable(presentation, capabilities));
  return (
    presentations.find(
      (presentation) =>
        headsetFrame(presentation).surface !== 'flat' &&
        availableRenditions(presentation).length > 0
    ) ||
    presentations.find((presentation) => availableRenditions(presentation).length > 0) ||
    presentations[0] ||
    null
  );
}

/** The rendition a client plays; null when no file is available, so no media links are sent. */
export const selectHeadsetRendition = (presentation) =>
  largestRendition(availableRenditions(presentation));

/** A scene's length: the played rendition's, else its largest one's (an unavailable scene). */
export const headsetDurationMs = (presentation, rendition) =>
  Math.max(
    0,
    Number((rendition || largestRendition(presentation?.renditions || []))?.durationMs || 0)
  );
