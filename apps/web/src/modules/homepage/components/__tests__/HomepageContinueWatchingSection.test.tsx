import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';

import HomepageContinueWatchingSection from '../HomepageContinueWatchingSection';
import type { SceneWithPlaybackProgress } from '../../homeFeed';
import { observeOfflineAccount } from '../../../user-data/accountState';
import { useSessionHistory } from '../../../../hooks/useSessionHistory';
import { queryClient } from '../../../../platform/query/client';
import {
  reportPlaybackStarted,
  savePlaybackProgress,
} from '../../../playback/playbackProgressReporting';
import { clearViewingHistory } from '../../../user-data/viewingHistory';
import { DEFAULT_EXCLUDED_ENTITIES } from '../../../../platform/settings/entityExclusions';
import { TanStackRouterTestProvider } from '../../../../test/TanStackRouterTestProvider';

const resume = (index: number): SceneWithPlaybackProgress => ({
  id: `resume-${index}`,
  title: `Resume scene ${index}`,
  _playbackProgress: {
    sceneId: `resume-${index}`,
    positionSeconds: 42,
    durationSeconds: 100,
    completed: false,
    updatedAt: 1000 - index,
  },
});

vi.mock('../../../../app/context/SceneCardProgressProvider', () => ({
  useSceneCardProgress: (id: string) =>
    id === 'resume-1' ? resume(1)._playbackProgress : undefined,
}));

vi.mock('../../../../components/SceneCardPreview', () => ({
  useSceneCardPreview: () => ({ interactions: {}, preview: null }),
}));

const renderRails = (
  props: Partial<React.ComponentProps<typeof HomepageContinueWatchingSection>>
) =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TanStackRouterTestProvider renderDirect>
        <HomepageContinueWatchingSection
          recommendationMode="local"
          sessionMode="local"
          continueWatchingScenes={[]}
          {...props}
        />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );

describe('HomepageContinueWatchingSection', () => {
  it('keeps films and scenes together in resume order with landscape artwork', () => {
    renderRails({ continueWatchingScenes: [{ ...resume(1), contentType: 'film' }, resume(2)] });
    const rail = screen.getByRole('region', { name: 'Continue watching' });
    expect(Array.from(rail.querySelectorAll('article'), (el) => el.dataset.sceneId)).toEqual([
      'resume-1',
      'resume-2',
    ]);
    expect(rail.querySelector('a[href*="/film/resume-1"]')).toBeTruthy();
    expect(rail.querySelectorAll('.aspect-video')).toHaveLength(2);
    expect(rail.querySelectorAll('article .min-h-24')).toHaveLength(2);
  });
  it('tells viewers their favorites and history stay on this device, without setup details', async () => {
    render(
      <HomepageContinueWatchingSection
        recommendationMode="smart"
        sessionMode="local"
        continueWatchingScenes={[]}
        userDataUnavailable
      />
    );

    const status = await screen.findByRole('status');
    expect(status).toHaveTextContent('Favorites and history are stored locally on your device.');
    expect(status).not.toHaveTextContent(/plugin/i);
    expect(screen.queryByRole('link')).toBeNull();
  });
  it('tells administrators to install the user-data plugin, with a Plugins link', async () => {
    render(
      <HomepageContinueWatchingSection
        recommendationMode="smart"
        sessionMode="local"
        continueWatchingScenes={[]}
        userDataUnavailable
        isAdmin
      />
    );
    expect(await screen.findByRole('link', { name: 'Admin → Plugins' })).toHaveAttribute(
      'href',
      '/admin#plugins'
    );
    const status = screen.getByRole('status');
    expect(status).toHaveTextContent(
      'Continue watching and favorites are not synced to the server.'
    );
    expect(status).not.toHaveTextContent('stored locally on your device');
  });

  it('stays silent when rails are simply empty or personalization is off', () => {
    const { rerender } = render(
      <HomepageContinueWatchingSection
        recommendationMode="smart"
        sessionMode="local"
        continueWatchingScenes={[]}
      />
    );
    expect(screen.queryByRole('status')).toBeNull();

    rerender(
      <HomepageContinueWatchingSection
        recommendationMode="off"
        sessionMode="local"
        continueWatchingScenes={[]}
        userDataUnavailable
      />
    );
    expect(screen.queryByRole('status')).toBeNull();
  });

  it('shows 20 continue scenes in the row, with shared progress and a History link', () => {
    renderRails({
      continueWatchingScenes: Array.from({ length: 22 }, (_, index) => resume(index)),
    });

    const rail = screen.getByRole('region', { name: 'Continue watching' });
    const cards = within(rail).getAllByRole('link', { name: /^Open Resume scene/ });
    expect(cards.map((card) => card.getAttribute('href'))).toEqual(
      Array.from({ length: 20 }, (_, index) => `/scene/resume-${index}`)
    );
    expect(cards[1]).toHaveAccessibleDescription(/42% watched/i);
    expect(within(rail as HTMLElement).getByRole('link', { name: /view all/i })).toHaveAttribute(
      'href',
      '/collection?tab=history'
    );
  });

  it.each([
    ['ltr', 1],
    ['rtl', -1],
  ])('scrolls toward later cards from inline start in %s', (direction, sign) => {
    const root = document.documentElement;
    const originalDirection = root.dir;
    root.dir = direction;
    try {
      renderRails({ continueWatchingScenes: [0, 1, 2, 3, 4].map(resume) });
      const rail = screen.getByRole('region', { name: 'Continue watching' });
      const scrollport = within(rail)
        .getByRole('link', { name: 'Open Resume scene 1' })
        .closest<HTMLElement>('.snap-x')!;
      Object.defineProperties(scrollport, {
        clientWidth: { value: 300 },
        scrollWidth: { value: 900 },
      });
      const scrollBy = vi.fn();
      scrollport.scrollBy = scrollBy;
      fireEvent.scroll(scrollport);

      const next = within(rail).getByRole('button', { name: 'Next' });
      expect(within(rail).queryByRole('button', { name: 'Previous' })).toBeNull();
      expect(next).toHaveClass('end-1');

      expect(next.querySelector('svg')).toHaveClass('rtl:-scale-x-100');

      fireEvent.click(next);
      expect(scrollBy).toHaveBeenLastCalledWith({ left: sign * 300 });

      scrollport.scrollLeft = sign * 600;
      fireEvent.scroll(scrollport);
      expect(within(rail).queryByRole('button', { name: 'Next' })).toBeNull();
      const previous = within(rail).getByRole('button', { name: 'Previous' });
      expect(previous).toHaveClass('start-1');
      fireEvent.click(previous);
      expect(scrollBy).toHaveBeenLastCalledWith({ left: -sign * 300 });
    } finally {
      root.dir = originalDirection;
    }
  });

  it('shows the Continue row when one scene is in progress', () => {
    renderRails({ continueWatchingScenes: [resume(0)] });
    const rail = screen.getByRole('region', { name: 'Continue watching' });
    expect(within(rail).getByRole('link', { name: 'Open Resume scene 0' })).toBeInTheDocument();
  });

  it('shows synced history only when the furthest position has under five seconds left', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => Response.json({}, { status: 503 }))
    );
    renderRails({
      historyStoredOnCore: true,
      personalHistory: [
        { id: 'unknown', title: 'Unknown length', viewedAt: 3, watchDuration: 100 },
        {
          id: 'unfinished',
          title: 'Five seconds left',
          viewedAt: 2,
          watchDuration: 95,
          totalDuration: 100,
        },
        {
          id: 'finished',
          title: 'Under five seconds left',
          viewedAt: 1,
          watchDuration: 95.5,
          totalDuration: 100,
        },
      ],
    });
    const rail = await screen.findByRole('region', { name: 'Watch again' });
    expect(
      within(rail)
        .getAllByRole('link', { name: /^Open / })
        .map((link) => link.getAttribute('aria-label'))
    ).toEqual(['Open Under five seconds left']);
  });
});

