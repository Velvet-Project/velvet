import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { createAppRouter } from '../appRouter';
import { SettingsProvider } from '../../../app/context/SettingsProvider';
import { SurfaceProvider } from '../../../app/context/SurfaceProvider';
import { FavoritesProvider } from '../../../app/context/FavoritesProvider';
import { queryClient as appQueryClient } from '../../query/client';
import { queryKeys } from '../../query/keys';
import { SCENE_ID, createFixtureNetwork } from '../../../perf/fixtureNetwork';
import { clearPlaybackSessions } from '../../velvet/playbackSessions';

// While the scene page's player plays and its slot scrolls out of <main>, the same player
// docks in the viewer's corner; scrolling back returns it to the page. The real scene page, page
// player and Vidstack adapter run here; only Vidstack's element and the observer are stand-ins.

const MANIFEST = '/api/v1/playback-sessions/00000000-0000-4000-8000-000000000099/master.m3u8';

const media = vi.hoisted(() => ({
  videos: [] as HTMLVideoElement[],
  sourceLoads: [] as string[],
  seeks: [] as number[],
  paused: new WeakMap<HTMLVideoElement, boolean>(),
}));

vi.mock('../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: false,
    isLoading: false,
    user: null,
    logout: vi.fn(),
  }),
}));

