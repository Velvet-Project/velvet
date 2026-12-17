export type VRProjectionMode = 'vr180-sbs-left' | 'equirectangular-360';

/**
 * The VR viewer cannot take the video frame as one WebGL texture (above
 * MAX_TEXTURE_SIZE, or the upload failed). A plan inside the limit plays.
 */
export class VRTextureLimitError extends Error {
  constructor(message: string) {
    super(message);
    this.name = 'VRTextureLimitError';
  }
}

export const isVRTextureLimitError = (error: unknown): boolean =>
  error instanceof VRTextureLimitError ||
  (error instanceof Error && error.name === 'VRTextureLimitError');

export interface VRTextureTransform {
  repeatX: number;
  repeatY: number;
  offsetX: number;
  offsetY: number;
}

export interface VRViewAngles {
  yaw: number;
  pitch: number;
}

const clamp = (value: number, minimum: number, maximum: number): number =>
  Math.min(maximum, Math.max(minimum, value));

export function getVR180ProjectionMode(
  tags: Array<{ name: string }> = []
): VRProjectionMode | undefined {
  const names = tags.map((tag) => tag.name.trim().toUpperCase());
  const hasExplicitVR180 = names.some(
    (name) =>
      name === 'VR180' ||
      name === 'VR 180' ||
      name === '180VR' ||
      name === '180 VR' ||
      name.includes('VR180') ||
      name.includes('VR 180')
  );
  const hasExplicitSBS = names.some(
    (name) =>
      name === 'SBS' ||
      name.includes('SIDE-BY-SIDE') ||
      name.includes('SIDE BY SIDE') ||
      name.includes('LEFT-RIGHT') ||
      name === 'LR'
  );
  const hasIncompatibleProjection = names.some(
    (name) =>
      name.includes('360') ||
      name.includes('FISHEYE') ||
      name.includes('MKX200') ||
      name.includes('MKX220') ||
      name.includes('RF52') ||
      name.includes('VRCA')
  );
  const hasTopBottomPacking = names.some(
    (name) =>
      name === 'TB' ||
      name === 'OU' ||
      name.includes('TOP-BOTTOM') ||
      name.includes('TOP BOTTOM') ||
      name.includes('OVER-UNDER') ||
      name.includes('OVER UNDER')
  );

  return hasExplicitVR180 && hasExplicitSBS && !hasIncompatibleProjection && !hasTopBottomPacking
    ? 'vr180-sbs-left'
    : undefined;
}

export function getLeftEyeSBSVideoTextureTransform(): VRTextureTransform {
  return {
    repeatX: 0.5,
    repeatY: 1,
    offsetX: 0,
    offsetY: 0,
  };
}

export function getEquirectangular360TextureTransform(): VRTextureTransform {
  return {
    repeatX: 1,
    repeatY: 1,
    offsetX: 0,
    offsetY: 0,
  };
}

export interface ProjectionScope {
  repeatX: number;
  repeatY: number;
  offsetX: number;
  offsetY: number;
  phiStart: number;
  phiLength: number;
  yawMin: number;
  yawMax: number;
  pitchMin: number;
  pitchMax: number;
  wrapsYaw: boolean;
}

export function projectionScopeForMode(mode: VRProjectionMode): ProjectionScope {
  switch (mode) {
    case 'equirectangular-360':
      return {
        repeatX: 1,
        repeatY: 1,
        offsetX: 0,
        offsetY: 0,
        phiStart: Math.PI,
        phiLength: Math.PI * 2,
        yawMin: -180,
        yawMax: 180,
        pitchMin: -89,
        pitchMax: 89,
        wrapsYaw: true,
      };
    case 'vr180-sbs-left':
      return {
        repeatX: 0.5,
        repeatY: 1,
        offsetX: 0,
        offsetY: 0,
        phiStart: Math.PI,
        phiLength: Math.PI,
        yawMin: -85,
        yawMax: 85,
        pitchMin: -75,
        pitchMax: 75,
        wrapsYaw: false,
      };
    default: {
      const unhandled: never = mode;
      throw new Error(`Unknown projection mode ${unhandled}`);
    }
  }
}

export function scopeForFrame(
  namedMode: VRProjectionMode,
  width: number,
  height: number,
  measurement: PackedEyeMeasurement | null
): ProjectionScope {
  const namedScope = projectionScopeForMode(namedMode);
  if (
    namedScope.repeatX === 1 &&
    measurement &&
    frameIsPackedSideBySide(width, height, measurement)
  ) {
    return projectionScopeForMode('vr180-sbs-left');
  }
  return namedScope;
}

export interface PackedEyeMeasurement {
  medianAbsoluteDifference: number;
  contentSpread: number;
}

const MIN_PACKED_EYE_SPREAD = 16;
const MAX_PACKED_EYE_MEDIAN = 16;

export function measurePackedSideBySideEyes(
  pixels: Uint8ClampedArray,
  width: number,
  height: number
): PackedEyeMeasurement | null {
  if (width < 4 || height < 2 || pixels.length < width * height * 4) return null;
  const half = Math.floor(width / 2);
  const stepX = Math.max(1, Math.floor(half / 24));
  const stepY = Math.max(1, Math.floor(height / 24));
  const differences: number[] = [];
  const luminance: number[] = [];
  for (let y = 0; y < height; y += stepY) {
    for (let x = 0; x < half; x += stepX) {
      const left = (y * width + x) * 4;
      const right = (y * width + x + half) * 4;
      differences.push(
        (Math.abs(pixels[left] - pixels[right]) +
          Math.abs(pixels[left + 1] - pixels[right + 1]) +
          Math.abs(pixels[left + 2] - pixels[right + 2])) /
          3
      );
      luminance.push(pixels[left] * 0.2126 + pixels[left + 1] * 0.7152 + pixels[left + 2] * 0.0722);
    }
  }
  if (differences.length === 0) return null;
  const meanLuminance = luminance.reduce((total, value) => total + value, 0) / luminance.length;
  const contentSpread =
    luminance.reduce((total, value) => total + Math.abs(value - meanLuminance), 0) /
    luminance.length;
  const sorted = [...differences].sort((left, right) => left - right);
  return {
    medianAbsoluteDifference: sorted[Math.floor(sorted.length / 2)] ?? 0,
    contentSpread,
  };
}

