import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import CanonicalPlaybackPlayer from '../CanonicalPlaybackPlayer';
import { AUTO_VERSION } from '../sceneVersionOptions';
import VidstackVideoPlayer, { VRProjectionErrorBoundary } from '../VidstackVideoPlayer';
import {
  flushPlaybackProgressOnHide,
  reportPlaybackStarted,
  savePlaybackProgress,
} from '../../modules/playback/playbackProgressReporting';
import { readSceneResume } from '../../modules/playback/scenePlayback';
import { loadLocalPlaybackProgress } from '../../modules/user-data/localPlaybackProgress';
import { observeOfflineAccount, captureAccount } from '../../modules/user-data/accountState';
import { readClearGenerations } from '../../modules/user-data/clearGenerations';
import { accountSubject } from '../../platform/query/accountSubject';
import { queryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';
import * as canonicalScenes from '../../platform/velvet/canonicalScenesSdk';
import { readUserDataCapability } from '../../platform/velvet/userDataCapability';
import { seekToChosenPosition } from '../../utils/playbackTrust';
import { VRTextureLimitError } from '../../utils/vrProjection';

let shouldRenderVideo = true;
const mockDefaultVideoLayout = vi.fn();
const mockMediaPlayer = vi.fn();
// Layout props hold React elements. Matching them with toHaveBeenCalledWith pretty-prints every
// element tree on each failed waitFor attempt, which is slow and can exhaust the worker heap.
const lastDefaultLayoutProps = () =>
  mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, unknown> | undefined;

vi.mock('../MiniPlayerMenuActions', () => ({ default: () => null }));

vi.mock('@vidstack/react', () => ({
  MediaPlayer: ({ children, ...props }: React.PropsWithChildren<Record<string, unknown>>) => {
    mockMediaPlayer(props);
    const sanitizedProps = { ...props };
    delete sanitizedProps.aspectRatio;
    delete sanitizedProps.onFullscreenChange;
    delete sanitizedProps.keyTarget;
    delete sanitizedProps.keyShortcuts;
    if ('viewType' in sanitizedProps) {
      sanitizedProps['data-viewtype'] = sanitizedProps.viewType;
      delete sanitizedProps.viewType;
    }
    if ('streamType' in sanitizedProps) {
      sanitizedProps['data-streamtype'] = sanitizedProps.streamType;
      delete sanitizedProps.streamType;
    }
    if ('logLevel' in sanitizedProps) {
      sanitizedProps['data-loglevel'] = sanitizedProps.logLevel;
      delete sanitizedProps.logLevel;
    }
    delete sanitizedProps.preferNativeHLS;
    delete sanitizedProps.onProviderChange;
    if ('crossOrigin' in sanitizedProps) {
      sanitizedProps['data-crossorigin'] = sanitizedProps.crossOrigin;
      delete sanitizedProps.crossOrigin;
    }
    if ('clipStartTime' in sanitizedProps) {
      sanitizedProps['data-clip-start-time'] = sanitizedProps.clipStartTime;
      delete sanitizedProps.clipStartTime;
    }
    if ('clipEndTime' in sanitizedProps) {
      sanitizedProps['data-clip-end-time'] = sanitizedProps.clipEndTime;
      delete sanitizedProps.clipEndTime;
    }

    return (
      <div data-testid="mock-media-player" data-media-player="" tabIndex={0} {...sanitizedProps}>
        {children}
      </div>
    );
  },
  SeekButton: ({ seconds, ...props }: React.PropsWithChildren<{ seconds: number }>) => (
    <button data-seconds={seconds} {...props} />
  ),
  Poster: (props: Record<string, unknown>) => <div data-testid="mock-poster" {...props} />,
  Icon: ({ className }: { className?: string }) => <svg className={className} />,
  MediaProvider: ({
    children,
    mediaProps,
  }: React.PropsWithChildren<{ mediaProps?: React.VideoHTMLAttributes<HTMLVideoElement> }>) => (
    <div data-testid="mock-media-provider-wrapper" data-media-provider="">
      {children}
      {shouldRenderVideo ? <video {...mediaProps} data-testid="mock-media-provider" /> : null}
    </div>
  ),
  Track: (props: Record<string, unknown>) => <track data-testid="mock-track" {...props} />,
  isHLSProvider: (provider: { type?: string } | null) => provider?.type === 'hls',
  // The version menu's own behavior is covered against the real player in PlayerVersionMenu.test.
  Menu: (() => {
    const Group = React.createContext<{ value?: string; onChange?: (value: string) => void }>({});
    return {
      Root: ({ children }: React.PropsWithChildren) => <div>{children}</div>,
      Button: ({ children, ...props }: React.PropsWithChildren<Record<string, unknown>>) => (
        <button type="button" {...props}>
          {children}
        </button>
      ),
      Items: ({ children }: React.PropsWithChildren) => <div role="menu">{children}</div>,
      RadioGroup: ({
        children,
        value,
        onChange,
      }: React.PropsWithChildren<{ value?: string; onChange?: (value: string) => void }>) => (
        <Group.Provider value={{ value, onChange }}>{children}</Group.Provider>
      ),
      Radio: function MockRadio({ children, value }: React.PropsWithChildren<{ value: string }>) {
        const group = React.useContext(Group);
        return (
          <button
            type="button"
            role="menuitemradio"
            aria-checked={group.value === value}
            onClick={() => group.onChange?.(value)}
          >
            {children}
          </button>
        );
      },
    };
  })(),
}));

vi.mock('@vidstack/react/player/layouts/default', () => ({
  DefaultVideoLayout: (props: Record<string, unknown>) => {
    mockDefaultVideoLayout(props);
    return <div data-testid="mock-default-video-layout" />;
  },
  DefaultMenuItem: ({ label, children }: { label: string; children: React.ReactNode }) => (
    <div>
      <div>{label}</div>
      {children}
    </div>
  ),
  defaultLayoutIcons: { mock: true },
}));

const projectionFailure = vi.hoisted(() => ({ error: null as Error | null }));

vi.mock('../VR180ProjectionSurface', () => {
  const MockProjectionSurface = ({
    video,
    onError,
  }: {
    video: HTMLVideoElement;
    onError: (error: Error) => void;
  }) => {
    React.useEffect(() => {
      if (projectionFailure.error) onError(projectionFailure.error);
    }, [onError]);
    return <div data-testid="mock-vr180-projection" data-video={video.tagName} />;
  };
  return { default: MockProjectionSurface };
});

describe('VidstackVideoPlayer', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
    shouldRenderVideo = true;
    Object.defineProperty(HTMLMediaElement.prototype, 'play', {
      configurable: true,
      value: vi.fn().mockResolvedValue(undefined),
    });
    Object.defineProperty(HTMLMediaElement.prototype, 'load', {
      configurable: true,
      value: vi.fn(),
    });
  });

  it('renders the official default Vidstack layout with thumbnails', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new Error('missing')));
    render(
      <VidstackVideoPlayer
        src="/video.mp4"
        title="Test Title"
        vttPath="/thumbs.vtt"
        textTracks={[
          {
            src: '/subs-en.vtt',
            label: 'English',
            language: 'en-US',
            kind: 'subtitles',
            type: 'vtt',
            default: true,
          },
          {
            src: '/chapters.vtt',
            language: 'en-US',
            kind: 'chapters',
            type: 'vtt',
          },
        ]}
      />
    );
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    const mediaPlayer = screen.getByTestId('mock-media-player');

    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    Object.defineProperty(video, 'currentTime', { value: 95, configurable: true, writable: true });
    fireEvent(video, new Event('loadedmetadata'));
    fireEvent(video, new Event('play'));
    fireEvent(video, new Event('timeupdate'));

    expect(screen.getByTestId('vidstack-player')).toBeTruthy();
    expect(screen.getByTestId('mock-poster')).toBeTruthy();
    expect(
      screen.getByTestId('mock-media-provider-wrapper').contains(screen.getByTestId('mock-poster'))
    ).toBe(true);
    expect(screen.getAllByTestId('mock-track')).toHaveLength(2);
    expect(screen.getByTestId('mock-default-video-layout')).toBeTruthy();
    expect(screen.queryByTestId('vidstack-player-status')).toBeNull();
    expect(mediaPlayer.getAttribute('load')).toBe('visible');
    expect(mediaPlayer.getAttribute('data-viewtype')).toBe('video');
    expect(mediaPlayer.getAttribute('data-streamtype')).toBe('on-demand');
    expect(mediaPlayer.getAttribute('data-loglevel')).toBe('warn');
    expect(mediaPlayer.getAttribute('data-crossorigin')).toBe('anonymous');
    expect(screen.getByTestId('vidstack-player').className).not.toContain('player-no-blur');
    expect(mockDefaultVideoLayout.mock.calls[0][0].slots).toEqual({
      beforePlayButton: expect.any(Object),
      afterPlayButton: expect.any(Object),
      afterFullscreenButton: undefined,
      afterSettingsMenu: undefined,
      settingsMenuItemsEnd: expect.any(Object),
    });
    await waitFor(() => {
      expect(lastDefaultLayoutProps()?.thumbnails).toBe('/thumbs.vtt');
    });
    expect(lastDefaultLayoutProps()?.icons).toEqual({ mock: true });
    vi.unstubAllGlobals();
  });

  it('resolves scrubber sprite cues against the track before the player loads them', async () => {
    const blobs: Blob[] = [];
    Object.defineProperty(URL, 'createObjectURL', {
      configurable: true,
      value: (blob: Blob) => {
        blobs.push(blob);
        return 'blob:scrubber';
      },
    });
    Object.defineProperty(URL, 'revokeObjectURL', { configurable: true, value: () => undefined });
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue({
        ok: true,
        text: async () =>
          'WEBVTT\n\n00:00:00.000 --> 00:00:10.000\n../sprite/content#xywh=0,0,1,1\n',
      })
    );

    render(
      <VidstackVideoPlayer
        src="/video.mp4"
        vttPath="/api/v1/libraries/library/generated-assets/vtt/content"
      />
    );

    await waitFor(() => {
      expect(lastDefaultLayoutProps()?.thumbnails).toBe('blob:scrubber');
    });
    // jsdom Blobs have no text(); read the generated track through FileReader instead.
    const trackText = new Promise<string>((resolve, reject) => {
      const reader = new FileReader();
      reader.onload = () => resolve(String(reader.result));
      reader.onerror = () => reject(reader.error);
      reader.readAsText(blobs[0]);
    });
    await expect(trackText).resolves.toContain(
      '/api/v1/libraries/library/generated-assets/sprite/content#xywh=0,0,1,1'
    );
    vi.unstubAllGlobals();
  });

  describe('seek thumbnails of a stereo-packed scene', () => {
    const sbsTrack =
      'WEBVTT\n\n00:00:00.000 --> 00:00:10.000\n../sprite/content#xywh=320,0,320,160\n';
    let blobs: Blob[];
    const readTrack = (blob: Blob) =>
      new Promise<string>((resolve, reject) => {
        const reader = new FileReader();
        reader.onload = () => resolve(String(reader.result));
        reader.onerror = () => reject(reader.error);
        reader.readAsText(blob);
      });
    beforeEach(() => {
      blobs = [];
      Object.defineProperty(URL, 'createObjectURL', {
        configurable: true,
        value: (blob: Blob) => {
          blobs.push(blob);
          return `blob:scrubber-${blobs.length}`;
        },
      });
      Object.defineProperty(URL, 'revokeObjectURL', {
        configurable: true,
        value: () => undefined,
      });
      vi.stubGlobal('fetch', vi.fn().mockResolvedValue({ ok: true, text: async () => sbsTrack }));
    });
    const vttPath = '/api/v1/libraries/library/generated-assets/vtt/content';
    const sprite = '/api/v1/libraries/library/generated-assets/sprite/content';

    // The VR180 viewer and the flat left-eye crop both draw the first half of the frame
    // (vrProjection.ts), even for eyes stored right first, so the thumbnails do too.
    it('shows the half the player draws, in the flat view and in the look-around view', async () => {
      render(
        <VidstackVideoPlayer
          src="/video.mp4"
          vttPath={vttPath}
          vrProjection="vr180-sbs-left"
          startInVRView
          presentation={{
            viewMode: 'viewport_2d',
            stereoLayout: 'side_by_side',
            eyeOrder: 'right_first',
          }}
        />
      );
      await waitFor(() => expect(lastDefaultLayoutProps()?.thumbnails).toBe('blob:scrubber-1'));
      expect(screen.getByTestId('vidstack-player').getAttribute('data-vr-projection')).toBe(
        'active'
      );
      await expect(readTrack(blobs[0])).resolves.toContain(`${sprite}#xywh=320,0,160,160`);

      const layoutProps = lastDefaultLayoutProps() as Record<string, any>;
      render(<>{layoutProps.slots.afterFullscreenButton}</>);
      fireEvent.click(screen.getByRole('button', { name: 'Exit VR view' }));
      expect(screen.getByTestId('vidstack-player').getAttribute('data-vr-projection')).toBe('flat');
      expect(lastDefaultLayoutProps()?.thumbnails).toBe('blob:scrubber-1');
      vi.unstubAllGlobals();
    });

    it('keeps both eyes for a headset (immersive) view and for a mono scene', async () => {
      const { unmount } = render(
        <VidstackVideoPlayer
          src="/video.mp4"
          vttPath={vttPath}
          presentation={{
            viewMode: 'immersive',
            stereoLayout: 'side_by_side',
            eyeOrder: 'left_first',
          }}
        />
      );
      await waitFor(() => expect(lastDefaultLayoutProps()?.thumbnails).toBe('blob:scrubber-1'));
      await expect(readTrack(blobs[0])).resolves.toContain(`${sprite}#xywh=320,0,320,160`);
      unmount();
      render(
        <VidstackVideoPlayer
          src="/video.mp4"
          vttPath={vttPath}
          presentation={{ viewMode: 'native', stereoLayout: 'mono', eyeOrder: 'not_applicable' }}
        />
      );
      await waitFor(() => expect(lastDefaultLayoutProps()?.thumbnails).toBe('blob:scrubber-2'));
      await expect(readTrack(blobs[1])).resolves.toContain(`${sprite}#xywh=320,0,320,160`);
      vi.unstubAllGlobals();
    });

    it('keeps both eyes on a VR device, even in its flat view', async () => {
      localStorage.setItem('vr_mode', 'true');
      render(
        <VidstackVideoPlayer
          src="/video.mp4"
          vttPath={vttPath}
          vrProjection="vr180-sbs-left"
          startInVRView
          presentation={{
            viewMode: 'viewport_2d',
            stereoLayout: 'side_by_side',
            eyeOrder: 'left_first',
          }}
        />
      );
      await waitFor(() => expect(lastDefaultLayoutProps()?.thumbnails).toBe('blob:scrubber-1'));
      await expect(readTrack(blobs[0])).resolves.toContain(`${sprite}#xywh=320,0,320,160`);
      vi.unstubAllGlobals();
    });
  });

  it('loads hls.js from the app bundle instead of the Vidstack CDN default', async () => {
    render(<VidstackVideoPlayer src="/video.m3u8" />);

    const props = mockMediaPlayer.mock.calls.at(-1)?.[0] as {
      onProviderChange?: (provider: unknown) => void;
    };
    const provider: { type: string; library?: unknown; config: Record<string, unknown> } = {
      type: 'hls',
      config: { maxBufferLength: 20 },
    };
    props.onProviderChange?.(provider);

    expect(typeof provider.library).toBe('function');
    expect(provider.config).toEqual({ maxBufferLength: 20, startPosition: 0 });
    const bundled = await (provider.library as () => Promise<{ default: unknown }>)();
    const hls = await import('hls.js');
    expect(bundled.default).toBe(hls.default);
  });

  it('requests unmuted autoplay for Vidstack videos', () => {
    render(<VidstackVideoPlayer src="/video.mp4" autoPlay />);

    expect(mockMediaPlayer).toHaveBeenCalledWith(
      expect.objectContaining({
        autoPlay: true,
      })
    );

    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    expect(video.autoplay).toBe(true);
    expect(video.muted).toBe(false);
    expect(video.defaultMuted).toBe(false);
    expect(video.getAttribute('muted')).toBeNull();
  });

  it.each([false, true])(
    'enables standard keyboard playback controls with VR view %s',
    async (vr) => {
      render(
        <VidstackVideoPlayer
          src="/video.mp4"
          vrProjection={vr ? 'vr180-sbs-left' : undefined}
          startInVRView={vr}
        />
      );
      if (vr) await screen.findByTestId('mock-vr180-projection');

      expect(mockMediaPlayer).toHaveBeenCalledWith(
        expect.objectContaining({
          keyTarget: 'document',
          keyShortcuts: {
            togglePaused: 'k Space',
            toggleMuted: 'm',
            toggleFullscreen: 'f',
            togglePictureInPicture: 'i',
            toggleCaptions: 'c',
            seekBackward: 'j ArrowLeft',
            seekForward: 'l ArrowRight',
            volumeUp: 'ArrowUp',
            volumeDown: 'ArrowDown',
            speedUp: '>',
            slowDown: '<',
          },
        })
      );
    }
  );

  it('does not mute when the browser blocks unmuted autoplay', async () => {
    const play = vi
      .fn()
      .mockRejectedValueOnce(new DOMException('Autoplay blocked', 'NotAllowedError'))
      .mockResolvedValue(undefined);
    Object.defineProperty(HTMLMediaElement.prototype, 'play', {
      configurable: true,
      value: play,
    });

    render(<VidstackVideoPlayer src="/video.mp4" autoPlay />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    fireEvent(video, new Event('loadedmetadata'));

    await waitFor(() => expect(play).toHaveBeenCalledTimes(1));
    expect(video.muted).toBe(false);
    expect(video.defaultMuted).toBe(false);
    expect(video.getAttribute('muted')).toBeNull();
  });

  it('resumes pending autoplay after initial buffering retries expire and respects a later pause', async () => {
    vi.useFakeTimers();
    let playable = false;
    const play = vi.fn(function (this: HTMLMediaElement) {
      if (!playable) return Promise.reject(new DOMException('Media loading', 'AbortError'));
      Object.defineProperty(this, 'paused', { value: false, configurable: true });
      return Promise.resolve();
    });
    Object.defineProperty(HTMLMediaElement.prototype, 'play', { configurable: true, value: play });
    const view = render(<VidstackVideoPlayer src="/video.mp4" autoPlay />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    try {
      fireEvent.loadedMetadata(video);
      await act(() => vi.advanceTimersByTimeAsync(2_000));
      expect(play).toHaveBeenCalled();
      expect(video.paused).toBe(true);

      playable = true;
      fireEvent.canPlay(video);
      await act(() => vi.advanceTimersByTimeAsync(50));
      expect(video.paused).toBe(false);
      expect(video.muted).toBe(false);

      fireEvent.play(video);
      Object.defineProperty(video, 'currentTime', { value: 10, configurable: true });
      Object.defineProperty(video, 'paused', { value: true, configurable: true });
      fireEvent.canPlay(video);
      fireEvent.pause(video);
      const callsBeforeReadiness = play.mock.calls.length;
      fireEvent.waiting(video);
      fireEvent.canPlay(video);
      await act(() => vi.advanceTimersByTimeAsync(1_500));
      expect(video.paused).toBe(true);
      expect(play).toHaveBeenCalledTimes(callsBeforeReadiness);

      // A pause also wins after an attempted recovery has queued its timed retry.
      fireEvent.play(video);
      playable = false;
      fireEvent.canPlay(video);
      await act(() => vi.advanceTimersByTimeAsync(50));
      fireEvent.pause(video);
      playable = true;
      const callsBeforeRetry = play.mock.calls.length;
      await act(() => vi.advanceTimersByTimeAsync(1_500));
      expect(video.paused).toBe(true);
      expect(play).toHaveBeenCalledTimes(callsBeforeRetry);
    } finally {
      view.unmount();
      vi.useRealTimers();
    }
  });

  it('suppresses native preloading while a stream is preparing', () => {
    const props = { src: '/master.m3u8', autoPlay: true, preload: 'auto' as const };
    const { rerender } = render(<VidstackVideoPlayer {...props} load="custom" />);
    const video = screen.getByTestId('mock-media-provider');
    expect(video).toHaveAttribute('preload', 'none');
    expect(video).not.toBeVisible();
    rerender(<VidstackVideoPlayer {...props} load="eager" />);
    expect(screen.getByTestId('mock-media-provider')).toBe(video);
    expect(video).toHaveAttribute('preload', 'auto');
    expect(video).toBeVisible();
  });

  it('keeps seek sprites out of preparation and autoplay until the first presented frame', async () => {
    const fetchTrack = vi.fn().mockRejectedValue(new Error('use raw track'));
    vi.stubGlobal('fetch', fetchTrack);
    try {
      const props = { src: '/master.m3u8', autoPlay: true, vttPath: '/seek.vtt' };
      const { rerender } = render(<VidstackVideoPlayer {...props} load="custom" />);
      const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
      const callbacks = new Set<VideoFrameRequestCallback>();
      video.requestVideoFrameCallback = (callback) => callbacks.add(callback).size;
      video.cancelVideoFrameCallback = vi.fn();
      expect(fetchTrack).not.toHaveBeenCalled();
      rerender(<VidstackVideoPlayer {...props} load="eager" />);
      fireEvent.loadedData(video);
      fireEvent.playing(video);
      expect(fetchTrack).not.toHaveBeenCalled();
      expect(lastDefaultLayoutProps()?.thumbnails).toBeUndefined();
      await act(async () => {
        for (const callback of callbacks) callback(100, {} as VideoFrameCallbackMetadata);
      });
      expect(fetchTrack).toHaveBeenCalledTimes(1);
      expect(lastDefaultLayoutProps()?.thumbnails).toBe('/seek.vtt');
    } finally {
      vi.unstubAllGlobals();
    }
  });

  it('forwards scene preload hints to Vidstack and the media element', async () => {
    render(<VidstackVideoPlayer src="/video.mp4" preload="auto" />);

    expect(mockMediaPlayer).toHaveBeenCalledWith(
      expect.objectContaining({
        preload: 'auto',
      })
    );

    await waitFor(() => {
      expect((screen.getByTestId('mock-media-provider') as HTMLVideoElement).preload).toBe('auto');
    });
  });

  it('uses visible loading by default and forwards eager loading when requested', () => {
    const { rerender } = render(<VidstackVideoPlayer src="/video.mp4" />);

    expect(mockMediaPlayer).toHaveBeenLastCalledWith(
      expect.objectContaining({
        load: 'visible',
      })
    );

    rerender(<VidstackVideoPlayer src="/video.mp4" load="eager" />);

    expect(mockMediaPlayer).toHaveBeenLastCalledWith(
      expect.objectContaining({
        load: 'eager',
      })
    );
  });

  it.each([
    [
      'Chromium Electron',
      'Mozilla/5.0 AppleWebKit/537.36 Chrome/152.0 Electron/44.0 Safari/537.36',
      false,
    ],
    ['Safari', 'Mozilla/5.0 AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15', true],
    ['Firefox', 'Mozilla/5.0 Gecko/20100101 Firefox/145.0', false],
  ] as const)(
    'types canonical HLS and selects the supported delivery provider for %s',
    (_name, agent, native) => {
      const userAgent = vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(agent);
      try {
        render(<VidstackVideoPlayer src="/api/v1/playback-sessions/session-1/master.m3u8" />);

        expect(mockMediaPlayer).toHaveBeenCalledWith(
          expect.objectContaining({
            preferNativeHLS: native,
            src: {
              src: '/api/v1/playback-sessions/session-1/master.m3u8',
              type: 'application/vnd.apple.mpegurl',
            },
          })
        );
      } finally {
        userAgent.mockRestore();
      }
    }
  );

  it('waits for the Vidstack provider instead of reloading a playing HLS stream', async () => {
    const readyState = vi
      .spyOn(HTMLMediaElement.prototype, 'readyState', 'get')
      .mockReturnValue(HTMLMediaElement.HAVE_ENOUGH_DATA);
    const canPlayType = vi
      .spyOn(HTMLMediaElement.prototype, 'canPlayType')
      .mockReturnValue('maybe');
    const dispatchEvent = vi.spyOn(HTMLMediaElement.prototype, 'dispatchEvent');

    render(<VidstackVideoPlayer src="/api/v1/playback-sessions/session-1/master.m3u8" />);
    const player = screen.getByTestId('mock-media-player');
    player.addEventListener('find-media-player', (event) => {
      (event as CustomEvent<(found: { provider: null }) => void>).detail({ provider: null });
    });

    await new Promise((resolve) => setTimeout(resolve, 50));
    const types = dispatchEvent.mock.calls.map(([event]) => event.type);
    expect(types).not.toContain('canplay');
    expect(screen.getByTestId('mock-media-provider').load).not.toHaveBeenCalled();

    dispatchEvent.mockRestore();
    canPlayType.mockRestore();
    readyState.mockRestore();
  });

  it.each(['video', 'hls'] as const)(
    'replays readiness only for the native HLS owner, provider=%s',
    async (type) => {
      const readyState = vi
        .spyOn(HTMLMediaElement.prototype, 'readyState', 'get')
        .mockReturnValue(HTMLMediaElement.HAVE_ENOUGH_DATA);
      const canPlayType = vi
        .spyOn(HTMLMediaElement.prototype, 'canPlayType')
        .mockReturnValue('maybe');
      const dispatchEvent = vi.spyOn(HTMLMediaElement.prototype, 'dispatchEvent');
      try {
        render(<VidstackVideoPlayer src="/api/v1/playback-sessions/session-1/master.m3u8" />);
        screen.getByTestId('mock-media-player').addEventListener('find-media-player', (event) => {
          (event as CustomEvent<(found: { provider: { type: string } }) => void>).detail({
            provider: { type },
          });
        });
        if (type === 'video') {
          await waitFor(() =>
            expect(dispatchEvent.mock.calls.map(([event]) => event.type)).toContain('canplay')
          );
        } else {
          await new Promise((resolve) => setTimeout(resolve, 100));
          const types = dispatchEvent.mock.calls.map(([event]) => event.type);
          expect(types).not.toContain('canplay');
          expect(types).not.toContain('playing');
        }
        expect(screen.getByTestId('mock-media-provider').load).not.toHaveBeenCalled();
      } finally {
        dispatchEvent.mockRestore();
        canPlayType.mockRestore();
        readyState.mockRestore();
      }
    }
  );

  it('does not reload an HLS stream that has already started', async () => {
    const readyState = vi
      .spyOn(HTMLMediaElement.prototype, 'readyState', 'get')
      .mockReturnValue(HTMLMediaElement.HAVE_ENOUGH_DATA);
    const paused = vi.spyOn(HTMLMediaElement.prototype, 'paused', 'get').mockReturnValue(false);
    const currentTime = vi
      .spyOn(HTMLMediaElement.prototype, 'currentTime', 'get')
      .mockReturnValue(4);
    const canPlayType = vi
      .spyOn(HTMLMediaElement.prototype, 'canPlayType')
      .mockReturnValue('maybe');
    const dispatchEvent = vi.spyOn(HTMLMediaElement.prototype, 'dispatchEvent');

    render(<VidstackVideoPlayer src="/api/v1/playback-sessions/session-1/master.m3u8" />);

    await waitFor(() => {
      const types = dispatchEvent.mock.calls.map(([event]) => event.type);
      expect(types).toContain('loadstart');
      expect(types).toContain('canplay');
    });
    expect(screen.getByTestId('mock-media-provider').load).not.toHaveBeenCalled();

    dispatchEvent.mockRestore();
    canPlayType.mockRestore();
    currentTime.mockRestore();
    paused.mockRestore();
    readyState.mockRestore();
  });

  it("reports buffering to the caller's session at the viewer's position", () => {
    const shiftNetwork = vi.fn();
    render(
      <VidstackVideoPlayer
        src="/video.mp4"
        network={{ plan: { rendition: { bitrate: 8_000_000 } }, canStepUp: false, shiftNetwork }}
      />
    );
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    const state = { readyState: 4 };
    Object.defineProperty(video, 'paused', { configurable: true, get: () => false });
    Object.defineProperty(video, 'readyState', { configurable: true, get: () => state.readyState });
    Object.defineProperty(video, 'currentTime', { configurable: true, writable: true, value: 120 });

    act(() => {
      fireEvent(video, new Event('playing'));
      for (let wait = 0; wait < 3; wait += 1) {
        state.readyState = 2;
        fireEvent(video, new Event('waiting'));
        state.readyState = 4;
        fireEvent(video, new Event('playing'));
      }
    });

    expect(shiftNetwork).toHaveBeenCalledTimes(1);
    expect(shiftNetwork).toHaveBeenCalledWith('down', 120, undefined);
  });

  it('re-asks for a smaller plan when the VR viewer cannot take a direct frame', async () => {
    projectionFailure.error = new VRTextureLimitError('too large');
    const onDirectPlayFailure = vi.fn();
    try {
      render(
        <VidstackVideoPlayer
          src="/video.mp4"
          vrProjection="equirectangular-360"
          startInVRView
          watchDirectPlay
          onDirectPlayFailure={onDirectPlayFailure}
        />
      );
      await waitFor(() => expect(onDirectPlayFailure).toHaveBeenCalledWith('not_smooth'));
    } finally {
      projectionFailure.error = null;
    }
  });

  it('does not re-ask for a converted plan when the VR viewer fails', async () => {
    projectionFailure.error = new VRTextureLimitError('too large');
    const onDirectPlayFailure = vi.fn();
    try {
      render(
        <VidstackVideoPlayer
          src="/video.mp4"
          vrProjection="equirectangular-360"
          startInVRView
          onDirectPlayFailure={onDirectPlayFailure}
        />
      );
      await waitFor(() => expect(screen.getByText(/VR view is unavailable/)).toBeTruthy());
      expect(onDirectPlayFailure).not.toHaveBeenCalled();
    } finally {
      projectionFailure.error = null;
    }
  });

  it('keeps a 360° frame projected through docking without cropping a left eye', async () => {
    const { rerender } = render(
      <VidstackVideoPlayer src="/video.mp4" vrProjection="equirectangular-360" startInVRView />
    );

    expect(screen.getByTestId('vidstack-player').className).not.toContain('vr180-flat-left-eye');
    const surface = await screen.findByTestId('mock-vr180-projection');
    rerender(
      <VidstackVideoPlayer
        src="/video.mp4"
        vrProjection="equirectangular-360"
        startInVRView
        docked
      />
    );
    expect(screen.getByTestId('mock-vr180-projection')).toBe(surface);
    expect(screen.getByTestId('vidstack-player').getAttribute('data-vr-projection')).toBe('active');
  });

  it('keeps the floating VR player compact until fullscreen without replacing the video', async () => {
    render(
      <VidstackVideoPlayer src="/video.mp4" vrProjection="vr180-sbs-left" startInVRView docked />
    );
    const video = screen.getByTestId('mock-media-provider');
    const surface = await screen.findByTestId('mock-vr180-projection');
    const slots = () => mockDefaultVideoLayout.mock.calls.at(-1)?.[0].slots;
    const changeFullscreen = (value: boolean) => {
      act(() => mockMediaPlayer.mock.calls.at(-1)?.[0].onFullscreenChange(value));
    };
    for (const key of [
      'beforePlayButton',
      'afterPlayButton',
      'airPlayButton',
      'googleCastButton',
      'captionButton',
      'pipButton',
      'fullscreenButton',
    ]) {
      expect(slots()[key]).toBeNull();
    }
    expect(slots().afterFullscreenButton).toBeUndefined();
    expect(slots().settingsMenuItemsStart).toBeTruthy();
    const menu = render(<>{slots().settingsMenuItemsStart}</>);
    const projection = screen.getByRole('menuitem', { name: 'Exit VR view' });
    expect(projection).not.toHaveAttribute('aria-checked');
    projection.focus();
    menu.unmount();
    changeFullscreen(true);
    expect(screen.getByTestId('mock-media-player')).toHaveFocus();
    expect(slots().beforePlayButton).toBeTruthy();
    expect(slots().fullscreenButton).toBeUndefined();
    expect(slots().afterFullscreenButton).toBeTruthy();
    expect(slots().settingsMenuItemsStart).toBeUndefined();
    changeFullscreen(false);
    expect(slots().settingsMenuItemsStart).toBeTruthy();
    expect(screen.getByTestId('mock-media-provider')).toBe(video);
    expect(screen.getByTestId('mock-vr180-projection')).toBe(surface);
  });

  it('crops the first eye uniformly if a docked VR180 projection fails', async () => {
    projectionFailure.error = new Error('WebGL unavailable');
    try {
      render(
        <VidstackVideoPlayer src="/video.mp4" vrProjection="vr180-sbs-left" startInVRView docked />
      );
      await screen.findByText(/VR view is unavailable/);
      const video = screen.getByTestId('mock-media-provider');
      const style = getComputedStyle(video);
      expect(style.objectFit).toBe('cover');
      expect(style.objectPosition).toBe('25% 50%');
      expect(style.width).toBe('200%');
      expect(style.height).toBe('100%');
      expect(style.transform).not.toContain('scaleX');
      expect(getComputedStyle(video.parentElement!).overflow).toBe('hidden');
    } finally {
      projectionFailure.error = null;
    }
  });

  it('offers an opt-in VR180 view and keeps the existing video as its media source', async () => {
    render(<VidstackVideoPlayer src="/video.mp4" vrProjection="vr180-sbs-left" />);

    expect(screen.getByTestId('vidstack-player').className).toContain('vr180-flat-left-eye');

    const layoutProps = mockDefaultVideoLayout.mock.calls[0][0] as Record<string, any>;
    const { unmount } = render(<>{layoutProps.slots.afterFullscreenButton}</>);
    fireEvent.click(screen.getByRole('button', { name: 'Enter VR view' }));
    unmount();

    await waitFor(() => expect(screen.getByTestId('mock-vr180-projection')).toBeTruthy());
    expect(screen.getByTestId('mock-vr180-projection').getAttribute('data-video')).toBe('VIDEO');
    expect(screen.getByTestId('vidstack-player').getAttribute('data-vr-projection')).toBe('active');

    const updatedLayoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
    render(<>{updatedLayoutProps.slots.afterFullscreenButton}</>);
    fireEvent.click(screen.getByRole('button', { name: 'Exit VR view' }));

    await waitFor(() => expect(screen.queryByTestId('mock-vr180-projection')).toBeNull());
    expect(screen.getByTestId('vidstack-player').getAttribute('data-vr-projection')).toBe('flat');
    expect(screen.getByTestId('vidstack-player').className).toContain('vr180-flat-left-eye');
  });

  it('catches a lazy projection failure so flat playback remains available', async () => {
    const onError = vi.fn();
    const consoleError = vi.spyOn(console, 'error').mockImplementation(() => undefined);
    const BrokenProjection = () => {
      throw new Error('projection chunk unavailable');
    };

    render(
      <VRProjectionErrorBoundary onError={onError}>
        <BrokenProjection />
      </VRProjectionErrorBoundary>
    );

    await waitFor(() => expect(onError).toHaveBeenCalledWith(expect.any(Error)));
    consoleError.mockRestore();
  });

  it('does not label normal buffering as stream reconnection', () => {
    render(<VidstackVideoPlayer src="/video.mp4" />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;

    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    fireEvent(video, new Event('loadedmetadata'));
    fireEvent(video, new Event('waiting'));

    expect(screen.queryByTestId('video-recovery-status')).toBeNull();
    expect(screen.getByTestId('mock-poster').className).not.toContain('bg-black');
    expect(screen.getByTestId('mock-default-video-layout')).toBeTruthy();

    fireEvent(video, new Event('playing'));
    expect(screen.queryByTestId('video-recovery-status')).toBeNull();
  });

  it('allows WebKit AirPlay on the provider video when available', () => {
    render(<VidstackVideoPlayer src="/video.mp4" />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;

    expect(video.getAttribute('x-webkit-airplay')).toBe('allow');
    expect(video.disableRemotePlayback).toBe(false);
  });

  it('starts at full volume when no user volume preference exists', () => {
    render(<VidstackVideoPlayer src="/video.mp4" />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;

    video.volume = 0;
    fireEvent(video, new Event('loadedmetadata'));

    expect(video.volume).toBe(1);
  });

  it('remembers user volume changes for later videos', () => {
    const { rerender } = render(<VidstackVideoPlayer src="/video.mp4" />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;

    fireEvent(video, new Event('loadedmetadata'));
    video.volume = 0.4;
    fireEvent(video, new Event('volumechange'));

    rerender(<VidstackVideoPlayer src="/next-video.mp4" />);
    const nextVideo = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    fireEvent(nextVideo, new Event('loadedmetadata'));

    expect(nextVideo.volume).toBe(0.4);
  });

  it('shows retry UI after recovery attempts are exhausted', async () => {
    render(<VidstackVideoPlayer src="/video.mp4" autoPlay />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement & {
      load: ReturnType<typeof vi.fn>;
      play: ReturnType<typeof vi.fn>;
    };

    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    Object.defineProperty(video, 'paused', { value: false, configurable: true });
    video.load = vi.fn();
    video.play = vi.fn().mockResolvedValue(undefined);

    fireEvent(video, new Event('loadedmetadata'));
    fireEvent(video, new Event('error'));

    expect(video.load).toHaveBeenCalledTimes(1);

    fireEvent(video, new Event('error'));

    expect(await screen.findByText('Playback interrupted')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Try Again' })).toBeTruthy();
  });

  it('asks the session owner to recover an interrupted progressive source', async () => {
    const onRetrySource = vi.fn();
    render(<VidstackVideoPlayer src="/master.m3u8" autoPlay onRetrySource={onRetrySource} />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    Object.defineProperty(video, 'paused', { value: false, configurable: true });
    video.load = vi.fn();
    video.play = vi.fn().mockResolvedValue(undefined);
    fireEvent(video, new Event('loadedmetadata'));
    fireEvent(video, new Event('error'));
    fireEvent(video, new Event('error'));
    fireEvent.click(await screen.findByRole('button', { name: 'Try Again' }));
    expect(onRetrySource).toHaveBeenCalledTimes(1);
  });

  it('does not reconnect a paused video after a media error', () => {
    render(<VidstackVideoPlayer src="/video.mp4" />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement & {
      load: ReturnType<typeof vi.fn>;
      play: ReturnType<typeof vi.fn>;
    };

    Object.defineProperty(video, 'currentTime', { value: 120, configurable: true });
    Object.defineProperty(video, 'ended', { value: false, configurable: true });
    Object.defineProperty(video, 'paused', { value: true, configurable: true });
    video.load = vi.fn();
    video.play = vi.fn().mockResolvedValue(undefined);

    fireEvent(video, new Event('error'));

    expect(video.load).not.toHaveBeenCalled();
    expect(video.play).not.toHaveBeenCalled();
    expect(screen.queryByTestId('video-recovery-status')).toBeNull();
    expect(screen.queryByText('Playback interrupted')).toBeNull();
  });

  it('renders scene versions as a player chrome button outside the settings menu', () => {
    const onSelectVersion = vi.fn();
    render(
      <VidstackVideoPlayer
        src="/video.mp4"
        versionOptions={[
          { label: '1080p H264', value: 0 },
          { label: '2160p HEVC', value: 1 },
        ]}
        activeVersionIndex={0}
        onSelectVersion={onSelectVersion}
      />
    );

    const layoutProps = mockDefaultVideoLayout.mock.calls[0][0] as Record<string, any>;
    expect(layoutProps.slots.settingsMenuItemsStart).toBeUndefined();
    expect(layoutProps.slots.playbackMenuItemsStart).toBeUndefined();
    expect(layoutProps.slots.afterSettingsMenu).toBeTruthy();

    render(<>{layoutProps.slots.afterSettingsMenu}</>);
    expect(screen.getByRole('button', { name: 'Version: 1080p H264' })).toBeInTheDocument();
    expect(screen.getByRole('menuitemradio', { name: '1080p H264' })).toHaveAttribute(
      'aria-checked',
      'true'
    );
    fireEvent.click(screen.getByRole('menuitemradio', { name: '2160p HEVC' }));

    expect(onSelectVersion).toHaveBeenCalledWith(1);
  });

  it('updates the Auto label from decoded VR dimensions as the video resizes', () => {
    render(
      <VidstackVideoPlayer
        src="/video.mp4"
        vrProjection="vr180-sbs-left"
        versionOptions={[
          { label: 'Auto', value: AUTO_VERSION, auto: true },
          { label: 'VR source', value: 0 },
        ]}
        activeVersionIndex={AUTO_VERSION}
        onSelectVersion={vi.fn()}
      />
    );
    const video = screen.getByTestId('mock-media-provider');
    const versionButton = () =>
      (lastDefaultLayoutProps()?.slots as { afterSettingsMenu?: React.ReactNode })
        .afterSettingsMenu;
    const { rerender } = render(<>{versionButton()}</>);
    expect(screen.getByRole('button', { name: 'Version: Auto' })).toBeInTheDocument();

    Object.defineProperties(video, {
      videoWidth: { value: 5760, configurable: true },
      videoHeight: { value: 2880, configurable: true },
    });
    fireEvent.loadedMetadata(video);
    rerender(<>{versionButton()}</>);
    expect(screen.getByRole('button', { name: 'Version: Auto · 5.7K' })).toBeInTheDocument();

    Object.defineProperties(video, {
      videoWidth: { value: 4096, configurable: true },
      videoHeight: { value: 2048, configurable: true },
    });
    fireEvent.resize(video);
    rerender(<>{versionButton()}</>);
    expect(screen.getByRole('button', { name: 'Version: Auto · 4K' })).toBeInTheDocument();
  });

  it('passes an explicit mp4 source type for validated scene file endpoints', () => {
    render(
      <VidstackVideoPlayer src="/media/scene/1/file?path=%2Fdata%2Fscenes%2Fcurrent-scene-1080.mp4" />
    );

    expect(mockMediaPlayer).toHaveBeenCalledWith(
      expect.objectContaining({
        src: {
          src: '/media/scene/1/file?path=%2Fdata%2Fscenes%2Fcurrent-scene-1080.mp4',
          type: 'video/mp4',
        },
        streamType: 'on-demand',
      })
    );
  });

  it('passes finite duration without clipping normal playback', () => {
    render(<VidstackVideoPlayer src="/video.mp4" duration={2253.317733} />);

    expect(mockMediaPlayer).toHaveBeenCalledWith(
      expect.objectContaining({
        duration: 2253.317733,
        clipStartTime: 0,
        clipEndTime: 0,
        streamType: 'on-demand',
      })
    );
  });

  it.each([3624.705, 7249.41])(
    'keeps the authorized duration when the media reports %s seconds',
    (nativeDuration) => {
      render(<VidstackVideoPlayer src="/video.mp4" duration={3624.705} />);

      const mediaPlayer = screen.getByTestId('mock-media-player');
      const durationChangeRequests: number[] = [];
      mediaPlayer.addEventListener('media-duration-change-request', (event) => {
        durationChangeRequests.push((event as CustomEvent<number>).detail);
      });

      const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
      Object.defineProperty(video, 'duration', { value: nativeDuration, configurable: true });

      fireEvent(video, new Event('loadedmetadata'));

      expect(durationChangeRequests).toEqual([3624.705]);
    }
  );

  it('seeks to initial position using the provided duration when media duration is pending', () => {
    const { rerender } = render(
      <VidstackVideoPlayer src="/video.mp4" duration={600} initialPosition={92} autoPlay />
    );

    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    let currentTime = 0;
    Object.defineProperty(video, 'duration', { value: Number.NaN, configurable: true });
    Object.defineProperty(video, 'currentTime', {
      get: () => currentTime,
      set: (nextValue) => {
        currentTime = nextValue;
      },
      configurable: true,
    });

    fireEvent(video, new Event('loadedmetadata'));

    expect(currentTime).toBe(92);

    currentTime = 120;
    Object.defineProperty(video, 'readyState', { value: 1, configurable: true });
    fireEvent.pause(video);
    rerender(
      <VidstackVideoPlayer src="/video.mp4" duration={600} initialPosition={92} autoPlay={false} />
    );
    expect(currentTime).toBe(120);

    rerender(
      <VidstackVideoPlayer src="/video.mp4" duration={600} initialPosition={180} autoPlay={false} />
    );
    expect(currentTime).toBe(180);
  });

  it.each([undefined, 0])(
    'resets stale tail only for a fresh source (initial position %s)',
    (initialPosition) => {
      const { rerender } = render(
        <VidstackVideoPlayer
          src="/video.mp4"
          duration={600}
          initialPosition={initialPosition}
          autoPlay
        />
      );

      const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
      let currentTime = 600;
      Object.defineProperty(video, 'duration', { value: 600, configurable: true });
      Object.defineProperty(video, 'currentTime', {
        get: () => currentTime,
        set: (nextValue) => {
          currentTime = nextValue;
        },
        configurable: true,
      });

      fireEvent(video, new Event('loadedmetadata'));

      expect(currentTime).toBe(0);

      currentTime = 580;
      Object.defineProperty(video, 'readyState', { value: 1, configurable: true });
      fireEvent.pause(video);
      rerender(
        <VidstackVideoPlayer
          src="/video.mp4"
          duration={600}
          initialPosition={initialPosition}
          autoPlay={false}
        />
      );
      expect(currentTime).toBe(580);

      rerender(
        <VidstackVideoPlayer
          src="/next.mp4"
          duration={600}
          initialPosition={initialPosition}
          autoPlay={false}
        />
      );
      expect(currentTime).toBe(0);
    }
  );

  it('resets stale tail position before starting playback', () => {
    render(<VidstackVideoPlayer src="/video.mp4" duration={600} />);

    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    let currentTime = 600;
    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    Object.defineProperty(video, 'currentTime', {
      get: () => currentTime,
      set: (nextValue) => {
        currentTime = nextValue;
      },
      configurable: true,
    });

    fireEvent(video, new Event('play'));

    expect(currentTime).toBe(0);
  });

  it('suppresses Vidstack live controls for finite on-demand media', async () => {
    render(<VidstackVideoPlayer src="/video.mp4" duration={992.257933} />);

    const mediaPlayer = screen.getByTestId('mock-media-player');
    mediaPlayer.setAttribute('data-media-player', '');
    mediaPlayer.setAttribute('data-stream-type', 'on-demand');
    mediaPlayer.setAttribute('aria-label', 'Live Video Player - Test');
    mediaPlayer.setAttribute('data-live', '');
    mediaPlayer.setAttribute('data-live-edge', '');

    const liveButton = document.createElement('button');
    liveButton.className = 'vds-live-button';
    liveButton.textContent = 'LIVE';
    const writes = vi.spyOn(liveButton, 'setAttribute');
    mediaPlayer.appendChild(liveButton);

    const sliderValue = document.createElement('div');
    sliderValue.className = 'vds-slider-value';
    sliderValue.textContent = 'LIVE';
    mediaPlayer.appendChild(sliderValue);

    await waitFor(() => expect(mediaPlayer.hasAttribute('data-live')).toBe(false));

    expect(mediaPlayer.hasAttribute('data-live-edge')).toBe(false);
    expect(mediaPlayer.getAttribute('aria-label')).toBe('Video Player - Test');
    expect(liveButton.hidden).toBe(true);
    expect(liveButton.getAttribute('aria-hidden')).toBe('true');
    expect(liveButton.style.display).toBe('none');
    mediaPlayer.setAttribute('data-live', '');
    await waitFor(() => expect(mediaPlayer.hasAttribute('data-live')).toBe(false));
    expect(writes.mock.calls.filter(([name]) => name === 'aria-hidden')).toHaveLength(1);
    expect(sliderValue.textContent).toBe('');
  });

  it('offers the color fix alone on a re-encoded HDR plan, without "Not playing well?"', () => {
    const onPlayConverted = vi.fn();
    render(
      <VidstackVideoPlayer src="/video.mp4" offerColorFix onPlayConverted={onPlayConverted} />
    );
    const layoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
    render(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    expect(screen.queryByRole('button', { name: 'Not playing well? Play converted' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Colors look wrong? Play converted' }));
    expect(onPlayConverted).toHaveBeenCalledWith('hdr_display');
  });

  it('shows the color notice when the plan has a color warning', () => {
    const onPlayConverted = vi.fn();
    const { rerender } = render(
      <VidstackVideoPlayer src="/video.mp4" onPlayConverted={onPlayConverted} />
    );
    expect(screen.queryByTestId('video-color-warning')).toBeNull();
    rerender(
      <VidstackVideoPlayer src="/video.mp4" onPlayConverted={onPlayConverted} colorWarning />
    );
    expect(screen.getByTestId('video-color-warning')).toHaveTextContent(
      "This video's colors can't be shown correctly on this device."
    );
    // Dismissed, it stays away for this playback.
    fireEvent.click(screen.getByRole('button', { name: 'Dismiss color warning' }));
    expect(screen.queryByTestId('video-color-warning')).toBeNull();
    rerender(
      <VidstackVideoPlayer src="/video.mp4" onPlayConverted={onPlayConverted} colorWarning />
    );
    expect(screen.queryByTestId('video-color-warning')).toBeNull();
  });

  it('offers "Play converted" on a direct plan, and the color fix only for HDR sent as is', () => {
    const onPlayConverted = vi.fn();
    const { rerender } = render(
      <VidstackVideoPlayer
        src="/video.mp4"
        offerPlayConverted
        offerColorFix
        onPlayConverted={onPlayConverted}
      />
    );
    let layoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
    const slot = render(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    fireEvent.click(screen.getByRole('button', { name: 'Colors look wrong? Play converted' }));
    expect(onPlayConverted).toHaveBeenLastCalledWith('hdr_display');
    // The generic way out when the automatic check cannot judge the picture.
    fireEvent.click(screen.getByRole('button', { name: 'Not playing well? Play converted' }));
    expect(onPlayConverted).toHaveBeenLastCalledWith('stalled_unverified');

    rerender(
      <VidstackVideoPlayer src="/video.mp4" offerPlayConverted onPlayConverted={onPlayConverted} />
    );
    layoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
    slot.rerender(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    expect(screen.queryByRole('button', { name: 'Colors look wrong? Play converted' })).toBeNull();
    expect(screen.getByRole('button', { name: 'Not playing well? Play converted' })).toBeTruthy();

    rerender(
      <VidstackVideoPlayer
        src="/video.mp4"
        offerPlayConverted={false}
        onPlayConverted={onPlayConverted}
      />
    );
    layoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
    slot.rerender(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    expect(screen.queryByRole('button', { name: 'Not playing well? Play converted' })).toBeNull();
  });

  it('wires first-party A-B loop props after marking loop points', () => {
    render(<VidstackVideoPlayer src="/video.mp4" />);

    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    Object.defineProperty(video, 'currentTime', { value: 12, configurable: true, writable: true });

    let layoutProps = mockDefaultVideoLayout.mock.calls[
      mockDefaultVideoLayout.mock.calls.length - 1
    ][0] as Record<string, any>;

    const slotRender = render(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    fireEvent.click(screen.getByRole('button', { name: 'Set loop start' }));

    Object.defineProperty(video, 'currentTime', { value: 24, configurable: true, writable: true });
    layoutProps = mockDefaultVideoLayout.mock.calls[
      mockDefaultVideoLayout.mock.calls.length - 1
    ][0] as Record<string, any>;

    slotRender.rerender(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    fireEvent.click(screen.getByRole('button', { name: 'Set loop end' }));

    const mediaPlayer = screen.getByTestId('mock-media-player');
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('12');
    expect(mediaPlayer.getAttribute('data-clip-end-time')).toBe('24');
    expect(mediaPlayer.getAttribute('loop')).not.toBeNull();
  });

  // Saved clips: a clip's range is the player's A-B loop.
  it('loops a requested clip from mount and takes a new one when its key changes', () => {
    const { rerender } = render(
      <VidstackVideoPlayer
        src="/video.mp4"
        loopRequest={{ key: 'route:754000-790500', startSeconds: 754, endSeconds: 790.5 }}
      />
    );
    const mediaPlayer = screen.getByTestId('mock-media-player');
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('754');
    expect(mediaPlayer.getAttribute('data-clip-end-time')).toBe('790.5');
    expect(mediaPlayer.getAttribute('loop')).not.toBeNull();

    // The same request again changes nothing; a new key replaces the loop.
    rerender(
      <VidstackVideoPlayer
        src="/video.mp4"
        loopRequest={{ key: 'route:754000-790500', startSeconds: 754, endSeconds: 790.5 }}
      />
    );
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('754');
    rerender(
      <VidstackVideoPlayer
        src="/video.mp4"
        loopRequest={{ key: 'picked:1', startSeconds: 10, endSeconds: 20 }}
      />
    );
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('10');
    expect(mediaPlayer.getAttribute('data-clip-end-time')).toBe('20');
  });

  it('drops a requested loop when the request goes away, and takes it again when it returns', () => {
    const request = { key: 'route:754000-790500', startSeconds: 754, endSeconds: 790.5 };
    const { rerender } = render(<VidstackVideoPlayer src="/video.mp4" loopRequest={request} />);
    const mediaPlayer = screen.getByTestId('mock-media-player');
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('754');

    // The scene opened again without a range: the clip's bounds and loop go.
    rerender(<VidstackVideoPlayer src="/video.mp4" />);
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('0');
    expect(mediaPlayer.getAttribute('data-clip-end-time')).toBe('0');
    expect(mediaPlayer.getAttribute('loop')).toBeNull();

    // The same clip opened again is applied again.
    rerender(<VidstackVideoPlayer src="/video.mp4" loopRequest={{ ...request }} />);
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('754');
    expect(mediaPlayer.getAttribute('loop')).not.toBeNull();
  });

  it('keeps a loop the viewer set by hand when a requested loop goes away', () => {
    const { rerender } = render(
      <VidstackVideoPlayer
        src="/video.mp4"
        loopRequest={{ key: 'route:1000-2000', startSeconds: 1, endSeconds: 2 }}
      />
    );
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    const menu = () => {
      const layoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
      return <>{layoutProps.slots.settingsMenuItemsEnd}</>;
    };
    const slot = render(menu());
    Object.defineProperty(video, 'currentTime', { value: 12, configurable: true, writable: true });
    fireEvent.click(screen.getByRole('button', { name: 'Set loop start' }));
    slot.rerender(menu());
    Object.defineProperty(video, 'currentTime', { value: 24, configurable: true, writable: true });
    fireEvent.click(screen.getByRole('button', { name: 'Set loop end' }));

    rerender(<VidstackVideoPlayer src="/video.mp4" />);
    const mediaPlayer = screen.getByTestId('mock-media-player');
    expect(mediaPlayer.getAttribute('data-clip-start-time')).toBe('12');
    expect(mediaPlayer.getAttribute('data-clip-end-time')).toBe('24');
    expect(mediaPlayer.getAttribute('loop')).not.toBeNull();
  });

  it('offers Save clip only while a range is set, and hands that range over', () => {
    const onSaveLoop = vi.fn();
    render(<VidstackVideoPlayer src="/video.mp4" onSaveLoop={onSaveLoop} />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    const menu = () => {
      const layoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
      return <>{layoutProps.slots.settingsMenuItemsEnd}</>;
    };
    const slot = render(menu());
    expect(screen.queryByRole('button', { name: 'Save this range as a clip' })).toBeNull();

    Object.defineProperty(video, 'currentTime', { value: 12, configurable: true, writable: true });
    fireEvent.click(screen.getByRole('button', { name: 'Set loop start' }));
    slot.rerender(menu());
    expect(screen.queryByRole('button', { name: 'Save this range as a clip' })).toBeNull();

    Object.defineProperty(video, 'currentTime', {
      value: 24.5,
      configurable: true,
      writable: true,
    });
    fireEvent.click(screen.getByRole('button', { name: 'Set loop end' }));
    slot.rerender(menu());
    fireEvent.click(screen.getByRole('button', { name: 'Save this range as a clip' }));
    expect(onSaveLoop).toHaveBeenCalledWith({ startSeconds: 12, endSeconds: 24.5 });
  });

  it('does not offer Save clip when the page cannot save clips', () => {
    render(
      <VidstackVideoPlayer
        src="/video.mp4"
        loopRequest={{ key: 'route:1-2', startSeconds: 1, endSeconds: 2 }}
      />
    );
    const layoutProps = mockDefaultVideoLayout.mock.calls.at(-1)?.[0] as Record<string, any>;
    render(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    expect(screen.queryByRole('button', { name: 'Save this range as a clip' })).toBeNull();
  });

  it('does not show reconnecting status when the active A-B loop buffers at the loop point', () => {
    render(<VidstackVideoPlayer src="/video.mp4" />);

    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    Object.defineProperty(video, 'currentTime', { value: 12, configurable: true, writable: true });

    let layoutProps = mockDefaultVideoLayout.mock.calls[
      mockDefaultVideoLayout.mock.calls.length - 1
    ][0] as Record<string, any>;

    const slotRender = render(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    fireEvent.click(screen.getByRole('button', { name: 'Set loop start' }));

    Object.defineProperty(video, 'currentTime', { value: 24, configurable: true, writable: true });
    layoutProps = mockDefaultVideoLayout.mock.calls[
      mockDefaultVideoLayout.mock.calls.length - 1
    ][0] as Record<string, any>;

    slotRender.rerender(<>{layoutProps.slots.settingsMenuItemsEnd}</>);
    fireEvent.click(screen.getByRole('button', { name: 'Set loop end' }));

    fireEvent(video, new Event('waiting'));

    expect(screen.queryByText('Reconnecting stream…')).toBeNull();
  });

  it('tracks playback when the underlying video element appears after initial mount', async () => {
    shouldRenderVideo = false;
    const { rerender } = render(<VidstackVideoPlayer src="/video.mp4" />);

    expect(screen.queryByTestId('mock-media-provider')).toBeNull();

    shouldRenderVideo = true;
    rerender(<VidstackVideoPlayer src="/video.mp4" />);

    const video = (await screen.findByTestId('mock-media-provider')) as HTMLVideoElement;

    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    Object.defineProperty(video, 'currentTime', { value: 95, configurable: true, writable: true });
    fireEvent(video, new Event('loadedmetadata'));
    fireEvent(video, new Event('play'));
    fireEvent(video, new Event('timeupdate'));

    await waitFor(() => {
      expect(screen.getByTestId('mock-poster')).toBeTruthy();
      expect(screen.getByTestId('mock-default-video-layout')).toBeTruthy();
      expect(screen.queryByTestId('vidstack-player-status')).toBeNull();
    });
  });

  it('does not re-run ready handling when playback callbacks change during progress updates', async () => {
    const onReady = vi.fn();

    const Parent: React.FC = () => {
      const [, setProgressTick] = React.useState(0);

      return (
        <VidstackVideoPlayer
          src="/video.mp4"
          duration={600}
          onReady={onReady}
          onProgressUpdate={() => setProgressTick((tick) => tick + 1)}
        />
      );
    };

    render(<Parent />);

    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    Object.defineProperty(video, 'readyState', { value: 1, configurable: true });
    Object.defineProperty(video, 'currentTime', { value: 42, configurable: true, writable: true });

    fireEvent(video, new Event('loadedmetadata'));
    expect(onReady).toHaveBeenCalledTimes(1);

    fireEvent(video, new Event('timeupdate'));

    await waitFor(() => {
      expect(onReady).toHaveBeenCalledTimes(1);
    });
  });

  it('reports the exact current playback time for frame capture controls', () => {
    const onCurrentTimeChange = vi.fn();
    render(<VidstackVideoPlayer src="/video.mp4" onCurrentTimeChange={onCurrentTimeChange} />);
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    Object.defineProperty(video, 'duration', { value: 600, configurable: true });
    Object.defineProperty(video, 'readyState', { value: 2, configurable: true });
    fireEvent.loadedMetadata(video);
    Object.defineProperty(video, 'currentTime', { value: 12.345, configurable: true });

    fireEvent(video, new Event('timeupdate'));

    expect(onCurrentTimeChange).toHaveBeenLastCalledWith(12.345);
  });

  it('reports no position for a new source until it is placed', () => {
    const onCurrentTimeChange = vi.fn();
    render(
      <VidstackVideoPlayer
        src="/video.mp4"
        initialPosition={250}
        onCurrentTimeChange={onCurrentTimeChange}
      />
    );
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    // The element's first update, at 0, before metadata places the source.
    fireEvent(video, new Event('timeupdate'));
    expect(onCurrentTimeChange).not.toHaveBeenCalled();
  });
});

describe('Vidstack resume persistence', () => {
  const user = { id: 'viewer', sub: 'viewer', accountPin: 'a'.repeat(64) };
  const resumePath = '/api/v1/libraries/library-1/scenes/scene-1/resume';
  const historyPath = '/api/v1/history/scene-1';
  const syncReadPath = '/api/v1/account-sync/read';
  const syncApplyPath = '/api/v1/account-sync/apply';

  const loadMedia = (video: HTMLVideoElement) => {
    Object.defineProperty(video, 'readyState', { value: 2, configurable: true });
    Object.defineProperty(video, 'duration', { value: 3600, configurable: true });
    fireEvent.loadedMetadata(video);
  };

  const setup = (
    keepSavedResume = false,
    initialPosition = 1800,
    props: Partial<React.ComponentProps<typeof VidstackVideoPlayer>> = {},
    viewer = user
  ) => {
    const signIn = (account: typeof user) => {
      viewer = account;
      observeOfflineAccount(accountSubject(viewer), viewer.accountPin);
      queryClient.setQueryData(queryKeys.session(), viewer);
      return captureAccount();
    };
    signIn(viewer);
    const state: {
      resume: number | null;
      updatedAt: string;
      read: (request: Request) => Promise<Response>;
      afterSyncRead?: () => void;
    } = {
      resume: 1800,
      updatedAt: new Date(Date.now() - 60_000).toISOString(),
      read: async () =>
        state.resume === null || state.resume > 3595
          ? new Response(null, { status: 404, headers: headers() })
          : Response.json(coreResume(), { headers: headers() }),
    };
    const coreResume = () =>
      state.resume === null
        ? null
        : { positionMs: state.resume * 1000, durationMs: 3_600_000, updatedAt: state.updatedAt };
    const revision = () => `${state.resume}:${state.updatedAt}`;
    const clearGenerations = { resume: 3, history: 4 };
    const headers = () => ({ 'Velvet-Account': viewer.accountPin });
    const reads: Request[] = [];
    const writes: Array<{ request: Request; body: Record<string, number> }> = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request | string) => {
        if (typeof request === 'string') {
          if (request === '/auth/user') return Response.json({ authenticated: true, user: viewer });
          throw new Error('Unexpected fetch');
        }
        const { pathname } = new URL(request.url);
        if (pathname === '/api/v1/system/info')
          return Response.json({ userData: { enabled: true, available: true } });
        if (pathname === '/api/v1/user-data')
          return Response.json({ clearGenerations }, { headers: headers() });
        if (pathname === '/api/v1/history')
          return Response.json({ items: [] }, { headers: headers() });
        if (pathname.startsWith('/api/v1/playback-sessions/')) {
          return Response.json(
            request.method === 'POST'
              ? await request.json()
              : { status: 'ready', timedActions: [] },
            { headers: headers() }
          );
        }
        if (pathname === resumePath && request.method === 'GET') {
          reads.push(request);
          return state.read(request);
        }
        if (pathname === syncReadPath || pathname === syncApplyPath) {
          const body = await request.json();
          expect(body.target).toEqual({ kind: 'resume', id: 'scene-1', libraryId: 'library-1' });
          expect(body.expectedAccount).toBe(viewer.accountPin);
          const answer = (status: 'read' | 'conflict' | 'applied') =>
            Response.json(
              { status, value: coreResume(), clearGenerations, revision: revision() },
              { headers: headers() }
            );
          if (pathname === syncReadPath) {
            const response = answer('read');
            state.afterSyncRead?.();
            return response;
          }
          writes.push({ request, body: body.value });
          expect(body.clearGeneration).toBe(clearGenerations.resume);
          if (body.expectedRevision !== revision()) return answer('conflict');
          state.resume = body.value.positionMs / 1000;
          state.updatedAt = new Date().toISOString();
          return answer('applied');
        }
        if (request.method === 'PUT' && [resumePath, historyPath].includes(pathname)) {
          const body = await request.json();
          writes.push({ request, body });
          if (pathname === resumePath) {
            state.resume = body.positionMs / 1000;
            state.updatedAt = new Date().toISOString();
          }
          return Response.json(body, { headers: headers() });
        }
        throw new Error('Unexpected Core request: ' + pathname);
      })
    );
    const player = (overrides: typeof props = {}) => (
      <VidstackVideoPlayer
        src="/video.mp4"
        reportingSceneId="scene-1"
        libraryId="library-1"
        duration={3600}
        initialPosition={initialPosition}
        keepSavedResume={keepSavedResume}
        resumeAccountEpoch={captureAccount().epoch}
        {...props}
        {...overrides}
      />
    );
    const view = render(player());
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    const resumeWrites = () =>
      writes.filter(({ request }) =>
        [resumePath, syncApplyPath].includes(new URL(request.url).pathname)
      );
    return {
      ...view,
      video,
      metadata: () => loadMedia(video),
      state,
      clearGenerations,
      reads,
      writes,
      resumeWrites,
      restore: undefined as (() => void) | undefined,
      signIn,
      updatePlayer: (overrides?: typeof props) => view.rerender(player(overrides)),
    };
  };

  const requestSeek = (seconds: number, origin: Event, trigger = origin) => {
    const request = new CustomEvent('media-seek-request', {
      detail: seconds,
      bubbles: true,
      cancelable: true,
    });
    Object.defineProperties(request, {
      originEvent: { value: origin },
      trigger: { value: trigger },
      isOriginTrusted: { value: true },
    });
    fireEvent(screen.getByTestId('mock-media-player'), request);
  };

  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.restoreAllMocks();
    observeOfflineAccount(null);
    queryClient.clear();
  });

  it('does not save the zero before an initial resume target was positioned', async () => {
    const { video, unmount, state, resumeWrites } = setup();

    fireEvent.play(video);
    unmount();
    await new Promise((resolve) => setTimeout(resolve, 50));

    expect(resumeWrites()).toEqual([]);
    expect(state.resume).toBe(1800);
  });

  it('reads a protected resume during playback and only saves after reaching it', async () => {
    vi.useFakeTimers();
    const { video, metadata, state, reads, resumeWrites, unmount } = setup(true, 0);
    metadata();
    fireEvent.play(video);
    video.currentTime = 18;
    fireEvent.timeUpdate(video);

    await act(() => vi.advanceTimersByTimeAsync(15_000));
    expect(reads.length).toBeGreaterThan(0);
    expect(state.resume).toBe(1800);
    expect(resumeWrites()).toEqual([]);

    video.currentTime = 1805;
    fireEvent.timeUpdate(video);
    unmount();
    await vi.advanceTimersByTimeAsync(0);

    expect(state.resume).toBe(1805);
  });

  it.each([0, 95])('honors a chosen position of %s seconds before the re-read', async (target) => {
    const { video, metadata, unmount, state } = setup(true, 0);
    metadata();
    fireEvent.play(video);
    seekToChosenPosition(video, target);
    fireEvent.seeked(video);
    unmount();

    await waitFor(() => expect(state.resume).toBe(target));
  });

  it('keeps the protected Core position when a hidden A–B loop wraps', async () => {
    vi.useFakeTimers();
    const { video, metadata, state, resumeWrites, unmount } = setup(true, 0, {
      loopRequest: { key: 'loop', startSeconds: 10, endSeconds: 40 },
    });
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
    metadata();
    fireEvent.play(video);
    video.currentTime = 40;
    const timeUpdate = new Event('timeupdate');
    fireEvent(video, timeUpdate);
    requestSeek(0, timeUpdate, new Event('end'));
    video.currentTime = 10;
    fireEvent.seeked(video);
    fireEvent(window, new Event('pagehide'));
    unmount();
    await vi.advanceTimersByTimeAsync(0);
    expect(resumeWrites()).toEqual([]);
    expect(state.resume).toBe(1800);
  });

  it('leaves Core alone when a viewer closes while an explicit seek is still pending', async () => {
    vi.useFakeTimers();
    const { video, metadata, state, resumeWrites, unmount } = setup(true, 0);
    await readUserDataCapability();
    await readClearGenerations();
    metadata();
    fireEvent.play(video);
    video.currentTime = 18;
    fireEvent.timeUpdate(video);
    requestSeek(100, new KeyboardEvent('keydown', { key: 'ArrowRight' }));
    Object.defineProperty(video, 'seeking', { value: true, configurable: true });
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
    fireEvent(document, new Event('visibilitychange'));
    fireEvent(window, new Event('pagehide'));
    fireEvent.pause(video);
    unmount();
    await vi.advanceTimersByTimeAsync(0);
    expect(resumeWrites()).toEqual([]);
    expect(state.resume).toBe(1800);
  });

  it('waits for a replacement transcode to reach a media-session seek target', async () => {
    const { unmount, state, resumeWrites } = setup();
    unmount();
    await readUserDataCapability();
    await readClearGenerations();
    const plan = (sessionId: string, startPositionMs: number) =>
      ({
        sessionId,
        editionId: 'edition',
        intent: 'transcode',
        startPositionMs,
        presentation: { id: 'presentation', viewMode: 'native' },
        rendition: { id: 'rendition', durationMs: 3_600_000 },
        masterManifestUrl: `/api/v1/playback-sessions/${sessionId}/master.m3u8`,
      }) as canonicalScenes.PlaybackPlan;
    let finishReplacement!: (replacement: canonicalScenes.PlaybackPlan) => void;
    const resolvePlan = vi
      .spyOn(canonicalScenes, 'resolveCanonicalPlayback')
      .mockResolvedValueOnce(plan('seek-first', 600_000))
      .mockImplementationOnce(
        () =>
          new Promise((resolve) => {
            finishReplacement = resolve;
          })
      );
    vi.spyOn(canonicalScenes, 'resolveCanonicalSceneAlias').mockResolvedValue('scene-1');
    vi.spyOn(canonicalScenes, 'isCanonicalPlaybackReady').mockResolvedValue(true);
    vi.spyOn(canonicalScenes, 'revokeCanonicalPlayback').mockResolvedValue(undefined);
    const page = render(
      <CanonicalPlaybackPlayer
        sceneId="scene-1"
        libraryId="library-1"
        title="Scene"
        editionId="edition"
        presentationId="presentation"
        renditionId="rendition"
        initialPosition={600}
        keepSavedResume
        resumeAccountEpoch={captureAccount().epoch}
        prominent
      />
    );
    const original = (await screen.findByTestId('mock-media-provider')) as HTMLVideoElement;
    loadMedia(original);
    fireEvent.play(original);
    original.currentTime = 618;
    fireEvent.timeUpdate(original);
    requestSeek(100, new CustomEvent('media-session-action', { detail: { action: 'seekto' } }));
    await waitFor(() => expect(resolvePlan).toHaveBeenCalledTimes(2));
    // The first stream plays on, on the same element, until the replacement is ready; nothing it
    // plays meanwhile is saved over the chosen position.
    expect(original.isConnected).toBe(true);
    original.currentTime = 622;
    fireEvent.timeUpdate(original);
    fireEvent(window, new Event('pagehide'));
    expect(state.resume).toBe(1800);

    await act(async () => finishReplacement(plan('seek-replacement', 100_000)));
    const replacement = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    expect(replacement).toBe(original);
    // The element loads the new stream's own resource.
    Object.defineProperty(replacement, 'readyState', { value: 0, configurable: true });
    replacement.currentTime = 0;
    fireEvent(replacement, new Event('emptied'));
    loadMedia(replacement);
    fireEvent.play(replacement);
    fireEvent.timeUpdate(replacement);
    page.unmount();
    await waitFor(() => expect(state.resume).toBe(100));
    expect(new Set(resumeWrites().map(({ body }) => body.positionMs))).toEqual(new Set([100_000]));
  });

  it.each([
    { name: 'before the new source has loaded', loads: false },
    { name: 'after it has loaded', loads: true },
  ])('keeps the place of a viewer whose saves fail, left $name', async ({ loads }) => {
    const { unmount } = setup();
    unmount();
    await readUserDataCapability();
    await readClearGenerations();
    const account = captureAccount();
    const read = () =>
      readSceneResume({
        libraryId: 'library-1',
        sceneId: 'scene-1',
        signal: account.signal,
        account,
      });
    // As once it has loaded with the first read of a scene.
    await import('../../modules/playback/unsentResume');
    expect(await read()).toMatchObject({ seconds: 1800 });
    await new Promise((resolve) => setTimeout(resolve, 50));
    const answer = fetch;
    vi.stubGlobal('fetch', async (request: Request | string) =>
      typeof request !== 'string' &&
      (request.method === 'PUT' || request.url.includes('/account-sync/'))
        ? new Response(null, { status: 502 })
        : answer(request)
    );
    const player = (src: string, start: number) => (
      <VidstackVideoPlayer
        src={src}
        reportingSceneId="scene-1"
        libraryId="library-1"
        duration={3600}
        initialPosition={start}
        resumeAccountEpoch={account.epoch}
      />
    );
    const page = render(player('/first.mp4', 1800));
    const video = screen.getByTestId('mock-media-provider') as HTMLVideoElement;
    loadMedia(video);
    fireEvent.play(video);
    video.currentTime = 1860;
    fireEvent.timeUpdate(video);
    fireEvent.pause(video);

    // A quality step: the new source starts where the viewer is.
    page.rerender(player('/lower-quality.mp4', 1860));
    Object.defineProperty(video, 'readyState', { value: 0, configurable: true });
    video.currentTime = 0;
    fireEvent(video, new Event('emptied'));
    fireEvent.timeUpdate(video);
    if (loads) {
      loadMedia(video);
      fireEvent.timeUpdate(video);
    }
    page.unmount();
    await waitFor(() => expect(Object.keys(localStorage).join()).toContain('unsentResume'));
    await new Promise((resolve) => setTimeout(resolve, 50));

    vi.stubGlobal('fetch', answer);
    expect(await read()).toEqual({ kind: 'saved', seconds: 1860, store: 'core' });
  });

  const coldResumeContext = (account: ReturnType<typeof captureAccount>) => ({
    libraryId: 'library-1',
    resumeAccountEpoch: account.epoch,
  });

  const readCoreResume = (account: ReturnType<typeof captureAccount>) =>
    readSceneResume({
      libraryId: 'library-1',
      sceneId: 'scene-1',
      signal: account.signal,
      account,
    });

  it.each([
    { name: 'keeps the Core position after an undispatched cold hide', corePosition: 1800 },
    { name: 'keeps a newer Core save with a fast browser clock', corePosition: 2100, skewed: true },
    {
      name: 'keeps a newer Core completion with a fast browser clock',
      corePosition: 3598,
      skewed: true,
    },
    { name: 'keeps a fresh Core save after an unseen clear', corePosition: 2100, cleared: true },
  ])('$name on the next load', async ({ name, corePosition, skewed, cleared }) => {
    const id = `cold-viewer-${name}`;
    const viewer = { id, sub: id, accountPin: 'c'.repeat(64) };
    const { state, clearGenerations, resumeWrites, signIn, unmount } = setup(false, 0, {}, viewer);
    unmount();
    const account = captureAccount();
    const now = Date.now();
    const clock = skewed ? vi.spyOn(Date, 'now').mockReturnValue(now + 3_600_000) : undefined;
    if (cleared) {
      clearGenerations.resume += 1;
      state.resume = corePosition;
      state.updatedAt = new Date(now - 5000).toISOString();
    }
    const position = 1842;
    expect(
      await flushPlaybackProgressOnHide('scene-1', position, 3600, coldResumeContext(account))
    ).toBe(false);
    clock?.mockRestore();
    expect(await loadLocalPlaybackProgress('Unavailable', account)).toEqual([
      expect.objectContaining({ sceneId: 'scene-1', positionSeconds: position }),
    ]);
    expect(resumeWrites()).toEqual([]);

    if (skewed) {
      state.resume = corePosition;
      state.updatedAt = new Date(now + 10_000).toISOString();
    }
    queryClient.clear();
    observeOfflineAccount(null);
    const nextAccount = signIn(viewer);
    const answer = await readCoreResume(nextAccount);
    expect.soft(resumeWrites()).toEqual([]);
    expect
      .soft(answer)
      .toEqual(
        corePosition === 3598
          ? { kind: 'none', store: 'core' }
          : { kind: 'saved', seconds: corePosition, store: 'core' }
      );
    expect(state.resume).toBe(corePosition);
  });

  it('does not recreate a Core resume cleared during a cold-session read', async () => {
    const id = 'cold-viewer-clear-race';
    const viewer = { id, sub: id, accountPin: 'd'.repeat(64) };
    const { state, clearGenerations, resumeWrites, signIn, unmount } = setup(false, 0, {}, viewer);
    unmount();
    const account = captureAccount();
    expect(
      await flushPlaybackProgressOnHide('scene-1', 1842, 3600, coldResumeContext(account))
    ).toBe(false);
    queryClient.clear();
    observeOfflineAccount(null);
    const nextAccount = signIn(viewer);
    const clearResume = () => {
      clearGenerations.resume += 1;
      state.resume = null;
    };
    // If the read opens a second observation, clear before that observation reaches the browser.
    state.afterSyncRead = clearResume;
    const answer = await readCoreResume(nextAccount);
    if (state.resume !== null) {
      clearResume();
    } else if (answer.kind === 'saved') {
      await reportPlaybackStarted('scene-1', answer.seconds, 3600, coldResumeContext(nextAccount));
    }
    state.afterSyncRead = undefined;
    expect.soft(resumeWrites()).toEqual([]);
    await expect(readCoreResume(nextAccount)).resolves.toEqual({ kind: 'none', store: 'core' });
  });

  it('reads a fresh Core floor when an account epoch changes with an old handoff', async () => {
    vi.useFakeTimers();
    const { video, metadata, state, reads, resumeWrites, signIn, updatePlayer, unmount } = setup(
      true,
      0
    );
    const handoff = {
      sceneId: 'scene-1',
      libraryId: 'library-1',
      accountEpoch: captureAccount().epoch,
      earliestPosition: 0,
    };
    updatePlayer({ coreResumeProtection: handoff });
    const newViewer = { id: 'new-viewer', sub: 'new-viewer', accountPin: 'b'.repeat(64) };
    const nextAccount = signIn(newViewer);
    // Keep the exact handoff object supplied before the switch.
    updatePlayer({
      resumeAccountEpoch: nextAccount.epoch,
      coreResumeProtection: handoff,
    });
    metadata();
    fireEvent.play(video);
    video.currentTime = 18;
    fireEvent.timeUpdate(video);
    await act(() => vi.advanceTimersByTimeAsync(2500));
    unmount();
    await vi.advanceTimersByTimeAsync(0);
    expect.soft(reads).toHaveLength(1);
    expect(resumeWrites()).toEqual([]);
    expect(state.resume).toBe(1800);
  });

  it('cancels an in-flight resume re-read when the account switches', async () => {
    vi.useFakeTimers();
    const { video, metadata, state, reads, resumeWrites, unmount } = setup(true, 0);
    let answer!: (response: Response) => void;
    state.read = () =>
      new Promise((resolve) => {
        answer = resolve;
      });
    metadata();
    fireEvent.play(video);
    await act(() => vi.advanceTimersByTimeAsync(15_000));
    expect(reads).toHaveLength(1);
    observeOfflineAccount('different-account', 'b'.repeat(64));
    expect(reads[0].signal.aborted).toBe(true);
    answer(Response.json({ positionMs: 1000 }, { headers: { 'Velvet-Account': user.accountPin } }));
    video.currentTime = 18;
    unmount();
    await vi.advanceTimersByTimeAsync(60_000);

    expect(reads).toHaveLength(1);
    expect(resumeWrites()).toEqual([]);
  });

  it('saves the final trusted resume and history once on hide and pagehide', async () => {
    const { video, metadata, writes, resumeWrites, unmount } = setup(false, 120);
    metadata();
    fireEvent.play(video);
    await waitFor(() =>
      expect(resumeWrites().some(({ body }) => body.positionMs === 120_000)).toBe(true)
    );
    video.currentTime = 129;

    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
    fireEvent(document, new Event('visibilitychange'));
    video.currentTime = 129.05;
    fireEvent(window, new Event('pagehide'));

    await waitFor(() => {
      const final = writes.filter(
        ({ body }) => body.positionMs >= 129_000 || body.watchedSeconds >= 129
      );
      expect(final).toHaveLength(2);
      for (const { request } of final) {
        expect(request.keepalive).toBe(true);
        expect(request.credentials).toBe('include');
        expect(request.headers.get('Velvet-Device-Class')).toBeTruthy();
        const url = new URL(request.url);
        expect(url.searchParams.get('expectedAccount')).toBe(user.accountPin);
        expect(url.searchParams.get('clearGeneration')).toBe(
          url.pathname === resumePath ? '3' : '4'
        );
      }
    });
    unmount();
    expect(resumeWrites().filter(({ body }) => body.positionMs >= 129_000)).toHaveLength(1);
  });

  it('uses pagehide as a fallback when no visibilitychange arrived', async () => {
    const { video, metadata, resumeWrites } = setup(false, 120);
    metadata();
    fireEvent.play(video);
    await waitFor(() =>
      expect(resumeWrites().some(({ body }) => body.positionMs === 120_000)).toBe(true)
    );
    video.currentTime = 129;
    fireEvent(window, new Event('pagehide'));

    await waitFor(() =>
      expect(
        resumeWrites().some(({ request, body }) => request.keepalive && body.positionMs === 129_000)
      ).toBe(true)
    );
  });

  it('retries the same position on pagehide after a hide could only save in the browser', async () => {
    const id = 'hide-retry-viewer';
    const viewer = { id, sub: id, accountPin: 'e'.repeat(64) };
    const { video, metadata, resumeWrites } = setup(false, 120, {}, viewer);
    metadata();
    fireEvent.play(video);
    await waitFor(() =>
      expect(resumeWrites().some(({ body }) => body.positionMs === 120_000)).toBe(true)
    );

    queryClient.removeQueries({ queryKey: queryKeys.userDataCapability() });
    video.currentTime = 129;
    vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
    fireEvent(document, new Event('visibilitychange'));
    await waitFor(async () =>
      expect(await loadLocalPlaybackProgress('Unavailable', captureAccount())).toContainEqual(
        expect.objectContaining({ sceneId: 'scene-1', positionSeconds: 129 })
      )
    );
    const hiddenWrites = () =>
      resumeWrites().filter(
        ({ request, body }) => request.keepalive && body.positionMs === 129_000
      );
    expect(hiddenWrites()).toEqual([]);

    await readUserDataCapability();
    fireEvent(window, new Event('pagehide'));
    await waitFor(() => expect(hiddenWrites()).toHaveLength(1));
  });

  it('saves again after a back/forward cache restore once playback went on', async () => {
    const { video, metadata, resumeWrites } = setup(false, 120);
    metadata();
    fireEvent.play(video);
    await waitFor(() =>
      expect(resumeWrites().some(({ body }) => body.positionMs === 120_000)).toBe(true)
    );
    video.currentTime = 129;
    const hiddenWrites = () => resumeWrites().filter(({ request }) => request.keepalive);
    const left = async () => {
      fireEvent(window, new Event('pagehide'));
      await new Promise((resolve) => setTimeout(resolve, 20));
    };
    await left();
    expect(hiddenWrites()).toHaveLength(1);
    fireEvent(window, new PageTransitionEvent('pageshow', { persisted: true }));
    await left();
    expect(hiddenWrites()).toHaveLength(1);
    fireEvent(window, new PageTransitionEvent('pageshow', { persisted: true }));
    video.currentTime = 131;
    await left();
    expect(hiddenWrites().map(({ body }) => body.positionMs)).toEqual([129_000, 131_000]);
  });

  describe('leaving a scene whose position is saved', () => {
    const settle = () => act(() => new Promise<void>((resolve) => setTimeout(resolve, 20)));
    // Plays to `position`, pauses there and lets that save be answered.
    const pausedAt = async (position: number, { refused = false } = {}) => {
      const view = setup(false, 120);
      view.metadata();
      fireEvent.play(view.video);
      await waitFor(() => expect(view.resumeWrites().length).toBeGreaterThan(0));
      await settle();
      if (refused) {
        const answer = vi.mocked(fetch).getMockImplementation()!;
        vi.mocked(fetch).mockImplementation(async (input, init) =>
          input instanceof Request && input.method === 'PUT' && input.url.includes('/resume')
            ? Response.json({ error: { code: 'busy', message: 'Busy' } }, { status: 503 })
            : answer(input, init)
        );
        view.restore = () => void vi.mocked(fetch).mockImplementation(answer);
      }
      view.video.currentTime = position;
      fireEvent.timeUpdate(view.video);
      fireEvent.pause(view.video);
      await settle();
      if (!refused) expect(view.state.resume).toBeCloseTo(position, 1);
      view.restore?.();
      const before = view.resumeWrites().length;
      return {
        ...view,
        sent: () =>
          view
            .resumeWrites()
            .slice(before)
            .map(({ body }) => body.positionMs),
      };
    };
    const hide = async () => {
      vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
      fireEvent(document, new Event('visibilitychange'));
      await settle();
      fireEvent(window, new Event('pagehide'));
      await settle();
    };

    it('sends nothing, so a later position of another device stays', async () => {
      const { state, sent, unmount } = await pausedAt(160);
      state.resume = 200;
      await hide();
      unmount();
      await settle();
      expect(sent()).toEqual([]);
      expect(state.resume).toBe(200);
    });

    it('sends nothing when the scene is left inside the app', async () => {
      const { state, sent, unmount } = await pausedAt(160);
      state.resume = 200;
      unmount();
      await settle();
      expect(sent()).toEqual([]);
      expect(state.resume).toBe(200);
    });

    it('sends nothing when it was paused at the very end', async () => {
      const { sent } = await pausedAt(3600);
      await hide();
      expect(sent()).toEqual([]);
    });

    it('sends nothing when the browser rounds the paused position differently', async () => {
      const { video, sent } = await pausedAt(160.0004);
      video.currentTime = 160.021;
      await hide();
      expect(sent()).toEqual([]);
    });

    it('sends two more seconds of playback', async () => {
      const { video, state, sent } = await pausedAt(160);
      video.currentTime = 162;
      await hide();
      expect(sent()).toEqual([162_000]);
      expect(state.resume).toBe(162);
    });

    it('sends the position when its last save was refused', async () => {
      const { state, sent } = await pausedAt(160, { refused: true });
      await hide();
      expect(sent()).toEqual([160_000]);
      expect(state.resume).toBe(160);
    });

    describe('when its last save was not accepted', () => {
      // Also moves the clock on while the page's own timers stand still, as in sleep.
      const later = (ms: number) => {
        const now = Date.now() + ms;
        vi.spyOn(Date, 'now').mockReturnValue(now);
      };

      it('leaves a later position of another device alone', async () => {
        const { state, sent } = await pausedAt(160, { refused: true });
        later(30_000);
        state.resume = 200;
        fireEvent(window, new Event('pagehide'));
        await settle();
        expect(sent()).toEqual([]);
        expect(state.resume).toBe(200);
      });

      it('still rescues the position when the page is closed soon after', async () => {
        const { state, sent } = await pausedAt(160, { refused: true });
        later(4_000);
        fireEvent(window, new Event('pagehide'));
        await settle();
        expect(sent()).toEqual([160_000]);
        expect(state.resume).toBe(160);
      });

      it('counts from the first save there, not from a tab switch in between', async () => {
        const view = await pausedAt(160, { refused: true });
        const serve = vi.mocked(fetch).getMockImplementation()!;
        const refuse = vi.fn(() =>
          Response.json({ error: { code: 'busy', message: 'Busy' } }, { status: 503 })
        );
        vi.mocked(fetch).mockImplementation(async (input, init) =>
          input instanceof Request && input.method === 'PUT' && input.url.includes('/resume')
            ? refuse()
            : serve(input, init)
        );
        later(3_000);
        const visibility = vi.spyOn(document, 'visibilityState', 'get').mockReturnValue('hidden');
        fireEvent(document, new Event('visibilitychange'));
        await settle();
        expect(refuse).toHaveBeenCalledTimes(1);
        visibility.mockReturnValue('visible');
        fireEvent(document, new Event('visibilitychange'));
        vi.mocked(fetch).mockImplementation(serve);
        later(3_000);
        view.state.resume = 200;
        fireEvent(window, new Event('pagehide'));
        await settle();
        expect(view.state.resume).toBe(200);
      });

      it('starts again when the scene is played and paused at the same spot', async () => {
        const { video, sent } = await pausedAt(160, { refused: true });
        const serve = vi.mocked(fetch).getMockImplementation()!;
        const refuse = vi.fn(() =>
          Response.json({ error: { code: 'busy', message: 'Busy' } }, { status: 503 })
        );
        vi.mocked(fetch).mockImplementation(async (input, init) =>
          input instanceof Request && input.method === 'PUT' && input.url.includes('/resume')
            ? refuse()
            : serve(input, init)
        );
        later(30_000);
        fireEvent.play(video);
        fireEvent.pause(video);
        await settle();
        expect(refuse).toHaveBeenCalled();
        vi.mocked(fetch).mockImplementation(serve);
        fireEvent(window, new Event('pagehide'));
        await settle();
        expect(sent()).toEqual([160_000]);
      });

      it('sends what was watched since, however late', async () => {
        const { video, state, sent } = await pausedAt(160, { refused: true });
        later(3_600_000);
        video.currentTime = 162;
        fireEvent(window, new Event('pagehide'));
        await settle();
        expect(sent()).toEqual([162_000]);
        expect(state.resume).toBe(162);
      });

      it('leaves another device alone after two quick seeks, both accepted', async () => {
        const { video, state, resumeWrites } = await pausedAt(160);
        const serve = vi.mocked(fetch).getMockImplementation()!;
        vi.mocked(fetch).mockImplementation(async (input, init) => {
          if (input instanceof Request && input.method === 'PUT' && input.url.includes('/resume'))
            await new Promise((resolve) => setTimeout(resolve, 150));
          return serve(input, init);
        });
        const seek = (to: number) => {
          video.currentTime = to;
          fireEvent.seeked(video);
        };
        const wait = (ms: number) =>
          act(() => new Promise<void>((resolve) => setTimeout(resolve, ms)));
        seek(170);
        await wait(100);
        seek(180);
        await wait(400);
        expect(state.resume).toBe(180);
        const before = resumeWrites().length;
        later(30_000);
        state.resume = 200;
        fireEvent(window, new Event('pagehide'));
        await wait(250);
        expect(resumeWrites()).toHaveLength(before);
        expect(state.resume).toBe(200);
      });
    });

    it('sends the position of another version of the scene', async () => {
      const { sent } = await pausedAt(160);
      await flushPlaybackProgressOnHide('scene-1', 160, 3000, { libraryId: 'library-1' });
      await settle();
      expect(sent()).toEqual([160_000]);
    });

    // The save at 45 s is still on its way, or lost, when the one at 60 s begins.
    describe('with an older save on its way', () => {
      const overlapping = async () => {
        const view = setup(false, 120);
        const context = { libraryId: 'library-1' };
        await readUserDataCapability();
        const save = (seconds: number) => savePlaybackProgress('scene-1', seconds, 3600, context);
        await save(20);
        const serve = vi.mocked(fetch).getMockImplementation()!;
        let arrive!: () => Promise<Response>;
        let end!: (answer: Response | Error) => void;
        vi.mocked(fetch).mockImplementation(async (input, init) => {
          if (!(input instanceof Request) || input.method !== 'PUT') return serve(input, init);
          const { positionMs } = await input.clone().json();
          if (positionMs !== 45_000) return serve(input, init);
          arrive = () => serve(input, init);
          const answer = await new Promise<Response | Error>((resolve) => (end = resolve));
          if (answer instanceof Error) throw answer;
          return answer;
        });
        const older = save(45);
        await settle();
        const leave = async (seconds: number) => {
          const before = view.resumeWrites().length;
          await flushPlaybackProgressOnHide('scene-1', seconds, 3600, context);
          await settle();
          return view.resumeWrites().length - before;
        };
        const lost = new TypeError('Failed to fetch');
        return {
          ...view,
          save,
          older,
          leave,
          lost,
          arrive: () => arrive(),
          end: (answer: Response | Error) => end(answer),
        };
      };
      type Overlap = Awaited<ReturnType<typeof overlapping>>;
      const orders: [string, (view: Overlap) => Promise<void>][] = [
        [
          'stored after the newer one, and answered',
          async ({ save, older, arrive, end }) => {
            await save(60);
            end(await arrive());
            await older;
          },
        ],
        [
          'stored after the newer one, its answer lost',
          async ({ save, older, arrive, end, lost }) => {
            await save(60);
            await arrive();
            end(lost);
            await older;
          },
        ],
        [
          'given up first, and stored after the newer one',
          async ({ save, older, arrive, end, lost }) => {
            end(lost);
            await older;
            await save(60);
            await arrive();
          },
        ],
        [
          'still without an answer',
          async ({ save, arrive }) => {
            await save(60);
            await arrive();
          },
        ],
      ];
      it.each(orders)('sends the newer position again: %s', async (_name, play) => {
        const view = await overlapping();
        await play(view);
        expect(view.state.resume).toBe(45);
        expect(await view.leave(60)).toBe(1);
        expect(view.state.resume).toBe(60);
      });
      it.each(orders.slice(0, 3))('is over after the next clean save: %s', async (_name, play) => {
        const view = await overlapping();
        await play(view);
        await view.save(75);
        await view.save(90);
        view.state.resume = 100;
        expect(await view.leave(90)).toBe(0);
        expect(view.state.resume).toBe(100);
      });
      it('does not count an older save that is answered last', async () => {
        const view = await overlapping();
        await view.save(60);
        view.end(await view.arrive());
        await view.older;
        view.state.resume = 60;
        // The same position to the app; the held connection takes only the exact one.
        expect(await view.leave(45.1)).toBe(1);
      });
      it('does not matter when it was refused', async () => {
        const view = await overlapping();
        view.end(Response.json({ error: { code: 'busy', message: 'Busy' } }, { status: 429 }));
        await view.older;
        await view.save(60);
        view.state.resume = 100;
        expect(await view.leave(60)).toBe(0);
      });
    });

    it('does not bring a cleared scene back', async () => {
      const { state, sent, clearGenerations } = await pausedAt(160);
      const serve = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation(async (input, init) =>
        input instanceof Request &&
        input.method === 'PUT' &&
        input.url.includes('clearGeneration=3')
          ? Response.json(
              {
                error: {
                  code: 'user_data_erased',
                  message: 'Cleared',
                  details: { category: 'resume', clearGenerations: { resume: 5, history: 5 } },
                },
              },
              { status: 409 }
            )
          : serve(input, init)
      );
      Object.assign(clearGenerations, { resume: 5, history: 5 });
      state.resume = null;
      // Nothing was watched since the accepted save: this one only repeats it.
      await savePlaybackProgress('scene-1', 160.1, 3600, { libraryId: 'library-1' });
      await flushPlaybackProgressOnHide('scene-1', 160.1, 3600, { libraryId: 'library-1' });
      await settle();
      expect(sent()).toEqual([]);
      expect(state.resume).toBeNull();
    });

    it('still records the history', async () => {
      const { writes } = await pausedAt(160);
      const history = () =>
        writes.filter(({ request }) => request.url.includes('/history/')).length;
      const before = history();
      await hide();
      expect(history()).toBeGreaterThan(before);
    });
  });
});
