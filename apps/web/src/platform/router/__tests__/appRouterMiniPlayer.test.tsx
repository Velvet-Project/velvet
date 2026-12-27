import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { createAppRouter } from '../appRouter';
import { useSceneMiniPlayerHandoff } from '../../../app/pages/useSceneMiniPlayerHandoff';
import { clearPlaybackSessions } from '../../velvet/playbackSessions';
import { resolveCanonicalPlayback } from '../../velvet/canonicalScenesSdk';
import { accountEpoch, observeOfflineAccount } from '../../../modules/user-data/accountState';
import { resetPlaybackLifecycleForTests } from '../../../modules/playback/playbackLifecycle';
import type { PlaybackActivityInput } from '../../velvet/playbackLifecycleSdk';
import type { CoreResumeProtection } from '../../../modules/playback/coreResumeProtection';
import { playbackProgressStore } from '../../../modules/playback/playbackProgressReporting';
import { readViewingHistory } from '../../../modules/user-data/viewingHistory';
import { peekConditionalVideoPlayer } from '../../../components/playerChunks';

// The persistent mini player must keep playing the same media while the viewer moves
// between shell pages: the same <video>, the same source and playback session, no seek.
const SCENE = '00000000-0000-4000-8000-000000000042';
const MASTER = '/api/v1/playback-sessions/session-1/master.m3u8';
// A direct-play (progressive MP4) source: its element seeks and becomes playable at once.
const DIRECT_FILE = '/media/scene-42.mp4';
const plan = vi.hoisted(() => ({ url: '' }));

const media = vi.hoisted(() => ({
  videos: [] as HTMLVideoElement[],
  playable: new WeakSet<HTMLVideoElement>(),
  sourceLoads: [] as string[],
  seeks: [] as number[],
}));

vi.mock('../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: true,
    isLoading: false,
    user: { id: 'viewer', name: 'Viewer', authDisabled: true, profile: { roles: ['user'] } },
    logout: vi.fn(),
  }),
}));

vi.mock('../../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({
      VITE_APP_NAME: 'Velvet',
      VITE_CUSTOM_APP_NAME: '',
      // The deployed build runs without sign-in.
      VITE_DISABLE_AUTH: 'true',
      VITE_HIDE_LOGOUT_BUTTON: false,
      VITE_SAVE_ALL_TIMESTAMPS: false,
    }),
  },
}));

vi.mock('../../../components/PillNav', () => ({ default: () => <nav aria-label="Primary" /> }));
vi.mock('../../../components/ContentCategoryDropdown', () => ({ default: () => null }));
vi.mock('../../../components/VideoTypeDropdown', () => ({ default: () => null }));
vi.mock('../../../components/QuickSettingsDropdown', () => ({ default: () => null }));
vi.mock('../../../components/MobileTabBar', () => ({ default: () => null }));
vi.mock('../../../components/UnifiedSearch', () => ({ default: () => null }));
vi.mock('../../../modules/help/HelpLauncher', () => ({ default: () => null }));
vi.mock('../../../components/BackgroundTaskMonitor', () => ({ default: () => null }));
vi.mock('../../../app/pages/admin/FirstRunPluginSetup', () => ({ default: () => null }));

vi.mock('../../velvet/canonicalScenesSdk', () => ({
  resolveCanonicalPlayback: vi.fn(async () => ({
    sessionId: 'session-1',
    editionId: 'edition-1',
    intent: 'direct',
    presentation: { id: 'presentation-1', viewMode: 'native' },
    rendition: { id: 'rendition-1', durationMs: 600_000 },
    masterManifestUrl: plan.url,
  })),
  resolveCanonicalSceneAlias: vi.fn(),
  isCanonicalPlaybackReady: vi.fn(async () => true),
  revokeCanonicalPlayback: vi.fn(async () => undefined),
  getCanonicalScene: vi.fn(async () => {
    throw new Error('offline');
  }),
}));

// The lifecycle queue can finish after React unmounts. Keep that traffic in the
// fixture even after teardown restores the real fetch implementation.
vi.mock('../../velvet/playbackLifecycleSdk', () => ({
  getPlaybackActivity: async () => undefined,
  recordPlaybackActivity: async (_sessionId: string, event: PlaybackActivityInput) => event,
}));

