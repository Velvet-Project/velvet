import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../../test/TanStackRouterTestProvider';
import type { ExcludedEntities } from '../../../../platform/settings/entityExclusions';
import {
  observeOfflineAccount,
  retireOfflineAccount,
} from '../../../../modules/user-data/accountState';
import { queryClient } from '../../../../platform/query/client';
import { queryKeys } from '../../../../platform/query/keys';
import VerticalShelf from '../VerticalShelf';

const state = vi.hoisted(() => ({
  settings: {} as Record<string, unknown>,
  history: [] as { id: string }[],
  scenes: [] as unknown[],
  list: vi.fn(),
}));
vi.mock('../../../../app/context/SettingsProvider', () => ({ useSettings: () => state.settings }));
vi.mock('../../../../app/context/ClientPolicyProvider', () => ({
  useScopedClientPolicy: () => ({ imagesAllowed: true }),
}));
vi.mock('../../../../hooks/useSessionHistory', () => ({
  useSessionHistory: () => ({ history: state.history }),
}));
vi.mock('../../../../components/CanonicalSceneCard', () => ({
  default: (p: { scene: { id: string; title: string }; onPlayVertical: (id: string) => void }) => (
    <button type="button" onClick={() => p.onPlayVertical(p.scene.id)}>
      {p.scene.title}
    </button>
  ),
}));
// The real viewer closes itself once its clip is no longer in the list.
vi.mock('../../../../app/pages/ClipViewer', () => ({
  default: (p: { initialId: string; items: { id: string }[]; onClose: () => void }) => (
    <div role="dialog" data-initial={p.initialId}>
      {p.items.map((item) => item.id).join(', ')}
      <button type="button" onClick={p.onClose}>
        Close
      </button>
    </div>
  ),
}));
vi.mock('../../../../platform/velvet/canonicalScenesSdk', () => ({
  listCanonicalScenes: state.list,
}));

const list = (type: string, count: number) =>
  Array.from({ length: count }, (_, index) => ({
    id: `${type}-${index}`,
    name: `${type} ${index}`,
  }));
const portrait = (id: string, links: object = {}) => ({
  id,
  title: id,
  libraryId: 'library-1',
  contentType: 'scene',
  isVr: false,
  width: 1080,
  height: 1920,
  studios: [],
  performers: [],
  tags: [],
  ...links,
});

describe('Verticals on Home for a viewer with more blocks than a read takes', () => {
  beforeEach(() => {
    const excludedEntities: ExcludedEntities = {
      scenes: list('scenes', 201),
      performers: list('performers', 51),
      studios: list('studios', 51),
      tags: list('tags', 51),
    };
    state.settings = { contentCategory: 'all', watchedSceneVisibility: 'show', excludedEntities };
    state.history = [];
    state.list.mockReset().mockImplementation(async () => ({
      items: [
        portrait('allowed', { performers: [{ id: 'other', name: 'Other' }] }),
        portrait('scenes-200'),
        portrait('by performer', { performers: list('performers', 51).slice(50) }),
        portrait('by studio', { studios: list('studios', 51).slice(50) }),
        portrait('by tag', { tags: list('tags', 51).slice(50) }),
        portrait('watched'),
      ],
      total: 6,
      nextCursor: null,
    }));
  });

  const shown = async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider>
          <VerticalShelf libraryId="library-1" displayed={new Set()} feed={[]} feedback={[]} />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    await screen.findByText('allowed');
    return screen.getAllByRole('listitem').map((item) => item.textContent);
  };

  it('reserves the vertical grid until the first page settles, including an empty page', async () => {
    const page = Promise.withResolvers<{ items: never[]; total: number; nextCursor: null }>();
    state.list.mockReturnValueOnce(page.promise);
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider>
          <VerticalShelf libraryId="library-1" displayed={new Set()} feed={[]} feedback={[]} />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    expect(await screen.findByTestId('vertical-shelf-skeleton')).toHaveAttribute(
      'aria-hidden',
      'true'
    );
    page.resolve({ items: [], total: 0, nextCursor: null });
    await waitFor(() => expect(screen.queryByTestId('vertical-shelf-skeleton')).toBeNull());
    expect(screen.queryByRole('list')).toBeNull();
  });

  it('shows none of the scenes past the limits', async () => {
    expect(await shown()).toEqual(['allowed', 'watched']);
  });

  it('hides watched scenes the blocked ones left no room for', async () => {
    state.settings.watchedSceneVisibility = 'hide';
    state.history = [{ id: 'watched' }];
    expect(await shown()).toEqual(['allowed']);
  });

  it('asks Core to leave out watched scenes when User Data can', async () => {
    state.settings.watchedSceneVisibility = 'hide';
    const key = queryKeys.userDataStatus();
    queryClient.setQueryData(key, { available: true, watchedFilterAvailable: true });
    await shown();
    queryClient.removeQueries({ queryKey: key });
    expect(JSON.stringify(state.list.mock.calls)).toContain('"watched":"hide"');
  });
});

