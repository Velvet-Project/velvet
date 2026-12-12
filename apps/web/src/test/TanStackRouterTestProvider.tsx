import React, { createContext, useContext, useMemo } from 'react';
import {
  Outlet,
  RouterContextProvider,
  RouterProvider,
  createMemoryHistory,
  createRootRoute,
  createRoute,
  createRouter,
  parseSearchWith,
  stringifySearchWith,
} from '@tanstack/react-router';
import {
  validateScenesRouteSearch,
  validateFilmsRouteSearch,
} from '../modules/browse/sceneBrowseRouteState';
import { loadSignInMethods } from '../platform/auth/signIn';
import { validateSearchRouteSearch } from '../modules/search/searchRoute';

interface TanStackRouterTestProviderProps {
  children: React.ReactNode;
  initialEntries?: string[];
  layout?: React.ReactElement;
  renderDirect?: boolean;
}

const DEFAULT_INITIAL_ENTRIES = ['/'];

// Children and layout reach the routes through context, so a rerender with new elements
// updates the rendered tree instead of replacing the router (which would remount it empty).
interface TestRouteContent {
  children: React.ReactNode;
  layout?: React.ReactElement;
}
const TestRouteContentContext = createContext<TestRouteContent>({ children: null });
const TestRouteChildren = () => <>{useContext(TestRouteContentContext).children}</>;
const TestRouteLayout = () => useContext(TestRouteContentContext).layout ?? <Outlet />;

const TEST_ROUTE_PATHS = [
  '/',
  '/login',
  '/callback',
  '/jellyfin-login',
  '/_stats',
  '/sfw',
  '/sfw/all',
  '/sfw/starred',
  '/sfw/mail/$id',
  '/sfw/contacts',
  '/sfw/senders',
  '/sfw/labels',
  '/sfw/folders',
  '/sfw/settings',
  '/scenes',
  '/films',
  '/scene/$id',
  '/scene/$id/edit',
  '/film/$id',
  '/film/$id/edit',
  '/performers',
  '/performer/$id',
  '/performer/$id/edit',
  '/studios',
  '/studio/$id',
  '/categories',
  '/tags',
  '/images',
  '/galleries',
  '/favorites',
  '/collection',
  '/search',
  '/playlists',
  '/playlist/$id',
  '/settings',
  '/admin',
  '/admin/performers/review',
] as const;

export const TanStackRouterTestProvider: React.FC<TanStackRouterTestProviderProps> = ({
  children,
  initialEntries = DEFAULT_INITIAL_ENTRIES,
  layout,
  renderDirect = false,
}) => {
  const initialEntriesKey = JSON.stringify(initialEntries);
  const router = useMemo(() => {
    const rootRoute = createRootRoute({ component: TestRouteLayout });
    const testRoutes = TEST_ROUTE_PATHS.map((path) =>
      createRoute({
        getParentRoute: () => rootRoute,
        path: path as never,
        loader: path === '/login' ? loadSignInMethods : undefined,
        validateSearch:
          path === '/films'
            ? validateFilmsRouteSearch
            : path === '/scenes'
              ? validateScenesRouteSearch
              : path === '/search'
                ? validateSearchRouteSearch
                : undefined,
        component: TestRouteChildren,
      })
    );

    return createRouter({
      routeTree: rootRoute.addChildren(testRoutes as any),
      history: createMemoryHistory({ initialEntries: JSON.parse(initialEntriesKey) as string[] }),
      parseSearch: parseSearchWith((value) => value),
      stringifySearch: stringifySearchWith(JSON.stringify),
    });
  }, [initialEntriesKey]);

  if (renderDirect) {
    return <RouterContextProvider router={router}>{children}</RouterContextProvider>;
  }

  return (
    <TestRouteContentContext.Provider value={{ children, layout }}>
      <RouterProvider router={router} />
    </TestRouteContentContext.Provider>
  );
};
