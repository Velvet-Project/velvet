# TanStack in Velvet Web

How the Web app uses TanStack libraries, and where direct `fetch` is allowed.

## Core Libraries

- TanStack Router owns typed route definitions, params, search state, redirects, and route loaders where the route is already migrated.
- TanStack Query owns server state, cache identity, prefetching, invalidation, and persisted query restore.
- TanStack Pacer owns explicit pacing needs such as route-intent prefetch limits, debounced search, throttled input, and queued user intent.
- TanStack Store is the preferred primitive for local app state that is not server state.
- TanStack DB remains a fit for browser-owned local collections, especially local watch history, ranking hints, and affinity inputs that must stay on the user device.
- TanStack Form, Table, and Virtual remain focused tools for forms, tabular state, and large rendered lists.

## Frontend Fetch Boundary

Client-side server-state reads belong in TanStack Query option factories in `src/platform/query/` or the owning bundled module, with stable entries in `queryKeys`. UI routes, panels, and hooks consume those factories through `useQuery` or `useInfiniteQuery`; mutations invalidate the list and detail keys they affect.

Direct browser `fetch` remains appropriate only at explicit boundaries:

- Runtime configuration (`/api/config`) and non-cacheable sign-in options (`/auth/methods`).
- User commands with immediate side effects: authentication, playback progress, media-device control, interactive-device control, and diagnostic reporting.
- Media artifacts and playback resources, such as funscripts and Jellyfin stream/item endpoints.
- Router transport warmup, where a hover intent intentionally primes an HTTP route before the route's query observer mounts.

Do not add manual request state (`useEffect` + `fetch` + local loading/error/data state) for cacheable server reads. Add or extend a query option factory and query key instead. `src/platform/query/__tests__/serverStateFetchGuardrail.test.ts` rejects every new direct `fetch` in React rendering code unless it is explicitly listed below.

### Direct-fetch audit inventory

Every remaining direct frontend fetch is classified here. Query option factories own cacheable reads; their internal transport fetches are intentional and are not rendering-lifecycle fetches.

| Boundary                                                      | Files                                                                                                                                                                                                                                                                                                                                                                                                                                          |
| ------------------------------------------------------------- | ---------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------------- |
| Bootstrap, configuration, and persisted preferences           | `src/platform/auth/signIn.ts`, `src/config/runtime.ts`, `src/modules/jellyfin/pages/JellyfinLogin.tsx`, `src/modules/user-data/userDataManager.ts`, `src/utils/userPreferences.ts`                                                                                                                                                                                                                                                                                            |
| Cacheable server reads, all owned by TanStack Query factories | `src/modules/jellyfin/jellyfinSceneQueryOptions.ts`, `src/platform/query/continueWatchingQueryOptions.ts`, `src/platform/query/deviceTokenQueryOptions.ts`, `src/platform/query/jellyfinStatsQueryOptions.ts`, `src/platform/query/playbackProgressQueryOptions.ts`, `src/platform/query/playlistQueryOptions.ts`, `src/platform/query/sessionAuthQueryOptions.ts`, `src/platform/query/versionQueryOptions.ts`, `src/plugins/availability.ts` |
| Playback commands and synchronization                         | `src/hooks/usePlaybackProgress.ts`, `src/utils/playbackUtils.ts`                                                                                                                                                                                                                                                                                                                                                                               |
| Playback media and device artifacts                           | `src/modules/interactive/timedActionScripts.ts`, `src/modules/interactive/drivers/`, `src/utils/funscript.ts`, `src/utils/mediaWarmup.ts`                                                                                                                                                                                                                                                                                                      |
| Explicit user commands and diagnostics                        | `src/platform/auth/administratorSignIn.ts`, `src/components/QuickSettingsDropdown.tsx`                                                                                                                                                                                                                                                                                                                                                             |

The only React rendering exception is `src/modules/jellyfin/pages/JellyfinLogin.tsx`. Any new `.tsx` direct fetch fails the guardrail until it is classified here and the allowlist is intentionally updated.
