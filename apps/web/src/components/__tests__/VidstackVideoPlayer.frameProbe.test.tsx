import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';

vi.mock('@vidstack/react', () => ({
  MediaPlayer: ({ children }: React.PropsWithChildren<Record<string, unknown>>) => (
    <div data-testid="mock-media-player" data-media-player="">
      {children}
    </div>
  ),
  SeekButton: ({ seconds, ...props }: React.PropsWithChildren<{ seconds: number }>) => (
    <button data-seconds={seconds} {...props} />
  ),
  Poster: () => <div data-testid="mock-poster" />,
  MediaProvider: ({ children }: React.PropsWithChildren) => (
    <div>
      {children}
      <video data-testid="mock-media-provider" />
    </div>
  ),
  Track: () => null,
  isHLSProvider: () => false,
}));

vi.mock('@vidstack/react/player/layouts/default', () => ({
  DefaultVideoLayout: () => <div data-testid="mock-default-video-layout" />,
  DefaultMenuItem: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  defaultLayoutIcons: {},
}));

vi.mock('../VR180ProjectionSurface', () => ({
  default: () => <div data-testid="mock-vr180-projection" />,
}));

const SAMPLE_WIDTH = 96;
const SAMPLE_HEIGHT = 48;

/** A frame whose two halves match and carry visible content: a packed side-by-side pair. */
const packedFrame = (): Uint8ClampedArray => {
  const pixels = new Uint8ClampedArray(SAMPLE_WIDTH * SAMPLE_HEIGHT * 4);
  const half = SAMPLE_WIDTH / 2;
  for (let y = 0; y < SAMPLE_HEIGHT; y += 1) {
    for (let x = 0; x < half; x += 1) {
      const value = (x * 11 + y * 7) % 256;
      for (const column of [x, x + half]) {
        const offset = (y * SAMPLE_WIDTH + column) * 4;
        pixels[offset] = value;
        pixels[offset + 1] = value;
        pixels[offset + 2] = value;
        pixels[offset + 3] = 255;
      }
    }
  }
  return pixels;
};

const darkFrame = (): Uint8ClampedArray => new Uint8ClampedArray(SAMPLE_WIDTH * SAMPLE_HEIGHT * 4);

let frames: Array<Uint8ClampedArray | Error>;
const getImageData = vi.fn(() => {
  const next = frames.length > 1 ? frames.shift()! : frames[0];
  if (next instanceof Error) throw next;
  return { data: next } as ImageData;
});
const createdCanvases = vi.fn();

const readyVideo = () => {
  const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
  Object.defineProperty(video, 'readyState', { configurable: true, value: 4 });
  Object.defineProperty(video, 'videoWidth', { configurable: true, value: 7680 });
  Object.defineProperty(video, 'videoHeight', { configurable: true, value: 3840 });
  return video;
};

const leftEyeCropped = () =>
  screen.getByTestId('vidstack-player').className.includes('vr180-flat-left-eye');