const historyEntry = (id: string, title: string) => ({
  id,
  title,
  viewedAt: 1000,
  watchDuration: 95,
  totalDuration: 100,
  performers: [{ id: 'retired', name: 'Retired Performer' }],
  paths: { screenshot: '/api/v1/libraries/main/generated-assets/old/content' },
});

afterEach(() => vi.unstubAllGlobals());

it('hydrates Watch again in one catalog request, follows merges, and omits missing scenes', async () => {
  const cover = '/api/v1/libraries/archive/generated-assets/current/content';
  const fetchCatalog = vi.fn<(request: Request) => Promise<Response>>(async () =>
    Response.json({
      items: [
        {
          requestedId: 'merged',
          scene: {
            id: 'survivor',
            libraryId: 'archive',
            title: 'Current Scene',
            performers: [{ id: 'current', name: 'Current Performer' }],
            studios: [],
            tags: [],
            durationMs: 100000,
            artworkState: 'ready',
            artworkUrl: cover,
            width: 3840,
            height: 2160,
          },
        },
      ],
    })
  );
  vi.stubGlobal('fetch', fetchCatalog);

  renderRails({
    personalHistory: [historyEntry('merged', 'Old Scene'), historyEntry('removed', 'Gone Scene')],
  });

  const card = await screen.findByRole('link', { name: 'Open Current Scene' });
  expect(card).toHaveAttribute('href', '/scene/survivor');
  expect(within(card).getByRole('img')).toHaveAttribute('src', cover);
  expect(screen.getByRole('link', { name: 'Current Performer' })).toBeInTheDocument();
  expect(screen.queryByText('Retired Performer')).not.toBeInTheDocument();
  expect(screen.queryByText('Gone Scene')).not.toBeInTheDocument();
  expect(fetchCatalog).toHaveBeenCalledTimes(1);
  const url = new URL(fetchCatalog.mock.calls[0][0].url);
  expect(url.pathname).toBe('/api/v1/scenes/summaries');
  expect(url.searchParams.get('ids')?.split(',').sort()).toEqual(['merged', 'removed']);
});