describe('the viewer opened from Verticals on Home', () => {
  const people = [{ id: 'person-1', name: 'Person 1' }];
  const none: ExcludedEntities = { scenes: [], performers: [], studios: [], tags: [] };
  const client = () => new QueryClient();
  const tree = (queries: QueryClient, feed: { id: string }[] = []) => (
    <QueryClientProvider client={queries}>
      <TanStackRouterTestProvider>
        <VerticalShelf libraryId="library-1" displayed={new Set()} feed={feed} feedback={[]} />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
  const open = async () => {
    const queries = client();
    const page = render(tree(queries));
    fireEvent.click(await screen.findByRole('button', { name: 'one' }));
    expect(await screen.findByRole('dialog')).toHaveTextContent('one, two, three');
    return { update: (feed?: { id: string }[]) => page.rerender(tree(queries, feed)) };
  };

  beforeEach(() => {
    state.settings = {
      contentCategory: 'all',
      watchedSceneVisibility: 'hide',
      excludedEntities: none,
    };
    state.history = [{ id: 'earlier' }];
    // As the server does: hidden scenes and performers are left out.
    state.list.mockReset().mockImplementation(async (...args: unknown[]) => {
      const options = args[4] as { excludeSceneId?: string[]; excludePerformerId?: string[] };
      return {
        items: [portrait('one'), portrait('two', { performers: people }), portrait('three')].filter(
          (scene) =>
            !options.excludeSceneId?.includes(scene.id) &&
            !(scene.id === 'two' && options.excludePerformerId?.includes('person-1'))
        ),
        total: 3,
        nextCursor: null,
      };
    });
  });

  it('keeps its clip and its list when the view is recorded, and the shelf follows after', async () => {
    const page = await open();
    state.history = [{ id: 'earlier' }, { id: 'one' }];
    page.update([{ id: 'two' }]);
    expect(screen.getByRole('dialog')).toHaveTextContent('one, two, three');
    expect(state.list).toHaveBeenCalledTimes(1);

    fireEvent.click(screen.getByRole('button', { name: 'Close' }));
    await waitFor(() =>
      expect(screen.getAllByRole('listitem').map((item) => item.textContent)).toEqual(['three'])
    );
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('keeps them with 200 blocked scenes, where the browser hides watched ones', async () => {
    state.settings.excludedEntities = { ...none, scenes: list('scenes', 200) };
    const page = await open();
    state.history = [{ id: 'earlier' }, { id: 'one' }];
    page.update();
    expect(screen.getByRole('dialog')).toHaveTextContent('one, two, three');
  });

  it('closes for a new block, and stays closed', async () => {
    const page = await open();
    state.settings = { ...state.settings, excludedEntities: { ...none, performers: people } };
    page.update();
    await waitFor(() =>
      expect(screen.getAllByRole('listitem').map((item) => item.textContent)).toEqual([
        'one',
        'three',
      ])
    );
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it('loses a scene blocked past the limit at once', async () => {
    const performers = list('performers', 50);
    state.settings.excludedEntities = { ...none, performers };
    const page = await open();
    state.settings = {
      ...state.settings,
      excludedEntities: { ...none, performers: [...performers, ...people] },
    };
    page.update();
    expect(screen.getByRole('dialog')).toHaveTextContent('one, three');
  });

  // In none of these does an emptied history change the request, which would close the viewer.
  describe.each([
    ['no history at opening', () => void (state.history = [])],
    [
      '200 blocked scenes',
      () => void (state.settings.excludedEntities = { ...none, scenes: list('scenes', 200) }),
    ],
    ['watched scenes shown', () => void (state.settings.watchedSceneVisibility = 'show')],
    ['watched scenes hidden', () => undefined],
  ])('with %s', (_name, arrange) => {
    beforeEach(() => {
      observeOfflineAccount('alice');
      arrange();
    });

    it('closes when the history is cleared', async () => {
      const page = await open();
      state.history = [...state.history, { id: 'one' }];
      page.update();
      expect(screen.getByRole('dialog')).toHaveTextContent('one, two, three');
      state.history = [];
      page.update();
      expect(screen.queryByRole('dialog')).toBeNull();
      state.history = [{ id: 'later' }];
      page.update();
      expect(screen.queryByRole('dialog')).toBeNull();
    });

    it.each([
      ['another account signs in', () => observeOfflineAccount('bob')],
      ['the account signs out', () => retireOfflineAccount()],
    ])('closes when %s', async (_change, change) => {
      await open();
      act(change);
      expect(screen.queryByRole('dialog')).toBeNull();
    });
  });
});
