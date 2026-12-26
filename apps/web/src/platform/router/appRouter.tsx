/* eslint-disable react-refresh/only-export-components */
import React, { Suspense } from 'react';
import { useQuery, type QueryClient } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import {
  Navigate,
  Outlet,
  RouterProvider,
  useRouterState,
  createBrowserHistory,
  createRootRouteWithContext,
  createRoute,
  createRouter,
  lazyRouteComponent,
  parseSearchWith,
  redirect,
  stringifySearchWith,
  useParams,
  useSearch,
  type RouterHistory,
} from '@tanstack/react-router';
import { trackBrowseNavigation } from '../performance/journeys';
import Layout from '../../components/Layout';
import PrivateRoute from '../../components/PrivateRoute';
import ScrollToTop from '../../components/ScrollToTop';
import ErrorBoundary from '../../components/ErrorBoundary';
import { RouteErrorState, RouteNotFound } from '../../components/RouteBoundaryStates';
import { AppDetectors } from '../../app/AppDetectors';
import LoadErrorState from '../../components/LoadErrorState';
import { useCollectionsAvailability } from '../../app/context/CollectionsProvider';
import { parseImagesRouteSearch } from '../../modules/browse/catalogBrowseRouteState';
import {
  validateScenesRouteSearch,
  validateFilmsRouteSearch,
} from '../../modules/browse/sceneBrowseRouteState';
import { validatePerformerRouteSearch } from '../../modules/browse/performerBrowseRouteState';
import { validateStudioRouteSearch } from '../../modules/browse/studioBrowseRouteState';
import { validateTagRouteSearch } from '../../modules/browse/tagBrowseRouteState';
import { validateSearchRouteSearch } from '../../modules/search/searchRoute';
import { validateSceneRouteSearch } from '../../modules/clips/clipRange';
import { createAppScrollSurfaceReset } from './appScrollRestoration';
import { trackHistoryActions } from './historyActions';
import { loadSignInMethods } from '../auth/signIn';
import { titleRoute, titleEditRoute } from './titleRoute';
import {
  canonicalSceneQueryOptions,
  isCanonicalSceneId,
  sceneIdentityQueryOptions,
} from '../velvet/canonicalSceneQueries';
import { loadSceneRoute, loadScenesRoute } from './routeLoaders';
import { queryClient as appQueryClient } from '../query/client';
import { useReducedMotion } from '../velvet/webMotionPolicy';

const Login = lazyRouteComponent(() => import('../../app/pages/Login'));
const Callback = lazyRouteComponent(() => import('../../app/pages/Callback'));
const Homepage = lazyRouteComponent(() => import('../../app/pages/Homepage'));
const SFWLayout = lazyRouteComponent(() => import('../../components/sfw/SFWLayout'));
const SFWInbox = lazyRouteComponent(() => import('../../app/pages/sfw/SFWInbox'));
const SFWAllMail = lazyRouteComponent(() => import('../../app/pages/sfw/SFWAllMail'));
const SFWStarred = lazyRouteComponent(() => import('../../app/pages/sfw/SFWStarred'));
const SFWMailView = lazyRouteComponent(() => import('../../app/pages/sfw/SFWMailView'));
const SFWContacts = lazyRouteComponent(
  () => import('../../app/pages/sfw/MailDirectory'),
  'SFWContacts'
);
const SFWSenders = lazyRouteComponent(
  () => import('../../app/pages/sfw/MailDirectory'),
  'SFWSenders'
);
const SFWLabels = lazyRouteComponent(
  () => import('../../app/pages/sfw/MailDirectory'),
  'SFWLabels'
);
const SFWFolders = lazyRouteComponent(() => import('../../app/pages/sfw/SFWFolders'));
const SFWMailSettings = lazyRouteComponent(() => import('../../components/sfw/SFWMailSettings'));
const Scenes = lazyRouteComponent(() => import('../../app/pages/CanonicalScenes'));
const SceneDetail = lazyRouteComponent(() => import('../../app/pages/CanonicalSceneDetail'));
const CanonicalEntities = lazyRouteComponent(() => import('../../app/pages/CanonicalEntities'));
const CanonicalEntityDetail = lazyRouteComponent(
  () => import('../../app/pages/CanonicalEntityDetail')
);
const CanonicalPerformerEdit = lazyRouteComponent(
  () => import('../../app/pages/CanonicalPerformerEdit')
);
const CanonicalStudioEdit = lazyRouteComponent(() => import('../../app/pages/CanonicalStudioEdit'));
const Images = lazyRouteComponent(() => import('../../app/pages/Images'));
const Galleries = lazyRouteComponent(() => import('../../app/pages/Galleries'));
const Search = lazyRouteComponent(() => import('../../app/pages/Search'));
const NewReleases = lazyRouteComponent(() => import('../../app/pages/NewReleases'));
const Favorites = lazyRouteComponent(() => import('../../app/pages/Favorites'));
const Playlists = lazyRouteComponent(() => import('../../app/pages/Playlists'));
const PlaylistDetail = lazyRouteComponent(() => import('../../app/pages/PlaylistDetail'));
const JellyfinLogin = lazyRouteComponent(
  () => import('../../modules/jellyfin/pages/JellyfinLogin')
);
const Stats = lazyRouteComponent(() => import('../../app/pages/Stats'));
const Settings = lazyRouteComponent(() => import('../../app/pages/Settings'));
const Admin = lazyRouteComponent(() => import('../../app/pages/Admin'));
const AdminPerformerReview = lazyRouteComponent(
  () => import('../../app/pages/AdminPerformerReview')
);