it('keeps the next eligible Watch again card when a current performer is blocked', async () => {
  const blocked = { id: 'blocked-performer', name: 'Blocked performer' };
  const entries = Array.from({ length: 21 }, (_, index) => ({
    ...historyEntry(`watched-${index}`, `Watched scene ${index}`),
    viewedAt: 1000 - index,
  }));
  vi.stubGlobal(
    'fetch',
    vi.fn(async () =>
      Response.json({
        items: entries.map(({ id, title }, index) => ({
          requestedId: id,
          scene: { id, title, performers: index === 0 ? [blocked] : [] },
        })),
      })
    )
  );
  const props = {
    personalHistory: entries,
    excludedEntities: { ...DEFAULT_EXCLUDED_ENTITIES, performers: [blocked] },
  };
  renderRails(props);

  const rail = await screen.findByRole('region', { name: 'Watch again' });
  expect(
    within(rail).queryByRole('link', { name: 'Open Watched scene 0' })
  ).not.toBeInTheDocument();
  expect(within(rail).getByRole('link', { name: 'Open Watched scene 20' })).toBeInTheDocument();
});

it('falls back to the saved card after a failed read and replaces its dead cover', async () => {
  const fetchCatalog = vi.fn(async () => Response.json({}, { status: 503 }));
  vi.stubGlobal('fetch', fetchCatalog);
  renderRails({ personalHistory: [historyEntry('offline', 'Saved Scene')] });

  const image = await screen.findByRole('img', { name: 'Saved Scene cover' });
  expect(screen.getByRole('link', { name: 'Retired Performer' })).toBeInTheDocument();
  fireEvent.error(image);
  expect(screen.queryByRole('img', { name: 'Saved Scene cover' })).not.toBeInTheDocument();
  expect(screen.getByRole('link', { name: 'Open Saved Scene' })).toBeInTheDocument();
  expect(fetchCatalog).toHaveBeenCalledTimes(1);
});

it('leaves an entirely filtered Watch again window hidden during playback and fetches once on return', async () => {
  const blocked = { id: 'blocked-performer', name: 'Blocked performer' };
  const sceneId = 'filtered-scene';
  const batches: string[] = [];
  vi.stubGlobal('fetch', async (request: Request) => {
    const url = new URL(request.url);
    if (url.pathname !== '/api/v1/scenes/summaries') return Response.json({});
    batches.push(url.searchParams.get('ids') ?? '');
    return Response.json({
      items: [{ requestedId: sceneId, scene: { id: sceneId, performers: [blocked] } }],
    });
  });
  const Rails = () => {
    const { history } = useSessionHistory();
    return (
      <HomepageContinueWatchingSection
        recommendationMode="local"
        sessionMode="local"
        continueWatchingScenes={[]}
        personalHistory={history}
        excludedEntities={{ ...DEFAULT_EXCLUDED_ENTITIES, performers: [blocked] }}
      />
    );
  };
  const page = (onHome: boolean) => (
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider renderDirect>
        {onHome ? <Rails /> : null}
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );

  try {
    observeOfflineAccount(null);
    clearViewingHistory();
    await reportPlaybackStarted(sceneId, 0, 100);
    const { rerender } = render(page(true));
    expect(batches).toEqual([]);
    await act(() => savePlaybackProgress(sceneId, 90, 100));
    await waitFor(() => expect(batches).toEqual([sceneId]));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(screen.queryByRole('region', { name: 'Watch again' })).not.toBeInTheDocument();

    for (const position of [93, 96, 99]) {
      await act(() => savePlaybackProgress(sceneId, position, 100));
    }
    expect(batches).toEqual([sceneId]);
    expect(screen.queryByRole('region', { name: 'Watch again' })).not.toBeInTheDocument();

    rerender(page(false));
    rerender(page(true));
    await waitFor(() => expect(queryClient.isFetching()).toBe(0));
    expect(batches).toEqual([sceneId, sceneId]);
    expect(screen.queryByRole('region', { name: 'Watch again' })).not.toBeInTheDocument();
  } finally {
    clearViewingHistory();
    queryClient.clear();
  }
});

it('keeps a restarted scene out of Watch again even below the Continue threshold', async () => {
  const entries = [
    historyEntry('restarted', 'Restarted scene'),
    { ...historyEntry('finished', 'Finished scene'), viewedAt: 999 },
  ];
  vi.stubGlobal(
    'fetch',
    vi.fn(async () =>
      Response.json({
        items: entries.map(({ id, title }) => ({ requestedId: id, scene: { id, title } })),
      })
    )
  );
  // The restarted scene is resuming at 10 s, too little to list in Continue watching.
  renderRails({ personalHistory: entries, resumingSceneIds: new Set(['restarted']) });

  const rail = await screen.findByRole('region', { name: 'Watch again' });
  expect(within(rail).getByRole('link', { name: 'Open Finished scene' })).toBeInTheDocument();
  expect(
    within(rail).queryByRole('link', { name: 'Open Restarted scene' })
  ).not.toBeInTheDocument();
});
