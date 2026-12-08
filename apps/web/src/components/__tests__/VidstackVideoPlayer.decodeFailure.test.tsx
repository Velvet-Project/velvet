import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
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

/** A playing element whose decoder holds a frame of the given size. */
const playingVideo = (width: number, height: number) => {
  const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
  Object.defineProperty(video, 'duration', { value: 600, configurable: true });
  Object.defineProperty(video, 'paused', { value: false, configurable: true });
  Object.defineProperty(video, 'currentTime', { value: 42, configurable: true, writable: true });
  Object.defineProperty(video, 'videoWidth', { value: width, configurable: true });
  Object.defineProperty(video, 'videoHeight', { value: height, configurable: true });
  Object.defineProperty(video, 'readyState', { value: 1, configurable: true });
  video.load = vi.fn();
  video.play = vi.fn().mockResolvedValue(undefined);
  fireEvent(video, new Event('loadedmetadata'));
  return video;
};

const failWith = (video: HTMLVideoElement, code: number) => {
  Object.defineProperty(video, 'error', { value: { code }, configurable: true });
  fireEvent(video, new Event('error'));
};

const MEDIA_ERR_NETWORK = 2;
const MEDIA_ERR_DECODE = 3;

describe('VidstackVideoPlayer decoder failures', () => {
  beforeEach(() => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('offline')));
    Object.defineProperty(HTMLMediaElement.prototype, 'play', {
      configurable: true,
      value: vi.fn().mockResolvedValue(undefined),
    });
    Object.defineProperty(HTMLMediaElement.prototype, 'load', {
      configurable: true,
      value: vi.fn(),
    });
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('names a 7K frame the browser cannot decode and plays it at a lower quality', () => {
    const stepDownDecode = vi.fn(() => true);
    const canStepDownDecode = vi.fn(() => true);
    render(
      <VidstackVideoPlayer
        src="/video.m3u8"
        autoPlay
        decodeStepDown={{ stepDownDecode, canStepDownDecode }}
      />
    );
    const video = playingVideo(7260, 3630);

    failWith(video, MEDIA_ERR_DECODE);

    // Never a black player and never "the connection dropped": the decoder is named.
    expect(screen.getByTestId('video-decode-failure')).toBeTruthy();
    expect(screen.getByText('This video is too large for this browser to play.')).toBeTruthy();
    expect(screen.queryByText('Playback interrupted')).toBeNull();
    expect(screen.queryByTestId('video-recovery-status')).toBeNull();
    expect(canStepDownDecode).toHaveBeenCalledWith({ width: 7260, height: 3630 });

    fireEvent.click(screen.getByRole('button', { name: 'Play at lower quality' }));

    expect(stepDownDecode).toHaveBeenCalledWith({ width: 7260, height: 3630 }, 42);
    expect(screen.queryByTestId('video-decode-failure')).toBeNull();
  });

  it('offers a retry when there is no lower quality to play', () => {
    const stepDownDecode = vi.fn(() => false);
    render(
      <VidstackVideoPlayer
        src="/video.m3u8"
        autoPlay
        decodeStepDown={{ stepDownDecode, canStepDownDecode: () => false }}
      />
    );
    const video = playingVideo(1280, 720);

    failWith(video, MEDIA_ERR_DECODE);

    expect(screen.getByText('This browser could not decode this video.')).toBeTruthy();
    const retry = screen.getByRole('button', { name: 'Retry' });
    const loadsBefore = (video.load as ReturnType<typeof vi.fn>).mock.calls.length;
    fireEvent.click(retry);
    expect(stepDownDecode).not.toHaveBeenCalled();
    expect((video.load as ReturnType<typeof vi.fn>).mock.calls.length).toBeGreaterThan(loadsBefore);
  });

  it('clears the failure when the stream plays again', () => {
    render(
      <VidstackVideoPlayer
        src="/video.m3u8"
        autoPlay
        decodeStepDown={{ stepDownDecode: () => true, canStepDownDecode: () => true }}
      />
    );
    const video = playingVideo(7260, 3630);
    failWith(video, MEDIA_ERR_DECODE);
    expect(screen.getByTestId('video-decode-failure')).toBeTruthy();

    fireEvent(video, new Event('playing'));

    expect(screen.queryByTestId('video-decode-failure')).toBeNull();
  });

  it('keeps network errors on the reconnect path', () => {
    render(
      <VidstackVideoPlayer
        src="/video.m3u8"
        autoPlay
        decodeStepDown={{ stepDownDecode: () => true, canStepDownDecode: () => true }}
      />
    );
    const video = playingVideo(7260, 3630);

    failWith(video, MEDIA_ERR_NETWORK);
    failWith(video, MEDIA_ERR_NETWORK);

    expect(screen.queryByTestId('video-decode-failure')).toBeNull();
    expect(screen.getByText('Playback interrupted')).toBeTruthy();
  });

  it('leaves a watched copy to the direct-play re-ask, named while it prepares', () => {
    const onDirectPlayFailure = vi.fn();
    const decodeStepDown = { stepDownDecode: () => true, canStepDownDecode: () => true };
    const { rerender } = render(
      <VidstackVideoPlayer
        src="/video.m3u8"
        autoPlay
        watchDirectPlay
        onDirectPlayFailure={onDirectPlayFailure}
        decodeStepDown={decodeStepDown}
      />
    );
    const video = playingVideo(7260, 3630);

    failWith(video, MEDIA_ERR_DECODE);
    expect(onDirectPlayFailure).toHaveBeenCalledWith('decode_error');
    // The re-ask stops the watch at once; its session is named while it prepares, never the panel.
    rerender(
      <VidstackVideoPlayer
        src="/video.m3u8"
        autoPlay
        watchDirectPlay={false}
        onDirectPlayFailure={onDirectPlayFailure}
        decodeStepDown={decodeStepDown}
        switchingStage="preparing"
      />
    );

    expect(screen.queryByTestId('video-decode-failure')).toBeNull();
    expect(screen.getByTestId('video-switching-status')).toBeTruthy();
  });

  it('names a failure before metadata by no earlier frame, and keeps the position', () => {
    const stepDownDecode = vi.fn(() => true);
    const { rerender } = render(
      <VidstackVideoPlayer
        src="/first.m3u8"
        autoPlay
        decodeStepDown={{ stepDownDecode, canStepDownDecode: () => true }}
      />
    );
    playingVideo(1280, 720);
    rerender(
      <VidstackVideoPlayer
        src="/second.m3u8"
        autoPlay
        decodeStepDown={{ stepDownDecode, canStepDownDecode: () => true }}
      />
    );
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    // The new source failed before its metadata; a reattached element reads 0.
    Object.defineProperty(video, 'videoWidth', { value: 0, configurable: true });
    Object.defineProperty(video, 'videoHeight', { value: 0, configurable: true });
    Object.defineProperty(video, 'currentTime', { value: 0, configurable: true, writable: true });

    failWith(video, MEDIA_ERR_DECODE);

    expect(screen.getByText('This browser could not decode this video.')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Play at lower quality' }));
    expect(stepDownDecode).toHaveBeenCalledWith(undefined, undefined);
  });
});
