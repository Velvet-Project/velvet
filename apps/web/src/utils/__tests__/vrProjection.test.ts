import { describe, expect, it, vi } from 'vitest';
import {
  fitVR180View,
  fitVRPosition,
  frameIsPackedSideBySide,
  getEquirectangular360TextureTransform,
  getVR180ProjectionMode,
  getVRViewAfterDrag,
  getLeftEyeSBSVideoTextureTransform,
  measurePackedSideBySideEyes,
  readPackedSideBySideEyes,
  scopeForFrame,
} from '../vrProjection';

describe('VR projection utilities', () => {
  it('enables the first projection slice only for equirectangular VR180 SBS media', () => {
    expect(getVR180ProjectionMode([{ name: 'VR180' }, { name: 'SBS' }])).toBe('vr180-sbs-left');
    expect(getVR180ProjectionMode([{ name: 'VR' }, { name: 'SBS' }])).toBeUndefined();
    expect(getVR180ProjectionMode([{ name: 'VR180' }])).toBeUndefined();
    expect(getVR180ProjectionMode([{ name: 'VR180' }, { name: 'TB' }])).toBeUndefined();
    expect(getVR180ProjectionMode([{ name: 'VR360' }, { name: 'SBS' }])).toBeUndefined();
    expect(
      getVR180ProjectionMode([{ name: 'VR180' }, { name: 'SBS' }, { name: 'FISHEYE' }])
    ).toBeUndefined();
  });

  it('selects the left half of a side-by-side frame without changing vertical UVs', () => {
    expect(getLeftEyeSBSVideoTextureTransform()).toEqual({
      repeatX: 0.5,
      repeatY: 1,
      offsetX: 0,
      offsetY: 0,
    });
  });

  it('maps a mono 2:1 frame across the whole sphere and lets yaw wrap', () => {
    expect(getEquirectangular360TextureTransform()).toEqual({
      repeatX: 1,
      repeatY: 1,
      offsetX: 0,
      offsetY: 0,
    });
    expect(
      getVRViewAfterDrag({ yaw: 170, pitch: 0 }, 200, 0, 'equirectangular-360').yaw
    ).toBeCloseTo(-166, 5);
    expect(getVRViewAfterDrag({ yaw: 0, pitch: 88 }, 0, 20, 'equirectangular-360').pitch).toBe(89);
  });

  it('treats matching 2:1 halves as one packed eye and leaves a real 360 frame whole', () => {
    const packed = new Uint8ClampedArray(8 * 4 * 4);
    for (let y = 0; y < 4; y += 1) {
      for (let x = 0; x < 4; x += 1) {
        const tone = x * 80;
        for (const eye of [0, 4]) {
          const index = (y * 8 + x + eye) * 4;
          packed[index] = tone;
          packed[index + 1] = tone;
          packed[index + 2] = tone;
          packed[index + 3] = 255;
        }
      }
    }
    const packedMeasurement = measurePackedSideBySideEyes(packed, 8, 4);
    expect(packedMeasurement).not.toBeNull();
    expect(frameIsPackedSideBySide(7260, 3630, packedMeasurement!)).toBe(true);
    const scope = scopeForFrame('equirectangular-360', 7260, 3630, packedMeasurement);
    expect(scope.repeatX).toBe(0.5);
    expect(scope.phiLength).toBe(Math.PI);
    expect(scope.wrapsYaw).toBe(false);

    const panorama = new Uint8ClampedArray(packed);
    for (let y = 0; y < 4; y += 1) {
      for (let x = 4; x < 8; x += 1) {
        const index = (y * 8 + x) * 4;
        panorama[index] = 255 - panorama[index];
        panorama[index + 1] = 255 - panorama[index + 1];
        panorama[index + 2] = 255 - panorama[index + 2];
      }
    }
    const panoramaMeasurement = measurePackedSideBySideEyes(panorama, 8, 4);
    expect(panoramaMeasurement).not.toBeNull();
    expect(frameIsPackedSideBySide(7260, 3630, panoramaMeasurement!)).toBe(false);
    expect(frameIsPackedSideBySide(1920, 1080, packedMeasurement!)).toBe(false);
  });

  it('clamps drag navigation to the useful VR180 field of view', () => {
    expect(getVRViewAfterDrag({ yaw: 84, pitch: 74 }, 100, 100)).toEqual({
      yaw: 85,
      pitch: 75,
    });
    expect(getVRViewAfterDrag({ yaw: -84, pitch: -74 }, -100, -100)).toEqual({
      yaw: -85,
      pitch: -75,
    });
  });

  it('reads a frame into a reused canvas and treats an unreadable frame as no measurement', () => {
    const video = document.createElement('video');
    Object.defineProperty(video, 'readyState', { configurable: true, value: 4 });
    Object.defineProperty(video, 'videoWidth', { value: 7680 });
    Object.defineProperty(video, 'videoHeight', { value: 3840 });
    const canvas = document.createElement('canvas');
    const getImageData = vi.fn(() => {
      throw new DOMException('tainted', 'SecurityError');
    });
    const getContext = vi
      .spyOn(canvas, 'getContext')
      .mockReturnValue({ drawImage: vi.fn(), getImageData } as unknown as CanvasRenderingContext2D);

    expect(readPackedSideBySideEyes(video, canvas)).toBeNull();
    expect(readPackedSideBySideEyes(video, canvas)).toBeNull();
    expect(getContext).toHaveBeenCalledTimes(2);
    expect(getImageData).toHaveBeenCalledTimes(2);
    expect(canvas.width).toBe(96);
    expect(canvas.height).toBe(48);

    Object.defineProperty(video, 'readyState', { configurable: true, value: 1 });
    expect(readPackedSideBySideEyes(video, canvas)).toBeNull();
    expect(getImageData).toHaveBeenCalledTimes(2);
  });
});

it('keeps VR180 corners forward when panning diagonally or resizing', () => {
  for (const aspect of [0.6, 16 / 9, 3]) {
    for (const fov of [45, 72, 90]) {
      for (const tilt of [-75, -25, 0, 25, 75]) {
        const { yaw, pitch } = fitVR180View({ yaw: 85, pitch: tilt }, fov, aspect);
        const h = Math.tan((fov * Math.PI) / 360);
        const y = (yaw * Math.PI) / 180;
        const p = (pitch * Math.PI) / 180;
        expect(Math.cos(y) * (Math.cos(p) - h * Math.abs(Math.sin(p)))).toBeGreaterThan(
          h * aspect * Math.sin(y)
        );
      }
    }
  }
  expect(fitVR180View({ yaw: 30, pitch: 0 }, 45, 1)).toEqual({ yaw: 30, pitch: 0 });
});

it('keeps rolled VR180 corners in front of the seam when leaning back', () => {
  for (const aspect of [0.55, 1.78, 3.5])
    for (const roll of [-12, 0, 12])
      for (const pitch of [-75, 0, 75]) {
        const view = fitVR180View({ yaw: 85, pitch }, 90, aspect, roll);
        const z = fitVRPosition({ ...view, roll, z: -0.12 }, 90, aspect);
        const [p, y, r] = [view.pitch, view.yaw, roll].map((a) => (a * Math.PI) / 180);
        for (const x of [-aspect, aspect])
          for (const h of [-1, 1]) {
            const u = x * Math.cos(r) - h * Math.sin(r),
              v = x * Math.sin(r) + h * Math.cos(r);
            const dz =
              (Math.cos(y) * (Math.cos(p) - v * Math.sin(p)) + u * Math.sin(y)) /
              Math.hypot(1, x, h);
            expect(z + 0.79 * dz).toBeGreaterThan(0);
          }
      }
});