export const RouteFallback: React.FC = () => (
  <div
    role="status"
    aria-label={t`Loading page`}
    className="flex min-h-[240px] items-center justify-center bg-noir-950 text-pearl-100"
  >
    <div
      className="h-8 w-8 animate-spin rounded-full border-b-2 border-pearl-50"
      aria-hidden="true"
    />
  </div>
);

const renderWithSuspense = (element: React.ReactElement) => (
  <Suspense fallback={<RouteFallback />}>{element}</Suspense>
);

type Preloadable = { preload?: () => Promise<void> | undefined };
type PreloadableComponent = (() => React.ReactElement) & Preloadable;
type LazyPage = React.ComponentType & Preloadable;

// Wraps a lazy page so the route still renders it with fixed props or an extra gate, while
// keeping the page's `preload` so the router can fetch its code before rendering the route.
const routePage = (page: Preloadable, render: () => React.ReactElement): PreloadableComponent =>
  Object.assign(() => render(), { preload: page.preload });

const adminPage = (Page: LazyPage) =>
  routePage(Page, () => (
    <PrivateRoute requireAdmin>
      <Page />
    </PrivateRoute>
  ));

// Observe the page's loaded title without starting any reads outside its access gate.
// Old links, playlists and aliases can point to the other type after a reclassification.
const TitlePage = ({ kind, edit = false }: { kind: 'scene' | 'film'; edit?: boolean }) => {
  const { id = '' } = useParams({ strict: false });
  const alias = useQuery({ ...sceneIdentityQueryOptions(id), enabled: false });
  const sceneId = isCanonicalSceneId(id) ? id : (alias.data ?? '');
  const { data: type } = useQuery({
    ...canonicalSceneQueryOptions(sceneId),
    enabled: false,
    select: (scene) => scene.contentType,
  });
  // Once editing starts, let Save finish its own navigation even if it changes the type.
  const mismatched = (type === 'scene' || type === 'film') && type !== kind;
  const [editingId, setEditingId] = React.useState('');
  React.useEffect(() => {
    if (edit && type && !mismatched) setEditingId(id);
  }, [edit, type, mismatched, id]);
  if (mismatched && editingId !== id) {
    return (
      <Navigate
        to={edit ? titleEditRoute(type) : titleRoute(type)}
        params={{ id }}
        replace
        search={true}
        hash={true}
        state={true}
        resetScroll={false}
      />
    );
  }
  return <SceneDetail />;
};

const titlePage = (kind: 'scene' | 'film', edit = false) => {
  const page = routePage(SceneDetail, () => <TitlePage kind={kind} edit={edit} />);
  return edit ? adminPage(page) : page;
};

