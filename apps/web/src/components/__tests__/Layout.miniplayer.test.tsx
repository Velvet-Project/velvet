import React from 'react';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useNavigate, useRouterState } from '@tanstack/react-router';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import Layout from '../Layout';
import { usePersistentMiniPlayer } from '../../app/context/PersistentMiniPlayerProvider';
import { useSceneMiniPlayerHandoff } from '../../app/pages/useSceneMiniPlayerHandoff';

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: false,
    logout: vi.fn(),
  }),
}));

vi.mock('../PillNav', () => ({ default: () => <div data-testid="pill-nav" /> }));
vi.mock('../ContentCategoryDropdown', () => ({
  default: () => <div data-testid="content-category-dropdown" />,
}));
vi.mock('../VideoTypeDropdown', () => ({
  default: () => <div data-testid="video-type-dropdown" />,
}));
vi.mock('../SurfaceSwitcher', () => ({ default: () => <div data-testid="surface-switcher" /> }));
vi.mock('../QuickSettingsDropdown', () => ({
  default: () => <div data-testid="quick-settings-dropdown" />,
}));
vi.mock('../MobileTabBar', () => ({ default: () => <div data-testid="mobile-tab-bar" /> }));
vi.mock('../UnifiedSearch', () => ({ default: () => <div data-testid="unified-search" /> }));
vi.mock('../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({
      VITE_APP_NAME: 'STASH',
      VITE_CUSTOM_APP_NAME: '',
      VITE_DISABLE_AUTH: 'false',
      VITE_HIDE_LOGOUT_BUTTON: false,
      VITE_SAVE_ALL_TIMESTAMPS: false,
    }),
  },
}));

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    thumbnailSize: 'medium',
    videoPlayerType: 'native',
    recommendationMode: 'smart',
  }),
}));

vi.mock('../../hooks/useFocusTrap', () => ({
  useFocusTrap: () => ({ containerRef: { current: null } }),
}));

const overlayMounts: string[] = [];

const mockConditionalVideoPlayer = vi.fn(
  ({
    sceneId,
  }: {
    sceneId?: string;
    autoPlay?: boolean;
    initialPosition?: number;
    onProgressUpdate?: (position: number, duration: number) => void;
  }) => {
    React.useEffect(() => {
      overlayMounts.push(sceneId ?? '');
    }, [sceneId]);

    return <div data-testid="persistent-mini-player">Video Player</div>;
  }
);

vi.mock('../ConditionalVideoPlayer', () => ({
  default: (props: { sceneId?: string }) => mockConditionalVideoPlayer(props),
}));

const setVideoFacts = (
  video: HTMLVideoElement,
  facts: { paused: boolean; currentTime: number }
) => {
  Object.defineProperty(video, 'paused', { value: facts.paused, configurable: true });
  Object.defineProperty(video, 'currentTime', { value: facts.currentTime, configurable: true });
};

// Stands in for CanonicalPlaybackPlayer: the scene page wires it through the real handoff hook.
const PagePlayer: React.FC<{ sceneId: string; keepSavedResume?: boolean; vr180?: boolean }> = ({
  sceneId,
  keepSavedResume = false,
  vr180 = false,
}) => {
  const contentType = useRouterState({
    select: (state) => (state.location.pathname.startsWith('/film/') ? 'film' : 'scene'),
  });
  const handoff = useSceneMiniPlayerHandoff({
    contentType,
    sceneId,
    renditionId: `rendition-${sceneId}`,
    title: `Scene ${sceneId}`,
    ...(vr180 ? { vrProjection: 'vr180-sbs-left' as const, startInVRView: true } : {}),
  });
  const videoRef = React.useRef<HTMLVideoElement | null>(null);
  const { onReady } = handoff;
  React.useEffect(() => {
    if (videoRef.current) onReady(videoRef.current);
  }, [onReady]);

  return (
    <>
      <video
        ref={videoRef}
        data-testid="page-player"
        data-initial-position={handoff.initialPosition ?? ''}
        data-autoplay={String(handoff.autoPlay)}
        data-keep-saved-resume={String(handoff.keepSavedResume)}
      />
      <button
        onClick={() => {
          setVideoFacts(videoRef.current!, { paused: false, currentTime: 73 });
          handoff.onPlaybackStateChange(true, keepSavedResume);
        }}
      >
        Play page player
      </button>
      <button
        onClick={() => {
          setVideoFacts(videoRef.current!, { paused: true, currentTime: 80 });
          handoff.onPlaybackStateChange(false, keepSavedResume);
        }}
      >
        Pause page player
      </button>
    </>
  );
};

