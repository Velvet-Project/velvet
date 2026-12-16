import React from 'react';
import { act, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { RouterProvider, createMemoryHistory } from '@tanstack/react-router';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { backOriginLabel } from '../backOriginLabel';
import { createAppRouter } from '../appRouter';
import { SettingsProvider } from '../../../app/context/SettingsProvider';
import { queryClient as appQueryClient } from '../../query/client';
import { queryKeys } from '../../query/keys';

// Route loaders warm the same canonical SDK reads the pages render from, so hovering a link
// (intent preload) fetches data, and opening the page does not fetch it again.

const viewer = vi.hoisted(() => ({
  roles: [] as string[],
  id: 'viewer',
  name: 'Viewer',
  email: 'viewer@example.test',
}));

vi.mock('../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    isAuthenticated: true,
    isLoading: false,
    user: viewer,
    logout: vi.fn(),
  }),
}));

vi.mock('../../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({
      VITE_APP_NAME: 'Velvet',
      VITE_CUSTOM_APP_NAME: '',
      VITE_DISABLE_AUTH: 'false',
      VITE_HIDE_LOGOUT_BUTTON: false,
    }),
  },
}));

vi.mock('../../../components/PillNav', () => ({ default: () => <nav aria-label="Primary" /> }));
vi.mock('../../../components/ContentCategoryDropdown', () => ({ default: () => null }));
vi.mock('../../../components/VideoTypeDropdown', () => ({
  default: () => null,
  VideoTypeSegments: () => null,
}));
vi.mock('../../../components/QuickSettingsDropdown', () => ({ default: () => null }));
vi.mock('../../../components/MobileTabBar', () => ({ default: () => null }));
vi.mock('../../../components/UnifiedSearch', () => ({ default: () => null }));
vi.mock('../../../modules/help/HelpLauncher', () => ({ default: () => null }));
vi.mock('../../../components/PersistentMiniPlayerOverlay', () => ({ default: () => null }));
vi.mock('../../../app/pages/Homepage', () => ({ default: () => <h1>Home page</h1> }));
const playerCode = vi.hoisted(() => ({ prefetch: vi.fn() }));
vi.mock('../../../components/playerChunks', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../components/playerChunks')>()),
  prefetchPlaybackPlayer: playerCode.prefetch,
}));

vi.mock('../../../app/pages/CanonicalSceneDetail', () => ({
  default: () => <h1>Scene detail page</h1>,
}));

const libraryId = '00000000-0000-4000-8000-000000000001';
const sceneId = '00000000-0000-4000-8000-000000000002';

const sceneListItem = {
  id: sceneId,
  libraryId,
  title: 'Preloaded room scene',
  description: '',
  performers: [],
  studios: [],
  tags: [],
  durationMs: 60_000,
  width: 1920,
  height: 1080,
  isVr: false,
  interactive: false,
  organized: true,
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
  artworkState: 'missing',
  artworkUrl: '',
};

const requestUrl = (input: RequestInfo | URL) =>
  new URL(input instanceof Request ? input.url : String(input), 'http://localhost');

const requestedPaths = () => vi.mocked(fetch).mock.calls.map(([input]) => requestUrl(input));

const sceneListRequests = () =>
  requestedPaths().filter((url) => url.pathname === `/api/v1/libraries/${libraryId}/scenes`);

const graphqlRequests = () =>
  requestedPaths().filter((url) => url.pathname.startsWith('/api/graphql'));

type Responder = (url: URL) => Response | Promise<Response> | undefined;

const stubFetch = (respond: Responder = () => undefined) => {
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const url = requestUrl(input);
      const response = await respond(url);
      if (response) return response;
      if (url.pathname === '/api/v1/libraries') {
        return Response.json({
          items: [{ id: libraryId, name: 'Main library' }],
          nextCursor: null,
        });
      }
      if (url.pathname === `/api/v1/libraries/${libraryId}/scenes`) {
        return Response.json({ items: [sceneListItem], nextCursor: null, total: 1 });
      }
      return new Response(null, { status: 404 });
    })
  );
};

