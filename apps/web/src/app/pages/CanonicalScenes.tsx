import InternalLink from '../../platform/router/InternalLink';
import { verticalVideoCandidates } from '../../modules/browse/verticalVideo';
import { useFilmLayout, setFilmLayout } from '../../hooks/useFilmLayout';
import React, { useCallback, useEffect, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useNavigate, useSearch } from '@tanstack/react-router';
import {
  useInfiniteQuery,
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
} from '@tanstack/react-query';
import { CheckCircleIcon, MagnifyingGlassIcon, XMarkIcon } from '@heroicons/react/24/outline';
import { plural, t } from '@lingui/core/macro';

import { saveCanonicalContinuation } from '../../modules/playback/continuationStore';
import {
  canonicalSceneBrowseRequest,
  canonicalScenesQueryOptions,
  requestedSceneBrowseLibrary,
} from '../../modules/browse/canonicalSceneBrowseQuery';
import { sceneWindowOffset } from '../../modules/browse/scenePageWindow';
import SaveSearchButton from '../../components/SaveSearchButton';
import { browseActionClassName } from '../../components/browseActionClassName';
import BrowsePageHeader, { BrowseFilterPanel } from '../../components/BrowsePageHeader';
import StudioArtwork from '../../components/StudioArtwork';
import type { StudioArtworkSource } from '../../components/studioArtworkChoice';
import CanonicalSceneCard from '../../components/CanonicalSceneCard';
import VirtualSceneGrid from '../../components/VirtualSceneGrid';
import { useSceneGridColumnCount } from '../../components/virtualSceneGridLayout';
import LoadErrorState from '../../components/LoadErrorState';
import { posterGridClassName, sceneGridClassName } from '../../components/sceneGridLayout';
import { useOpenClip } from '../../hooks/useOpenClip';
import { useRefreshUnwatched } from '../../hooks/useRefreshUnwatched';
import { useSessionHistory } from '../../hooks/useSessionHistory';
import { EXCLUDED_ENTITY_LIMITS } from '../../platform/settings/entityExclusions';
import BlockLimitNote from '../../components/BlockLimitNote';
import { useScopedClientPolicy } from '../context/ClientPolicyProvider';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { useSettings } from '../context/SettingsProvider';
import { librarySourcesQuery } from '../../platform/admin/librarySourcesQueries';
import { hasAdminAccess } from '../../platform/admin/access';
import { getCatalogEntity } from '../../platform/admin/catalogEntitiesApi';
import { refreshOperationalJobs } from '../../platform/admin/jobsQueries';
import { queryKeys } from '../../platform/query/keys';
import { startJourney } from '../../platform/performance/journeys';
import { useBrowseReady } from '../../platform/performance/useJourney';
import { librariesQueryOptions, browseLibraryId } from '../../platform/velvet/librarySelection';

import { CatalogVisibility } from '../../platform/velvet/catalogVisibility';
import { randomUUID } from '../../utils/randomUUID';

const ProvisionalTitles = React.lazy(() => import('./ProvisionalTitles'));

// Search params owned by the filter form; everything else in the URL is kept on submit.
const FORM_SEARCH_KEYS = [
  'q',
  'sort',
  'dir',
  'period',
  'releaseYear',
  'length',
  'interactive',
  'organization',
  'fingerprint',
  'sourceId',
] as const;
// The grid pages in memory today, but a stale cursor must never survive a new filter set.
const PAGINATION_SEARCH_KEYS = ['cursor', 'page'] as const;

type ScenesSearch = Record<string, unknown>;
type EntityListKey = 'performers' | 'studios' | 'tags';

interface ActiveFilter {
  key: string;
  typeLabel?: string;
  label: string;
  next: ScenesSearch;
  /** A studio filter's studio, for its mark or monogram. */
  studio?: StudioArtworkSource;
}

// Placeholder cards for the first page; enough to cover the first rows at every grid width.
const SKELETON_CARD_COUNT = 10;

// Plain markup rather than a component: it adds no render work to the loading commits.
const renderSceneGridSkeleton = (isFilm: boolean, portrait: boolean) => (
  <div data-testid="scene-grid-skeleton" role="status" aria-busy="true" className="mt-3">
    <span className="sr-only">{isFilm ? t`Loading films…` : t`Loading scenes…`}</span>
    <ul aria-hidden="true" className={portrait ? posterGridClassName : sceneGridClassName}>
      {Array.from({ length: SKELETON_CARD_COUNT }, (_, index) => (
        <li
          key={index}
          data-skeleton-card
          className="overflow-hidden rounded-lg border border-noir-700/60 bg-noir-850"
        >
          <div
            className={`${portrait ? (isFilm ? 'aspect-[2/3]' : 'aspect-[9/16]') : 'aspect-video'} animate-pulse bg-noir-800 motion-reduced:animate-none`}
          />
          <div className="min-h-24 space-y-1 p-2">
            <div className="h-10 rounded bg-noir-800" />
            <div className="h-4 w-2/3 rounded bg-noir-800" />
          </div>
        </li>
      ))}
    </ul>
  </div>
);

