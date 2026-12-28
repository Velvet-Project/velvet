import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { seekToChosenPosition } from '../../utils/playbackTrust';
import * as playerChunks from '../playerChunks';
import VidstackVideoPlayer from '../VidstackVideoPlayer';

type PlayerError = (detail: { message: string; code?: number; error?: Error }) => void;
interface FakeHlsProvider {
  type: 'hls';
  library?: unknown;
  config: { startPosition?: number };
}
interface FakeHls {
  config: { startPosition: number; maxBufferLength?: number; maxBufferSize?: number };
}
const fakeHls = (startPosition: number): FakeHls =>
  ({ config: { startPosition }, on: () => {}, recoverMediaError: () => {} }) as FakeHls;
const player = vi.hoisted(() => ({
  onError: undefined as PlayerError | undefined,
  autoPlay: undefined as boolean | undefined,
  onProviderChange: undefined as ((provider: FakeHlsProvider) => void) | undefined,
  onHlsInstance: undefined as ((instance: FakeHls) => void) | undefined,
  onHlsLevelUpdated: undefined as
    ((level: { details: { edge: number; live: boolean } }) => void) | undefined,
  onHlsManifestLoading: undefined as (() => void) | undefined,
}));

vi.mock('@vidstack/react', () => ({
  MediaPlayer: ({
    children,
    onError,
    autoPlay,
    onProviderChange,
    onHlsInstance,
    onHlsManifestLoading,
    onHlsLevelUpdated,
  }: React.PropsWithChildren<{
    onError?: PlayerError;
    autoPlay?: boolean;
    onProviderChange?: (provider: FakeHlsProvider) => void;
    onHlsInstance?: (instance: FakeHls) => void;
    onHlsManifestLoading?: () => void;
    onHlsLevelUpdated?: typeof player.onHlsLevelUpdated;
  }>) => {
    player.onError = onError;
    player.autoPlay = autoPlay;
    player.onProviderChange = onProviderChange;
    player.onHlsInstance = onHlsInstance;
    player.onHlsManifestLoading = onHlsManifestLoading;
    player.onHlsLevelUpdated = onHlsLevelUpdated;
    return (
      <div data-testid="mock-media-player" data-media-player="">
        {children}
      </div>
    );
  },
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
  isHLSProvider: (provider: { type?: string } | null) => provider?.type === 'hls',
}));

vi.mock('@vidstack/react/player/layouts/default', () => ({
  DefaultVideoLayout: () => <div data-testid="mock-default-video-layout" />,
  DefaultMenuItem: ({ children }: { children: React.ReactNode }) => <div>{children}</div>,
  defaultLayoutIcons: {},
}));

// The player that owns its source (the mini-player) uses the source hook directly.
const source = vi.hoisted(() => ({
  handleSourceFailure: vi.fn<(position?: number) => Promise<boolean>>(),
  restartAt: vi.fn<(position: number) => void>(),
  streamStart: 0,
  intent: 'transcode' as 'transcode' | 'direct',
  startPosition: undefined as number | undefined,
}));
vi.mock('../../hooks/useCanonicalPlaybackSource', () => ({
  useCanonicalPlaybackSource: () => ({
    plan: { intent: source.intent, rendition: { durationMs: 600_000 } },
    source: '/api/v1/playback-sessions/session-1/master.m3u8',
    failed: false,
    retry: vi.fn(),
    restartAt: source.restartAt,
    handleSourceFailure: source.handleSourceFailure,
    startPosition: source.startPosition,
    streamStart: source.streamStart,
  }),
}));

const mountedVideo = () => {
  const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
  Object.defineProperty(video, 'duration', { value: 3600, configurable: true });
  Object.defineProperty(video, 'paused', { value: false, configurable: true });
  video.load = vi.fn();
  video.play = vi.fn().mockResolvedValue(undefined);
  return video;
};