const createClient = () => {
  // The app's query defaults (its staleTime decides whether a preload is reused), minus retries.
  const queryClient = new QueryClient({
    defaultOptions: { queries: { ...appQueryClient.getDefaultOptions().queries, retry: false } },
  });
  // The signed-in session the app already loaded.
  queryClient.setQueryData(queryKeys.session(), viewer);
  return queryClient;
};

const renderAppRouter = (queryClient: QueryClient, initialPath = '/') => {
  const router = createAppRouter({
    history: createMemoryHistory({ initialEntries: [initialPath] }),
    context: { queryClient },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <SettingsProvider>
        <RouterProvider router={router} />
      </SettingsProvider>
    </QueryClientProvider>
  );
  return router;
};

const deferred = () => {
  let resolve!: (response: Response) => void;
  const promise = new Promise<Response>((done) => {
    resolve = done;
  });
  return { promise, resolve };
};

describe('app router loaders', () => {
  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    viewer.roles = [];
    playerCode.prefetch.mockClear();
  });

  afterEach(() => {
    vi.unstubAllGlobals();
  });

  it.each([
    ['scene', 'film'],
    ['film', 'scene'],
  ])(
    'corrects a %s link after its %s loads without losing the clip or adding history',
    async (from, type) => {
      const queryClient = createClient();
      const detail = deferred();
      stubFetch((url) =>
        url.pathname === `/api/v1/scenes/${sceneId}` ? detail.promise : undefined
      );
      const router = renderAppRouter(
        queryClient,
        `/${from}/${sceneId}?loopStart=10&loopEnd=50#play`
      );
      await screen.findByText('Scene detail page');
      detail.resolve(Response.json({ id: sceneId, contentType: type }));
      await vi.waitFor(() => expect(router.state.location.pathname).toBe(`/${type}/${sceneId}`));
      expect(router.state.location.search).toMatchObject({ loopStart: 10, loopEnd: 50 });
      expect(router.state.location.hash).toBe('play');
      expect(router.history.length).toBe(1);
      expect(
        requestedPaths().filter((url) => url.pathname === `/api/v1/scenes/${sceneId}`)
      ).toHaveLength(1);
    }
  );

  it('preserves a legacy alias and search when opening its film editor', async () => {
    viewer.roles = ['admin'];
    const queryClient = createClient();
    stubFetch();
    queryClient.setQueryData(queryKeys.sceneIdentity('legacy'), sceneId);
    queryClient.setQueryData(queryKeys.canonicalScene(sceneId), { contentType: 'film' });
    const router = renderAppRouter(queryClient, '/scene/legacy/edit?library=main');
    await screen.findByText('Scene detail page');
    expect(router.state.location.pathname).toBe('/film/legacy/edit');
    expect(router.state.location.search).toMatchObject({ library: 'main' });
    expect(router.history.length).toBe(1);
  });

  it('guards the film editor before any title read for non-admins', async () => {
    stubFetch();
    const router = renderAppRouter(createClient(), `/film/${sceneId}/edit`);
    await screen.findByText('Home page');
    expect(router.state.location.pathname).toBe('/');
    expect(requestedPaths().some(({ pathname }) => pathname.includes(sceneId))).toBe(false);
  });

  it('names the film on back links when available', () => {
    expect(backOriginLabel({ pathname: '/film/1', title: 'Example' })).toBe('Back to Example');
    expect(backOriginLabel({ pathname: '/film/1' })).toBe('Back to film');
  });

  it('preloads the first scenes page under the key the page renders, so opening it does not fetch again', async () => {
    stubFetch();
    const queryClient = createClient();
    const router = renderAppRouter(queryClient);
    await screen.findByRole('heading', { name: 'Home page' });
    const search = { q: 'room', library: libraryId };

    await act(() => router.preloadRoute({ to: '/scenes', search }));

    // The shell separately probes each destination with a one-item count request.
    const pageRequests = () =>
      sceneListRequests().filter(({ searchParams }) => searchParams.get('limit') !== '1');
    expect(pageRequests()).toHaveLength(1);
    expect(pageRequests()[0].searchParams.get('q')).toBe('room');

    await act(() => router.navigate({ to: '/scenes', search }));

    expect(await screen.findByText('Preloaded room scene')).toBeInTheDocument();
    expect(pageRequests()).toHaveLength(1);
    expect(graphqlRequests()).toEqual([]);
  });

  it('does not read the catalog while preloading for a signed-out visitor', async () => {
    stubFetch();
    const queryClient = createClient();
    queryClient.setQueryData(queryKeys.session(), null);
    const router = createAppRouter({
      history: createMemoryHistory({ initialEntries: ['/'] }),
      context: { queryClient },
    });

    await router.preloadRoute({ to: '/scenes', search: { q: 'room' } });
    await router.preloadRoute({ to: '/scene/$id', params: { id: sceneId } });

    expect(requestedPaths().filter((url) => url.pathname.startsWith('/api/'))).toEqual([]);
    expect(playerCode.prefetch).not.toHaveBeenCalled();
  });

  it('preloads a scene and its relationships in parallel', async () => {
    const pending = new Map<string, ReturnType<typeof deferred>>();
    stubFetch((url) => {
      if (!url.pathname.startsWith(`/api/v1/scenes/${sceneId}`)) return undefined;
      const response = deferred();
      pending.set(url.pathname, response);
      return response.promise;
    });
    const queryClient = createClient();
    const router = createAppRouter({
      history: createMemoryHistory({ initialEntries: ['/'] }),
      context: { queryClient },
    });

    void router.preloadRoute({ to: '/scene/$id', params: { id: sceneId } });

    // The player code loads with the scene, before any read answers.
    await vi.waitFor(() => expect(playerCode.prefetch).toHaveBeenCalledTimes(1));
    // Every read starts before any of them answers.
    await vi.waitFor(() =>
      expect([...pending.keys()].sort()).toEqual([
        `/api/v1/scenes/${sceneId}`,
        `/api/v1/scenes/${sceneId}/relationships/group`,
        `/api/v1/scenes/${sceneId}/relationships/performer`,
        `/api/v1/scenes/${sceneId}/relationships/studio`,
        `/api/v1/scenes/${sceneId}/relationships/tag`,
      ])
    );

    pending.forEach((response, path) =>
      response.resolve(
        path.includes('/relationships/')
          ? Response.json({ items: [] })
          : Response.json({ id: sceneId, title: 'Preloaded scene' })
      )
    );
    await vi.waitFor(() =>
      expect(queryClient.getQueryData(queryKeys.canonicalScene(sceneId))).toMatchObject({
        title: 'Preloaded scene',
      })
    );
    await vi.waitFor(() =>
      expect(
        queryClient.getQueryData(queryKeys.canonicalSceneRelationships(sceneId, 'performer'))
      ).toEqual([])
    );
    expect(graphqlRequests()).toEqual([]);
  });

  it('still opens the scenes page when the loader read fails, and the page shows the error', async () => {
    vi.spyOn(console, 'error').mockImplementation(() => undefined);
    stubFetch((url) =>
      url.pathname === '/api/v1/libraries' ? new Response(null, { status: 500 }) : undefined
    );
    const queryClient = createClient();
    const router = renderAppRouter(queryClient);
    await screen.findByRole('heading', { name: 'Home page' });

    await act(() => router.navigate({ to: '/scenes' }));

    expect(await screen.findByText('The library could not be loaded.')).toBeInTheDocument();
    expect(router.state.location.pathname).toBe('/scenes');
    expect(screen.getByRole('navigation', { name: 'Primary' })).toBeInTheDocument();
  });

  it('still opens a scene when its preload read fails', async () => {
    stubFetch((url) =>
      url.pathname.startsWith('/api/v1/scenes/') ? new Response(null, { status: 500 }) : undefined
    );
    const queryClient = createClient();
    const router = renderAppRouter(queryClient);
    await screen.findByRole('heading', { name: 'Home page' });

    await act(() => router.navigate({ to: '/scene/$id', params: { id: sceneId } }));

    expect(await screen.findByRole('heading', { name: 'Scene detail page' })).toBeInTheDocument();
  });
});