// Keep canonical image deep links available; old browse links now open photo galleries.
const LegacyImagesRoute = () => {
  const { library, image } = parseImagesRouteSearch(
    useSearch({ strict: false }) as Record<string, unknown>
  );
  return image ? (
    <Images />
  ) : (
    <Navigate to="/galleries" search={library ? { library } : {}} replace />
  );
};

const CollectionAccess: React.FC<{ children: React.ReactNode }> = ({ children }) => {
  const { available, isLoading, retry, offline, throttled, retryAt } = useCollectionsAvailability();
  if (!available && retry)
    return (
      <LoadErrorState
        title={t`Could not load collections.`}
        onRetry={retry}
        retryAt={retryAt}
        description={
          offline
            ? t`You’re offline. Reconnect to load your collection.`
            : throttled
              ? t`Too many requests. Please wait before trying again.`
              : t`Collection access could not be verified. Try again.`
        }
      />
    );
  if (isLoading && !available)
    return <p role="status" className="p-6 text-pearl-400">{t`Loading…`}</p>;
  if (!available)
    return (
      <p
        role="status"
        className="p-6 text-pearl-400"
      >{t`Collections are unavailable on this server.`}</p>
    );
  return children;
};

const collectionsPage = (Page: LazyPage) =>
  routePage(Page, () => (
    <CollectionAccess>
      <Page />
    </CollectionAccess>
  ));

const RootRouteShell: React.FC = () => (
  <>
    <ScrollToTop />
    <AppDetectors>
      <Outlet />
    </AppDetectors>
  </>
);

// The main app shell is a pathless layout route: it renders once and stays mounted while the
// user moves between its child pages, so the persistent mini player keeps playing.
const MainShellLayout: React.FC = () => (
  <PrivateRoute>
    <ErrorBoundary>
      <Layout />
    </ErrorBoundary>
  </PrivateRoute>
);

const SfwShellLayout: React.FC = () => (
  <PrivateRoute>
    <ErrorBoundary>{renderWithSuspense(<SFWLayout />)}</ErrorBoundary>
  </PrivateRoute>
);

const PerformersPage = routePage(CanonicalEntities, () => <CanonicalEntities kind="performer" />);
const StudiosPage = routePage(CanonicalEntities, () => <CanonicalEntities kind="studio" />);
// Categories is the tag browse page: featured tiles above the full tag directory.
const CategoriesPage = routePage(CanonicalEntities, () => (
  <CanonicalEntities kind="tag" featured />
));

// The old Tags address keeps working: it opens Categories with the same directory state.
const LegacyTagsRoute = () => {
  const search = useSearch({ strict: false }) as Record<string, unknown>;
  return <Navigate to="/categories" search={search} replace />;
};
const PerformerDetailPage = routePage(CanonicalEntityDetail, () => (
  <CanonicalEntityDetail kind="performer" />
));
const StudioDetailPage = routePage(CanonicalEntityDetail, () => (
  <CanonicalEntityDetail kind="studio" />
));

// Velvet's existing URLs use plain query values (for example, `interactive=true`),
// rather than TanStack Router's JSON-aware default encoding. Keep that public URL
// contract stable while routes are progressively migrated to native router APIs.
const parseLegacySearch = parseSearchWith((value) => value);
const stringifyLegacySearch = stringifySearchWith(JSON.stringify);

// Addresses of removed surfaces, including anything below them: the Big Screen (TV browser)
// surface, the headset landing page and scene player, and the in-browser VR hub.
const RETIRED_SURFACE_PATHS = [
  '/hub',
  '/hub/$',
  '/tv',
  '/tv/$',
  '/bigscreen',
  '/bigscreen/$',
  '/bigscreen-landing',
  '/vr',
  '/vr/$',
  '/vr-landing',
];

// The administration pages that once lived under Settings and the Administration sections they
// are now.
const SETTINGS_ADMIN_REDIRECTS = [
  { path: '/settings/client-policy', hash: 'client-policy' },
  { path: '/settings/people-identification', hash: 'people-identification' },
] as const;

export interface AppRouterContext {
  /** The app's one TanStack Query client; loaders warm the cache the pages read. */
  queryClient: QueryClient;
}