vi.mock('../../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({
      VITE_APP_NAME: 'Velvet',
      VITE_CUSTOM_APP_NAME: '',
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
vi.mock('../../../app/pages/CanonicalEntities', () => ({
  default: ({ kind }: { kind: string }) => <h1>{`${kind} directory page`}</h1>,
}));

// Vidstack stands in as the element it manages: one <video> per provider, loaded whenever the
// player's source changes. Its paused state is driven by play()/pause().
vi.mock('@vidstack/react', () => {
  const SourceContext = React.createContext<string>('');
  const sourceOf = (src: unknown) =>
    typeof src === 'string' ? src : ((src as { src?: string } | undefined)?.src ?? '');
  return {
    MediaPlayer: ({ children, src }: React.PropsWithChildren<{ src?: unknown }>) => (
      <SourceContext.Provider value={sourceOf(src)}>
        <div data-media-player="">{children}</div>
      </SourceContext.Provider>
    ),
    MediaProvider: ({ children }: React.PropsWithChildren) => {
      const source = React.useContext(SourceContext);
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
            data-testid="scene-video"
            ref={(video) => {
              videoRef.current = video;
              if (!video || media.videos.includes(video)) return;
              media.videos.push(video);
              let currentTime = 0;
              media.paused.set(video, true);
              Object.defineProperty(video, 'currentTime', {
                configurable: true,
                get: () => currentTime,
                set: (value: number) => {
                  media.seeks.push(value);
                  currentTime = value;
                },
              });
              Object.defineProperty(video, 'duration', { value: 600, configurable: true });
              Object.defineProperty(video, 'readyState', { value: 4, configurable: true });
              Object.defineProperty(video, 'paused', {
                configurable: true,
                get: () => media.paused.get(video) ?? true,
              });
              video.play = () => {
                if (media.paused.get(video)) {
                  media.paused.set(video, false);
                  video.dispatchEvent(new Event('play'));
                }
                return Promise.resolve();
              };
              video.pause = () => {
                if (!media.paused.get(video)) {
                  media.paused.set(video, true);
                  video.dispatchEvent(new Event('pause'));
                }
              };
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

// The VR view's surface needs WebGL; the page only needs to know whether it shows.
vi.mock('../../../components/VR180ProjectionSurface', () => ({
  default: ({ docked }: { docked: boolean }) => (
    <div data-testid="vr-projection-surface" data-docked={docked} />
  ),
}));

// The layout's player-mode slot carries the "Enter VR view" / "Exit VR view" button.
vi.mock('@vidstack/react/player/layouts/default', () => ({
  DefaultVideoLayout: ({ slots }: { slots?: { afterFullscreenButton?: React.ReactNode } }) => (
    <>{slots?.afterFullscreenButton}</>
  ),
  DefaultMenuItem: ({ children }: React.PropsWithChildren) => <div>{children}</div>,
  defaultLayoutIcons: {},
}));

// An IntersectionObserver the test drives: it reports how much of each target its root shows.
const observers = vi.hoisted(
  () =>
    [] as Array<{
      root: Element | Document | null;
      targets: Element[];
      callback: IntersectionObserverCallback;
      thresholds: number[];
    }>
);
class DrivenIntersectionObserver {
  readonly root: Element | Document | null;
  readonly thresholds: number[];
  private readonly record: (typeof observers)[number];
  constructor(callback: IntersectionObserverCallback, options: IntersectionObserverInit = {}) {
    this.root = options.root ?? null;
    this.thresholds = ([] as number[]).concat(options.threshold ?? 0);
    this.record = { root: this.root, targets: [], callback, thresholds: this.thresholds };
    observers.push(this.record);
  }
  observe(target: Element) {
    this.record.targets.push(target);
  }
  unobserve(target: Element) {
    this.record.targets = this.record.targets.filter((item) => item !== target);
  }
  disconnect() {
    this.record.targets = [];
    const index = observers.indexOf(this.record);
    if (index >= 0) observers.splice(index, 1);
  }
  takeRecords() {
    return [];
  }
}

const slot = () => screen.getByTestId('scene-detail-player-frame');

/** The main scroll surface shows `ratio` of the page player's slot. */
const scrollSlotTo = (ratio: number) =>
  act(() => {
    const target = slot();
    for (const observer of [...observers]) {
      if (!observer.targets.includes(target)) continue;
      observer.callback(
        [
          {
            target,
            isIntersecting: ratio > 0,
            intersectionRatio: ratio,
          } as IntersectionObserverEntry,
        ],
        observer as unknown as IntersectionObserver
      );
    }
  });

const dock = () => screen.queryByTestId('scene-player-dock');
/** How many times the page player's slot was scrolled into view. */
const slotScrolls = () =>
  vi.mocked(Element.prototype.scrollIntoView).mock.contexts.filter((element) => element === slot())
    .length;

const renderScene = () => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createAppRouter({
    history: createMemoryHistory({ initialEntries: [`/scene/${SCENE_ID}`] }),
    context: { queryClient },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <SettingsProvider>
        <SurfaceProvider>
          <FavoritesProvider>
            <RouterProvider router={router} />
          </FavoritesProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );
  return router;
};

let planRequests = 0;
// Serves the scene and its playback plan as a side-by-side VR180 presentation.
let vrScene = false;
const asVR180 = <T extends { projection?: string; stereoLayout?: string }>(presentation: T) => ({
  ...presentation,
  kind: 'vr',
  projection: 'equirectangular_180',
  stereoLayout: 'side_by_side',
  horizontalFov: 180,
  verticalFov: 180,
});

/** The viewport changes width; Layout reports it to Mini-Player Continuity. */
const resizeTo = (width: number) =>
  act(() => {
    Object.defineProperty(window, 'innerWidth', { value: width, configurable: true });
    window.dispatchEvent(new Event('resize'));
  });

/** Opens the scene, lets the page player start, and plays to 0:30. */
const playScene = async () => {
  const router = renderScene();
  const video = (await screen.findByTestId(
    'scene-video',
    {},
    { timeout: 4000 }
  )) as HTMLVideoElement;
  await waitFor(() => expect(video.getAttribute('src')).toBe(MANIFEST));
  await act(async () => {
    await video.play();
  });
  act(() => {
    video.currentTime = 30;
    fireEvent(video, new Event('timeupdate'));
  });
  media.seeks.length = 0;
  return { router, video, loads: media.sourceLoads.length, plans: planRequests };
};

const expectSamePlayback = (
  video: HTMLVideoElement,
  before: { loads: number; plans: number },
  position = 30
) => {
  expect(screen.getAllByTestId('scene-video')).toEqual([video]);
  expect(media.videos).toEqual([video]);
  expect(media.sourceLoads.length).toBe(before.loads);
  expect(planRequests).toBe(before.plans);
  expect(media.seeks).toEqual([]);
  expect(video.currentTime).toBe(position);
};

describe('scroll-docked mini player on the scene page', () => {
  beforeEach(() => {
    media.videos.length = 0;
    media.sourceLoads.length = 0;
    media.seeks.length = 0;
    observers.length = 0;
    planRequests = 0;
    vrScene = false;
    window.localStorage.clear();
    window.sessionStorage.clear();
    Object.defineProperty(window, 'innerWidth', { value: 1440, configurable: true });
    Object.defineProperty(window, 'innerHeight', { value: 900, configurable: true });
    Object.defineProperty(HTMLMediaElement.prototype, 'load', {
      configurable: true,
      value: vi.fn(),
    });
    Element.prototype.scrollIntoView = vi.fn();
    vi.stubGlobal('IntersectionObserver', DrivenIntersectionObserver);
    appQueryClient.clear();
    appQueryClient.setQueryData(queryKeys.session(), null);
    const network = createFixtureNetwork();
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
      const method = input instanceof Request ? input.method : (init?.method ?? 'GET');
      if (url.pathname.endsWith('/playback-plans') && method === 'POST') planRequests += 1;
      const response = await network.fetch(input, init);
      if (!vrScene || !response.ok) return response;
      if (url.pathname === `/api/v1/scenes/${SCENE_ID}`) {
        const scene = await response.json();
        for (const edition of scene.editions)
          edition.presentations = edition.presentations.map(asVR180);
        return Response.json(scene);
      }
      if (url.pathname.endsWith('/playback-plans') && method === 'POST') {
        const plan = await response.json();
        return Response.json({ ...plan, presentation: asVR180(plan.presentation) });
      }
      return response;
    });
  });

  afterEach(() => {
    clearPlaybackSessions();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('watches the slot against the main scroll surface', async () => {
    await playScene();
    const observer = observers.find((item) => item.targets.includes(slot()));
    expect(observer?.root).toBe(screen.getByRole('main'));
  });

  it('docks the same playing video when the slot scrolls out, and returns it on scroll-in', async () => {
    const { video, ...before } = await playScene();
    const focused = document.activeElement;

    scrollSlotTo(0.1);
    const docked = await screen.findByTestId('scene-player-dock');
    expect(docked).toContainElement(video);
    expect(within(docked).getByRole('button', { name: 'Return to page player' })).toBeVisible();
    expect(within(docked).getByRole('button', { name: 'Close mini player' })).toBeVisible();
    expect(within(docked).getByText('Fixture scene 1')).toBeVisible();
    expect(screen.getByText('Playing in the mini player')).toBeInTheDocument();
    // The browse-away mini player stays out of the way: there is one player.
    expect(screen.queryByTestId('persistent-mini-player-shell')).toBeNull();
    expect(document.activeElement).toBe(focused);
    expect(media.paused.get(video)).toBe(false);
    expectSamePlayback(video, before);

    scrollSlotTo(0.9);
    await waitFor(() => expect(dock()).toBeNull());
    expect(slot()).toContainElement(video);
    expect(media.paused.get(video)).toBe(false);
    expectSamePlayback(video, before);
  });

  it('does not flicker between the dock and undock thresholds', async () => {
    const { video, ...before } = await playScene();

    scrollSlotTo(0.4);
    expect(dock()).toBeNull();
    scrollSlotTo(0.2);
    expect(dock()).not.toBeNull();
    // Between the two thresholds it stays where it is.
    scrollSlotTo(0.4);
    expect(dock()).not.toBeNull();
    scrollSlotTo(0.3);
    expect(dock()).not.toBeNull();
    scrollSlotTo(0.6);
    expect(dock()).toBeNull();
    scrollSlotTo(0.3);
    expect(dock()).toBeNull();
    expectSamePlayback(video, before);
  });

  it('does not dock paused playback, keeps a dock that is paused, and docks on the next play', async () => {
    const { video, ...before } = await playScene();
    act(() => video.pause());

    scrollSlotTo(0.1);
    expect(dock()).toBeNull();

    await act(async () => {
      await video.play();
    });
    expect(dock()).not.toBeNull();

    act(() => video.pause());
    expect(dock()).not.toBeNull();
    expectSamePlayback(video, before);
  });

  it('offers the docked controls from the end of the page to keyboard users', async () => {
    const { video, ...before } = await playScene();
    expect(screen.queryByRole('button', { name: 'Go to mini player' })).toBeNull();
    scrollSlotTo(0.1);

    const skip = screen.getByRole('button', { name: 'Go to mini player' });
    // After everything in <main>, where a viewer who scrolled past the player is tabbing.
    expect(screen.getByRole('main').lastElementChild).toBe(skip);
    expect(slot().compareDocumentPosition(skip) & Node.DOCUMENT_POSITION_FOLLOWING).toBeTruthy();
    fireEvent.click(skip);
    expect(document.activeElement).toBe(
      within(dock()!).getByRole('button', { name: 'Return to page player' })
    );
    expectSamePlayback(video, before);

    scrollSlotTo(0.9);
    expect(screen.queryByRole('button', { name: 'Go to mini player' })).toBeNull();
  });

  it('Return to page player scrolls the slot back into view', async () => {
    await playScene();
    scrollSlotTo(0.1);
    fireEvent.click(screen.getByRole('button', { name: 'Return to page player' }));
    expect(slotScrolls()).toBe(1);

    scrollSlotTo(0.8);
    expect(dock()).toBeNull();
  });

  it('Close pauses at the same position and does not dock again until the next play', async () => {
    const { video, ...before } = await playScene();
    scrollSlotTo(0.1);

    fireEvent.click(screen.getByRole('button', { name: 'Close mini player' }));
    expect(dock()).toBeNull();
    expect(media.paused.get(video)).toBe(true);
    expect(slot()).toContainElement(video);

    scrollSlotTo(0.6);
    scrollSlotTo(0.1);
    expect(dock()).toBeNull();

    await act(async () => {
      await video.play();
    });
    expect(dock()).not.toBeNull();
    expectSamePlayback(video, before);
  });

  it('docks the same player on a narrow viewport', async () => {
    Object.defineProperty(window, 'innerWidth', { value: 600, configurable: true });
    const { video, ...before } = await playScene();

    scrollSlotTo(0.1);
    expect(dock()).toContainElement(video);
    expectSamePlayback(video, before);
  });

  it('keeps a docked page session through resizing and mobile browse-away', async () => {
    const { router, video, ...before } = await playScene();
    scrollSlotTo(0.1);
    expect(dock()).not.toBeNull();

    resizeTo(390);
    expect(dock()).toContainElement(video);
    expect(slotScrolls()).toBe(0);
    expect(media.paused.get(video)).toBe(false);
    scrollSlotTo(0.9);
    expectSamePlayback(video, before);

    expect(dock()).toBeNull();
    scrollSlotTo(0.1);
    expect(dock()).not.toBeNull();
    expectSamePlayback(video, before);

    act(() => {
      video.currentTime = 44;
    });
    media.seeks.length = 0;
    await act(() => router.navigate({ to: '/performers' }));
    await screen.findByRole('heading', { name: 'performer directory page' });
    const shell = await screen.findByTestId('persistent-mini-player-shell');
    const mini = (await within(shell).findByTestId('scene-video')) as HTMLVideoElement;
    await waitFor(() => expect(mini.getAttribute('src')).toBeTruthy());
    expect(media.seeks).not.toContain(0);
    expect(media.seeks.at(-1)).toBe(44);
  });

  it('keeps the same VR projection when docking and respects an explicit flat view', async () => {
    vrScene = true;
    const { video, ...before } = await playScene();
    const surface = await screen.findByTestId('vr-projection-surface');
    scrollSlotTo(0.1);
    expect(dock()).toContainElement(surface);
    expect(surface).toHaveAttribute('data-docked', 'true');
    expect(screen.getByTestId('vidstack-player')).not.toHaveClass('vr180-flat-left-eye');
    expect(screen.queryByRole('button', { name: /VR view/ })).toBeNull();
    scrollSlotTo(1);
    expect(screen.getByTestId('vr-projection-surface')).toBe(surface);
    expect(surface).toHaveAttribute('data-docked', 'false');
    fireEvent.click(screen.getByRole('button', { name: 'Exit VR view' }));
    scrollSlotTo(0.1);
    expect(screen.queryByTestId('vr-projection-surface')).toBeNull();
    expect(screen.getByTestId('vidstack-player')).toHaveClass('vr180-flat-left-eye');
    scrollSlotTo(1);
    expect(screen.queryByTestId('vr-projection-surface')).toBeNull();
    expect(media.paused.get(video)).toBe(false);
    expectSamePlayback(video, before);
  });

  it('continues in the persistent mini player when browsing away from the dock', async () => {
    const { router, video } = await playScene();
    scrollSlotTo(0.1);
    expect(dock()).not.toBeNull();
    act(() => {
      video.currentTime = 42;
    });
    media.seeks.length = 0;

    await act(() => router.navigate({ to: '/performers' }));
    await screen.findByRole('heading', { name: 'performer directory page' });
    const shell = await screen.findByTestId('persistent-mini-player-shell');
    const mini = (await within(shell).findByTestId('scene-video')) as HTMLVideoElement;
    await waitFor(() => expect(mini.getAttribute('src')).toBeTruthy());
    // It starts where the docked page player was, not where playback began.
    expect(media.seeks).not.toContain(0);
    expect(media.seeks.at(-1)).toBe(42);
  });
});