vi.mock('../../velvet/subtitlesApi', () => ({
  subtitleKey: (libraryId: string, sceneId: string) => ['subtitles', libraryId, sceneId],
  listSceneSubtitles: vi.fn(async () => []),
}));

// Vidstack stands in as the element it manages: one <video> per provider, loaded whenever the
// player's source changes. Like Vidstack, the player queues its `currentTime` prop (0 unless
// given) when it mounts and applies it once the media can play, unless the player's time
// already equals it; `player.currentTime` replaces that request until then.
vi.mock('@vidstack/react', () => {
  const PlayerContext = React.createContext<{
    source: string;
    onVideo: (video: HTMLVideoElement | null) => void;
  }>({ source: '', onVideo: () => undefined });
  const sourceOf = (src: unknown) =>
    typeof src === 'string' ? src : ((src as { src?: string } | undefined)?.src ?? '');
  const MediaPlayer = React.forwardRef<
    unknown,
    React.PropsWithChildren<{ src?: unknown; currentTime?: number }>
  >(({ children, src, currentTime = 0 }, ref) => {
    const source = sourceOf(src);
    const videoRef = React.useRef<HTMLVideoElement | null>(null);
    const queue = React.useRef<{ currentTime?: number }>({ currentTime });
    const canPlay = React.useRef(false);
    React.useImperativeHandle(ref, () => ({
      get state() {
        return { canPlay: canPlay.current, clipStartTime: 0 };
      },
      get currentTime() {
        return videoRef.current?.currentTime ?? 0;
      },
      set currentTime(time: number) {
        if (canPlay.current) {
          if (videoRef.current) videoRef.current.currentTime = time;
        } else queue.current.currentTime = time;
      },
    }));
    React.useEffect(() => {
      if (!source) return undefined;
      const timer = setTimeout(() => {
        canPlay.current = true;
        const queued = queue.current.currentTime;
        queue.current = {};
        const video = videoRef.current;
        if (video && queued !== undefined && queued !== video.currentTime)
          video.currentTime = queued;
        if (video) {
          video.dispatchEvent(new Event('canplay'));
          media.playable.add(video);
        }
      }, 0);
      return () => clearTimeout(timer);
    }, [source]);
    const context = React.useMemo(
      () => ({ source, onVideo: (video: HTMLVideoElement | null) => (videoRef.current = video) }),
      [source]
    );
    return (
      <PlayerContext.Provider value={context}>
        <div data-media-player="">{children}</div>
      </PlayerContext.Provider>
    );
  });
  return {
    MediaPlayer,
    MediaProvider: ({ children }: React.PropsWithChildren) => {
      const { source, onVideo } = React.useContext(PlayerContext);
      const videoRef = React.useRef<HTMLVideoElement | null>(null);
      React.useLayoutEffect(() => {
        const video = videoRef.current;
        if (!video || !source) return;
        media.sourceLoads.push(source);
        video.setAttribute('src', source);
      }, [source]);
      return (
        <div data-media-provider="">
          {children}
          <video
            data-testid="mini-player-video"
            ref={(video) => {
              videoRef.current = video;
              onVideo(video);
              if (video && !media.videos.includes(video)) {
                media.videos.push(video);
                let currentTime = 0;
                Object.defineProperty(video, 'currentTime', {
                  configurable: true,
                  get: () => currentTime,
                  set: (value: number) => {
                    media.seeks.push(value);
                    currentTime = value;
                    video.dispatchEvent(new Event('seeking'));
                  },
                });
                Object.defineProperty(video, 'duration', { value: 600, configurable: true });
                Object.defineProperty(video, 'readyState', { value: 4, configurable: true });
                Object.defineProperty(video, 'paused', { value: false, configurable: true });
              }
            }}
          />
        </div>
      );
    },
    Poster: () => null,
    Track: () => null,
    SeekButton: ({ children }: React.PropsWithChildren) => (
      <button type="button">{children}</button>
    ),
    isHLSProvider: () => false,
  };
});