const createAppRouteTree = () => {
  const rootRoute = createRootRouteWithContext<AppRouterContext>()({
    component: RootRouteShell,
  });

  const mainShellRoute = createRoute({
    getParentRoute: () => rootRoute,
    id: 'main-shell',
    component: MainShellLayout,
  });

  const sfwShellRoute = createRoute({
    getParentRoute: () => rootRoute,
    id: 'sfw-shell',
    component: SfwShellLayout,
  });

  const standaloneRoutes = [
    createRoute({
      getParentRoute: () => rootRoute,
      path: '/login',
      loader: loadSignInMethods,
      gcTime: 0,
      preload: false,
      validateSearch: (search) =>
        typeof search.returnTo === 'string' ? { returnTo: search.returnTo } : {},
      component: Login,
    }),
    createRoute({
      getParentRoute: () => rootRoute,
      path: '/callback',
      component: Callback,
    }),
    createRoute({
      getParentRoute: () => rootRoute,
      path: '/jellyfin-login',
      component: JellyfinLogin,
    }),
    // Velvet Web has no TV browser surface, /vr headset pages or /hub; their old
    // addresses open Home.
    ...RETIRED_SURFACE_PATHS.map((path) =>
      createRoute({
        getParentRoute: () => rootRoute,
        path,
        beforeLoad: () => {
          throw redirect({ to: '/', replace: true });
        },
      })
    ),
    createRoute({
      getParentRoute: () => rootRoute,
      path: '/_stats',
      component: Stats,
    }),
    createRoute({
      getParentRoute: () => rootRoute,
      path: '/favorites',
      // Redirect before leaving the main shell and tearing down its player.
      beforeLoad: () => {
        throw redirect({ to: '/collection', replace: true });
      },
    }),
  ];

  const sfwRoutes = [
    createRoute({ getParentRoute: () => sfwShellRoute, path: '/sfw', component: SFWInbox }),
    createRoute({ getParentRoute: () => sfwShellRoute, path: '/sfw/all', component: SFWAllMail }),
    createRoute({
      getParentRoute: () => sfwShellRoute,
      path: '/sfw/starred',
      component: SFWStarred,
    }),
    createRoute({
      getParentRoute: () => sfwShellRoute,
      path: '/sfw/mail/$id',
      component: SFWMailView,
    }),
    createRoute({
      getParentRoute: () => sfwShellRoute,
      path: '/sfw/contacts',
      component: SFWContacts,
    }),
    createRoute({
      getParentRoute: () => sfwShellRoute,
      path: '/sfw/senders',
      component: SFWSenders,
    }),
    createRoute({
      getParentRoute: () => sfwShellRoute,
      path: '/sfw/labels',
      component: SFWLabels,
    }),
    createRoute({
      getParentRoute: () => sfwShellRoute,
      path: '/sfw/folders',
      component: SFWFolders,
    }),
    createRoute({
      getParentRoute: () => sfwShellRoute,
      path: '/sfw/settings',
      component: SFWMailSettings,
    }),
  ];

  const mainRoutes = [
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/',
      component: Homepage,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/films',
      validateSearch: validateFilmsRouteSearch,
      loaderDeps: ({ search }) => ({ search }),
      loader: ({ context, deps }) => loadScenesRoute(context.queryClient, deps.search),
      component: Scenes,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/scenes',
      validateSearch: validateScenesRouteSearch,
      loaderDeps: ({ search }) => ({ search }),
      // Waits for the first page so the grid opens filled; a failed read still opens the page.
      loader: ({ context, deps }) => loadScenesRoute(context.queryClient, deps.search),
      component: Scenes,
    }),
    ...(['scene', 'film'] as const).flatMap((kind) => [
      createRoute({
        getParentRoute: () => mainShellRoute,
        path: titleRoute(kind),
        validateSearch: validateSceneRouteSearch,
        // Start reads without holding navigation while the page shows cached artwork.
        loader: ({ context, params }) => {
          void loadSceneRoute(context.queryClient, params.id);
        },
        component: titlePage(kind),
      }),
      createRoute({
        getParentRoute: () => mainShellRoute,
        path: titleEditRoute(kind),
        component: titlePage(kind, true),
      }),
    ]),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/performers',
      validateSearch: validatePerformerRouteSearch,
      component: PerformersPage,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/performer/$id',
      component: PerformerDetailPage,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/performer/$id/edit',
      component: adminPage(CanonicalPerformerEdit),
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/studios',
      validateSearch: validateStudioRouteSearch,
      component: StudiosPage,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/studio/$id',
      component: StudioDetailPage,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/studio/$id/edit',
      component: adminPage(CanonicalStudioEdit),
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/categories',
      validateSearch: validateTagRouteSearch,
      component: CategoriesPage,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/tags',
      component: LegacyTagsRoute,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/images',
      component: LegacyImagesRoute,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/galleries',
      component: Galleries,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/releases',
      component: collectionsPage(NewReleases),
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/collection',
      validateSearch: (search: Record<string, unknown>): { tab?: string } =>
        typeof search.tab === 'string' ? { tab: search.tab } : {},
      component: collectionsPage(Favorites),
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/search',
      validateSearch: validateSearchRouteSearch,
      component: Search,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/playlists',
      component: collectionsPage(Playlists),
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/playlist/$id',
      component: collectionsPage(PlaylistDetail),
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/settings',
      component: Settings,
    }),
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/admin',
      component: adminPage(Admin),
    }),
    // Administration → Performers → Review: the possible-same-performer queue.
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '/admin/performers/review',
      validateSearch: (search: Record<string, unknown>): { library?: string } =>
        typeof search.library === 'string' && search.library ? { library: search.library } : {},
      component: adminPage(AdminPerformerReview),
    }),
    // Client policy and People Identification moved from Settings to Administration.
    // Their old addresses, from bookmarks and deep links, open the new sections.
    ...SETTINGS_ADMIN_REDIRECTS.map(({ path, hash }) =>
      createRoute({
        getParentRoute: () => mainShellRoute,
        path,
        beforeLoad: () => {
          throw redirect({ to: '/admin', hash, replace: true });
        },
      })
    ),
    // Any other address renders not found inside the shell, keeping navigation available.
    createRoute({
      getParentRoute: () => mainShellRoute,
      path: '$',
      component: RouteNotFound,
    }),
  ];

  return rootRoute.addChildren([
    ...standaloneRoutes,
    sfwShellRoute.addChildren(sfwRoutes),
    mainShellRoute.addChildren(mainRoutes),
  ]);
};

