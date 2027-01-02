import React from 'react';
import { act, fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import Homepage from '../Homepage';
import type { ContentFilter, VRFilter } from '../../../types/filters';
import {
  DEFAULT_EXCLUDED_ENTITIES,
  type ExcludedEntities,
} from '../../../platform/settings/entityExclusions';
import type { ViewingHistory } from '../../../utils/recommendations';

let feedState: Record<string, unknown> = {};
let recommendationMode = 'smart';
let contentCategory: ContentFilter = 'all';
let vrFilter: VRFilter = 'all';
const useEmptyHistory = (): { history: ViewingHistory[] } => ({ history: [] });
let useHistory = useEmptyHistory;
let excludedEntities: ExcludedEntities;

const baseFeedState = () => ({
  performersData: undefined,
  candidateSeed: 'test',
  newContentPool: Array.from({ length: 8 }, (_, index) => ({
    id: 'old-' + index,
    title: 'Old ' + index,
    recommendationSources: ['random'],
  })),
  recentContentPool: [],
  continueWatchingScenes: [],
  continueWatchingPending: false,
  userDataUnavailable: false,
  isAdmin: false,
  isLoading: false,
  librariesError: false,
  noLibraries: false,
  retryLibraries: vi.fn(),
  sessionMode: 'local',
});

vi.mock('../../../modules/recommendations/useRecommendationFeedback', () => ({
  useRecommendationFeedback: () => ({
    items: [],
    enabled: false,
    error: false,
    undo: null,
    update: vi.fn(),
  }),
}));
vi.mock('../../../modules/recommendations/useRecommendationExposure', () => ({
  useRecommendationExposure: () => ({ ref: { current: null }, seen: {} }),
}));
vi.mock('../../../hooks/useSessionHistory', () => ({
  useSessionHistory: () => useHistory(),
}));
vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({
    contentCategory,
    vrFilter,
    recommendationMode,
    excludedEntities,
    thumbnailSize: 'medium',
  }),
}));
vi.mock('../../../hooks/useFavorites', () => ({
  useFavorites: () => ({ favoritePerformers: [] }),
}));
vi.mock('../../../modules/homepage/hooks/useHomepageFeed', () => ({
  useHomepageFeed: () => feedState,
}));
vi.mock('../../../modules/homepage/hooks/useHomepageFeaturedPerformer', () => ({
  useHomepageFeaturedPerformer: () => ({
    featuredPerformer: null,
    featuredPerformerHeading: '',
    performerRailScenes: [],
    performerRailIds: new Set<string>(),
  }),
}));
vi.mock('../../../modules/homepage/components/VerticalShelf', () => ({
  default: () => <h2>Verticals</h2>,
}));
vi.mock('../../../modules/homepage/components/HomepageRecommendationRail', () => ({
  default: ({
    performerList,
    children,
  }: {
    performerList: unknown[];
    children: React.ReactNode;
  }) => (
    <>
      {performerList.length > 0 && <h2>Ready performers</h2>}
      {children}
    </>
  ),
}));
vi.mock('../../../components/SceneCard', () => ({
  default: ({ scene }: { scene: { id: string; title: string } }) => (
    <a href={`/scene/${scene.id}`}>{scene.title}</a>
  ),
}));

const continueSkeleton = () => screen.queryByTestId('continue-watching-skeleton');