vi.mock('@vidstack/react/player/layouts/default', () => ({
  DefaultVideoLayout: () => null,
  DefaultMenuItem: ({ children }: React.PropsWithChildren) => <div>{children}</div>,
  defaultLayoutIcons: {},
}));

// The scene page wires its player through the real handoff hook, as CanonicalSceneDetail does.
let pinnedRenditionId: string | undefined;
let pagePlay: CoreResumeProtection | undefined;
let handedBack: CoreResumeProtection | undefined;
const ScenePage: React.FC = () => {
  const handoff = useSceneMiniPlayerHandoff({
    sceneId: SCENE,
    libraryId: 'library-1',
    editionId: 'edition-1',
    presentationId: 'presentation-1',
    renditionId: pinnedRenditionId,
    title: 'Scene 42',
    duration: 600,
  });
  handedBack = handoff.coreResumeProtection;
  const videoRef = React.useRef<HTMLVideoElement | null>(null);
  const { onReady } = handoff;
  React.useEffect(() => {
    if (videoRef.current) onReady(videoRef.current);
  }, [onReady]);
  return (
    <>
      <h1>Scene detail page</h1>
      <video ref={videoRef} data-testid="page-player" />
      <button
        type="button"
        onClick={() => {
          // Playback starts from the beginning: the continuity session opens at 0.
          const video = videoRef.current!;
          Object.defineProperty(video, 'paused', { value: false, configurable: true });
          Object.defineProperty(video, 'currentTime', { value: 0, configurable: true });
          handoff.onPlaybackStateChange(true, false, accountEpoch(), pagePlay);
        }}
      >
        Play page player
      </button>
      <button
        type="button"
        onClick={() => {
          Object.defineProperty(videoRef.current!, 'currentTime', {
            value: 30,
            configurable: true,
          });
        }}
      >
        Play on to 0:30
      </button>
    </>
  );
};

vi.mock('../../../app/pages/CanonicalSceneDetail', () => ({ default: ScenePage }));
vi.mock('../../../app/context/CollectionsProvider', () => ({
  useCollectionsAvailability: () => ({ available: true, isLoading: false }),
}));
vi.mock('../../../app/pages/Favorites', () => ({ default: () => <h1>Collection</h1> }));
vi.mock('../../../app/pages/Search', () => ({ default: () => <h1>Search</h1> }));
vi.mock('../../../app/pages/Settings', async () => {
  const { default: InternalLink } = await import('../InternalLink');
  return {
    default: () => (
      <>
        <h1>Settings</h1>
        <InternalLink href="/admin?status=failed#operational-jobs">Activity</InternalLink>
      </>
    ),
  };
});
vi.mock('../../../app/pages/Admin', () => ({ default: () => <h1>Admin</h1> }));
vi.mock('../../../app/pages/AdminPerformerReview', () => ({ default: () => <h1>Review</h1> }));
vi.mock('../../../app/pages/Galleries', () => ({ default: () => <h1>Galleries</h1> }));
vi.mock('../../../app/pages/Playlists', () => ({ default: () => <h1>Playlists</h1> }));
vi.mock('../../../app/pages/NewReleases', () => ({ default: () => <h1>Releases</h1> }));
vi.mock('../../../app/pages/PlaylistDetail', () => ({ default: () => <h1>Playlist</h1> }));
vi.mock('../../../app/pages/Homepage', () => ({ default: () => <h1>Home page</h1> }));
vi.mock('../../../app/pages/CanonicalScenes', () => ({ default: () => <h1>Scenes page</h1> }));
vi.mock('../../../app/pages/CanonicalEntities', () => ({
  default: ({ kind }: { kind: string }) => <h1>{`${kind} directory page`}</h1>,
}));
vi.mock('../../../app/pages/CanonicalEntityDetail', () => ({
  default: ({ kind }: { kind: string }) => <h1>{`${kind} detail page`}</h1>,
}));

const renderApp = (initialPath: string) => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createAppRouter({
    history: createMemoryHistory({ initialEntries: [initialPath] }),
    context: { queryClient },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <RouterProvider router={router} />
    </QueryClientProvider>
  );
  return router;
};

