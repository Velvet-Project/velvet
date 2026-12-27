import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import type { ExcludedEntities } from '../../../platform/settings/entityExclusions';
import {
  observeOfflineAccount,
  retireOfflineAccount,
} from '../../../modules/user-data/accountState';
import CanonicalScenes from '../CanonicalScenes';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';

const libraryId = '00000000-0000-4000-8000-000000000001';
const state = vi.hoisted(() => ({
  history: [] as { id: string }[],
  watched: 'hide',
  excludedEntities: {} as ExcludedEntities,
}));
vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));
vi.mock('../../context/SettingsProvider', async (importOriginal) => {
  const original = await importOriginal<typeof import('../../context/SettingsProvider')>();
  return {
    ...original,
    useSettings: () => ({
      ...original.useSettings(),
      watchedSceneVisibility: state.watched,
      excludedEntities: state.excludedEntities,
    }),
  };
});
vi.mock('../../../hooks/useSessionHistory', () => ({
  useSessionHistory: () => ({ history: state.history }),
}));
vi.mock('../../../modules/user-data/viewingHistory', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  readViewingHistory: () => state.history,
  viewingHistoryChangedAt: () => Date.now(),
  viewingHistorySettled: async () => undefined,
}));
vi.mock('../../../components/VirtualSceneGrid', () => ({
  default: (p: {
    items: { id: string }[];
    renderItem: (item: { id: string }) => React.ReactNode;
  }) => p.items.map((item) => <div key={item.id}>{p.renderItem(item)}</div>),
}));
vi.mock('../../../components/CanonicalSceneCard', () => ({
  default: (p: { scene: { id: string }; onPlayVertical?: (id: string) => void }) => (
    <button type="button" onClick={() => p.onPlayVertical?.(p.scene.id)}>
      {`Play ${p.scene.id}`}
    </button>
  ),
}));
vi.mock('../ClipViewer', () => ({
  default: (p: { items: { id: string }[]; onClose: () => void }) => (
    <div role="dialog">
      {p.items.map((item) => item.id).join(', ')}
      <button type="button" onClick={p.onClose}>
        Close
      </button>
    </div>
  ),
}));

const none: ExcludedEntities = { scenes: [], performers: [], studios: [], tags: [] };
beforeEach(() => {
  state.history = [{ id: 'earlier' }];
  state.excludedEntities = none;
  state.watched = 'hide';
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
    if (url.pathname === '/api/v1/libraries')
      return Response.json({ items: [{ id: libraryId, name: 'Main library' }], nextCursor: null });
    if (url.pathname !== `/api/v1/libraries/${libraryId}/scenes`)
      return new Response(null, { status: 404 });
    const hidden = url.searchParams.getAll('excludeSceneId');
    const items = ['one', 'two'].filter((id) => !hidden.includes(id));
    return Response.json({
      items: items.map((id) => ({
        id,
        title: id,
        libraryId,
        contentType: 'scene',
        isVr: false,
        width: 1080,
        height: 1920,
        performers: [],
        studios: [],
        tags: [],
      })),
      nextCursor: null,
      total: items.length,
    });
  });
});
afterEach(() => vi.restoreAllMocks());

const open = async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const tree = () => (
    <QueryClientProvider client={client}>
      <SettingsProvider>
        <SurfaceProvider>
          <TanStackRouterTestProvider initialEntries={['/scenes?orientation=portrait']}>
            <CanonicalScenes />
          </TanStackRouterTestProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );
  const page = render(tree());
  fireEvent.click(await screen.findByRole('button', { name: 'Play one' }));
  expect(await screen.findByRole('dialog')).toHaveTextContent('one, two');
  return () => page.rerender(tree());
};

it('keeps the clip viewer and its list when the view is recorded', async () => {
  const update = await open();
  state.history = [{ id: 'earlier' }, { id: 'one' }];
  update();
  expect(screen.getByRole('dialog')).toHaveTextContent('one, two');

  fireEvent.click(screen.getByRole('button', { name: 'Close' }));
  await waitFor(() => expect(screen.queryByRole('button', { name: 'Play one' })).toBeNull());
  expect(await screen.findByRole('button', { name: 'Play two' })).toBeVisible();
  expect(screen.queryByRole('dialog')).toBeNull();
});

it('closes the clip viewer for a new block', async () => {
  const update = await open();
  state.excludedEntities = { ...none, scenes: [{ id: 'two', name: 'Two' }] };
  update();
  await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
  expect(await screen.findByRole('button', { name: 'Play one' })).toBeVisible();
  expect(screen.queryByRole('dialog')).toBeNull();
});

// In none of these does an emptied history change the request, which would close the viewer.
describe.each([
  ['no history at opening', () => void (state.history = [])],
  [
    '200 blocked scenes',
    () => {
      const scenes = Array.from({ length: 200 }, (_, index) => ({ id: `b-${index}`, name: 'B' }));
      state.excludedEntities = { ...none, scenes };
    },
  ],
  ['watched scenes shown', () => void (state.watched = 'show')],
  ['watched scenes hidden', () => undefined],
])('with %s', (_name, arrange) => {
  beforeEach(() => {
    observeOfflineAccount('alice');
    arrange();
  });

  it('closes the clip viewer when the history is cleared', async () => {
    const update = await open();
    state.history = [...state.history, { id: 'one' }];
    update();
    expect(screen.getByRole('dialog')).toHaveTextContent('one, two');
    state.history = [];
    update();
    expect(screen.queryByRole('dialog')).toBeNull();
  });

  it.each([
    ['another account signs in', () => observeOfflineAccount('bob')],
    ['the account signs out', () => retireOfflineAccount()],
  ])('closes the clip viewer when %s', async (_change, change) => {
    await open();
    act(change);
    expect(screen.queryByRole('dialog')).toBeNull();
  });
});
