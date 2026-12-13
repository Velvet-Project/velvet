import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import Favorites from '../Favorites';
import { AppScrollSurfaceProvider } from '../../context/AppScrollSurfaceProvider';

const mockUseSessionHistory = vi.fn();
const mockUseSettings = vi.fn();
const mockUseFavorites = vi.fn();
const mockUseAccountSavedSearches = vi.fn();
const mockUseAccountClips = vi.fn();

vi.mock('../../../utils/favorites', () => ({ clearCurrentAccountFavorites: vi.fn() }));
vi.mock('../../../platform/query/savedSearchQueryOptions', () => ({
  useAccountSavedSearches: () => mockUseAccountSavedSearches(),
}));
vi.mock('../../../platform/query/clipQueryOptions', () => ({
  useAccountClips: () => mockUseAccountClips(),
}));
// The sections' suites exercise the real list rows and account operations.
vi.mock('../../../components/SavedSearchesSection', () => ({
  default: () => <h2>Saved search panel</h2>,
}));
vi.mock('../../../components/ClipsSection', () => ({
  default: () => <h2>Clip panel</h2>,
}));
vi.mock('../../../hooks/useFavorites', () => ({ useFavorites: () => mockUseFavorites() }));
vi.mock('../../../hooks/useSessionHistory', () => ({
  useSessionHistory: (includeUnavailable: boolean) => mockUseSessionHistory(includeUnavailable),
}));
vi.mock('../../context/SettingsProvider', () => ({ useSettings: () => mockUseSettings() }));
vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: null, isAuthenticated: false }),
}));
vi.mock('../../../components/SceneCard', () => ({
  default: ({ scene }: { scene: { title: string } }) => (
    <div data-testid="scene-card">{scene.title}</div>
  ),
}));
vi.mock('../../../components/PerformerAvatar', () => ({
  default: () => <div>Performer Avatar</div>,
}));
vi.mock('../../../components/StudioAvatar', () => ({ default: () => <div>Studio Avatar</div> }));

const settings = (
  thumbnailSize: 'small' | 'medium' | 'large',
  filters: Record<string, unknown> = {}
) =>
  mockUseSettings.mockReturnValue({
    personalizedSuggestionsEnabled: true,
    thumbnailSize,
    recommendationMode: 'smart',
    ...filters,
  });

const favorites = (performers: unknown[] = []) =>
  mockUseFavorites.mockReturnValue({
    scenes: [],
    favorites: { scenes: [], performers, studios: [], tags: [] },
    isLoading: false,
  });

const performer = (index: number, sceneCount = 1) => ({
  id: `performer-${index}`,
  name: `Performer ${index}`,
  addedAt: index,
  scene_count: sceneCount,
});

const favoritesQueryClient = new QueryClient();

const page = (children: React.ReactNode = <Favorites />) => (
  <QueryClientProvider client={favoritesQueryClient}>
    <TanStackRouterTestProvider renderDirect>{children}</TanStackRouterTestProvider>
  </QueryClientProvider>
);

beforeEach(() => {
  favorites();
  mockUseAccountSavedSearches.mockReturnValue({ available: false, query: {} });
  mockUseAccountClips.mockReturnValue({ available: false, query: {} });
  settings('medium');
  mockUseSessionHistory.mockReturnValue({ history: [], refreshCount: 0 });
});

