import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import { libraryAssetUrl } from '../platform/velvet/generatedAssetUrl';
import { packedEye, type PackedEye } from '../platform/velvet/stereoEye';

/** The browse fields that decide which preview clip a scene card plays, and how. */
export type ScenePreviewFields = Pick<
  CanonicalSceneListItem,
  | 'libraryId'
  | 'previewState'
  | 'previewUrl'
  | 'previewSource'
  | 'stereoPreviewState'
  | 'stereoPreviewUrl'
  | 'stereoPreview'
>;

/** Which eye of a stereo-packed clip a flat card shows, and where that eye is in the frame. */
export type PreviewEye = PackedEye;

export type ScenePreviewSelection =
  | { kind: 'none' }
  /** A flat or mono preview, played as it is. */
  | { kind: 'flat'; url: string }
  /** A stereo-packed clip of which a flat display shows the left eye only. */
  | { kind: 'one-eye'; url: string; clip: 'stereo' | 'preview'; eye: PreviewEye }
  /** The stereo clip for a display that shows each eye its own half (left|right). */
  | { kind: 'stereo'; url: string; eyeWidth: number; eyeHeight: number };

const readyUrl = (state: string | undefined, url: string | undefined, libraryId: string) =>
  state === 'ready' ? libraryAssetUrl(libraryId, url) : undefined;

/**
 * A stereo display prefers the stereo clip. A flat display prefers the ordinary preview,
 * cropping it to one eye when the source is packed. If only the stereo clip is ready,
 * a flat display can show its left eye.
 */
export const selectScenePreview = (
  scene: ScenePreviewFields,
  display: 'flat' | 'stereo' = 'flat'
): ScenePreviewSelection => {
  const previewUrl = readyUrl(scene.previewState, scene.previewUrl, scene.libraryId);
  const stereo = scene.stereoPreview;
  const stereoUrl =
    stereo?.packing === 'side_by_side'
      ? readyUrl(scene.stereoPreviewState, scene.stereoPreviewUrl, scene.libraryId)
      : '';
  if (stereoUrl && stereo && (display === 'stereo' || !previewUrl)) {
    if (display === 'stereo') {
      return {
        kind: 'stereo',
        url: stereoUrl,
        eyeWidth: stereo.eyeWidth,
        eyeHeight: stereo.eyeHeight,
      };
    }
    return {
      kind: 'one-eye',
      url: stereoUrl,
      clip: 'stereo',
      eye: { stereoLayout: 'side_by_side', index: 0 },
    };
  }
  if (!previewUrl) return { kind: 'none' };
  const eye = packedEye(scene.previewSource);
  return eye
    ? { kind: 'one-eye', url: previewUrl, clip: 'preview', eye }
    : { kind: 'flat', url: previewUrl };
};

export interface EyeCropStyle {
  width: string;
  height: string;
  left: string;
  top: string;
}

/**
 * Places a stereo-packed video in a container so that one eye covers the container, centered, and
 * the other eye is outside it. Sizes are percentages of the container, so the crop follows the
 * container's size; the video element itself must not letterbox (object-fit: fill).
 */
export const oneEyeCropStyle = (
  video: { width: number; height: number },
  container: { width: number; height: number },
  eye: PreviewEye
): EyeCropStyle | undefined => {
  if (!(video.width > 0 && video.height > 0 && container.width > 0 && container.height > 0)) {
    return undefined;
  }
  const sideBySide = eye.stereoLayout === 'side_by_side';
  const eyeAspect = sideBySide ? video.width / 2 / video.height : video.width / (video.height / 2);
  const containerAspect = container.width / container.height;
  // Cover: the eye fills the container and overflows on one axis.
  const eyeWidth = eyeAspect >= containerAspect ? eyeAspect / containerAspect : 1;
  const eyeHeight = eyeAspect >= containerAspect ? 1 : containerAspect / eyeAspect;
  const left = (1 - eyeWidth) / 2 - (sideBySide ? eye.index * eyeWidth : 0);
  const top = (1 - eyeHeight) / 2 - (sideBySide ? 0 : eye.index * eyeHeight);
  const percent = (value: number) => `${Math.round(value * 100000) / 1000}%`;
  return {
    width: percent(sideBySide ? 2 * eyeWidth : eyeWidth),
    height: percent(sideBySide ? eyeHeight : 2 * eyeHeight),
    left: percent(left),
    top: percent(top),
  };
};