describe('Homepage loading states', () => {
  beforeEach(() => {
    feedState = baseFeedState();
    recommendationMode = 'smart';
    contentCategory = 'all';
    vrFilter = 'all';
    useHistory = useEmptyHistory;
    excludedEntities = DEFAULT_EXCLUDED_ENTITIES;
    sessionStorage.clear();
  });

  afterEach(() => vi.unstubAllGlobals());

  it('keeps loading local to the feed instead of covering the page', async () => {
    feedState = { ...baseFeedState(), isLoading: true };
    const { container } = render(<Homepage />);

    expect(container.querySelector('.fixed')).toBeNull();
    expect(screen.queryByText('Updating content...')).toBeNull();
    expect(screen.getByTestId('homepage-feed-skeleton')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: /Old/ })).toBeNull();
    await act(async () => {});
  });

  it('keeps new titles out of reach until the initial recommendation inputs settle', async () => {
    feedState = { ...baseFeedState(), discoveryPending: true };
    const { rerender } = render(<Homepage />);
    expect(screen.getByTestId('homepage-feed-skeleton')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Old 0' })).toBeNull();
    feedState = baseFeedState();
    rerender(<Homepage />);
    expect(await screen.findByRole('link', { name: 'Old 0' })).toBeInTheDocument();
  });

  it('shows performers without waiting for the scene catalog', async () => {
    feedState = {
      ...baseFeedState(),
      isLoading: true,
      performersData: {
        findPerformers: { performers: [{ id: 'p', name: 'Artist', sceneCount: 1 }] },
      },
    };
    render(<Homepage />);
    expect(await screen.findByText('Ready performers')).toBeInTheDocument();
    expect(screen.getByTestId('homepage-feed-skeleton')).toBeInTheDocument();
  });
  it('shows scenes without waiting for the performer directory', async () => {
    feedState = { ...baseFeedState(), performersPending: true };
    render(<Homepage />);
    expect(await screen.findByRole('link', { name: 'Old 0' })).toBeInTheDocument();
  });

  it.each(['film', 'scene'] as const)(
    'shows a ready %s rail while the other catalog loads',
    async (contentType) => {
      const { TanStackRouterTestProvider } =
        await import('../../../test/TanStackRouterTestProvider');
      feedState = {
        ...baseFeedState(),
        libraryId: 'library',
        filmsPending: contentType === 'scene',
        scenesPending: contentType === 'film',
        newContentPool: [{ id: 'ready', title: 'Ready title', contentType }],
      };
      render(
        <TanStackRouterTestProvider renderDirect>
          <Homepage />
        </TanStackRouterTestProvider>
      );
      expect(await screen.findByRole('link', { name: 'Ready title' })).toBeInTheDocument();
      // The main feed also reserves space below the title rails.
      const [missing] = screen.getAllByTestId('homepage-feed-skeleton');
      const ready = screen.getByRole('link', { name: 'Ready title' });
      expect(
        Boolean(ready.compareDocumentPosition(missing) & Node.DOCUMENT_POSITION_FOLLOWING)
      ).toBe(contentType === 'scene');
    }
  );

  it.each([true, false])(
    'orders available recommendations, verticals and recent titles with history=%s',
    async (personalized) => {
      const { TanStackRouterTestProvider } =
        await import('../../../test/TanStackRouterTestProvider');
      vi.stubGlobal('IntersectionObserver', undefined);
      if (personalized) {
        useHistory = () => ({ history: [{ id: 'seen', title: 'Seen', viewedAt: Date.now() }] });
      }
      feedState = {
        ...baseFeedState(),
        libraryId: 'library',
        continueWatchingScenes: personalized ? [{ id: '0', title: 'Title 0' }] : [],
        performersData: personalized
          ? { findPerformers: { performers: [{ id: 'p', name: 'Artist', sceneCount: 1 }] } }
          : undefined,
        newContentPool: Array.from({ length: 40 }, (_, i) => ({
          id: String(i),
          title: 'Title ' + i,
          contentType: i % 2 ? 'scene' : 'film',
          rating: 5,
        })),
      };
      render(
        <TanStackRouterTestProvider renderDirect>
          <Homepage />
        </TanStackRouterTestProvider>
      );
      await screen.findByRole('heading', { name: 'Verticals' });
      const order = personalized
        ? [
            'Continue watching',
            'Ready performers',
            'Recommended Scenes',
            'Verticals',
            'Recommended Films',
            'New Scenes',
            'New Films',
          ]
        : ['Verticals', 'New Scenes', 'New Films'];
      expect(
        screen
          .getAllByRole('heading')
          .slice(0, order.length)
          .map((h) => h.textContent)
      ).toEqual(order);
      const links = screen.getAllByRole('link', { name: /^Title / });
      expect(new Set(links.map((link) => link.textContent)).size).toBe(links.length);
    }
  );

  it('shows the feed once the active result arrives', async () => {
    render(<Homepage />);

    expect(await screen.findByRole('link', { name: 'Old 0' })).toBeInTheDocument();
    expect(screen.queryByTestId('homepage-feed-skeleton')).toBeNull();
  });

  it('shows a library failure with a retry on the home feed', async () => {
    const retryLibraries = vi.fn();
    feedState = { ...baseFeedState(), librariesError: true, retryLibraries };
    render(<Homepage />);

    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(retryLibraries).toHaveBeenCalledTimes(1);
    expect(screen.queryByText('Nothing matches your current filters')).toBeNull();
    await act(async () => {});
  });

  it('reserves the Continue Watching space while its data is still expected', async () => {
    feedState = { ...baseFeedState(), continueWatchingPending: true };
    render(<Homepage />);

    expect(continueSkeleton()).toBeInTheDocument();
    await act(async () => {});
    expect(continueSkeleton()).toBeInTheDocument();
  });

  it.each([
    ['Ghost mode', { sessionMode: 'ghost' }, 'smart'],
    ['personalization off', {}, 'off'],
    ['user data unavailable', { userDataUnavailable: true }, 'smart'],
  ])('reserves no Continue Watching space in %s', async (_label, overrides, mode) => {
    recommendationMode = mode;
    feedState = { ...baseFeedState(), continueWatchingPending: true, ...overrides };
    render(<Homepage />);

    expect(continueSkeleton()).toBeNull();
    await act(async () => {});
    expect(continueSkeleton()).toBeNull();
  });

  it('collapses the reserved space when the rail turns out empty', async () => {
    feedState = { ...baseFeedState(), continueWatchingPending: true };
    const { rerender } = render(<Homepage />);
    expect(continueSkeleton()).toBeInTheDocument();

    feedState = { ...baseFeedState(), continueWatchingPending: false };
    rerender(<Homepage />);
    await act(async () => {});
    expect(continueSkeleton()).toBeNull();
  });

  it('shows Continue Watching without waiting for the lazy recommendation rail', async () => {
    feedState = {
      ...baseFeedState(),
      continueWatchingScenes: [{ id: 'scene-1', title: 'Resume me' }],
    };
    // Start with an unloaded recommendation chunk.
    vi.resetModules();
    const { default: FreshHomepage } = await import('../Homepage');
    const { TanStackRouterTestProvider } = await import('../../../test/TanStackRouterTestProvider');
    render(
      <TanStackRouterTestProvider renderDirect>
        <FreshHomepage />
      </TanStackRouterTestProvider>
    );

    expect(screen.getByRole('region', { name: 'Continue watching' })).toBeInTheDocument();
    await act(async () => {});
    expect(continueSkeleton()).toBeNull();
  });

  it.each([12, 52])(
    'hydrates %i Core entries before filtering and limiting Watch again',
    async (count) => {
      const { TanStackRouterTestProvider } =
        await import('../../../test/TanStackRouterTestProvider');
      const { useSessionHistory } = await vi.importActual<
        typeof import('../../../hooks/useSessionHistory')
      >('../../../hooks/useSessionHistory');
      const { observeOfflineAccount } = await import('../../../modules/user-data/accountState');
      const { accountSubject } = await import('../../../platform/query/accountSubject');
      const user = { id: `watch-again-${count}` };
      const { forgetAccountDigest, resolveAccountDigest } =
        await import('../../../modules/user-data/accountBuckets');
      const { queryClient } = await import('../../../platform/query/client');
      contentCategory = 'gay';
      vrFilter = 'vr-only';
      const gay = { id: 'gay', name: 'Gay' };
      const straight = { id: 'straight', name: 'Straight' };
      const blocked = { id: 'blocked', name: 'Blocked' };
      const entries = Array.from({ length: count }, (_, index) => ({
        sceneId: `scene-${index}`,
        title: `Saved scene ${index}`,
        viewedAt: new Date(1_700_000_000_000 + index * 1000).toISOString(),
        watchedSeconds: index === 51 ? 95 : 100,
        durationSeconds: 100,
        tags: [straight],
      }));
      excludedEntities = {
        scenes: [{ ...blocked, id: 'scene-50' }],
        performers: [blocked],
        studios: [blocked],
        tags: [blocked],
      };
      feedState = {
        ...baseFeedState(),
        continueWatchingScenes: [{ id: 'scene-49', title: 'Resume banner' }],
      };

      const summaryBatches: string[][] = [];
      vi.stubGlobal('fetch', async (request: Request | string) => {
        if (request === '/auth/user') {
          return Response.json({ authenticated: true, user });
        }
        const url = new URL((request as Request).url);
        if (url.pathname === '/api/v1/system/info')
          return Response.json({ userData: { available: true } });
        if (url.pathname === '/api/v1/history') return Response.json({ items: entries });
        expect(url.pathname).toBe('/api/v1/scenes/summaries');
        const ids = url.searchParams.get('ids')?.split(',') ?? [];
        summaryBatches.push(ids);
        return Response.json({
          items: entries
            .filter(({ sceneId }) => ids.includes(sceneId))
            .map(({ sceneId: id }) => ({
              requestedId: id,
              scene: {
                id: id === 'scene-46' ? 'scene-49' : id,
                title: `Current ${id}`,
                tags: id === 'scene-44' ? [straight] : id === 'scene-45' ? [gay, blocked] : [gay],
                isVr: id !== 'scene-43',
                performers: id === 'scene-48' ? [blocked] : [],
                studios: id === 'scene-47' ? [blocked] : [],
              },
            })),
        });
      });
      observeOfflineAccount(accountSubject(user));
      await resolveAccountDigest();
      useHistory = useSessionHistory;
      const client = new QueryClient();
      const page = () => (
        <QueryClientProvider client={client}>
          <TanStackRouterTestProvider renderDirect>
            <Homepage />
          </TanStackRouterTestProvider>
        </QueryClientProvider>
      );
      try {
        const { rerender } = render(page());
        const rail = await screen.findByRole('region', { name: 'Watch again' });
        expect(
          within(rail)
            .getAllByRole('link', { name: /Current scene-/ })
            .map((link) => link.textContent)
        ).toEqual(
          Array.from(
            { length: Math.min(count, 20) },
            (_, index) => `Current scene-${(count === 12 ? 11 : 42) - index}`
          )
        );
        expect(summaryBatches.map((batch) => batch.length)).toEqual([Math.min(count, 50)]);
        expect(summaryBatches.flat()).toEqual(
          entries
            .slice(0, 51)
            .map(({ sceneId }) => sceneId)
            .filter((id) => id !== 'scene-49')
            .sort()
        );

        recommendationMode = 'off';
        rerender(page());
        expect(screen.queryByRole('region', { name: 'Watch again' })).not.toBeInTheDocument();
        expect(screen.queryByRole('region', { name: 'Continue watching' })).not.toBeInTheDocument();
      } finally {
        observeOfflineAccount(null);
        forgetAccountDigest();
        queryClient.clear();
      }
    }
  );
});