// A mono 360 frame and a side-by-side VR180 frame are both 2:1. Most pixels in
// a stereo pair match; a watermark or the frame edge can pull the average up,
// so the median is what decides.
export function frameIsPackedSideBySide(
  width: number,
  height: number,
  measurement: PackedEyeMeasurement
): boolean {
  if (height < 1) return false;
  const ratio = width / height;
  if (ratio < 1.9 || ratio > 2.1) return false;
  return (
    measurement.contentSpread >= MIN_PACKED_EYE_SPREAD &&
    measurement.medianAbsoluteDifference <= MAX_PACKED_EYE_MEDIAN
  );
}

/** Whether the video has a decoded frame that can be sampled. */
export function videoHasSampleableFrame(video: HTMLVideoElement): boolean {
  return (
    video.readyState >= HTMLMediaElement.HAVE_CURRENT_DATA &&
    video.videoWidth >= 2 &&
    video.videoHeight >= 1
  );
}

/**
 * Samples the current frame. Pass a canvas to reuse it across samples; a cross-origin
 * (tainted) or undecodable frame reads as null rather than as a measurement.
 */
export function readPackedSideBySideEyes(
  video: HTMLVideoElement,
  canvas: HTMLCanvasElement = document.createElement('canvas')
): PackedEyeMeasurement | null {
  if (!videoHasSampleableFrame(video)) return null;
  const sampleWidth = 96;
  const sampleHeight = 48;
  if (canvas.width !== sampleWidth) canvas.width = sampleWidth;
  if (canvas.height !== sampleHeight) canvas.height = sampleHeight;
  const context = canvas.getContext('2d', { willReadFrequently: true });
  if (!context) return null;
  try {
    context.drawImage(video, 0, 0, sampleWidth, sampleHeight);
    return measurePackedSideBySideEyes(
      context.getImageData(0, 0, sampleWidth, sampleHeight).data,
      sampleWidth,
      sampleHeight
    );
  } catch {
    return null;
  }
}

const wrapYaw = (yaw: number): number => {
  const wrapped = (((yaw + 180) % 360) + 360) % 360;
  return wrapped - 180;
};

export function dragWithinScope(
  current: VRViewAngles,
  deltaX: number,
  deltaY: number,
  scope: ProjectionScope
): VRViewAngles {
  const yaw = current.yaw + deltaX * 0.12;
  const pitch = clamp(current.pitch + deltaY * 0.12, scope.pitchMin, scope.pitchMax);
  if (scope.wrapsYaw) {
    return { yaw: wrapYaw(yaw), pitch };
  }
  return { yaw: clamp(yaw, scope.yawMin, scope.yawMax), pitch };
}

export function getVRViewAfterDrag(
  current: VRViewAngles,
  deltaX: number,
  deltaY: number,
  mode: VRProjectionMode = 'vr180-sbs-left'
): VRViewAngles {
  return dragWithinScope(current, deltaX, deltaY, projectionScopeForMode(mode));
}

// Bound the rotated viewport by its upright rectangle before fitting the hemisphere.
function viewBounds(fov: number, aspect: number, roll: number) {
  const h = Math.tan((fov * Math.PI) / 360);
  const r = (Math.abs(roll) * Math.PI) / 180;
  return {
    width: h * (aspect * Math.cos(r) + Math.sin(r)),
    height: h * (Math.cos(r) + aspect * Math.sin(r)),
  };
}

export function fitVR180View(
  view: VRViewAngles,
  verticalFov: number,
  aspect: number,
  roll = 0
): VRViewAngles {
  const radians = Math.PI / 180;
  const { width, height } = viewBounds(verticalFov, aspect, roll);
  const maxPitch = Math.max(0, 89 - Math.atan(height) / radians);
  const pitch = clamp(view.pitch, -maxPitch, maxPitch);
  const angle = Math.abs(pitch) * radians;
  const forward = Math.cos(angle) - height * Math.sin(angle);
  const maxYaw = Math.max(0, Math.atan2(forward, width) / radians - 1);
  return { pitch, yaw: clamp(view.yaw, -maxYaw, maxYaw) };
}

// The camera remains within 0.21 radii of center. Even the shortest ray travels
// at least 0.79 radii, so limit retreat before its nearest corner crosses z=0.
export function fitVRPosition(
  pose: VRViewAngles & { roll: number; z: number },
  fov: number,
  aspect: number
) {
  const { width, height } = viewBounds(fov, aspect, pose.roll);
  const yaw = (Math.abs(pose.yaw) * Math.PI) / 180;
  const pitch = (Math.abs(pose.pitch) * Math.PI) / 180;
  const forward =
    Math.cos(yaw) * (Math.cos(pitch) - height * Math.sin(pitch)) - width * Math.sin(yaw);
  return Math.max(pose.z, (-0.78 * forward) / Math.hypot(1, width, height));
}

export function clampVRFieldOfView(fieldOfView: number): number {
  return clamp(fieldOfView, 45, 90);
}
