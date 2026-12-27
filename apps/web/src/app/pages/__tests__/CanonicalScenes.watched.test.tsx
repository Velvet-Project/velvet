import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { observeOfflineAccount } from '../../../modules/user-data/accountState';
import { isPersistedQueryKey } from '../../../platform/query/persistedQueryScopes';
import { queryClient } from '../../../platform/query/client';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';
import CanonicalScenes from '../CanonicalScenes';

// A stand-in for a server whose plugin keeps watched marks (home-rails.v13), or an older one.
const libraryId = '00000000-0000-4000-8000-000000000001';
const server = vi.hoisted(() => ({
  marks: new Set<string>(),
  filter: true as boolean | undefined,
  failing: false,
  reads: [] as string[],
  hold: undefined as Promise<void> | undefined,
}));
const page = vi.hoisted(() => ({ history: [] as { id: string }[], changedAt: 0, onCore: true }));

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: { id: 'viewer', roles: ['user'] }, isAuthenticated: true }),
}));
vi.mock('../../context/SettingsProvider', async (importOriginal) => {
  const original = await importOriginal<typeof import('../../context/SettingsProvider')>();
  return {
    ...original,
    useSettings: () => ({ ...original.useSettings(), watchedSceneVisibility: 'hide' }),
  };
});
vi.mock('../../../hooks/useSessionHistory', () => ({
  useSessionHistory: () => ({ history: page.history }),
}));
vi.mock('../../../modules/user-data/viewingHistory', async (importOriginal) => ({
  ...(await importOriginal<object>()),
  readViewingHistory: () => page.history,
  viewingHistoryChangedAt: () => page.changedAt,
  viewingHistorySettled: async () => undefined,
  viewingHistoryStoredOnCore: () => page.onCore,
  hydrateViewingHistory: async () => undefined,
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

const watch = (...ids: string[]) => {
  for (const id of ids) server.marks.add(id);
  page.history = [...page.history, ...ids.map((id) => ({ id }))];
  page.changedAt = Date.now();
};
const refusal = (code: string) =>
  Response.json({ error: { code, message: 'No.' } }, { status: 503 });

beforeEach(() => {
  localStorage.removeItem('sessionMode');
  queryClient.clear();
  observeOfflineAccount('alice');
  Object.assign(server, {
    marks: new Set(['old']),
    filter: true,
    failing: false,
    reads: [],
    hold: undefined,
  });
  Object.assign(page, { history: [{ id: 'old' }], changedAt: 0, onCore: true });
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
    if (url.pathname === '/api/v1/system/info')
      return Response.json({
        serverName: 'Test',
        userData: { available: true, watchedFilterAvailable: server.filter },
      });
    if (url.pathname === '/api/v1/libraries')
      return Response.json({ items: [{ id: libraryId, name: 'Main' }], nextCursor: null });
    if (url.pathname !== `/api/v1/libraries/${libraryId}/scenes`)
      return new Response(null, { status: 404 });
    server.reads.push(url.search);
    await server.hold;
    const hide = url.searchParams.get('watched') === 'hide';
    if (hide && server.failing) return refusal('user_data_unavailable');
    if (hide && !server.filter) return refusal('user_data_upgrade_required');
    const excluded = url.searchParams.getAll('excludeSceneId');
    const items = ['one', 'two', 'three', 'four', 'old'].filter(
      (id) => !excluded.includes(id) && !(hide && server.marks.has(id))
    );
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
afterEach(() => {
  vi.restoreAllMocks();
  vi.useRealTimers();
});

const client = () => new QueryClient({ defaultOptions: { queries: { retry: false } } });
const tree = (queries: QueryClient) => (
  <QueryClientProvider client={queries}>
    <SettingsProvider>
      <SurfaceProvider>
        <TanStackRouterTestProvider initialEntries={['/scenes?orientation=portrait']}>
          <CanonicalScenes />
        </TanStackRouterTestProvider>
      </SurfaceProvider>
    </SettingsProvider>
  </QueryClientProvider>
);
const shown = () =>
  screen.queryAllByRole('button', { name: /^Play (?!verticals)/ }).map((b) => b.textContent);
const scenes = (...ids: string[]) => ids.map((id) => `Play ${id}`);

it('leaves the list alone while someone looks at it, and reads it again when they come back', async () => {
  const queries = client();
  const first = render(tree(queries));
  await waitFor(() => expect(shown()).toEqual(scenes('one', 'two', 'three', 'four')));
  expect(server.reads).toHaveLength(1);
  expect(server.reads[0]).toContain('watched=hide');
  expect(server.reads[0]).not.toContain('excludeSceneId');

  // Played beside the list, in the mini player.
  watch('two');
  first.rerender(tree(queries));
  await act(async () => new Promise((resolve) => setTimeout(resolve, 50)));
  expect(shown()).toEqual(scenes('one', 'two', 'three', 'four'));
  expect(server.reads).toHaveLength(1);

  first.unmount();
  let answer = () => {};
  server.hold = new Promise((resolve) => (answer = resolve));
  render(tree(queries));
  // The kept list is there at once, so the place in it is too; then it follows.
  await waitFor(() => expect(server.reads).toHaveLength(2));
  expect(shown()).toEqual(scenes('one', 'two', 'three', 'four'));
  answer();
  await waitFor(() => expect(shown()).toEqual(scenes('one', 'three', 'four')));
  expect(server.reads).toHaveLength(2);
});

it('keeps three clips watched in a row until the viewer closes, then all three are gone', async () => {
  const queries = client();
  const list = render(tree(queries));
  fireEvent.click(await screen.findByRole('button', { name: 'Play one' }));
  expect(await screen.findByRole('dialog')).toHaveTextContent('one, two, three, four');
  for (const id of ['one', 'two', 'three']) {
    watch(id);
    list.rerender(tree(queries));
    expect(screen.getByRole('dialog')).toHaveTextContent('one, two, three, four');
  }
  expect(server.reads).toHaveLength(1);
  fireEvent.click(screen.getByRole('button', { name: 'Close' }));
  await waitFor(() => expect(shown()).toEqual(scenes('four')));
  expect(screen.queryByRole('dialog')).toBeNull();
});

it('shows everything again as soon as the history is cleared', async () => {
  const queries = client();
  const list = render(tree(queries));
  await waitFor(() => expect(shown()).toHaveLength(4));
  server.marks.clear();
  page.history = [];
  page.changedAt = Date.now();
  list.rerender(tree(queries));
  await waitFor(() => expect(shown()).toHaveLength(5));
});

it('reads the list once when the history arrives after it', async () => {
  page.history = [];
  const queries = client();
  const list = render(tree(queries));
  await waitFor(() => expect(shown()).toHaveLength(4));
  page.history = [{ id: 'old' }];
  page.changedAt = Date.now();
  list.rerender(tree(queries));
  await act(async () => new Promise((resolve) => setTimeout(resolve, 50)));
  expect(server.reads).toHaveLength(1);
});

it('follows a private session at once, in both directions', async () => {
  const queries = client();
  const list = render(tree(queries));
  await waitFor(() => expect(shown()).toHaveLength(4));
  localStorage.setItem('sessionMode', 'ghost');
  list.rerender(tree(queries));
  await waitFor(() => expect(shown()).toEqual(scenes('one', 'two', 'three', 'four', 'old')));
  expect(server.reads[1]).not.toMatch(/watched|excludeSceneId/);
  localStorage.setItem('sessionMode', 'local');
  list.rerender(tree(queries));
  await waitFor(() => expect(shown()).toHaveLength(4));
});

it('hides the newest history entries where the plugin is older, without a note', async () => {
  server.filter = undefined;
  render(tree(client()));
  await waitFor(() => expect(shown()).toEqual(scenes('one', 'two', 'three', 'four')));
  expect(server.reads).toHaveLength(1);
  expect(server.reads[0]).toContain('excludeSceneId=old');
  expect(screen.queryByText('Watched scenes could not be hidden.')).toBeNull();
});

it('keeps one person’s list from the next, and out of the browser’s storage', async () => {
  const queries = client();
  const first = render(tree(queries));
  await waitFor(() => expect(shown()).toHaveLength(4));
  const keys = queries
    .getQueryCache()
    .getAll()
    .map((query) => query.queryKey)
    .filter((key) => key[1] === 'scenes' && key[2] === libraryId);
  expect(keys).toHaveLength(1);
  expect(isPersistedQueryKey(keys[0])).toBe(false);
  expect(isPersistedQueryKey(keys[0].slice(0, 5))).toBe(true);

  first.unmount();
  server.marks = new Set(['one', 'two']);
  observeOfflineAccount('bob');
  render(tree(queries));
  expect(shown()).toEqual([]);
  await waitFor(() => expect(shown()).toEqual(scenes('three', 'four', 'old')));
});

// Last: the page remembers a refusal for a while.
it('says so when a failing plugin leaves watched scenes in the list', async () => {
  server.failing = true;
  Object.assign(page, { history: [], onCore: false });
  render(tree(client()));
  expect(await screen.findByText('Watched scenes could not be hidden.')).toBeVisible();
  expect(shown()).toHaveLength(5);
});
