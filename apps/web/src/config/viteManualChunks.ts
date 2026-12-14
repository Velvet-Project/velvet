// Rollup moves the unassigned dependencies of a manual chunk into that chunk. Anything the
// player shares with first-paint code (Vite's runtime helpers, floating-ui via Headless UI)
// therefore needs an explicit home, or the entry ends up statically importing the player.
const VITE_RUNTIME_HELPERS = [
  '\0vite/preload-helper',
  '\0vite/modulepreload-polyfill',
  '\0commonjsHelpers',
];

// These glyphs are only used by featured category tiles. Let the bundler keep them with the tiles.
const FEATURED_CATEGORY_ICONS =
  /\/24\/outline\/(?:esm\/)?(?:Gift|GlobeEuropeAfrica|ShoppingBag|Swatch)Icon\.js$/;

const FLOATING_UI_REACT = /\/@floating-ui\/react(?:-dom)?\//;

export function getManualChunkName(id: string): string | undefined {
  if (VITE_RUNTIME_HELPERS.some((helper) => id.startsWith(helper))) {
    // vendor-react is always eager, so the helpers cost no extra request.
    return 'vendor-react';
  }

  if (!id.includes('node_modules')) {
    return;
  }

  // Shared by the shell and Home. Keep the small navigation hooks in one request.
  if (
    /\/@tanstack\/react-router\/.*\/(useLocation|useMatch|useNavigate|useSearch|useRouter)\.js$/.test(
      id
    )
  ) {
    return 'router-hooks';
  }

  if (id.includes('/@heroicons/')) {
    return FEATURED_CATEGORY_ICONS.test(id) ? undefined : 'vendor-icons';
  }

  if (id.includes('/@floating-ui/')) {
    // The React bindings serve Headless UI only; the player needs just the DOM layer.
    return FLOATING_UI_REACT.test(id) ? undefined : 'vendor-floating-ui';
  }

  if (id.includes('/hls.js/')) {
    return 'vendor-hls';
  }

  if (id.includes('/@vidstack/') || id.includes('/media-icons/')) {
    return 'vendor-player';
  }

  if (
    id.includes('/node_modules/react/') ||
    id.includes('/node_modules/react-dom/') ||
    id.includes('/node_modules/scheduler/')
  ) {
    return 'vendor-react';
  }

  if (id.includes('/three/examples/')) {
    return 'vendor-xr-examples';
  }

  // three resolves to build/three.module.js (+ three.core.js), not /three/src/, so it cannot be
  // split further by path. Only the lazily loaded VR180 surface imports it.
  if (id.includes('/three/')) {
    return 'vendor-three';
  }

  if (id.includes('/graphql/') || id.includes('/ts-invariant/') || id.includes('/optimism/')) {
    return 'vendor-graphql';
  }
}

// Rolldown (Vite 8) puts a module in the highest-priority group that captures it, and a group
// also captures the dependencies of its modules. Ranking the shared first-paint chunks above the
// lazily loaded vendors keeps, for example, the preload helper out of vendor-player.
const CHUNK_PRIORITY = [
  'vendor-react',
  'vendor-floating-ui',
  'vendor-icons',
  'router-hooks',
  'vendor-graphql',
  'vendor-hls',
  'vendor-three',
  'vendor-xr-examples',
  'vendor-player',
] as const;

// The app shell's scroll surface context, used by lazily loaded grid helpers too. In a chunk of
// its own (it has no dependencies of its own), so a helper depends on that context, not the whole shell.
const APP_SCROLL_SURFACE_CONTEXT = /\/src\/app\/context\/AppScrollSurfaceContext\.ts$/;

export const manualChunkGroups = [
  ...CHUNK_PRIORITY.map((name, index) => ({
    name,
    test: (id: string) => getManualChunkName(id) === name,
    priority: CHUNK_PRIORITY.length - index + 1,
  })),
  // Keep small, related dependencies in the same request without bringing
  // their lazy consumers (player, gallery or editors) into Home.
  {
    name: 'card-artwork',
    test: (id: string) =>
      /\/src\/platform\/velvet\/(generatedAssetsSdk|catalogArtworkQueries)\.ts$/.test(id),
    includeDependenciesRecursively: false,
    priority: 1,
  },
  {
    name: 'card-menu',
    test: (id: string) => /\/src\/components\/(CardAction|useCardMenu)\.tsx$/.test(id),
    includeDependenciesRecursively: false,
    priority: 1,
  },
  // Startup always needs these together. Keep the generated SDK and lazy
  // account journal outside the group so the bootstrap stays small.
  {
    name: 'account-bootstrap',
    test: (id: string) =>
      /\/src\/(modules\/user-data\/(module|accountBuckets|userDataHome|userDataAvailability)|platform\/(query\/sessionAuthQueryOptions|auth\/accountCheck|velvet\/userDataCapability))\.ts$/.test(
        id
      ),
    includeDependenciesRecursively: false,
    priority: 1,
  },
  {
    name: 'app-scroll-surface',
    test: (id: string) => APP_SCROLL_SURFACE_CONTEXT.test(id),
    priority: 1,
  },
];