describe('persistent mini player across shell navigation', () => {
  beforeEach(() => {
    observeOfflineAccount(null);
    pagePlay = handedBack = undefined;
    playbackProgressStore.clear();
    media.videos.length = 0;
    media.sourceLoads.length = 0;
    media.seeks.length = 0;
    plan.url = MASTER;
    pinnedRenditionId = 'rendition-1';
    Object.defineProperty(window, 'innerWidth', { value: 1440, configurable: true });
    Object.defineProperty(window, 'innerHeight', { value: 900, configurable: true });
    Object.defineProperty(HTMLMediaElement.prototype, 'play', {
      configurable: true,
      value: vi.fn().mockResolvedValue(undefined),
    });
    Object.defineProperty(HTMLMediaElement.prototype, 'load', {
      configurable: true,
      value: vi.fn(),
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ items: [], nextCursor: null })))
    );
  });

  afterEach(() => {
    clearPlaybackSessions();
    resetPlaybackLifecycleForTests();
    vi.unstubAllGlobals();
    vi.clearAllMocks();
  });

  // Plays from 0 on the scene page, reaches 0:30, then browses away to the performers page.
  const dockAt30 = async () => {
    const router = renderApp(`/scene/${SCENE}`);
    await screen.findByRole('heading', { name: 'Scene detail page' });
    fireEvent.click(screen.getByRole('button', { name: 'Play page player' }));
    // While the scene plays, the shell warms the mini player's code, so docking renders the
    // player in the same commit that leaves the scene page (as in the browser).
    // A cold transform of the player graph can exceed Testing Library's polling
    // window under CI load. Await the imports started by the shell itself.
    await vi.dynamicImportSettled();
    expect(peekConditionalVideoPlayer()).toBeDefined();
    fireEvent.click(screen.getByRole('button', { name: 'Play on to 0:30' }));

    await act(() => router.navigate({ to: '/performers' }));
    await screen.findByRole('heading', { name: 'performer directory page' });
    const video = (await screen.findByTestId('mini-player-video')) as HTMLVideoElement;
    await waitFor(() => expect(video.getAttribute('src')).toBe(plan.url));
    // Let the player become playable (Vidstack serves its queued requests then).
    await waitFor(() => expect(media.playable.has(video)).toBe(true));
    return { router, video };
  };

  it('continues from where the page player was when browsing away, not from where it started', async () => {
    await dockAt30();

    // The session is asked for, and the video placed at, 0:30: never back at the start.
    const request = vi.mocked(resolveCanonicalPlayback).mock.calls.at(-1)?.[1];
    expect(request?.startPositionMs).toBe(30_000);
    expect(media.seeks).not.toContain(0);
    expect(media.seeks.at(-1)).toBe(30);
  });

  it('continues Auto playback in the same edition and presentation', async () => {
    pinnedRenditionId = undefined;
    await dockAt30();

    const request = vi.mocked(resolveCanonicalPlayback).mock.calls.at(-1)?.[1];
    expect(request).toMatchObject({ editionId: 'edition-1', presentationId: 'presentation-1' });
    expect(request?.renditionId).toBeUndefined();
  });

  it.each(['Close mini player', 'Return to page player'])(
    'saves the last position in Continue watching and History on %s',
    async (action) => {
      const { video } = await dockAt30();
      // The media was playing when it attached. It has not emitted another play or pause.
      expect(playbackProgressStore.getSceneProgress(SCENE)?.positionSeconds).not.toBe(95);
      video.currentTime = 95;
      fireEvent.click(screen.getByRole('button', { name: action }));

      await waitFor(() =>
        expect(playbackProgressStore.getSceneProgress(SCENE)?.positionSeconds).toBe(95)
      );
      await waitFor(() =>
        expect(readViewingHistory().find((entry) => entry.id === SCENE)?.watchDuration).toBe(95)
      );
    }
  );

  it.each(['Close mini player', 'Return to page player'])(
    'saves nothing of a play that was private on the page: %s',
    async (action) => {
      pagePlay = { sceneId: SCENE, privacyMark: -1 };
      const before = readViewingHistory();
      const { video } = await dockAt30();
      video.currentTime = 95;
      fireEvent.click(screen.getByRole('button', { name: action }));
      await act(() => new Promise<void>((resolve) => setTimeout(resolve, 100)));

      expect(playbackProgressStore.getSceneProgress(SCENE)).toBeNull();
      expect(readViewingHistory()).toEqual(before);
      if (action === 'Return to page player') {
        await screen.findByRole('heading', { name: 'Scene detail page' });
        expect(handedBack).toEqual(pagePlay);
      }
    }
  );

  it('retires the docked player when its account epoch changes', async () => {
    const { video } = await dockAt30();
    video.currentTime = 95;
    act(() => observeOfflineAccount('another-viewer'));

    expect(screen.queryByTestId('mini-player-video')).toBeNull();
    expect(playbackProgressStore.getSceneProgress(SCENE)).toBeNull();
  });

  it('continues a direct-play (MP4) source from where the page player was', async () => {
    plan.url = DIRECT_FILE;
    const { video } = await dockAt30();

    expect(video.getAttribute('src')).toBe(DIRECT_FILE);
    expect(media.seeks).not.toContain(0);
    expect(video.currentTime).toBe(30);
  });

  it('keeps the same live video, source, session and position across the signed-in app', async () => {
    const { router, video } = await dockAt30();
    // Playback moves on in the mini player.
    video.currentTime = 95;
    fireEvent(video, new Event('timeupdate'));
    media.seeks.length = 0;
    const loadsBefore = media.sourceLoads.length;
    const sessionsBefore = vi.mocked(resolveCanonicalPlayback).mock.calls.length;

    const visit = async (to: string, params: Record<string, string> | undefined, name: string) => {
      await act(() => router.navigate({ to, params } as never));
      await screen.findByRole('heading', { name });
      expect(screen.getByTestId('mini-player-video')).toBe(video);
      expect(video.currentTime).toBe(95);
      // Let the player settle (playback trust schedules its play request on a frame).
      await act(async () => {
        await new Promise<void>((resolve) => requestAnimationFrame(() => resolve()));
      });
    };

    await visit('/', undefined, 'Home page');
    await visit('/films', undefined, 'Scenes page');
    expect(router.state.location.pathname).toBe('/films');
    expect(router.state.matches.at(-1)?.search).toMatchObject({ contentType: 'film' });
    await visit('/scenes', undefined, 'Scenes page');
    expect(router.state.matches.at(-1)?.search).not.toHaveProperty('contentType');
    await visit('/performer/$id', { id: 'performer-1' }, 'performer detail page');
    await visit('/studio/$id', { id: 'studio-1' }, 'studio detail page');
    await visit('/categories', undefined, 'tag directory page');
    await visit('/search', undefined, 'Search');
    await visit('/galleries', undefined, 'Galleries');
    await visit('/collection', undefined, 'Collection');
    await visit('/releases', undefined, 'Releases');
    await visit('/playlists', undefined, 'Playlists');
    await visit('/playlist/$id', { id: 'list-1' }, 'Playlist');
    await visit('/favorites', undefined, 'Collection');
    await visit('/settings', undefined, 'Settings');
    const shortcut = screen.getByRole('link', { name: 'Activity' });
    expect(shortcut).toHaveAttribute('href', '/admin?status=failed#operational-jobs');
    fireEvent.click(shortcut);
    await screen.findByRole('heading', { name: 'Admin' });
    expect(router.state.location.href).toBe('/admin?status=failed#operational-jobs');
    expect(screen.getByTestId('mini-player-video')).toBe(video);
    await visit('/admin/performers/review', undefined, 'Review');
    await visit('/studios', undefined, 'studio directory page');
    await visit('/', undefined, 'Home page');
    await act(async () => router.history.back());
    await screen.findByRole('heading', { name: 'studio directory page' });

    expect(screen.getByTestId('mini-player-video')).toBe(video);
    expect(media.videos).toEqual([video]);
    expect(media.sourceLoads.length).toBe(loadsBefore);
    expect(vi.mocked(resolveCanonicalPlayback).mock.calls.length).toBe(sessionsBefore);
    expect(media.seeks).toEqual([]);
    expect(video.currentTime).toBe(95);
  });
});