export interface CreateAppRouterOptions {
  history?: RouterHistory;
  /** Defaults to the app's query client; tests pass their own. */
  context?: Partial<AppRouterContext>;
}

export const createAppRouter = ({ history, context }: CreateAppRouterOptions = {}) => {
  const scrollSurfaceReset = createAppScrollSurfaceReset();
  const router = createRouter({
    routeTree: createAppRouteTree(),
    history: history ?? createBrowserHistory(),
    context: { queryClient: context?.queryClient ?? appQueryClient },
    defaultPreload: 'intent',
    defaultPreloadDelay: 120,
    // Loaders only warm TanStack Query, which owns staleness; always run them so a preload
    // or navigation reuses fresh cached data and refetches stale data.
    defaultPreloadStaleTime: 0,
    defaultPendingComponent: RouteFallback,
    defaultErrorComponent: RouteErrorState,
    defaultNotFoundComponent: RouteNotFound,
    defaultViewTransition: true,
    scrollRestoration: true,
    scrollToTopSelectors: [scrollSurfaceReset.selector],
    parseSearch: parseLegacySearch,
    stringifySearch: stringifyLegacySearch,
  });
  router.subscribe('onBeforeNavigate', ({ fromLocation, toLocation, pathChanged }) => {
    if (fromLocation && pathChanged) trackBrowseNavigation(toLocation.pathname);
  });
  scrollSurfaceReset.attach(router);
  trackHistoryActions(router.history);
  return router;
};

export const appRouter = createAppRouter();

declare module '@tanstack/react-router' {
  interface Register {
    router: typeof appRouter;
  }
}

export const AppRouterProvider = ({ router = appRouter }: { router?: typeof appRouter }) => {
  const reducedMotion = useReducedMotion();
  // There is no previous page to fade on startup. Waiting for a browser
  // snapshot here can leave the root empty until the compositor wakes up.
  const ready = useRouterState({ router, select: (state) => !!state.resolvedLocation });
  return <RouterProvider router={router} defaultViewTransition={ready && !reducedMotion} />;
};