let renderPagePlayer = false;
let pageKeepsSavedResume = false;
let pagePlaysVR180 = false;

// Stands in for a scene page that hands its playback to the persistent mini player.
const SceneRoute: React.FC<{ sceneId: string }> = ({ sceneId }) => {
  const navigate = useNavigate();
  const { activateSession } = usePersistentMiniPlayer();

  return (
    <>
      <h1>{`Scene ${sceneId}`}</h1>
      {renderPagePlayer ? (
        <PagePlayer
          sceneId={sceneId}
          keepSavedResume={pageKeepsSavedResume}
          vr180={pagePlaysVR180}
        />
      ) : null}
      <button
        onClick={() =>
          activateSession({
            sceneId,
            src: `/stream/${sceneId}.mp4`,
            title: `Scene ${sceneId}`,
            textTracks: [],
            currentTime: 42,
            isPlaying: true,
            dockCorner: 'bottom-right',
          })
        }
      >
        Dock player
      </button>
      <button onClick={() => navigate({ to: '/performers' })}>Browse away</button>
    </>
  );
};

const BrowsePage: React.FC = () => {
  const navigate = useNavigate();

  return (
    <div>
      <h1>Browse Page</h1>
      <button onClick={() => navigate({ to: '/tags' })}>Open tags page</button>
      <button onClick={() => navigate({ to: '/scene/$id', params: { id: 'scene-1' } })}>
        Open first scene
      </button>
      <button onClick={() => navigate({ to: '/scene/$id', params: { id: 'scene-2' } })}>
        Open other scene
      </button>
    </div>
  );
};

const LayoutTestRoute: React.FC = () => {
  const pathname = useRouterState({ select: (state) => state.matches.at(-1)?.pathname || '/' });

  if (pathname.startsWith('/film/'))
    return (
      <>
        <p>Film route</p>
        <SceneRoute sceneId={pathname.split('/')[2]} />
      </>
    );
  if (pathname.startsWith('/scene/')) return <SceneRoute sceneId={pathname.split('/')[2]} />;
  if (pathname === '/performers') return <BrowsePage />;
  return <h1>Tags Page</h1>;
};

function renderWithLayout(entry = '/scene/scene-1') {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false } },
  });

  return render(
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider initialEntries={[entry]} layout={<Layout />}>
        <LayoutTestRoute />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
}

const latestOverlayProps = () =>
  mockConditionalVideoPlayer.mock.calls.at(-1)?.[0] as
    | {
        autoPlay?: boolean;
        initialPosition?: number;
        renditionId?: string;
        keepSavedResume?: boolean;
        onProgressUpdate?: (position: number, duration: number) => void;
      }
    | undefined;

async function dockAndBrowseAway() {
  renderWithLayout();
  await screen.findByText('Scene scene-1');
  fireEvent.click(screen.getByRole('button', { name: 'Dock player' }));
  fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
  await screen.findByText('Browse Page');
  // The overlay player sits behind a lazy boundary so the app shell does not ship it.
  await screen.findByTestId('persistent-mini-player');
}

