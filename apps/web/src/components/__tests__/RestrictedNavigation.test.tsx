import React from 'react';
import { i18n } from '@lingui/core';
import { I18nProvider } from '@lingui/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
} from '@tanstack/react-router';
import { act, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import PrivateRoute from '../PrivateRoute';
import { SessionAuthProvider } from '../../app/context/SessionAuthProvider';
import { SettingsProvider } from '../../app/context/SettingsProvider';
import { configService } from '../../config/runtime';
import Admin from '../../app/pages/Admin';
import PeopleIdentificationAdmin from '../../app/pages/admin/PeopleIdentificationAdmin';
import ClientPolicyAdmin from '../../app/pages/admin/ClientPolicyAdmin';
import Galleries from '../../app/pages/Galleries';
import { appRouter } from '../../platform/router/appRouter';

const pages = [
  ['/admin', Admin],
  ['/settings/people-identification', PeopleIdentificationAdmin],
  ['/settings/client-policy', ClientPolicyAdmin],
] as const;

let session: Promise<Response>;
let requests: string[];
let galleriesAllowed: boolean | null;
let policyRequest: Promise<Response> | null;
let queryClient: QueryClient;
const policyResponse = () =>
  new Response(
    JSON.stringify({
      version: 'v1',
      environment: 'production',
      revision: 1,
      expiresAt: new Date(Date.now() + 60_000).toISOString(),
      cacheTtlSeconds: 60,
      appliedScopes: ['library:library-1'],
      rules: {
        imagesAllowed: true,
        galleriesAllowed,
        originalMediaAllowed: true,
        downloadsAllowed: false,
        offlineStorageAllowed: false,
        castingAllowed: false,
        externalPlaybackAllowed: false,
        immersivePlaybackAllowed: false,
        passthroughAllowed: false,
        mixedRealityAllowed: false,
        spatialSensingAllowed: false,
        interactiveDevicesAllowed: false,
        maxDownloadItems: 1,
        maxDownloadBytes: 1024,
        downloadRetentionHours: 1,
        maxPlaybackWidth: 1920,
        maxPlaybackHeight: 1080,
        maxPlaybackBitrate: 10_000_000,
        allowedRenditionClasses: ['stream'],
      },
    })
  );
const sessionResponse = (roles: string[] | null) =>
  new Response(
    JSON.stringify({
      authenticated: roles !== null,
      user:
        roles === null
          ? null
          : {
              id: 'navigation-user',
              name: 'Navigation user',
              email: 'navigation@example.test',
              profile: { roles },
            },
    })
  );

const renderDestination = (path: string, useApplicationRoutes = false) => {
  const root = createRootRoute();
  const routes = [
    createRoute({ getParentRoute: () => root, path: '/', component: () => <h1>Home</h1> }),
    createRoute({ getParentRoute: () => root, path: '/scenes', component: () => <h1>Scenes</h1> }),
    createRoute({ getParentRoute: () => root, path: '/login', component: () => <h1>Sign in</h1> }),
    createRoute({
      getParentRoute: () => root,
      path: '/scene/$id/edit',
      component: appRouter.routesByPath['/scene/$id/edit'].options.component,
    }),
    createRoute({
      getParentRoute: () => root,
      path: '/galleries',
      component: () => (
        <PrivateRoute>
          <SettingsProvider>
            <Galleries />
          </SettingsProvider>
        </PrivateRoute>
      ),
    }),
    ...pages.map(([pathname, Page]) =>
      createRoute({
        getParentRoute: () => root,
        path: pathname,
        // The production registration: the old Settings addresses of Client policy and People
        // Identification are redirects into Administration now, so their
        // beforeLoad is taken too, and Administration's guard decides.
        beforeLoad: useApplicationRoutes
          ? appRouter.routesByPath[pathname].options.beforeLoad
          : undefined,
        component: useApplicationRoutes
          ? appRouter.routesByPath[pathname].options.component
          : () => (
              <PrivateRoute requireAdmin>
                <Page />
              </PrivateRoute>
            ),
      })
    ),
  ];
  const router = createRouter({
    routeTree: root.addChildren(routes),
    history: createMemoryHistory({ initialEntries: ['/scenes', path] }),
  });
  render(
    <QueryClientProvider client={queryClient}>
      <I18nProvider i18n={i18n}>
        <SessionAuthProvider>
          <RouterProvider router={router} />
        </SessionAuthProvider>
      </I18nProvider>
    </QueryClientProvider>
  );
  return router;
};

beforeEach(async () => {
  requests = [];
  galleriesAllowed = null;
  policyRequest = null;
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  session = Promise.resolve(sessionResponse(['user']));
  vi.stubGlobal(
    'fetch',
    vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL(
        input instanceof Request ? input.url : String(input),
        window.location.origin
      ).pathname;
      requests.push(path);
      if (path === '/api/config')
        return new Response(JSON.stringify({ VITE_DISABLE_AUTH: 'false' }));
      if (path === '/auth/user') return (await session).clone();
      if (galleriesAllowed !== null && path === '/api/v1/libraries')
        return new Response(
          JSON.stringify({
            items: [
              {
                id: 'library-1',
                name: 'Library',
                createdAt: '2026-09-12T00:00:00Z',
                updatedAt: '2026-09-12T00:00:00Z',
              },
            ],
            nextCursor: null,
          })
        );
      if (path === '/api/v1/client-policy') return policyRequest ?? policyResponse();
      return new Response(JSON.stringify({ items: [], nextCursor: null }));
    })
  );
  await configService.preload();
});