describe('Favorites history tab', () => {
  const renderFavoritesPage = () =>
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/collection']}>
          <Favorites />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

  beforeEach(() => {
    const entry = (id: string, title: string, viewedAt: number, watchDuration: number) => ({
      id,
      title,
      viewedAt,
      watchDuration,
      totalDuration: 600,
      paths: { screenshot: `/${id}.jpg` },
      files: [{ duration: 600 }],
    });
    mockUseSessionHistory.mockReturnValue({
      history: [
        entry('scene-older', 'Older Scene', 1000, 90),
        entry('scene-newer', 'Newer Scene', 2000, 300),
      ],
      refreshCount: 0,
    });
  });

  afterEach(() => vi.unstubAllGlobals());

  it('shows a Collection toggle and renders saved history newest first when the catalog is down', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => Response.json({}, { status: 503 }))
    );
    renderFavoritesPage();

    await waitFor(() => {
      expect(screen.getByRole('link', { name: 'Collection' })).toBeTruthy();
    });

    fireEvent.click(screen.getByRole('link', { name: /history/i }));

    const historyCards = await screen.findAllByTestId('scene-card');
    expect(historyCards).toHaveLength(2);
    expect(historyCards[0].textContent).toBe('Newer Scene');
    expect(historyCards[1].textContent).toBe('Older Scene');
    expect(screen.getByText(/50% watched/i)).toBeTruthy();
  });

  it('uses one batch for the history page and redacts any scene omitted by the catalog', async () => {
    const fetchCatalog = vi.fn<(request: Request) => Promise<Response>>(async () =>
      Response.json({
        items: [{ requestedId: 'scene-newer', scene: { id: 'survivor', title: 'Current Scene' } }],
      })
    );
    vi.stubGlobal('fetch', fetchCatalog);
    renderFavoritesPage();
    fireEvent.click(await screen.findByRole('link', { name: /history/i }));

    expect(await screen.findByTestId('scene-card')).toHaveTextContent('Current Scene');
    const unavailable = screen.getByRole('article');
    expect(within(unavailable).getByText('Unavailable')).toBeVisible();
    expect(unavailable.querySelector('time')).toHaveAttribute(
      'datetime',
      new Date(1000).toISOString()
    );
    expect(screen.queryByText('Older Scene')).not.toBeInTheDocument();
    expect(screen.queryByText('15% watched')).not.toBeInTheDocument();
    expect(within(unavailable).queryByRole('link')).not.toBeInTheDocument();
    expect(within(unavailable).queryByRole('img')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'History 2' })).toBeVisible();
    expect(fetchCatalog).toHaveBeenCalledTimes(1);
    const url = new URL(fetchCatalog.mock.calls[0][0].url);
    expect(url.pathname).toBe('/api/v1/scenes/summaries');
    expect(url.searchParams.get('ids')?.split(',')).toEqual(['scene-newer', 'scene-older']);
  });

  it.each([12, 52])('shows all %i Core history entries after the first render', async (count) => {
    const { useSessionHistory } = await vi.importActual<
      typeof import('../../../hooks/useSessionHistory')
    >('../../../hooks/useSessionHistory');
    const { hydrateViewingHistory } = await import('../../../modules/user-data/viewingHistory');
    const { observeOfflineAccount } = await import('../../../modules/user-data/accountState');
    const { accountSubject } = await import('../../../platform/query/accountSubject');
    const user = { id: `history-${count}` };
    const { accountStorageKey, forgetAccountDigest, resolveAccountDigest } =
      await import('../../../modules/user-data/accountBuckets');
    const { inUserDataHome, resetUserDataHome } =
      await import('../../../modules/user-data/userDataHome');
    const { listEntityFavorites } = await import('../../../platform/velvet/accountCollectionsSdk');
    const { queryClient } = await import('../../../platform/query/client');

    const items = Array.from({ length: count }, (_, index) => ({
      sceneId: `scene-${String(index).padStart(2, '0')}`,
      viewedAt: new Date(1_700_000_000_000 + index * 1000).toISOString(),
      title: `Saved scene ${index}`,
      watchedSeconds: 100,
      durationSeconds: 100,
      playCount: 1,
    }));
    const summaryBatches: string[][] = [];
    const historyResponse = Promise.withResolvers<Response>();
    const historyRequested = vi.fn();
    vi.stubGlobal('fetch', async (request: Request | string) => {
      if (request === '/auth/user') {
        return Response.json({ authenticated: true, user });
      }
      const url = new URL((request as Request).url);
      switch (url.pathname) {
        case '/api/v1/system/info':
          return Response.json({ userData: { available: true } });
        case '/api/v1/history':
          expect(url.searchParams.get('includeUnavailable')).toBe('true');
          historyRequested();
          return (await historyResponse.promise).clone();
        case '/api/v1/favorites/performers':
          return Response.json({ error: { code: 'command_forbidden' } }, { status: 403 });
        case '/api/v1/scenes/summaries': {
          const ids = url.searchParams.get('ids')?.split(',') ?? [];
          summaryBatches.push(ids);
          return Response.json({
            items: ids.map((id) => ({ requestedId: id, scene: { id, title: `Current ${id}` } })),
          });
        }
        default:
          throw new Error(`Unexpected request: ${url.pathname}`);
      }
    });

    resetUserDataHome();
    observeOfflineAccount(accountSubject(user));
    const digest = await resolveAccountDigest();
    const storageKey = accountStorageKey('stash.userData.viewingHistory.v1', digest);
    const stale = {
      id: 'stale-scene',
      sceneId: 'stale-scene',
      viewedAt: 1_600_000_000,
      title: 'Stale browser scene',
    };
    localStorage.setItem(
      storageKey,
      JSON.stringify({ [stale.id]: { versionKey: '1', data: stale } })
    );
    mockUseSessionHistory.mockImplementation(useSessionHistory);

    try {
      renderFavoritesPage();
      const tab = await screen.findByRole('link', { name: /^History/ });
      fireEvent.click(tab);
      const initiallyEmpty = screen.queryByRole('link', { name: 'History 0' }) === tab;

      const hydration = hydrateViewingHistory();
      await waitFor(() => expect(historyRequested).toHaveBeenCalled());
      // Another collection's browser fallback can finish while the history response is in flight.
      await inUserDataHome(
        () => listEntityFavorites('performers'),
        () => []
      );
      await act(async () => {
        historyResponse.resolve(Response.json({ items }));
        await hydration;
      });

      await waitFor(() => expect(tab).toHaveAccessibleName(`History ${count}`));
      const cards = await screen.findAllByTestId('scene-card');
      expect(cards).toHaveLength(Math.min(count, 30));
      expect(cards[0]).toHaveTextContent(`Current ${items.at(-1)?.sceneId}`);
      expect(initiallyEmpty).toBe(true);
      expect(summaryBatches.map((batch) => batch.length)).toEqual(count > 50 ? [50, 2] : [12]);
      expect(summaryBatches.flat()).toEqual(items.map(({ sceneId }) => sceneId));
      expect(historyRequested).toHaveBeenCalledTimes(1);
      expect(localStorage.getItem(storageKey)).toContain(stale.id);
    } finally {
      historyResponse.resolve(Response.json({ items }));
      localStorage.removeItem(storageKey);
      observeOfflineAccount(null);
      forgetAccountDigest();
      resetUserDataHome();
      queryClient.clear();
    }
  });

  it.each([0, 16])('hides rejected events (%i visible)', async (visibleCount) => {
    const tags = [{ id: 'gay', name: 'Gay' }];
    const blocked = { id: 'blocked', name: 'Blocked performer' };
    const blockedStudio = { id: 'studio', name: 'Blocked studio' };
    const blockedTag = { id: 'tag', name: 'Blocked tag' };
    settings('large', {
      contentCategory: 'gay',
      vrFilter: 'vr-only',
      excludedEntities: {
        scenes: [{ id: 'blocked-scene', name: 'Blocked scene' }],
        performers: [blocked],
        studios: [blockedStudio],
        tags: [blockedTag],
      },
    });
    const noLongerVisible = [
      { id: 'category', tags: [{ id: 'straight', name: 'Straight' }], isVr: true },
      { id: 'flat', tags, isVr: false },
      { id: 'blocked-performer', tags, isVr: true, performers: [blocked] },
      { id: 'blocked-studio', tags, isVr: true, studios: [blockedStudio] },
      { id: 'blocked-tag', tags: [...tags, blockedTag], isVr: true },
      { id: 'blocked-scene', tags, isVr: true },
    ];
    const visible = Array.from({ length: visibleCount }, (_, index) => ({
      id: `visible-${index}`,
      tags,
      isVr: true,
    }));
    const scenes = [...visible, ...noLongerVisible];
    mockUseSessionHistory.mockReturnValue({
      history: scenes.map(({ id }, index) => ({
        id,
        title: 'Saved scene ' + id,
        tags,
        viewedAt: index + 1,
      })),
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        Response.json({
          items: scenes.map((scene) => ({
            requestedId: scene.id,
            scene: { ...scene, title: 'Current scene ' + scene.id },
          })),
        })
      )
    );
    const { container } = renderFavoritesPage();
    const historyTab = await screen.findByRole('link', { name: /^History/ });
    fireEvent.click(historyTab);

    if (visibleCount === 0) {
      await screen.findByText('No viewing history yet');
    } else {
      const cards = await screen.findAllByTestId('scene-card');
      expect(cards).toHaveLength(visibleCount);
      expect(cards.at(-1)).toHaveTextContent('Current scene visible-0');
    }
    expect(historyTab).toHaveAccessibleName(`History ${visibleCount}`);
    expect(screen.getByText(/Page 1 of 1/)).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Next →' })).not.toBeInTheDocument();
    expect(screen.queryByText('Unavailable')).not.toBeInTheDocument();
    expect(container.querySelector('time')).toBeNull();
  });

  it.each(['Scenes', 'Performers', 'Studios', 'Tags'])(
    'says the empty %s tab in one complete sentence',
    async (tab) => {
      vi.stubGlobal(
        'fetch',
        vi.fn(async () => Response.json({}, { status: 503 }))
      );
      renderFavoritesPage();

      fireEvent.click(await screen.findByRole('link', { name: new RegExp(`^${tab}`) }));

      const kind = tab.toLowerCase();
      expect(await screen.findByText(`No ${kind} saved yet`)).toBeVisible();
      expect(
        screen.getByText(`Save ${kind} while browsing and they will appear here.`)
      ).toBeTruthy();
      expect(screen.getByText(`Viewing: ${tab}`)).toBeTruthy();
    }
  );
});