describe('VidstackVideoPlayer VR frame probe', () => {
  const originalCreateElement = document.createElement.bind(document);

  beforeEach(() => {
    frames = [darkFrame()];
    getImageData.mockClear();
    createdCanvases.mockClear();
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('offline')));
    Object.defineProperty(HTMLMediaElement.prototype, 'play', {
      configurable: true,
      value: vi.fn().mockResolvedValue(undefined),
    });
    Object.defineProperty(HTMLMediaElement.prototype, 'load', {
      configurable: true,
      value: vi.fn(),
    });
    vi.spyOn(HTMLCanvasElement.prototype, 'getContext').mockImplementation(
      () => ({ drawImage: vi.fn(), getImageData }) as unknown as CanvasRenderingContext2D
    );
    vi.spyOn(document, 'createElement').mockImplementation(((
      tagName: string,
      options?: ElementCreationOptions
    ) => {
      if (tagName.toLowerCase() === 'canvas') createdCanvases();
      return originalCreateElement(tagName, options);
    }) as typeof document.createElement);
  });

  afterEach(() => {
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('does not read pixels from a known packed 180 projection', () => {
    render(<VidstackVideoPlayer src="/video.mp4" vrProjection="vr180-sbs-left" />);
    const video = readyVideo();
    fireEvent.loadedData(video);
    fireEvent.timeUpdate(video);
    expect(getImageData).not.toHaveBeenCalled();
  });

  it('gives the first decoded frame a paint before sampling a 360 projection', async () => {
    render(<VidstackVideoPlayer src="/video.mp4" vrProjection="equirectangular-360" />);
    const video = readyVideo();
    fireEvent.loadedData(video);
    fireEvent.timeUpdate(video);
    expect(getImageData).not.toHaveBeenCalled();
    await waitFor(() => expect(getImageData).toHaveBeenCalledTimes(1));
  });

  it('keeps sampling through a dark intro, then applies the packed geometry with one canvas', async () => {
    frames = [darkFrame(), darkFrame(), darkFrame(), packedFrame()];
    render(<VidstackVideoPlayer src="/video.mp4" vrProjection="equirectangular-360" />);
    const video = readyVideo();

    for (let i = 0; i < 3; i += 1) fireEvent(video, new Event('timeupdate'));
    expect(leftEyeCropped()).toBe(false);
    fireEvent(video, new Event('timeupdate'));

    await waitFor(() => expect(leftEyeCropped()).toBe(true));
    expect(createdCanvases).toHaveBeenCalledTimes(1);
    const calls = getImageData.mock.calls.length;
    fireEvent(video, new Event('timeupdate'));
    expect(getImageData).toHaveBeenCalledTimes(calls);
  });

  it('stops after 20 inconclusive or unreadable samples and keeps the named geometry', () => {
    frames = [new DOMException('tainted canvas', 'SecurityError') as unknown as Error];
    render(<VidstackVideoPlayer src="/video.mp4" vrProjection="equirectangular-360" />);
    const video = readyVideo();

    for (let i = 0; i < 40; i += 1) fireEvent(video, new Event('timeupdate'));

    expect(getImageData).toHaveBeenCalledTimes(20);
    expect(createdCanvases).toHaveBeenCalledTimes(1);
    expect(leftEyeCropped()).toBe(false);
  });

  it('stops probing after 10 seconds and removes its timer and listeners on teardown', () => {
    vi.useFakeTimers({ toFake: ['setTimeout', 'clearTimeout'] });
    const { unmount } = render(
      <VidstackVideoPlayer src="/video.mp4" vrProjection="equirectangular-360" />
    );
    const video = readyVideo();
    fireEvent(video, new Event('timeupdate'));
    const afterFirst = getImageData.mock.calls.length;
    expect(afterFirst).toBeGreaterThan(0);

    act(() => {
      vi.advanceTimersByTime(10_001);
    });
    fireEvent(video, new Event('timeupdate'));
    expect(getImageData).toHaveBeenCalledTimes(afterFirst);

    const clearTimeoutSpy = vi.spyOn(globalThis, 'clearTimeout');
    unmount();
    fireEvent(video, new Event('timeupdate'));
    expect(getImageData).toHaveBeenCalledTimes(afterFirst);
    expect(clearTimeoutSpy).toHaveBeenCalled();
  });

  it('starts a fresh probe when the source changes', async () => {
    const { rerender } = render(
      <VidstackVideoPlayer src="/video.mp4" vrProjection="equirectangular-360" />
    );
    const video = readyVideo();
    for (let i = 0; i < 25; i += 1) fireEvent(video, new Event('timeupdate'));
    expect(getImageData).toHaveBeenCalledTimes(20);

    frames = [packedFrame()];
    rerender(<VidstackVideoPlayer src="/other.mp4" vrProjection="equirectangular-360" />);
    fireEvent(readyVideo(), new Event('timeupdate'));

    await waitFor(() => expect(getImageData.mock.calls.length).toBeGreaterThan(20));
    expect(leftEyeCropped()).toBe(true);
  });
});
