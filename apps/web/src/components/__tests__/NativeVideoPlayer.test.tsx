import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import NativeVideoPlayer from '../NativeVideoPlayer';
import { clearPlaybackSessions } from '../../platform/velvet/playbackSessions';
import {
  resolveCanonicalPlayback,
  resolveCanonicalSceneAlias,
  isCanonicalPlaybackReady,
  revokeCanonicalPlayback,
  type PlaybackPlan,
} from '../../platform/velvet/canonicalScenesSdk';
import { SCENE_ID, createFixtureNetwork } from '../../perf/fixtureNetwork';

const trustDispatch = vi.fn();
vi.mock('../../utils/playbackTrust', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../utils/playbackTrust')>();
  return {
    ...actual,
    createPlaybackTrustRuntime: (...args: Parameters<typeof actual.createPlaybackTrustRuntime>) => {
      const runtime = actual.createPlaybackTrustRuntime(...args);
      return {
        ...runtime,
        dispatch: (...event: Parameters<typeof runtime.dispatch>) => {
          trustDispatch(...event);
          return runtime.dispatch(...event);
        },
      };
    },
  };
});

vi.mock('../../platform/velvet/canonicalScenesSdk', () => ({
  resolveCanonicalSceneAlias: vi.fn(),
  resolveCanonicalPlayback: vi.fn(),
  isCanonicalPlaybackReady: vi.fn(),
  revokeCanonicalPlayback: vi.fn(),
}));