it('opens a collection deep link and lets users switch between counted panels', async () => {
  mockUseAccountSavedSearches.mockReturnValue({ available: true, query: { data: [{}] } });
  mockUseAccountClips.mockReturnValue({ available: true, query: { data: [] } });
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TanStackRouterTestProvider initialEntries={['/collection?tab=saved-searches']}>
        <Favorites />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );

  const nav = await screen.findByRole('navigation', { name: 'Collection', exact: true });
  const saved = within(nav).getByRole('link', { name: /^Saved searches\s*1$/ });
  const clips = within(nav).getByRole('link', { name: /^Saved moments\s*0$/ });
  expect(saved).toHaveAttribute('href', '/collection?tab=saved-searches');
  expect(saved).toHaveAttribute('aria-current', 'page');
  expect(clips).toHaveAttribute('href', '/collection?tab=clips');
  expect(await screen.findByRole('heading', { name: 'Saved search panel' })).toBeVisible();
  expect(screen.queryByRole('heading', { name: 'Clip panel' })).toBeNull();

  fireEvent.click(clips);
  expect(await screen.findByRole('heading', { name: 'Clip panel' })).toBeVisible();
  expect(clips).toHaveAttribute('aria-current', 'page');
  expect(screen.queryByRole('heading', { name: 'Saved search panel' })).toBeNull();
});