describe('Layout persistent miniplayer', () => {
  beforeEach(() => {
    mockConditionalVideoPlayer.mockClear();
    overlayMounts.length = 0;
    localStorage.clear();
    sessionStorage.clear();
    Object.defineProperty(window, 'innerWidth', {
      value: 1280,
      configurable: true,
      writable: true,
    });
    Object.defineProperty(window, 'innerHeight', {
      value: 720,
      configurable: true,
      writable: true,
    });
  });

  it('mounts the persistent mini player once and resumes playing at the session position', async () => {
    await dockAndBrowseAway();

    expect(overlayMounts).toEqual(['scene-1']);
    const controls = screen.getByRole('group', { name: 'Mini player controls' });
    // Window controls must occupy their own row above Vidstack's top toolbar.
    expect(controls).toHaveClass('relative', 'h-11');
    expect(controls).not.toHaveClass('absolute');
    expect(within(controls).getByRole('button', { name: 'Return to page player' })).toBeVisible();
    expect(within(controls).getByRole('button', { name: 'Close mini player' })).toBeVisible();
    expect(within(controls).getByText('Scene scene-1')).toBeVisible();
    expect(latestOverlayProps()).toMatchObject({
      autoPlay: true,
      initialPosition: 42,
      docked: true,
    });
  });

  it('keeps the complete player card inside a short viewport when resized', async () => {
    window.innerHeight = 400;
    await dockAndBrowseAway();
    const shell = screen.getByTestId('persistent-mini-player-shell');
    vi.spyOn(shell, 'getBoundingClientRect').mockReturnValue({
      x: 600,
      y: 60,
      left: 600,
      top: 60,
      right: 920,
      bottom: 284,
      width: 320,
      height: 224,
      toJSON: () => ({}),
    });
    const handle = screen.getByRole('button', { name: 'Resize mini player from bottom right' });
    fireEvent.pointerDown(handle, { pointerId: 1, clientX: 920, clientY: 284 });
    fireEvent.pointerMove(window, { pointerId: 1, clientX: 1200, clientY: 600 });
    fireEvent.pointerUp(window, { pointerId: 1, clientX: 1200, clientY: 600 });
    const width = parseFloat(shell.style.width);
    expect(width).toBeGreaterThan(320);
    expect(60 + 44 + (width * 9) / 16).toBeLessThanOrEqual(400);
  });

  it('gives touch users 44px resize targets outside the controls and shows a grip on hover or focus', async () => {
    await dockAndBrowseAway();
    const shell = screen.getByTestId('persistent-mini-player-shell');
    expect(shell.className).toContain('group/mini-player');

    for (const corner of ['top left', 'top right', 'bottom left', 'bottom right']) {
      const handle = screen.getByRole('button', { name: `Resize mini player from ${corner}` });
      // The visible footprint stays small; only an invisible pseudo-element grows on touch.
      expect(handle.className).toContain('h-6 w-6');
      expect(handle.className).not.toContain('opacity-0');
      expect(handle.className).toContain('[@media(pointer:coarse)]:after:h-11');
      expect(handle.className).toContain('[@media(pointer:coarse)]:after:w-11');
      // The touch region grows away from the player, so it cannot cover close/move/player controls.
      const [vertical, horizontal] = corner.split(' ');
      expect(handle.className).toContain(`[@media(pointer:coarse)]:after:-${vertical}-7`);
      expect(handle.className).toContain(`[@media(pointer:coarse)]:after:-${horizontal}-7`);
      const grip = handle.querySelector('[data-resize-grip]');
      expect(grip?.getAttribute('aria-hidden')).toBe('true');
      expect(grip?.className).toContain('opacity-0');
      expect(grip?.className).toContain('group-hover/resize:opacity-100');
      expect(grip?.className).toContain('group-focus-visible/resize:opacity-100');
    }

    // The window controls stay clickable and are not resize targets.
    fireEvent.click(screen.getByRole('button', { name: 'Close mini player' }));
    expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
  });

  it('does not feed live overlay progress back into the initial position while browsing', async () => {
    await dockAndBrowseAway();

    act(() => {
      latestOverlayProps()?.onProgressUpdate?.(95, 600);
    });

    fireEvent.click(screen.getByRole('button', { name: 'Open tags page' }));
    await screen.findByText('Tags Page');

    expect(screen.getByTestId('persistent-mini-player')).toBeTruthy();
    expect(overlayMounts).toEqual(['scene-1']);
    expect(latestOverlayProps()?.initialPosition).toBe(42);
  });

  it('lets the user close the persistent mini player while browsing', async () => {
    await dockAndBrowseAway();

    fireEvent.click(screen.getByRole('button', { name: 'Close mini player' }));

    expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Return to page player' })).toBeNull();
  });

  it('clears the mini player when another scene opens', async () => {
    await dockAndBrowseAway();

    fireEvent.click(screen.getByRole('button', { name: 'Open other scene' }));
    await screen.findByText('Scene scene-2');

    expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Return to page player' })).toBeNull();
  });

  describe('scene page handoff', () => {
    beforeEach(() => {
      renderPagePlayer = true;
    });
    afterEach(() => {
      renderPagePlayer = false;
    });

    async function playOnScenePage() {
      renderWithLayout();
      await screen.findByText('Scene scene-1');
      fireEvent.click(screen.getByRole('button', { name: 'Play page player' }));
    }

    it('keeps the overlay hidden on the scene page while its player plays', async () => {
      await playOnScenePage();

      expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
      expect(screen.queryByRole('button', { name: 'Return to page player' })).toBeNull();
    });

    it('keeps the 3D viewer when a VR scene continues in the mini player', async () => {
      pagePlaysVR180 = true;
      try {
        await playOnScenePage();
        fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
        await screen.findByText('Browse Page');
        await screen.findByTestId('persistent-mini-player');

        expect(latestOverlayProps()).toMatchObject({
          vrProjection: 'vr180-sbs-left',
          startInVRView: true,
        });
      } finally {
        pagePlaysVR180 = false;
      }
    });

    it('continues playback in the mini player after browsing away from a playing scene', async () => {
      await playOnScenePage();
      fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
      await screen.findByText('Browse Page');
      await screen.findByTestId('persistent-mini-player');

      expect(latestOverlayProps()).toMatchObject({
        autoPlay: true,
        initialPosition: 73,
        renditionId: 'rendition-scene-1',
      });
    });

    it('does not open the mini player when the scene was paused before browsing away', async () => {
      await playOnScenePage();
      fireEvent.click(screen.getByRole('button', { name: 'Pause page player' }));
      fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
      await screen.findByText('Browse Page');

      expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
    });

    it('restores the film route and position after browsing away', async () => {
      renderWithLayout('/film/film-1');
      fireEvent.click(await screen.findByRole('button', { name: 'Play page player' }));
      expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
      await screen.findByTestId('persistent-mini-player');
      act(() => {
        latestOverlayProps()?.onProgressUpdate?.(95, 600);
      });
      fireEvent.click(screen.getByRole('button', { name: 'Return to page player' }));
      await screen.findByText('Film route');
      expect(screen.getByTestId('page-player')).toHaveAttribute('data-initial-position', '95');
      expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
    });

    it('hands the mini player timestamp back to the page player on restore', async () => {
      await playOnScenePage();
      fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
      await screen.findByTestId('persistent-mini-player');
      act(() => {
        latestOverlayProps()?.onProgressUpdate?.(95, 600);
      });

      fireEvent.click(screen.getByRole('button', { name: 'Return to page player' }));
      await screen.findByText('Scene scene-1');

      expect(screen.getByTestId('page-player')).toHaveAttribute('data-initial-position', '95');
      expect(screen.getByTestId('page-player')).toHaveAttribute('data-autoplay', 'true');
      expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
    });

    it('keeps an unread saved position safe in the mini player and back on the page', async () => {
      pageKeepsSavedResume = true;
      try {
        await playOnScenePage();
        fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
        await screen.findByTestId('persistent-mini-player');

        expect(latestOverlayProps()).toMatchObject({ keepSavedResume: true });

        fireEvent.click(screen.getByRole('button', { name: 'Return to page player' }));
        await screen.findByText('Scene scene-1');

        expect(screen.getByTestId('page-player')).toHaveAttribute('data-keep-saved-resume', 'true');
      } finally {
        pageKeepsSavedResume = false;
      }
    });

    it('lets a read saved position move on in the mini player', async () => {
      await playOnScenePage();
      fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
      await screen.findByTestId('persistent-mini-player');

      expect(latestOverlayProps()?.keepSavedResume).toBeFalsy();
    });

    it('hands the timestamp back when the scene is reopened from a link', async () => {
      await playOnScenePage();
      fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
      await screen.findByTestId('persistent-mini-player');
      act(() => {
        latestOverlayProps()?.onProgressUpdate?.(120, 600);
      });

      fireEvent.click(screen.getByRole('button', { name: 'Open first scene' }));
      await screen.findByText('Scene scene-1');

      expect(screen.getByTestId('page-player')).toHaveAttribute('data-initial-position', '120');
      expect(screen.queryByTestId('persistent-mini-player')).toBeNull();
    });

    it('keeps the same player during mobile navigation and rotation', async () => {
      Object.defineProperty(window, 'innerWidth', { value: 500, configurable: true });
      await playOnScenePage();
      fireEvent.click(screen.getByRole('button', { name: 'Browse away' }));
      await screen.findByText('Browse Page');
      const player = await screen.findByTestId('persistent-mini-player');
      Object.defineProperty(window, 'innerWidth', { value: 905, configurable: true });
      Object.defineProperty(window, 'innerHeight', { value: 479, configurable: true });
      fireEvent.resize(window);
      expect(screen.getByTestId('persistent-mini-player')).toBe(player);
    });
  });
});