afterEach(() => vi.unstubAllGlobals());

describe('restricted navigation', () => {
  it.each([['user'], null])(
    'keeps the scene edit route private while identity resolves, then redirects %s',
    async (roles) => {
      let resolveSession!: (response: Response) => void;
      session = new Promise((resolve) => {
        resolveSession = resolve;
      });
      const path = '/scene/00000000-0000-4000-8000-000000000002/edit';
      const router = renderDestination(path, true);
      await waitFor(() => expect(requests).toContain('/auth/user'));
      expect(router.state.location.pathname).toBe(path);
      expect(screen.queryByRole('heading', { name: 'Edit scene' })).toBeNull();
      expect(
        requests.filter((path) => path.startsWith('/api/v1/') && path !== '/api/v1/system/info')
      ).toEqual([]);
      await act(async () => resolveSession(sessionResponse(roles)));
      await screen.findByRole('heading', { name: roles ? 'Home' : 'Sign in' });
      expect(router.state.location.pathname).toBe(roles ? '/' : '/login');
      expect(
        requests.filter((path) => path.startsWith('/api/v1/') && path !== '/api/v1/system/info')
      ).toEqual([]);
    }
  );
  it.each(pages)('guards the production route registration for %s', async (path) => {
    const router = renderDestination(path, true);
    await screen.findByRole('heading', { name: 'Home' });
    expect(router.state.location.href).toBe('/');
    expect(
      requests.filter((path) => path.startsWith('/api/v1/') && path !== '/api/v1/system/info')
    ).toEqual([]);
  });

  it.each(pages)('silently replaces %s with Home for a viewer', async (path) => {
    const router = renderDestination(`${path}?library=private#metadata-providers`);

    await screen.findByRole('heading', { name: 'Home' });
    expect(router.state.location.href).toBe('/');
    expect(screen.queryByText(/administrator access required/i)).toBeNull();
    expect(screen.queryByRole('heading', { name: 'Administration' })).toBeNull();
    expect(
      requests.filter((path) => path.startsWith('/api/v1/') && path !== '/api/v1/system/info')
    ).toEqual([]);

    await waitFor(() => expect(router.state.status).toBe('idle'));
    await act(async () => router.history.back());
    await screen.findByRole('heading', { name: 'Scenes' });
    expect(router.state.location.pathname).toBe('/scenes');
  });

  it.each([
    ['/admin', 'Administration'],
    ['/settings/people-identification', 'People Identification'],
    ['/settings/client-policy', 'Client policy'],
  ])('keeps an administrator at %s', async (path, heading) => {
    session = Promise.resolve(sessionResponse(['admin']));
    const router = renderDestination(path);
    await screen.findByRole('heading', { name: heading });
    expect(router.state.location.pathname).toBe(path);
    expect(screen.queryByRole('heading', { name: 'Home' })).toBeNull();
  });

  it('waits for session resolution without mounting a restricted page', async () => {
    let resolveSession!: (response: Response) => void;
    session = new Promise((resolve) => {
      resolveSession = resolve;
    });
    const router = renderDestination('/settings/client-policy');
    await waitFor(() => expect(requests).toContain('/auth/user'));
    expect(router.state.location.pathname).toBe('/settings/client-policy');
    expect(screen.queryByRole('heading')).toBeNull();
    expect(
      requests.filter((path) => path.startsWith('/api/v1/') && path !== '/api/v1/system/info')
    ).toEqual([]);
    await act(async () => resolveSession(sessionResponse(['user'])));
    await screen.findByRole('heading', { name: 'Home' });
    expect(
      requests.filter((path) => path.startsWith('/api/v1/') && path !== '/api/v1/system/info')
    ).toEqual([]);
  });

  it('sends an expired session to login without exposing restricted content', async () => {
    session = Promise.resolve(sessionResponse(null));
    const router = renderDestination('/admin?library=private');
    await screen.findByRole('heading', { name: 'Sign in' });
    expect(router.state.location.search).toEqual({ returnTo: '/admin?library=private' });
    expect(screen.queryByText(/administrator access required/i)).toBeNull();
    expect(
      requests.filter((path) => path.startsWith('/api/v1/') && path !== '/api/v1/system/info')
    ).toEqual([]);
  });

  it('silently returns Home when the selected library disallows galleries', async () => {
    galleriesAllowed = false;
    const router = renderDestination('/galleries');
    await screen.findByRole('heading', { name: 'Home' });
    expect(router.state.location.href).toBe('/');
    expect(screen.queryByText(/Galleries are disabled/i)).toBeNull();
    expect(requests.some((path) => path.endsWith('/galleries'))).toBe(false);
  });

  it('keeps Galleries available when the selected library allows it', async () => {
    galleriesAllowed = true;
    const router = renderDestination('/galleries');
    await waitFor(() => expect(requests.some((path) => path.endsWith('/galleries'))).toBe(true));
    expect(router.state.location.pathname).toBe('/galleries');
    expect(screen.queryByRole('heading', { name: 'Home' })).toBeNull();
  });

  it.each([false, true])(
    'hides cached galleries while policy resolves (expired cache: %s)',
    async (expired) => {
      galleriesAllowed = true;
      let resolvePolicy!: (response: Response) => void;
      policyRequest = new Promise((resolve) => {
        resolvePolicy = resolve;
      });
      if (expired) {
        const cachedPolicy = await policyResponse().json();
        cachedPolicy.expiresAt = '2020-01-01T00:00:00Z';
        queryClient.setQueryData(['client-policy', 'effective', 'web', 'library-1'], cachedPolicy);
      }
      queryClient.setQueryData(['velvet', 'galleries', 'library-1'], {
        pages: [
          {
            items: [
              {
                id: 'cached-gallery',
                name: 'Private cached gallery',
                items: [],
                artwork: { status: 'missing' },
              },
            ],
            nextCursor: null,
          },
        ],
        pageParams: [null],
      });
      const router = renderDestination('/galleries');
      await waitFor(() => expect(requests).toContain('/api/v1/client-policy'));
      expect(screen.queryByText('Private cached gallery')).toBeNull();
      expect(screen.queryByRole('heading', { name: 'Home' })).toBeNull();
      expect(router.state.location.pathname).toBe('/galleries');
      await act(async () => resolvePolicy(policyResponse()));
      await screen.findByRole('heading', { name: 'Galleries' });
    }
  );
});