it.each([
  ['ltr', 280, 60],
  ['rtl', 40, -60],
])(
  'brings a clipped Collection tab into view in %s using the physical delta',
  async (dir, x, delta) => {
    const root = document.documentElement;
    const originalDirection = root.dir;
    root.dir = dir;
    try {
      render(
        <QueryClientProvider client={new QueryClient()}>
          <TanStackRouterTestProvider initialEntries={['/collection']}>
            <Favorites />
          </TanStackRouterTestProvider>
        </QueryClientProvider>
      );
      const nav = await screen.findByRole('navigation', { name: 'Collection', exact: true });
      const tab = within(nav).getByRole('link', { name: /^History/ });
      const strip = tab.parentElement!;
      Object.defineProperties(strip, {
        clientWidth: { value: 200 },
        scrollWidth: { value: 600 },
      });
      const scrollBy = vi.fn();
      strip.scrollBy = scrollBy;
      vi.spyOn(strip, 'getBoundingClientRect').mockReturnValue(new DOMRect(100, 0, 200, 40));
      vi.spyOn(tab, 'getBoundingClientRect').mockReturnValue(new DOMRect(x, 0, 80, 40));

      fireEvent.click(tab);
      await waitFor(() => expect(scrollBy).toHaveBeenCalledWith({ left: delta }));
    } finally {
      root.dir = originalDirection;
    }
  }
);

describe('Favorites performer grid sizing', () => {
  it('changes performer grid density when thumbnail size changes', async () => {
    favorites([performer(1, 3)]);
    settings('small');
    const { rerender } = render(page());

    for (const [size, columns] of [
      ['small', 'lg:grid-cols-6'],
      ['medium', 'lg:grid-cols-5'],
      ['large', 'lg:grid-cols-4'],
    ] as const) {
      settings(size);
      rerender(page());
      await waitFor(() => {
        expect(screen.getByTestId('performer-grid').className).toContain(columns);
      });
    }
  });

  it('scrolls the app scroll surface back to the top when paging', async () => {
    favorites(Array.from({ length: 30 }, (_, index) => performer(index)));
    settings('large');
    const scrollSurface = document.createElement('main');
    scrollSurface.scrollTop = 900;

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider initialEntries={['/collection']}>
          <AppScrollSurfaceProvider scrollElement={scrollSurface}>
            <Favorites />
          </AppScrollSurfaceProvider>
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    fireEvent.click(await screen.findByRole('link', { name: /Performers/ }));
    fireEvent.click(await screen.findByRole('button', { name: 'Next' }));

    expect(scrollSurface.scrollTop).toBe(0);
  });
});