describe('NativeVideoPlayer', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    localStorage.clear();
  });

  afterEach(() => {
    clearPlaybackSessions();
    vi.useRealTimers();
  });

  it('never gives a first-party player a raw path when a scene identity is present', async () => {
    const canPlayType = vi
      .spyOn(HTMLMediaElement.prototype, 'canPlayType')
      .mockReturnValue('maybe');
    const load = vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => undefined);
    vi.mocked(resolveCanonicalSceneAlias).mockResolvedValue('00000000-0000-4000-8000-000000000042');
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue({
      sessionId: '00000000-0000-4000-8000-000000000099',
      masterManifestUrl:
        '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8',
    } as never);
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
    vi.mocked(revokeCanonicalPlayback).mockResolvedValue();

    const { container, unmount } = render(
      <NativeVideoPlayer src="/media/scene/42/stream?path=%2Fprivate%2Fmovie.mp4" sceneId="42" />
    );
    expect(container.querySelector('source')).toBeNull();

    await waitFor(() =>
      expect(container.querySelector('source')).toHaveAttribute(
        'src',
        '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8'
      )
    );
    expect(resolveCanonicalSceneAlias).toHaveBeenCalledWith('stash', '42', expect.any(AbortSignal));
    unmount();
    canPlayType.mockRestore();
    load.mockRestore();
  });

  it('announces the VR quality downshift while the replacement stream is preparing', async () => {
    const network = createFixtureNetwork();
    const first: PlaybackPlan = await (
      await network.fetch(`/api/v1/scenes/${SCENE_ID}/playback-plans`, { method: 'POST' })
    ).json();
    first.masterManifestUrl = `/api/v1/playback-sessions/${first.sessionId}/file.mp4`;
    const next: PlaybackPlan = {
      ...first,
      sessionId: '00000000-0000-4000-8000-000000000100',
      masterManifestUrl: '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000100/file.mp4',
    };
    const replacement = Promise.withResolvers<PlaybackPlan>();
    vi.mocked(resolveCanonicalPlayback)
      .mockResolvedValueOnce(first)
      .mockReturnValueOnce(replacement.promise);
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
    vi.mocked(revokeCanonicalPlayback).mockResolvedValue();

    const { container } = render(
      <NativeVideoPlayer src="" sceneId={SCENE_ID} playbackPreference="immersive" />
    );
    const video = container.querySelector('video')!;
    await waitFor(() =>
      expect(video.querySelector('source')).toHaveAttribute('src', first.masterManifestUrl)
    );
    Object.defineProperties(video, {
      paused: { value: false },
      readyState: { value: HTMLMediaElement.HAVE_FUTURE_DATA },
    });
    for (let wait = 0; wait < 3; wait += 1) {
      fireEvent.playing(video);
      fireEvent.waiting(video);
    }
    await waitFor(() => expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2));
    const note = 'Lowered quality for a smoother stream';
    const status = within(container).getByRole('status');
    expect(status).toHaveTextContent(note);
    const shown = within(container)
      .getAllByText(note)
      .find((element) => element !== status);
    expect(shown).toBeVisible();
    expect(shown).toHaveAttribute('aria-hidden', 'true');

    await act(async () => replacement.resolve(next));
    await waitFor(() =>
      expect(video.querySelector('source')).toHaveAttribute('src', next.masterManifestUrl)
    );
    expect(within(container).queryAllByText(note)).toHaveLength(0);
    expect(within(container).getByRole('status')).toBeEmptyDOMElement();
  });

  it('creates a fresh opaque session after a canonical playback failure', async () => {
    vi.mocked(resolveCanonicalSceneAlias).mockResolvedValue('00000000-0000-4000-8000-000000000042');
    vi.mocked(resolveCanonicalPlayback)
      .mockRejectedValueOnce(new Error('temporary failure'))
      .mockResolvedValueOnce({
        sessionId: '00000000-0000-4000-8000-000000000099',
        masterManifestUrl:
          '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8',
      } as never);
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
    vi.mocked(revokeCanonicalPlayback).mockResolvedValue();
    const canPlayType = vi
      .spyOn(HTMLMediaElement.prototype, 'canPlayType')
      .mockReturnValue('maybe');
    const load = vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => undefined);

    const { unmount } = render(<NativeVideoPlayer src="" sceneId="42" />);
    fireEvent.click(await screen.findByRole('button', { name: /try again/i }));

    await waitFor(() => expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2));
    unmount();
    canPlayType.mockRestore();
    load.mockRestore();
  });

  it('stops readiness polling after the unused session handoff window expires', async () => {
    vi.useFakeTimers();
    vi.mocked(resolveCanonicalSceneAlias).mockResolvedValue('00000000-0000-4000-8000-000000000042');
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue({
      sessionId: '00000000-0000-4000-8000-000000000099',
      masterManifestUrl:
        '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8',
    } as never);
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(false);
    vi.mocked(revokeCanonicalPlayback).mockResolvedValue();

    const { unmount } = render(<NativeVideoPlayer src="" sceneId="42" />);
    await act(async () => undefined);
    await act(async () => undefined);
    expect(isCanonicalPlaybackReady).toHaveBeenCalledTimes(1);

    unmount();
    await act(async () => {
      await vi.advanceTimersByTimeAsync(30_000);
    });
    const pollsAtExpiry = vi.mocked(isCanonicalPlaybackReady).mock.calls.length;
    await act(async () => {
      await vi.advanceTimersByTimeAsync(5_000);
    });
    expect(isCanonicalPlaybackReady).toHaveBeenCalledTimes(pollsAtExpiry);
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith('00000000-0000-4000-8000-000000000099');
  });

  it('fails visibly when an opaque playback session never becomes ready', async () => {
    vi.useFakeTimers();
    vi.mocked(resolveCanonicalSceneAlias).mockResolvedValue('00000000-0000-4000-8000-000000000042');
    vi.mocked(resolveCanonicalPlayback).mockResolvedValue({
      sessionId: '00000000-0000-4000-8000-000000000099',
      masterManifestUrl:
        '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8',
    } as never);
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(false);
    vi.mocked(revokeCanonicalPlayback).mockResolvedValue();

    render(<NativeVideoPlayer src="" sceneId="42" />);
    await act(async () => {
      await vi.advanceTimersByTimeAsync(125_000);
    });

    expect(screen.getByRole('button', { name: /try again/i })).toBeInTheDocument();
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith('00000000-0000-4000-8000-000000000099');
  });

  it('does not label normal buffering as stream reconnection', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;

    fireEvent(video, new Event('waiting'));
    expect(screen.queryByTestId('video-recovery-status')).toBeNull();

    fireEvent(video, new Event('canplay'));
    expect(screen.queryByTestId('video-recovery-status')).toBeNull();
  });

  it('requests unmuted autoplay for native videos', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" autoPlay />);
    const video = container.querySelector('video') as HTMLVideoElement;

    expect(video.autoplay).toBe(true);
    expect(video.muted).toBe(false);
  });

  it('does not mute when the browser blocks unmuted autoplay', async () => {
    const play = vi
      .spyOn(HTMLMediaElement.prototype, 'play')
      .mockRejectedValueOnce(new DOMException('Autoplay blocked', 'NotAllowedError'))
      .mockResolvedValue(undefined);
    const { container } = render(<NativeVideoPlayer src="/video.mp4" autoPlay />);
    const video = container.querySelector('video') as HTMLVideoElement;

    fireEvent(video, new Event('loadedmetadata'));

    await waitFor(() => expect(play).toHaveBeenCalledTimes(1));
    expect(video.muted).toBe(false);
    expect(video.defaultMuted).toBe(false);
    expect(video.getAttribute('muted')).toBeNull();
    play.mockRestore();
  });

  it('keeps a keyboard skip chosen before the duration is known over the resume point', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" initialPosition={92} />);
    const video = container.querySelector('video') as HTMLVideoElement;
    let duration = Number.NaN;
    Object.defineProperty(video, 'duration', { get: () => duration });
    fireEvent(video, new Event('loadedmetadata'));

    // Where the engine happened to be: an automatic position, not a choice.
    video.currentTime = 50;
    fireEvent.keyDown(document, { code: 'ArrowLeft' });
    expect(video.currentTime).toBe(40);

    duration = 600;
    fireEvent(video, new Event('durationchange'));
    expect(video.currentTime).toBe(40);
  });

  it('skips forward from where it is while the duration is unknown, not to 0', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" initialPosition={92} />);
    const video = container.querySelector('video') as HTMLVideoElement;
    let duration = Number.NaN;
    Object.defineProperty(video, 'duration', { get: () => duration });
    fireEvent(video, new Event('loadedmetadata'));

    video.currentTime = 50;
    fireEvent.keyDown(document, { code: 'ArrowRight' });
    expect(video.currentTime).toBe(60);

    duration = 600;
    fireEvent(video, new Event('durationchange'));
    expect(video.currentTime).toBe(60);
  });

  it('takes the usual player keys: k, m, j and l, and the speed keys', () => {
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;
    Object.defineProperty(video, 'duration', { get: () => 600 });
    fireEvent(video, new Event('loadedmetadata'));
    try {
      video.currentTime = 50;
      fireEvent.keyDown(document.body, { code: 'KeyK', key: 'k' });
      expect(play).toHaveBeenCalled();
      fireEvent.keyDown(document.body, { code: 'KeyM', key: 'm' });
      expect(video.muted).toBe(true);
      fireEvent.keyDown(document.body, { code: 'KeyL', key: 'l' });
      expect(video.currentTime).toBe(60);
      fireEvent.keyDown(document.body, { code: 'KeyJ', key: 'j' });
      fireEvent.keyDown(document.body, { code: 'KeyJ', key: 'j' });
      expect(video.currentTime).toBe(40);
      fireEvent.keyDown(document.body, { code: 'Period', key: '>', shiftKey: true });
      expect(video.playbackRate).toBe(1.25);
      fireEvent.keyDown(document.body, { code: 'Comma', key: '<', shiftKey: true });
      fireEvent.keyDown(document.body, { code: 'Comma', key: '<', shiftKey: true });
      expect(video.playbackRate).toBe(0.75);
    } finally {
      play.mockRestore();
    }
  });

  it('leaves keys aimed at another control to that control', () => {
    const pause = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {});
    const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;
    Object.defineProperty(video, 'paused', { get: () => false });
    video.currentTime = 50;
    const button = document.createElement('button');
    document.body.appendChild(button);
    try {
      button.focus();
      // The browser activates the button on Space and scrolls on arrows; the player stays put.
      expect(fireEvent.keyDown(button, { code: 'Space', key: ' ' })).toBe(true);
      expect(fireEvent.keyDown(button, { code: 'ArrowRight', key: 'ArrowRight' })).toBe(true);
      expect(video.currentTime).toBe(50);
      expect(pause).not.toHaveBeenCalled();
      // The page itself, with no control focused, still drives the player.
      fireEvent.keyDown(document.body, { code: 'ArrowRight', key: 'ArrowRight' });
      expect(video.currentTime).toBe(60);
    } finally {
      button.remove();
      pause.mockRestore();
    }
  });

  it("keeps the playback shortcuts on the player's own controls, and their activation keys", () => {
    localStorage.setItem('velvet.interactive.plugin', 'app.velvet.interactive.preview');
    const pause = vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {});
    const play = vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
    const requestFullscreen = vi.fn(async () => undefined);
    const stops: Event[] = [];
    const recordStop = (event: Event) => stops.push(event);
    window.addEventListener('velvet:interactive-emergency-stop', recordStop);
    try {
      const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
      const video = container.querySelector('video') as HTMLVideoElement;
      Object.defineProperty(video, 'paused', { get: () => false });
      Object.defineProperty(video, 'requestFullscreen', { value: requestFullscreen });
      video.currentTime = 50;
      const stop = screen.getByRole('button', { name: 'Stop interactive output' });
      stop.focus();

      // The video's shortcuts that do not activate a button still act on the video.
      fireEvent.keyDown(stop, { code: 'ArrowRight', key: 'ArrowRight' });
      expect(video.currentTime).toBe(60);
      fireEvent.keyDown(stop, { code: 'KeyF', key: 'f' });
      expect(requestFullscreen).toHaveBeenCalledTimes(1);

      // Space activates the focused button, which the browser then clicks; playback is untouched.
      if (fireEvent.keyDown(stop, { code: 'Space', key: ' ' })) fireEvent.click(stop);
      expect(stops).toHaveLength(1);
      expect(pause).not.toHaveBeenCalled();
      expect(play).not.toHaveBeenCalled();
    } finally {
      window.removeEventListener('velvet:interactive-emergency-stop', recordStop);
      pause.mockRestore();
      play.mockRestore();
    }
  });

  it('gives a nested player’s controls to that player, not the one around it', () => {
    localStorage.setItem('velvet.interactive.plugin', 'app.velvet.interactive.preview');
    const outer = render(<NativeVideoPlayer src="/outer.mp4" />);
    const outerRoot = outer.container.querySelector('.native-video-player') as HTMLElement;
    const outerVideo = outerRoot.querySelector('video') as HTMLVideoElement;
    const innerHost = document.createElement('div');
    outerRoot.appendChild(innerHost);
    render(<NativeVideoPlayer src="/inner.mp4" />, { container: innerHost });
    const innerVideo = innerHost.querySelector('video') as HTMLVideoElement;
    outerVideo.currentTime = 50;
    innerVideo.currentTime = 50;
    const innerStop = within(innerHost).getByRole('button', { name: 'Stop interactive output' });
    innerStop.focus();

    fireEvent.keyDown(innerStop, { code: 'ArrowRight', key: 'ArrowRight' });
    expect(innerVideo.currentTime).toBe(60);
    expect(outerVideo.currentTime).toBe(50);
  });

  it("leaves the arrows to the player's open version menu", () => {
    const { container } = render(
      <NativeVideoPlayer
        src="/video.mp4"
        versionOptions={[
          { label: '4K', value: 0 },
          { label: '1080p', value: 1 },
        ]}
        activeVersionIndex={0}
        onSelectVersion={vi.fn()}
      />
    );
    const video = container.querySelector('video') as HTMLVideoElement;
    video.currentTime = 50;
    const trigger = screen.getByRole('button', { name: /^Version/ });
    fireEvent.click(trigger);
    trigger.focus();
    expect(fireEvent.keyDown(trigger, { code: 'ArrowRight', key: 'ArrowRight' })).toBe(true);
    const option = screen.getAllByRole('option')[1];
    option.focus();
    expect(fireEvent.keyDown(option, { code: 'ArrowDown', key: 'ArrowDown' })).toBe(true);
    expect(fireEvent.keyDown(option, { code: 'ArrowLeft', key: 'ArrowLeft' })).toBe(true);
    expect(fireEvent.keyDown(option, { code: 'ArrowRight', key: 'ArrowRight' })).toBe(true);
    expect(video.currentTime).toBe(50);
  });

  it('leaves a key another handler already took to that handler', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;
    video.currentTime = 50;
    const takeKey = (event: KeyboardEvent) => event.preventDefault();
    window.addEventListener('keydown', takeKey, true);
    try {
      fireEvent.keyDown(document, { code: 'ArrowLeft' });
      expect(video.currentTime).toBe(50);
    } finally {
      window.removeEventListener('keydown', takeKey, true);
    }
  });

  it('applies the resume point when the duration arrives and nothing was chosen', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" initialPosition={92} />);
    const video = container.querySelector('video') as HTMLVideoElement;
    let duration = Number.NaN;
    Object.defineProperty(video, 'duration', { get: () => duration });
    fireEvent(video, new Event('loadedmetadata'));
    video.currentTime = 50;

    duration = 600;
    fireEvent(video, new Event('durationchange'));
    expect(video.currentTime).toBe(92);
  });

  it('allows preload behavior to be configured', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" preload="metadata" />);
    const video = container.querySelector('video') as HTMLVideoElement;

    expect(video.preload).toBe('metadata');
  });

  it('shows retry UI after native recovery attempts are exhausted', async () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" autoPlay />);
    const video = container.querySelector('video') as HTMLVideoElement & {
      load: ReturnType<typeof vi.fn>;
      play: ReturnType<typeof vi.fn>;
    };

    Object.defineProperty(video, 'paused', { value: false, configurable: true });
    video.load = vi.fn();
    video.play = vi.fn().mockResolvedValue(undefined);

    fireEvent(video, new Event('error'));
    expect(video.load).toHaveBeenCalledTimes(1);

    fireEvent(video, new Event('error'));
    expect(await screen.findByText('Playback interrupted')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Try Again' })).toBeTruthy();
  });

  it('replaces an interrupted canonical session after playback has already started', async () => {
    const canPlay = vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockReturnValue('maybe');
    vi.mocked(resolveCanonicalPlayback)
      .mockResolvedValueOnce({ sessionId: 'first', masterManifestUrl: '/first.m3u8' } as never)
      .mockResolvedValueOnce({ sessionId: 'next', masterManifestUrl: '/next.m3u8' } as never);
    vi.mocked(isCanonicalPlaybackReady).mockResolvedValue(true);
    vi.mocked(revokeCanonicalPlayback).mockResolvedValue();
    const { container, unmount } = render(
      <NativeVideoPlayer src="" sceneId="00000000-0000-4000-8000-000000000042" autoPlay />
    );
    await waitFor(() =>
      expect(container.querySelector('source')).toHaveAttribute('src', '/first.m3u8')
    );
    const video = container.querySelector('video')!;
    Object.defineProperty(video, 'paused', { value: false, configurable: true });
    video.load = vi.fn();
    video.play = vi.fn().mockResolvedValue(undefined);
    fireEvent(video, new Event('error'));
    fireEvent(video, new Event('error'));
    fireEvent.click(await screen.findByRole('button', { name: 'Try Again' }));
    await waitFor(() =>
      expect(container.querySelector('source')).toHaveAttribute('src', '/next.m3u8')
    );
    // A viewer's retry never reuses the interrupted session: it is revoked first.
    expect(resolveCanonicalPlayback).toHaveBeenCalledTimes(2);
    expect(revokeCanonicalPlayback).toHaveBeenCalledWith('first');
    unmount();
    canPlay.mockRestore();
  });

  it('does not restore autoplay intent from paused buffering or a media error', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" autoPlay />);
    const video = container.querySelector('video') as HTMLVideoElement & {
      load: ReturnType<typeof vi.fn>;
      play: ReturnType<typeof vi.fn>;
    };

    Object.defineProperty(video, 'currentTime', { value: 120, configurable: true });
    Object.defineProperty(video, 'ended', { value: false, configurable: true });
    Object.defineProperty(video, 'paused', { value: true, configurable: true });
    video.load = vi.fn();
    video.play = vi.fn().mockResolvedValue(undefined);

    fireEvent.pause(video);
    fireEvent.waiting(video);
    fireEvent(video, new Event('error'));

    expect(video.load).not.toHaveBeenCalled();
    expect(video.play).not.toHaveBeenCalled();
    expect(screen.queryByTestId('video-recovery-status')).toBeNull();
    expect(screen.queryByText('Playback interrupted')).toBeNull();
  });

  it('renders a version button when multiple scene files are available', () => {
    const onSelectVersion = vi.fn();
    render(
      <NativeVideoPlayer
        src="/video.mp4"
        versionOptions={[
          { label: '1080p H264', value: 0 },
          { label: '2160p HEVC', value: 1 },
        ]}
        activeVersionIndex={0}
        onSelectVersion={onSelectVersion}
      />
    );

    fireEvent.click(screen.getByRole('button', { name: 'Version: 1080p H264' }));

    expect(screen.getByRole('listbox', { name: 'Version' })).toBeTruthy();
    expect(screen.getByRole('option', { name: /^1080p H264 ?Playing$/ })).toBeTruthy();

    fireEvent.click(screen.getByRole('option', { name: '2160p HEVC' }));

    expect(onSelectVersion).toHaveBeenCalledWith(1);
  });

  it('declares an explicit mp4 source type for scene file endpoints', () => {
    const { container } = render(
      <NativeVideoPlayer src="/media/scene/1173/file?path=%2Fdata%2Fscenes%2Fclip.mp4" />
    );

    const source = container.querySelector('source');
    expect(source?.getAttribute('src')).toBe(
      '/media/scene/1173/file?path=%2Fdata%2Fscenes%2Fclip.mp4'
    );
    expect(source?.getAttribute('type')).toBe('video/mp4');
  });

  it('allows WebKit AirPlay on the native video element', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;

    expect(video.getAttribute('x-webkit-airplay')).toBe('allow');
  });

  it('starts at full volume when no user volume preference exists', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;

    video.volume = 0;
    fireEvent(video, new Event('loadedmetadata'));

    expect(video.volume).toBe(1);
  });

  it('remembers user volume changes for later videos', () => {
    const { container, rerender } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;

    fireEvent(video, new Event('loadedmetadata'));
    video.volume = 0.25;
    fireEvent(video, new Event('volumechange'));

    rerender(<NativeVideoPlayer src="/next-video.mp4" />);
    const nextVideo = container.querySelector('video') as HTMLVideoElement;
    fireEvent(nextVideo, new Event('loadedmetadata'));

    expect(nextVideo.volume).toBe(0.25);
  });

  it('resets stale tail position when loading a fresh source', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" />);
    const video = container.querySelector('video') as HTMLVideoElement;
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
  });

  it('reports the length of the movie, not of a stream that is still being encoded', () => {
    const { container } = render(<NativeVideoPlayer src="/video.m3u8" duration={3600} />);
    const video = container.querySelector('video') as HTMLVideoElement;
    Object.defineProperty(video, 'duration', { value: 12, configurable: true });
    for (const type of ['play', 'pause', 'seeked', 'ratechange', 'ended'])
      fireEvent(video, new Event(type));
    expect(
      trustDispatch.mock.calls.map(([event, context]) => [
        event.type,
        event.duration,
        context.lengthUnknown,
      ])
    ).toEqual(['play', 'pause', 'seek', 'ratechange', 'ended'].map((type) => [type, 3600, false]));
  });

  it.each([undefined, 0])('says so when the length of the movie is not known: %s', (duration) => {
    const { container } = render(<NativeVideoPlayer src="/video.m3u8" duration={duration} />);
    const video = container.querySelector('video') as HTMLVideoElement;
    Object.defineProperty(video, 'duration', { value: 12, configurable: true });
    fireEvent(video, new Event('pause'));
    const [event, context] = trustDispatch.mock.lastCall!;
    expect([event.duration, context.lengthUnknown]).toEqual([12, true]);
  });

  it('positions once per source and target even when autoplay or metadata changes', () => {
    const { container, rerender } = render(
      <NativeVideoPlayer src="/video.mp4" duration={600} initialPosition={92} />
    );
    const video = container.querySelector('video') as HTMLVideoElement;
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
    rerender(<NativeVideoPlayer src="/video.mp4" duration={600} initialPosition={92} autoPlay />);
    fireEvent.loadedMetadata(video);
    expect(currentTime).toBe(120);

    rerender(<NativeVideoPlayer src="/video.mp4" duration={600} initialPosition={180} />);
    expect(currentTime).toBe(180);

    currentTime = 250;
    rerender(<NativeVideoPlayer src="/next.mp4" duration={600} initialPosition={180} />);
    expect(currentTime).toBe(180);
  });

  it.each([true, false])(
    'tells Playback Trust whether to keep the saved resume position (%s)',
    (keepSavedResume) => {
      const { container } = render(
        <NativeVideoPlayer
          src="/video.mp4"
          libraryId="library-1"
          keepSavedResume={keepSavedResume}
        />
      );
      const video = container.querySelector('video') as HTMLVideoElement;
      Object.defineProperty(video, 'duration', { value: 600, configurable: true });

      fireEvent(video, new Event('play'));

      expect(trustDispatch).toHaveBeenCalledWith(
        expect.anything(),
        expect.objectContaining({ libraryId: 'library-1', keepSavedResume })
      );
    }
  );

  it('carries on a play with its privacy, and begins its own for another scene', () => {
    const { container, rerender } = render(
      <NativeVideoPlayer
        src="/video.mp4"
        sceneId="scene-1"
        coreResumeProtection={{ sceneId: 'scene-1', privacyMark: 7 }}
      />
    );
    const mark = () => {
      fireEvent(container.querySelector('video')!, new Event('play'));
      return trustDispatch.mock.lastCall?.[1].privacyMark;
    };
    expect(mark()).toBe(7);
    rerender(<NativeVideoPlayer src="/other.mp4" sceneId="scene-1" />);
    expect(mark()).toBe(7);
    rerender(<NativeVideoPlayer src="/video.mp4" sceneId="scene-2" />);
    expect(mark()).toBe(0);
  });

  it('starts playback after metadata loads when mounted with autoPlay', () => {
    const { container } = render(<NativeVideoPlayer src="/video.mp4" autoPlay />);
    const video = container.querySelector('video') as HTMLVideoElement & {
      play: ReturnType<typeof vi.fn>;
    };

    video.play = vi.fn().mockResolvedValue(undefined);

    fireEvent(video, new Event('loadedmetadata'));

    expect(video.play).toHaveBeenCalledTimes(1);
  });

  it('crops side-by-side mono fallback to the left eye by default', () => {
    const { container } = render(
      <NativeVideoPlayer src="/video.mp4" monoEye="left" monoLayout="sbs" />
    );
    const video = container.querySelector('video') as HTMLVideoElement;

    expect(video.style.width).toBe('200%');
    expect(video.style.height).toBe('100%');
    expect(video.style.objectPosition).toBe('0% center');
  });

  it('crops top-bottom mono fallback to the top eye by default', () => {
    const { container } = render(
      <NativeVideoPlayer src="/video.mp4" monoEye="left" monoLayout="tb" />
    );
    const video = container.querySelector('video') as HTMLVideoElement;

    expect(video.style.width).toBe('100%');
    expect(video.style.height).toBe('200%');
    expect(video.style.objectPosition).toBe('center 0%');
  });
});