describe('VidstackVideoPlayer with a stream that can start later', () => {
  beforeEach(() => {
    player.onError = undefined;
    player.autoPlay = undefined;
    source.handleSourceFailure.mockReset();
    source.restartAt.mockReset();
    source.streamStart = 0;
    source.intent = 'transcode';
    source.startPosition = undefined;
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

  it('restarts the mini-player at the position where its stream failed, not where it docked', async () => {
    source.handleSourceFailure.mockResolvedValue(true);
    render(<VidstackVideoPlayer src="" sceneId="scene-1" initialPosition={300} autoPlay />);
    const video = mountedVideo();
    video.currentTime = 1800;

    act(() => player.onError?.({ message: 'HTTP Error 409', code: 1 }));

    await waitFor(() => expect(source.handleSourceFailure).toHaveBeenCalledWith(1800));
  });

  it('keeps the requested seek position if the replacement stream fails before metadata', async () => {
    source.handleSourceFailure.mockResolvedValue(true);
    source.startPosition = 1800;
    source.streamStart = 1800;
    render(<VidstackVideoPlayer src="" sceneId="scene-1" initialPosition={300} autoPlay />);
    expect(mountedVideo().currentTime).toBe(0);

    act(() => player.onError?.({ message: 'HTTP Error 409', code: 1 }));

    await waitFor(() => expect(source.handleSourceFailure).toHaveBeenCalledWith(1800));
  });

  it('keeps a near-end seek target when the replacement starts playing', () => {
    source.startPosition = 3598;
    source.streamStart = 3596;
    render(
      <VidstackVideoPlayer
        src=""
        sceneId="scene-1"
        initialPosition={300}
        duration={3600}
        autoPlay
      />
    );
    const video = mountedVideo();
    fireEvent.loadedMetadata(video);
    fireEvent.play(video);

    expect(video.currentTime).toBe(3598);
  });

  it('does not autoplay from 0 while a resume position is pending', () => {
    render(<VidstackVideoPlayer src="" sceneId="scene-1" initialPosition={300} autoPlay />);
    const video = mountedVideo();
    expect(player.autoPlay).toBe(false);
    expect(video.autoplay).toBe(false);
  });

  it('autoplays a stream that starts at the beginning', () => {
    render(<VidstackVideoPlayer src="" sceneId="scene-1" autoPlay />);
    expect(player.autoPlay).toBe(true);
  });

  it('takes autoplay off the element when a resume target becomes pending', () => {
    const { rerender } = render(<VidstackVideoPlayer src="" sceneId="scene-1" autoPlay />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    expect(video.autoplay).toBe(true);

    // A seek before the stream start replaces the session at 600 s.
    source.startPosition = 600;
    rerender(<VidstackVideoPlayer src="" sceneId="scene-1" autoPlay />);
    expect(player.autoPlay).toBe(false);
    expect(video.autoplay).toBe(false);
    expect(video.hasAttribute('autoplay')).toBe(false);
  });

  it('uses the mini-player rendition duration when no duration prop is supplied', () => {
    render(<VidstackVideoPlayer src="" sceneId="scene-1" initialPosition={120} seekableVod />);
    const hls: FakeHls = fakeHls(0);
    act(() => player.onHlsInstance?.(hls));
    act(() => player.onHlsManifestLoading?.());
    expect(hls.config.startPosition).toBe(120);
  });

  it('loads a resumed VOD at the playhead when a prepared provider becomes ready', () => {
    const { rerender } = render(
      <VidstackVideoPlayer
        src="/master.m3u8"
        load="custom"
        streamStart={0}
        initialPosition={120}
        duration={600}
      />
    );
    const hls: FakeHls = fakeHls(0);
    act(() => player.onHlsInstance?.(hls));
    rerender(
      <VidstackVideoPlayer
        src="/master.m3u8"
        load="eager"
        streamStart={0}
        initialPosition={120}
        duration={600}
        seekableVod
      />
    );
    act(() => player.onHlsManifestLoading?.());
    expect(hls.config.startPosition).toBe(120);
    rerender(
      <VidstackVideoPlayer
        src="/master.m3u8"
        streamStart={0}
        initialPosition={599}
        duration={600}
        seekableVod
      />
    );
    act(() => player.onHlsManifestLoading?.());
    expect(hls.config.startPosition).toBe(0);
  });

  it('starts hls.js at the stream start, not at 0 before the gap segments', () => {
    source.streamStart = 1800;
    const { rerender } = render(
      <VidstackVideoPlayer src="" sceneId="scene-1" initialPosition={1800} autoPlay />
    );
    const provider: FakeHlsProvider = { type: 'hls', config: { startPosition: 0 } };
    act(() => player.onProviderChange?.(provider));
    expect(provider.config.startPosition).toBe(1800);

    // The provider keeps one hls.js instance across sources: each new source sets its start.
    const hls: FakeHls = fakeHls(1800);
    act(() => player.onHlsInstance?.(hls));
    source.streamStart = 600;
    rerender(<VidstackVideoPlayer src="" sceneId="scene-1" initialPosition={600} autoPlay />);
    act(() => player.onHlsManifestLoading?.());
    expect(hls.config.startPosition).toBe(600);

    source.streamStart = 0;
    rerender(<VidstackVideoPlayer src="" sceneId="scene-1" autoPlay />);
    act(() => player.onHlsManifestLoading?.());
    expect(hls.config.startPosition).toBe(0);
  });

  it('applies the deeper buffer only while its reused HLS instance plays a full VR frame', () => {
    const vr = { stereoLayout: 'side_by_side', viewMode: 'viewport_2d' };
    const flat = { stereoLayout: 'mono', viewMode: 'native' };
    const manifest = '/api/v1/playback-sessions/session-1/master.m3u8';
    const { rerender } = render(<VidstackVideoPlayer src={manifest} presentation={vr} />);
    const hls: FakeHls = {
      ...fakeHls(0),
      config: { startPosition: 0, maxBufferLength: 30, maxBufferSize: 60_000_000 },
    };
    act(() => player.onHlsInstance?.(hls));
    act(() => player.onHlsManifestLoading?.());
    expect(hls.config).toMatchObject({ maxBufferLength: 45, maxBufferSize: 90_000_000 });

    rerender(<VidstackVideoPlayer src={manifest} presentation={flat} />);
    act(() => player.onHlsManifestLoading?.());
    expect(hls.config).toMatchObject({ maxBufferLength: 30, maxBufferSize: 60_000_000 });
  });

  it.each(['mini flat', 'mini VR', 'scene flat', 'scene VR'] as const)(
    'uses the produced edge for timeline requests and chapter jumps on the %s player',
    (surface) => {
      const page = surface.startsWith('scene');
      render(
        <VidstackVideoPlayer
          src={page ? '/api/v1/playback-sessions/session-1/master.m3u8' : ''}
          sceneId={page ? undefined : 'scene-1'}
          streamStart={page ? 0 : undefined}
          transcodedStream={page ? true : undefined}
          onSeekOutsideStream={page ? source.restartAt : undefined}
          vrProjection={surface.endsWith('VR') ? 'equirectangular-360' : undefined}
          autoPlay
        />
      );
      const video = mountedVideo();
      act(() => player.onHlsLevelUpdated?.({ details: { edge: 100, live: true } }));
      const request = (target: number, user = true) => {
        const event = new CustomEvent('media-seek-request', {
          detail: target,
          bubbles: true,
          cancelable: true,
        });
        Object.defineProperties(event, {
          isOriginTrusted: { value: user },
          originEvent: { value: new PointerEvent('pointerup') },
        });
        fireEvent(screen.getByTestId('mock-media-player'), event);
      };
      request(80);
      request(102);
      request(190, false);
      expect(source.restartAt).not.toHaveBeenCalled();

      request(102.01);
      expect(source.restartAt).toHaveBeenLastCalledWith(102.01);
      act(() => seekToChosenPosition(video, 180));
      expect(source.restartAt).toHaveBeenLastCalledWith(180);
      act(() => player.onHlsLevelUpdated?.({ details: { edge: 3600, live: false } }));
      request(1800);
      expect(source.restartAt).toHaveBeenCalledTimes(2);
    }
  );

  it('asks for a new session when the viewer seeks before the stream starts', () => {
    source.streamStart = 1800;
    render(<VidstackVideoPlayer src="" sceneId="scene-1" initialPosition={1800} autoPlay />);
    const video = mountedVideo();
    video.currentTime = 1810;
    fireEvent(video, new Event('seeking'));
    expect(source.restartAt).not.toHaveBeenCalled();
    video.currentTime = 600;
    fireEvent(video, new Event('seeking'));
    expect(source.restartAt).toHaveBeenCalledWith(600);
  });

  it('warms bundled hls.js eagerly on non-Safari preparation and skips it on Safari', () => {
    const spy = vi
      .spyOn(playerChunks, 'loadHlsLibrary')
      .mockResolvedValue({ default: {} } as never);
    vi.stubGlobal('navigator', {
      userAgent: 'Mozilla/5.0 (X11; Linux x86_64) Chrome/140.0 Safari/537.36',
    });
    const first = render(<VidstackVideoPlayer src="/master.m3u8" load="custom" />);
    expect(spy).toHaveBeenCalledTimes(1);
    first.unmount();

    spy.mockClear();
    vi.stubGlobal('navigator', {
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 15_0) Version/18.0 Safari/605.1.15',
    });
    render(<VidstackVideoPlayer src="/master.m3u8" load="custom" />);
    expect(spy).not.toHaveBeenCalled();
  });
});
