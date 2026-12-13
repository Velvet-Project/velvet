import React from 'react';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import Homepage from '../Homepage';

const storageState: Record<string, string> = {};
const storageMock = {
  getItem: vi.fn((key: string) => (key in storageState ? storageState[key] : null)),
  setItem: vi.fn((key: string, value: string) => {
    storageState[key] = value;
  }),
  removeItem: vi.fn((key: string) => {
    delete storageState[key];
  }),
  clear: vi.fn(() => {
    Object.keys(storageState).forEach((key) => delete storageState[key]);
  }),
};

const buildFeedItems = () =>
  Array.from({ length: 120 }, (_, index) => ({
    id: `scene-${index + 1}`,
    title: `Scene ${index + 1}`,
  }));

let triggerLoadMore: (() => void | Promise<void>) | null = null;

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
  useSessionHistory: () => ({ history: [] }),
}));

vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({
    contentCategory: 'all',
    vrFilter: 'all',
    recommendationMode: 'smart',
    thumbnailSize: 'medium',
  }),
}));

vi.mock('../../../hooks/useFavorites', () => ({
  useFavorites: () => ({ favoritePerformers: [] }),
}));

vi.mock('../../../utils/recommendationScoring', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../utils/recommendationScoring')>()),
  buildHomepageFeed: () => buildFeedItems(),
}));

vi.mock('../../../modules/homepage/hooks/useHomepageFeed', () => ({
  useHomepageFeed: () => ({
    performersData: undefined,
    newContentPool: [],
    recentContentPool: [],
    continueWatchingScenes: [],
    isLoading: false,
    sessionMode: 'local',
    loadingMore: false,
    serverExhausted: false,
    fetchMoreFromServer: vi.fn(),
  }),
}));

vi.mock('../../../modules/homepage/hooks/useHomepageRecommendations', () => ({
  useHomepageRecommendations: () => ({
    filteredHistory: [],
    recommendations: [],
    performerList: [],
    strongestPerformer: null,
  }),
}));

vi.mock('../../../modules/homepage/hooks/useHomepageFeaturedPerformer', () => ({
  useHomepageFeaturedPerformer: () => ({
    featuredPerformer: null,
    featuredPerformerHeading: '',
    performerRailScenes: [],
    performerRailIds: new Set<string>(),
  }),
}));

vi.mock('../../../hooks/useInfiniteScroll', () => ({
  useInfiniteScroll: ({ onLoadMore }: { onLoadMore: () => void | Promise<void> }) => {
    triggerLoadMore = onLoadMore;
    return { sentinelRef: vi.fn() };
  },
}));

vi.mock('../../../modules/homepage/components/HomepageContinueWatchingSection', () => ({
  default: () => null,
}));

vi.mock('../../../modules/homepage/components/HomepageRecommendationRail', () => ({
  default: () => null,
}));

vi.mock('../../../modules/homepage/components/HomepageFeed', () => ({
  default: ({ visibleFeed }: { visibleFeed: Array<{ id: string }> }) => (
    <div>
      <div data-testid="visible-feed-count">{visibleFeed.length}</div>
      <button type="button" onClick={() => void triggerLoadMore?.()}>
        Load more
      </button>
    </div>
  ),
}));

describe('Homepage back navigation state', () => {
  beforeEach(() => {
    storageMock.clear();
    vi.clearAllMocks();
    triggerLoadMore = null;

    Object.defineProperty(window, 'sessionStorage', {
      value: storageMock,
      configurable: true,
      writable: true,
    });
  });

  it('restores the revealed feed page after the homepage remounts', async () => {
    const { unmount } = render(<Homepage />);

    expect(await screen.findByTestId('visible-feed-count')).toHaveTextContent('6');

    await act(async () => {
      fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    });

    expect(await screen.findByTestId('visible-feed-count')).toHaveTextContent('12');

    unmount();
    render(<Homepage />);

    expect(await screen.findByTestId('visible-feed-count')).toHaveTextContent('12');
  });
});