const withoutKeys = (search: ScenesSearch, keys: readonly string[]): ScenesSearch => {
  const next = { ...search };
  keys.forEach((key) => delete next[key]);
  return next;
};

const withoutListValue = (
  search: ScenesSearch,
  key: EntityListKey,
  values: string[],
  removed: string
): ScenesSearch => {
  // Tags also accept the legacy single `tag` param; removing a tag rewrites both.
  const next = withoutKeys(search, key === 'tags' ? ['tags', 'tag'] : [key]);
  const remaining = values.filter((value) => value !== removed);
  if (remaining.length > 0) next[key] = remaining.join(',');
  return next;
};

const emptySelection = { scope: '', ids: [] as string[] };

const CanonicalScenes: React.FC = () => {
  const { scanning = false } = React.useContext(CatalogVisibility);
  const [waiting, setWaiting] = useState(false);
  const search = useSearch({ strict: false }) as Record<string, unknown>;
  const navigate = useNavigate();
  const { user } = useSessionAuth();
  const {
    vrFilter,
    contentCategory,
    excludedEntities,
    addExcludedEntity,
    removeExcludedEntity,
    watchedSceneVisibility,
    setWatchedSceneVisibility,
  } = useSettings();
  const { history: watched } = useSessionHistory();
  const { clip, openClip, closeClip } = useOpenClip({ history: watched });
  const isAdmin = hasAdminAccess(user);
  const filterButton = useRef<HTMLButtonElement>(null);
  const [filtersOpen, setFiltersOpen] = useState(false);
  const closeFilters = useCallback(() => setFiltersOpen(false), []);
  const request = canonicalSceneBrowseRequest(search, {
    isAdmin,
    vrFilter,
    contentCategory,
    excludedEntities,
    watchedSceneVisibility,
  });
  const { route, query, organization, fingerprint, hasLegacyEntityFilter } = request;
  const librariesQuery = useQuery(librariesQueryOptions());
  const libraryId = browseLibraryId(librariesQuery.data, requestedSceneBrowseLibrary(search));
  // Names of entities picked in this view; the pickers search on the server.
  const [pickedNames, setPickedNames] = useState<Record<string, string>>({});
  const rememberName = useCallback(
    (entity: { id: string; name: string }) =>
      setPickedNames((current) =>
        current[entity.id] === entity.name ? current : { ...current, [entity.id]: entity.name }
      ),
    []
  );
  const clientPolicy = useScopedClientPolicy(libraryId);
  const { contentType, sourceId, releaseYear, orientation } = request.sceneOptions;
  const { wide, choice } = useFilmLayout();
  const isFilm = contentType === 'film';
  const heading = isFilm ? t`Films` : t`Scenes`;
  const sources = useQuery(
    librarySourcesQuery(isAdmin && (filtersOpen || sourceId) ? libraryId : null)
  );
  const browseOptions = canonicalScenesQueryOptions(libraryId, request);
  const scenesQuery = useInfiniteQuery({
    ...browseOptions,
    // Refresh the first page as videos arrive without reloading an entire scroll history.
    // The clip viewer plays from this list, so nothing leaves it while it is open.
    refetchInterval: ({ state }) =>
      scanning && !clip && state.data?.pages.length === 1 ? 30_000 : false,
  });
  useRefreshUnwatched(
    request.sceneOptions.watched !== undefined && browseOptions.queryKey,
    clip !== undefined,
    watched.length === 0
  );
  const queryClient = useQueryClient();
  const previousScan = useRef(false);
  useEffect(() => {
    if (previousScan.current && !scanning && scenesQuery.data?.pages.length === 1) {
      void queryClient.invalidateQueries({ queryKey: browseOptions.queryKey, exact: true });
    }
    previousScan.current = scanning;
  }, [scanning, scenesQuery.data, queryClient, browseOptions.queryKey]);
  const scenes = useMemo(
    () => scenesQuery.data?.pages.flatMap((page) => page.items) ?? [],
    [scenesQuery.data]
  );
  const clips = useMemo(
    () => (orientation === 'portrait' ? verticalVideoCandidates(scenes) : []),
    [orientation, scenes]
  );
  const sceneNames = useMemo(() => {
    const names = new Map<string, string>();
    for (const scene of scenes) {
      for (const group of [scene.performers, scene.studios, scene.tags]) {
        for (const entity of group) names.set(entity.id, entity.name);
      }
    }
    return names;
  }, [scenes]);
  const sceneOffset = sceneWindowOffset(scenesQuery.data?.pages ?? []);
  // Only the first visible row asks for high-priority artwork.
  const vertical = orientation === 'portrait';
  const portrait = vertical || (isFilm && !wide);
  const columnCount = useSceneGridColumnCount(portrait);
  const { fetchNextPage, fetchPreviousPage } = scenesQuery;
  // A page read never cancels a refetch already running; it waits for it instead.
  const loadNextScenes = useCallback(() => {
    startJourney('browse_page');
    return fetchNextPage({ cancelRefetch: false });
  }, [fetchNextPage]);
  const loadPreviousScenes = useCallback(
    () => fetchPreviousPage({ cancelRefetch: false }),
    [fetchPreviousPage]
  );
  // One open callback for every card keeps the memoized cards stable across pages.
  const loadedScenes = useRef(scenes);
  useLayoutEffect(() => {
    loadedScenes.current = scenes;
  }, [scenes]);
  const openScene = useCallback((sceneId: string) => {
    saveCanonicalContinuation(
      loadedScenes.current.map((item) => ({
        canonicalSceneId: item.id,
        availability: 'available',
      })),
      sceneId
    );
  }, []);
  const selectionScope = JSON.stringify([libraryId, query, request.sceneOptions]);
  const playVertical = useCallback(
    (id: string) => openClip(id, selectionScope),
    [openClip, selectionScope]
  );
  const [selection, setSelection] = useState(emptySelection);
  const canFingerprint = isAdmin && fingerprint === 'missing';
  // Every selected scene was loaded when it was picked; one whose page has since left the bounded
  // window stays selected, and a new filter or library clears the selection.
  const selecting = isAdmin && selection.scope === selectionScope;
  const selectedIds = new Set(selecting ? selection.ids : []);
  const selectionButton = useRef<HTMLButtonElement>(null);
  const clearSelection = useCallback(() => setSelection(emptySelection), []);
  useEffect(clearSelection, [selectionScope, isAdmin, clearSelection]);
  useEffect(closeClip, [selectionScope, closeClip]);
  useEffect(() => {
    if (!selecting && !filtersOpen) return;
    const escape = (event: KeyboardEvent) => {
      if (event.key !== 'Escape' || event.defaultPrevented) return;
      if (filtersOpen) {
        setFiltersOpen(false);
        return;
      }
      if (event.target instanceof Element && event.target.closest('dialog, [role="dialog"]'))
        return;
      clearSelection();
      selectionButton.current?.focus({ preventScroll: true });
    };
    window.addEventListener('keydown', escape);
    return () => window.removeEventListener('keydown', escape);
  }, [clearSelection, filtersOpen, selecting]);
  const bulkMutation = useMutation({
    mutationFn: async (input: {
      action: 'fingerprint' | 'metadata';
      scope: string;
      libraryId: string;
      ids: string[];
      nonce: string;
    }) => {
      if (input.action === 'metadata') {
        const { queueSceneMetadataRefresh } = await import('../../platform/admin/metadataQueries');
        return {
          ...input,
          ...(await queueSceneMetadataRefresh(
            queryClient,
            input.libraryId,
            input.ids,
            input.nonce,
            { isFilm: () => isFilm }
          )),
        };
      }
      const { forceSceneFingerprint } = await import('../../platform/admin/metadataApi');
      const accepted: string[] = [];
      const failed: string[] = [];
      // Submit in order with bounded load; the server owns durable execution and deduplication.
      for (const id of input.ids) {
        try {
          await forceSceneFingerprint(input.libraryId, id);
          accepted.push(id);
        } catch {
          failed.push(id);
        }
      }
      return { ...input, accepted, failed, requestCount: accepted.length, providerCount: 0 };
    },
    onSuccess: (result) => {
      setSelection((current) =>
        current.scope === result.scope ? { scope: result.scope, ids: result.failed } : current
      );
      if (result.action === 'fingerprint') {
        void refreshOperationalJobs(queryClient);
        void queryClient.invalidateQueries({
          queryKey: queryKeys.libraryFingerprints(result.libraryId),
        });
      }
    },
  });
  const bulkResult = bulkMutation.data?.scope === selectionScope ? bulkMutation.data : undefined;
  const submitSelection = (action: 'fingerprint' | 'metadata') => {
    const retry =
      action === 'metadata' &&
      bulkResult?.action === 'metadata' &&
      [...selectedIds].every((id) => bulkResult.failed.includes(id));
    bulkMutation.mutate({
      action,
      scope: selectionScope,
      libraryId,
      ids: [...selectedIds],
      nonce: retry ? bulkResult.nonce : randomUUID(),
    });
  };
  const renderScene = (scene: (typeof scenes)[number], index: number) => (
    <>
      {selecting && (
        <label className="absolute end-1 top-1 z-20 flex size-11 cursor-pointer items-center justify-center rounded-lg bg-noir-950/80 focus-within:ring-2 focus-within:ring-crimson-400">
          <input
            type="checkbox"
            aria-label={t`Select ${scene.title}`}
            checked={selectedIds.has(scene.id)}
            disabled={bulkMutation.isPending}
            onChange={(event) => {
              const next = new Set(selectedIds);
              if (event.target.checked) next.add(scene.id);
              else next.delete(scene.id);
              setSelection({ scope: selectionScope, ids: [...next] });
            }}
            className="size-5 cursor-pointer accent-crimson-600"
          />
        </label>
      )}
      <CanonicalSceneCard
        scene={scene}
        compactPoster
        filmLibrary={isFilm}
        disablePreview={selecting}
        imagesAllowed={clientPolicy.imagesAllowed}
        showUnorganizedStatus={isAdmin && scene.organized === false}
        imagePriority={index < columnCount ? 'high' : 'low'}
        onOpen={openScene}
        verticalPoster={vertical}
        onPlayVertical={!selecting && vertical ? playVertical : undefined}
      />
    </>
  );
  const total = scenesQuery.data?.pages[0]?.total ?? 0;
  // No count until the active result arrives; zero would read as an empty result.
  const sceneCountLabel = scenesQuery.data
    ? isFilm
      ? plural(total, { one: '# film', other: '# films' })
      : plural(total, { one: '# scene', other: '# scenes' })
    : undefined;
  const gridRendered = scenesQuery.isSuccess && !scenesQuery.isFetching;
  useBrowseReady(gridRendered, scenesQuery.data);

  const navigateScenes = (next: ScenesSearch) => {
    startJourney('browse_page');
    void navigate({
      to: isFilm ? '/films' : '/scenes',
      search: withoutKeys(next, ['contentType']) as never,
    });
  };

  const addEntityFilter = (key: EntityListKey, id: string) => {
    const next = withoutKeys(search, [
      ...PAGINATION_SEARCH_KEYS,
      ...(key === 'tags' ? ['tag'] : []),
    ]);
    next[key] = [...new Set([...route[key], id])].join(',');
    navigateScenes(next);
  };

  const applyFilters = (event: React.FormEvent<HTMLFormElement>) => {
    // Merge form values into the URL so entity and library filters survive.
    event.preventDefault();
    const next = withoutKeys(search, [...FORM_SEARCH_KEYS, ...PAGINATION_SEARCH_KEYS]);
    new FormData(event.currentTarget).forEach((value, key) => {
      if (typeof value === 'string' && value !== '') next[key] = value;
    });
    navigateScenes(next);
  };

  const entityNames = new Map(Object.entries(pickedNames));
  const entityName = (id: string) => entityNames.get(id) ?? sceneNames.get(id);
  excludedEntities.performers
    .concat(excludedEntities.studios, excludedEntities.tags)
    .forEach((entity) => entityNames.set(entity.id, entity.name));
  // A filter from the URL whose entity no loaded scene or pick names is read by ID, a few at most.
  const unnamedIds = [
    ...route.performers,
    ...route.studios,
    ...route.tags,
    ...(route.featuredCategory ? [route.featuredCategory] : []),
  ]
    .filter((id) => entityName(id) === undefined)
    .slice(0, 20);
  // A studio chip shows the studio's square mark, else its monogram.
  // Scene rows name studios without artwork, so the few studios
  // filtered or hidden here are read by ID, from the same cache.
  const chipStudioIds = [
    ...new Set([...route.studios, ...excludedEntities.studios.map((entity) => entity.id)]),
  ].slice(0, 20);
  const chipQueries = useQueries({
    queries: [...new Set([...unnamedIds, ...chipStudioIds])].map((id) => ({
      queryKey: queryKeys.catalogEntity(libraryId, id),
      queryFn: ({ signal }: { signal: AbortSignal }) => getCatalogEntity(libraryId, id, signal),
      enabled: Boolean(libraryId),
      staleTime: 5 * 60_000,
    })),
  });
  const chipStudios = new Map<string, StudioArtworkSource>();
  chipQueries.forEach((result) => {
    const entity = result.data?.entity;
    if (!entity) return;
    if (entityName(entity.id) === undefined) entityNames.set(entity.id, entity.name);
    if (chipStudioIds.includes(entity.id)) chipStudios.set(entity.id, entity);
  });
  const chipStudio = (id: string, name: string): StudioArtworkSource =>
    chipStudios.get(id) ?? { name };
  const entityTypeLabels: Record<EntityListKey, string> = {
    performers: t`Performer`,
    studios: t`Studio`,
    tags: t`Tag`,
  };
  const periodLabels: Record<Exclude<typeof route.period, 'all'>, string> = {
    today: t`Added today`,
    week: t`Added in the last week`,
    month: t`Added in the last month`,
    year: t`Added in the last year`,
  };
  const activeFilters: ActiveFilter[] = [];
  sourceId?.forEach((id) => {
    const next = withoutKeys(search, ['sourceId', ...PAGINATION_SEARCH_KEYS]);
    const remaining = sourceId.filter((value) => value !== id);
    if (remaining.length) next.sourceId = remaining.join(',');
    activeFilters.push({
      key: 'sourceId:' + id,
      typeLabel: t`Location`,
      label: sources.data?.find((source) => source.id === id)?.name ?? t`Selected location`,
      next,
    });
  });
  (['performers', 'studios', 'tags'] as const).forEach((key) => {
    const ids = route[key];
    new Set(ids).forEach((id) =>
      activeFilters.push({
        key: `${key}:${id}`,
        typeLabel: entityTypeLabels[key],
        label: entityName(id) ?? id,
        next: withoutListValue(search, key, ids, id),
        studio:
          key === 'studios' && (chipStudios.has(id) || entityName(id) !== undefined)
            ? chipStudio(id, entityName(id) ?? '')
            : undefined,
      })
    );
  });
  if (route.featuredCategory) {
    // A featured category's family, named by its most-used tag.
    activeFilters.push({
      key: 'featuredCategory',
      typeLabel: t`Category`,
      label: entityName(route.featuredCategory) ?? route.featuredCategory,
      next: withoutKeys(search, ['featuredCategory']),
    });
  }
  if (releaseYear)
    activeFilters.push({
      key: 'releaseYear',
      label: t`Release year` + ' · ' + releaseYear,
      next: withoutKeys(search, ['releaseYear']),
    });
  if (route.period !== 'all') {
    activeFilters.push({
      key: 'period',
      label: periodLabels[route.period],
      next: withoutKeys(search, ['period']),
    });
  }
  if (route.interactive) {
    activeFilters.push({
      key: 'interactive',
      label: t`Interactive only`,
      next: withoutKeys(search, ['interactive']),
    });
  }
  if (route.dir === 'ASC') {
    activeFilters.push({
      key: 'dir',
      label: t`Ascending order`,
      next: withoutKeys(search, ['dir']),
    });
  }

  // Unverified files have no reliable category, performer, layout, or watch history yet.
  const showProvisional =
    libraryId &&
    !selecting &&
    !query &&
    !activeFilters.length &&
    !request.sceneOptions.video &&
    !request.sceneOptions.category &&
    !request.sceneOptions.excludePerformerId &&
    !request.sceneOptions.excludeStudioId &&
    !request.sceneOptions.excludeTagId &&
    !request.sceneOptions.excludeSceneId &&
    route.length === 'all' &&
    !organization &&
    !fingerprint;

  if (librariesQuery.isLoading) {
    return (
      <div role="status" className="px-4 py-12 text-center text-sm text-pearl-500">
        {t`Loading library…`}
      </div>
    );
  }
  if (librariesQuery.isError) {
    return (
      <LoadErrorState
        title={t`The library could not be loaded.`}
        description={t`Check your connection and try again.`}
        retryLabel={t`Try Again`}
        onRetry={() => void librariesQuery.refetch()}
      />
    );
  }

  return (
    <div className="mx-auto min-h-full max-w-7xl px-4 pb-32 pt-2 sm:px-6 lg:px-8">
      <div className="sticky top-0 z-40 bg-noir-950">
        <BrowsePageHeader
          compact
          title={heading}
          countLabel={sceneCountLabel}
          filterButton={filterButton}
          filtersOpen={filtersOpen}
          onToggleFilters={() => setFiltersOpen((current) => !current)}
          actions={
            <>
              {isFilm && (
                <select
                  aria-label={t`Film layout`}
                  value={choice}
                  onChange={(event) => setFilmLayout(event.target.value)}
                  className="min-h-11 rounded-md border border-noir-700 bg-noir-850 px-2 text-sm text-pearl-200"
                >
                  <option value="auto">{t`Auto`}</option>
                  <option value="wide">{t`Wide`}</option>
                  <option value="poster">{t`Poster`}</option>
                </select>
              )}
              {!isFilm && !selecting && orientation === 'portrait' && clips.length > 0 && (
                <button
                  type="button"
                  className={browseActionClassName(false)}
                  onClick={() => playVertical(clips[0].id)}
                >
                  {t`Play verticals`}
                </button>
              )}
              {isAdmin && scenes.length > 0 && (
                <button
                  type="button"
                  ref={selectionButton}
                  title={selecting ? t`Cancel` : t`Select`}
                  aria-expanded={selecting}
                  className={browseActionClassName(true)}
                  disabled={!selecting && bulkMutation.isPending}
                  onClick={() => {
                    if (selecting) clearSelection();
                    else {
                      setFiltersOpen(false);
                      bulkMutation.reset();
                      setSelection({ scope: selectionScope, ids: [] });
                    }
                  }}
                >
                  {selecting ? (
                    <XMarkIcon aria-hidden="true" className="size-5" />
                  ) : (
                    <CheckCircleIcon aria-hidden="true" className="size-5" />
                  )}
                  <span className="sr-only sm:not-sr-only">
                    {selecting ? t`Cancel` : t`Select`}
                  </span>
                </button>
              )}
              <SaveSearchButton
                compact
                page="scenes"
                search={{ ...search, contentType }}
                settings={{ contentCategory, vrFilter, watchedSceneVisibility }}
                entityNames={(['performers', 'studios', 'tags'] as const).flatMap((key) =>
                  route[key].flatMap((id) => {
                    const name = entityName(id);
                    return name ? [name] : [];
                  })
                )}
              />
              {(librariesQuery.data?.length ?? 0) > 1 ? (
                <label>
                  <span className="sr-only">{t`Library`}</span>
                  <select
                    value={libraryId}
                    aria-label={t`Library`}
                    onChange={(event) =>
                      navigateScenes({
                        ...withoutKeys(search, [...PAGINATION_SEARCH_KEYS, 'sourceId']),
                        library: event.target.value,
                      })
                    }
                    className="min-h-[44px] max-w-36 rounded-lg border border-noir-700 bg-noir-850 px-3 text-sm text-pearl-100"
                  >
                    {librariesQuery.data?.map((library) => (
                      <option key={library.id} value={library.id}>
                        {library.name}
                      </option>
                    ))}
                  </select>
                </label>
              ) : null}
            </>
          }
        />

        {filtersOpen && (
          <BrowseFilterPanel
            key={JSON.stringify([
              sourceId,
              route.query,
              route.sort,
              route.dir,
              route.period,
              releaseYear,
              orientation,
              route.length,
              route.interactive,
              organization,
              fingerprint,
            ])}
            apply={applyFilters}
            fields={{
              kind: 'video',
              query,
              isAdmin,
              sourceId,
              sources,
              route,
              isFilm,
              releaseYear,
            }}
            trigger={filterButton}
            close={closeFilters}
          >
            <React.Suspense
              fallback={
                <div
                  role="status"
                  aria-busy="true"
                  className="min-h-64 animate-pulse rounded-lg bg-noir-800 motion-reduced:animate-none"
                />
              }
            >
              <div className="border-t border-noir-700 pt-3">
                <h2 className="mb-3 text-xs font-medium uppercase tracking-wide text-pearl-400">{t`People and tags`}</h2>
                <div className="space-y-3">
                  <CanonicalEntityPicker
                    label={t`Performer`}
                    libraryId={libraryId}
                    kind="performer"
                    selectedIds={route.performers}
                    onSelect={(entity) => {
                      rememberName(entity);
                      addEntityFilter('performers', entity.id);
                    }}
                  />
                  <CanonicalEntityPicker
                    label={t`Studio`}
                    libraryId={libraryId}
                    kind="studio"
                    selectedIds={route.studios}
                    onSelect={(entity) => {
                      rememberName(entity);
                      addEntityFilter('studios', entity.id);
                    }}
                  />
                  <CanonicalEntityPicker
                    label={t`Tag`}
                    libraryId={libraryId}
                    kind="tag"
                    selectedIds={route.tags}
                    onSelect={(entity) => {
                      rememberName(entity);
                      addEntityFilter('tags', entity.id);
                    }}
                  />
                </div>
              </div>
              <div className="border-t border-noir-700 pt-3">
                <h2 className="mb-3 text-xs font-medium uppercase tracking-wide text-pearl-400">{t`Exclusions`}</h2>
                <div className="space-y-3">
                  {(
                    [
                      ['performers', 'performer', t`Hide performer`, t`Performers`],
                      ['studios', 'studio', t`Hide studio`, t`Studios`],
                      ['tags', 'tag', t`Hide tag`, t`Tags`],
                    ] as const
                  ).map(([type, kind, label, name]) => (
                    <React.Fragment key={type}>
                      <CanonicalEntityPicker
                        label={label}
                        libraryId={libraryId}
                        kind={kind}
                        selectedIds={excludedEntities[type].map((item) => item.id)}
                        onSelect={(entity) => addExcludedEntity(type, entity)}
                        disabled={excludedEntities[type].length >= EXCLUDED_ENTITY_LIMITS[type]}
                        describedBy={`block-limit-${type}`}
                      />
                      <BlockLimitNote type={type} label={name} blocked={excludedEntities[type]} />
                    </React.Fragment>
                  ))}
                </div>
                {(excludedEntities.performers.length > 0 ||
                  excludedEntities.studios.length > 0 ||
                  excludedEntities.tags.length > 0) && (
                  <div className="mt-3 flex flex-wrap gap-2">
                    {(['performers', 'studios', 'tags'] as const).flatMap((key) =>
                      excludedEntities[key].map((entity) => (
                        <button
                          key={`${key}:${entity.id}`}
                          type="button"
                          onClick={() => removeExcludedEntity(key, entity.id)}
                          aria-label={t`Stop hiding ${entity.name}`}
                          className="inline-flex min-h-9 items-center gap-1 rounded-md border border-noir-600 bg-noir-800 px-2.5 text-xs text-pearl-200 hover:bg-noir-700"
                        >
                          {key === 'studios' && (
                            <StudioArtwork
                              studio={chipStudio(entity.id, entity.name)}
                              size={16}
                              allowed={clientPolicy.imagesAllowed}
                              loading="lazy"
                            />
                          )}
                          {entity.name}
                          <XMarkIcon aria-hidden="true" className="h-3.5 w-3.5" />
                        </button>
                      ))
                    )}
                  </div>
                )}
              </div>
            </React.Suspense>
            <div className="flex flex-col border-t border-noir-700 pt-3">
              <label className="flex min-h-11 items-center gap-2 text-sm text-pearl-300">
                <input
                  type="checkbox"
                  name="interactive"
                  value="true"
                  defaultChecked={route.interactive}
                  className="rounded border-noir-600 bg-noir-900 text-crimson-600"
                />
                {t`Interactive only`}
              </label>
              <label className="flex min-h-11 items-center gap-2 text-sm text-pearl-300">
                <input
                  type="checkbox"
                  checked={watchedSceneVisibility === 'show'}
                  onChange={(event) =>
                    setWatchedSceneVisibility(event.target.checked ? 'show' : 'hide')
                  }
                  className="rounded border-noir-600 bg-noir-900 text-crimson-600"
                />
                {t`Show viewed`}
              </label>
            </div>
            {isAdmin && (
              <>
                <label className="text-xs font-medium text-pearl-400">
                  {t`Provider match`}
                  <select
                    name="organization"
                    defaultValue={organization ?? ''}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
                  >
                    <option value="">{isFilm ? t`All films` : t`All scenes`}</option>
                    <option value="organized">{t`Matched`}</option>
                    <option value="unorganized">{t`Unmatched`}</option>
                  </select>
                </label>
                <label className="text-xs font-medium text-pearl-400">
                  {t`Fingerprint`}
                  <select
                    name="fingerprint"
                    defaultValue={fingerprint ?? ''}
                    className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
                  >
                    <option value="">{isFilm ? t`All films` : t`All scenes`}</option>
                    <option value="missing">{t`Not fingerprinted`}</option>
                  </select>
                </label>
              </>
            )}
          </BrowseFilterPanel>
        )}
      </div>

      {activeFilters.length > 0 && (
        <ul aria-label={t`Active filters`} className="mt-4 flex flex-wrap gap-2">
          {activeFilters.map((filter) => {
            const { typeLabel, label } = filter;
            return (
              <li key={filter.key}>
                <button
                  type="button"
                  aria-label={
                    typeLabel ? t`Remove filter: ${typeLabel} ${label}` : t`Remove filter: ${label}`
                  }
                  onClick={() => navigateScenes(filter.next)}
                  className="inline-flex min-h-[32px] items-center gap-1.5 rounded-md border border-noir-700 bg-noir-850 px-2.5 text-xs text-pearl-200 hover:bg-noir-800"
                >
                  {typeLabel && <span className="text-pearl-400">{typeLabel}</span>}
                  {filter.studio && (
                    <StudioArtwork
                      studio={filter.studio}
                      size={16}
                      allowed={clientPolicy.imagesAllowed}
                      loading="lazy"
                    />
                  )}
                  <span className="max-w-[16rem] truncate">{label}</span>
                  <XMarkIcon aria-hidden="true" className="h-3.5 w-3.5 text-pearl-400" />
                </button>
              </li>
            );
          })}
        </ul>
      )}

      {query && <p className="mt-5 text-sm text-pearl-400">{t`Results for “${query}”`}</p>}
      {scenesQuery.data?.pages.some((page) => page.watchedShown) && (
        <p role="status" className="mt-5 text-sm text-pearl-400">
          {t`Watched scenes could not be hidden.`}
        </p>
      )}
      {hasLegacyEntityFilter && (
        <div role="alert" className="mt-5 text-sm text-amber-300">
          {t`Legacy Stash filters cannot be applied here. Choose the canonical performer, studio, or tag again.`}
        </div>
      )}
      {(scanning || waiting) && showProvisional && (
        <React.Suspense fallback={null}>
          <ProvisionalTitles
            key={libraryId + contentType + (user?.id ?? '')}
            libraryId={libraryId}
            kind={isFilm ? 'film' : 'scene'}
            scanning={scanning}
            onWaiting={setWaiting}
          />
        </React.Suspense>
      )}
      {scenesQuery.isLoading && renderSceneGridSkeleton(isFilm, portrait)}
      {scenesQuery.isError && (
        <div role="alert" className="py-12 text-center text-sm text-crimson-300">
          {t`The catalog could not be loaded.`}
          <button
            onClick={() => void scenesQuery.refetch()}
            className="ms-3 rounded-md bg-noir-800 px-3 py-1.5 text-pearl-100 hover:bg-noir-700"
          >
            {t`Retry`}
          </button>
        </div>
      )}
      {!scenesQuery.isLoading && !scenesQuery.isError && scenes.length === 0 && (
        <div className="mt-8 rounded-lg border border-noir-700 bg-noir-850 p-8 text-center">
          <MagnifyingGlassIcon className="mx-auto h-6 w-6 text-pearl-600" />
          <p className="mt-3 text-sm text-pearl-400">
            {scanning && showProvisional
              ? t`Verified videos will appear here.`
              : isFilm
                ? t`No films match this view.`
                : t`No canonical scenes match this view.`}
          </p>
        </div>
      )}
      {selecting && scenes.length > 0 && (
        <div className="mt-2 space-y-2 rounded-lg bg-noir-850 p-3">
          <div className="flex flex-wrap items-center gap-x-4 gap-y-2">
            <label className="flex min-h-11 cursor-pointer items-center gap-2 text-sm text-pearl-200">
              <input
                type="checkbox"
                ref={(checkbox) => {
                  if (checkbox)
                    checkbox.indeterminate =
                      !checkbox.checked && scenes.some((scene) => selectedIds.has(scene.id));
                }}
                checked={scenes.length > 0 && scenes.every((scene) => selectedIds.has(scene.id))}
                disabled={bulkMutation.isPending}
                onChange={(event) =>
                  setSelection({
                    scope: selectionScope,
                    ids: event.target.checked ? scenes.map((scene) => scene.id) : [],
                  })
                }
                className="h-4 w-4 accent-crimson-600"
              />
              {isFilm ? t`Select loaded films` : t`Select loaded scenes`}
            </label>
            <span aria-live="polite" className="text-sm tabular-nums text-pearl-400">
              {plural(selectedIds.size, { one: '# selected', other: '# selected' })}
            </span>
            {canFingerprint && (
              <button
                type="button"
                disabled={selectedIds.size === 0 || bulkMutation.isPending}
                onClick={() => submitSelection('fingerprint')}
                className="min-h-11 rounded-md border border-noir-600 bg-noir-800 px-4 text-sm text-pearl-100 hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
              >
                {bulkMutation.isPending && bulkMutation.variables?.action === 'fingerprint'
                  ? t`Queuing…`
                  : t`Force fingerprint`}
              </button>
            )}
            <button
              type="button"
              disabled={selectedIds.size === 0 || bulkMutation.isPending}
              onClick={() => submitSelection('metadata')}
              className="min-h-11 rounded-md border border-noir-600 bg-noir-800 px-4 text-sm text-pearl-100 hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:cursor-not-allowed disabled:opacity-50"
            >
              {bulkMutation.isPending && bulkMutation.variables?.action === 'metadata'
                ? t`Queuing…`
                : t`Refresh metadata`}
            </button>
          </div>
          <p className="text-xs text-pearl-400">
            {canFingerprint
              ? isFilm
                ? t`Only selected, loaded films are submitted. Metadata refreshes after fingerprinting succeeds.`
                : t`Only selected, loaded scenes are submitted. Metadata refreshes after fingerprinting succeeds.`
              : isFilm
                ? t`Only selected, loaded films are submitted.`
                : t`Only selected, loaded scenes are submitted.`}
          </p>
          {bulkMutation.isError && bulkMutation.variables?.scope === selectionScope && (
            <p
              role="alert"
              className="text-sm text-amber-300"
            >{t`Requests could not be queued. Try again.`}</p>
          )}
          {bulkResult && (
            <>
              <p role="status" className="text-sm text-pearl-300">
                {bulkResult.action === 'fingerprint'
                  ? plural(bulkResult.accepted.length, {
                      one: '# fingerprint request accepted.',
                      other: '# fingerprint requests accepted.',
                    })
                  : plural(bulkResult.requestCount, {
                      one: '# metadata provider request accepted.',
                      other: '# metadata provider requests accepted.',
                    })}
              </p>
              <InternalLink
                href="/admin#operational-jobs"
                className="inline-flex min-h-11 items-center text-sm text-pearl-200 underline underline-offset-4"
              >
                {t`View Activity`}
              </InternalLink>
              {bulkResult.failed.length > 0 && (
                <p role="alert" className="text-sm text-amber-300">
                  {bulkResult.action === 'metadata'
                    ? bulkResult.providerCount === 0
                      ? isFilm
                        ? t`No film metadata providers are enabled.`
                        : t`No scene metadata providers are enabled.`
                      : isFilm
                        ? t`Some metadata providers could not be queued. Retry the selected films.`
                        : t`Some metadata providers could not be queued. Retry the selected scenes.`
                    : isFilm
                      ? plural(bulkResult.failed.length, {
                          one: '# request could not be queued. Retry the selected films.',
                          other: '# requests could not be queued. Retry the selected films.',
                        })
                      : plural(bulkResult.failed.length, {
                          one: '# request could not be queued. Retry the selected scenes.',
                          other: '# requests could not be queued. Retry the selected scenes.',
                        })}
                </p>
              )}
              <button
                type="button"
                disabled={scenesQuery.isFetching}
                onClick={() => void scenesQuery.refetch()}
                className="ms-4 min-h-11 text-sm text-pearl-200 underline underline-offset-4 disabled:opacity-50"
              >
                {t`Refresh results`}
              </button>
            </>
          )}
        </div>
      )}
      {clip?.scope === selectionScope && clips.length > 0 && (
        <React.Suspense fallback={<p role="status">{t`Loading player…`}</p>}>
          <ClipViewer
            items={clips}
            initialId={clip.id}
            nextFailed={scenesQuery.isFetchNextPageError}
            previousFailed={scenesQuery.isFetchPreviousPageError}
            onClose={closeClip}
            pending={scenesQuery.isFetching}
            hasNext={!!scenesQuery.hasNextPage}
            loadNext={loadNextScenes}
            hasPrevious={!!scenesQuery.hasPreviousPage}
            loadPrevious={loadPreviousScenes}
          />
        </React.Suspense>
      )}
      {scenes.length > 0 && (
        <VirtualSceneGrid
          listKey={selectionScope}
          items={scenes}
          offset={sceneOffset}
          total={total}
          label={heading}
          posters={isFilm}
          vertical={vertical}
          className="mt-3"
          renderItem={renderScene}
          hasNextPage={Boolean(scenesQuery.hasNextPage)}
          isFetchingNextPage={scenesQuery.isFetchingNextPage}
          onLoadNext={loadNextScenes}
          hasPreviousPage={Boolean(scenesQuery.hasPreviousPage)}
          isFetchingPreviousPage={scenesQuery.isFetchingPreviousPage}
          onLoadPrevious={loadPreviousScenes}
          autoLoadPaused={scenesQuery.isFetchNextPageError || scenesQuery.isFetchPreviousPageError}
        />
      )}
    </div>
  );
};

const CanonicalEntityPicker = React.lazy(
  () => import('../../modules/browse/components/CanonicalEntityPicker')
);
const ClipViewer = React.lazy(() => import('./ClipViewer'));

export default CanonicalScenes;
