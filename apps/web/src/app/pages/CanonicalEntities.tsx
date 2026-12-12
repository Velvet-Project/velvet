import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link, useSearch } from '@tanstack/react-router';
import { useInfiniteQuery, useQuery, useQueryClient } from '@tanstack/react-query';
import { MagnifyingGlassIcon, PhotoIcon } from '@heroicons/react/24/outline';
import { plural, t } from '@lingui/core/macro';

import {
  listCatalogEntityDirectoryFullPage,
  listCatalogEntityDirectoryLetters,
  type CatalogEntity,
  type CatalogEntityKind,
} from '../../platform/admin/catalogEntitiesApi';
import EntityCardActions from '../../components/EntityCardActions';
import PolicyImage from '../../components/PolicyImage';
import StudioLogo from '../../components/StudioLogo';
import StudioArtwork from '../../components/StudioArtwork';
import BrowsePageHeader from '../../components/BrowsePageHeader';
import DirectoryLetterRail from '../../components/DirectoryLetterRail';
import { DIRECTORY_LETTERS } from '../../modules/browse/directoryLetters';
import { useAppScrollSurface } from '../context/AppScrollSurfaceContext';
import SaveSearchButton from '../../components/SaveSearchButton';

import {
  getGenderOptions,
  getEyeColorOptions,
  getHairColorOptions,
} from '../../utils/performerFilterData';
import LoadErrorState from '../../components/LoadErrorState';
import AlsoKnownAs from '../../components/AlsoKnownAs';
import { useScopedClientPolicy } from '../context/ClientPolicyProvider';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { useSettings } from '../context/SettingsProvider';
import { canonicalVideoFilter } from '../../utils/canonicalVideoFilter';
import { contentCategoryParameter } from '../../utils/contentCategory';
import { hasAdminAccess } from '../../platform/admin/access';
import { queryKeys } from '../../platform/query/keys';
import { useInfiniteScroll } from '../../hooks/useInfiniteScroll';
import {
  isDirectoryCursorExpired,
  restartDirectoryWalk,
  useDirectoryCursorRestart,
} from '../../platform/velvet/directoryCursor';
import {
  parseEntityDirectoryRouteSearch,
  useCatalogBrowseRoute,
} from '../../modules/browse/catalogBrowseRouteState';

/** Where a letter's header counts as reached: just under the sticky page header. */
const LETTER_LINE_PX = 160;

/** Rows per directory page read from Core. */
const DIRECTORY_PAGE_SIZE = 60;
// How often a list Core is still sorting into the chosen category is read again.
const DIRECTORY_SORTING_REFETCH_MS = 5000;

const entityLetter = (name: string): string => {
  const match = name.trim().match(/\p{L}|\p{N}/u);
  if (!match) return '#';
  const folded = match[0].normalize('NFD').replace(/\p{M}/gu, '').toLocaleUpperCase();
  if (folded >= '0' && folded <= '9') return '#';
  if (folded >= 'A' && folded <= 'Z') return folded;
  return '#';
};

interface CanonicalEntitiesProps {
  kind: Extract<CatalogEntityKind, 'performer' | 'studio' | 'tag'>;
  /**
   * The Categories page: featured tiles above the tag directory, which keeps its
   * behavior under an "All tags" heading.
   */
  featured?: boolean;
}

const kindTitle = (kind: CanonicalEntitiesProps['kind']): string => {
  if (kind === 'performer') return t`Performers`;
  if (kind === 'studio') return t`Studios`;
  return t`Tags`;
};

const emptyTitle = (kind: CanonicalEntitiesProps['kind']): string => {
  if (kind === 'performer') return t`No performers yet`;
  if (kind === 'studio') return t`No studios yet`;
  return t`No tags yet`;
};

const kindDescription = (kind: CanonicalEntitiesProps['kind']): string => {
  if (kind === 'performer') return t`Browse performers in your library.`;
  if (kind === 'studio') return t`Browse studios in your library.`;
  return t`Browse tags in your library.`;
};

/** Keeps the list geometry while the active directory or filter result loads. */
const EntityListSkeleton: React.FC<{ kind: CanonicalEntitiesProps['kind'] }> = ({ kind }) => (
  <div aria-busy="true" data-testid="entity-list-skeleton" className="mt-6">
    <p role="status" className="sr-only">{t`Loading…`}</p>
    <div aria-hidden="true" className="motion-allowed:animate-pulse">
      {kind === 'tag' ? (
        <div className="flex flex-wrap gap-2">
          {Array.from({ length: 18 }, (_, slot) => (
            <div key={slot} className="h-10 w-28 rounded-lg border border-noir-700 bg-noir-850" />
          ))}
        </div>
      ) : (
        <div
          className={
            kind === 'performer'
              ? 'grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6'
              : 'grid grid-cols-2 gap-3 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5'
          }
        >
          {Array.from({ length: 12 }, (_, slot) => (
            <div key={slot} className="overflow-hidden rounded-lg border border-noir-700/60">
              <div
                className={`bg-noir-900 ${kind === 'performer' ? 'aspect-[2/3]' : 'aspect-video'}`}
              />
              <div className="space-y-2 p-3">
                <div className="h-4 w-3/4 rounded bg-noir-800" />
                <div className="h-3 w-1/3 rounded bg-noir-800" />
              </div>
            </div>
          ))}
        </div>
      )}
    </div>
  </div>
);

const EntityLink: React.FC<{
  entity: CatalogEntity;
  className?: string;
  children?: React.ReactNode;
}> = ({ entity, className, children }) => {
  const content = children ?? entity.name;
  const label = children ? entity.name : undefined;
  if (entity.kind === 'performer') {
    return (
      <Link
        to="/performer/$id"
        params={{ id: entity.id }}
        search={{}}
        className={className}
        aria-label={label}
      >
        {content}
      </Link>
    );
  }
  if (entity.kind === 'studio') {
    return (
      <Link
        to="/studio/$id"
        params={{ id: entity.id }}
        search={{}}
        className={className}
        aria-label={label}
      >
        {content}
      </Link>
    );
  }
  return (
    <Link
      to="/search"
      search={{ tab: 'tag', targetId: entity.id, library: entity.libraryId }}
      className={className}
      aria-label={label}
    >
      {content}
    </Link>
  );
};

const DirectoryValuePicker = React.lazy(
  () => import('../../modules/browse/components/DirectoryValuePicker')
);
const FeaturedCategoryGrid = React.lazy(
  () => import('../../modules/browse/components/FeaturedCategoryGrid')
);

const CanonicalEntities: React.FC<CanonicalEntitiesProps> = ({ kind, featured = false }) => {
  const route = useCatalogBrowseRoute(parseEntityDirectoryRouteSearch);
  // The raw URL search, exactly as the browser holds it, for Save search.
  const rawSearch = useSearch({ strict: false }) as Record<string, unknown>;
  const { libraryId, libraries } = route;
  const { query, letter, sort, direction, parentMode } = route.search;
  const { user } = useSessionAuth();
  const { vrFilter, contentCategory } = useSettings();
  // Core keeps a performer or studio with a scene in the video choice and the content category,
  // both on one scene, and counts only those scenes. Tags are filtered by
  // neither.
  const video = kind === 'tag' ? undefined : canonicalVideoFilter(vrFilter);
  const category = kind === 'tag' ? undefined : contentCategoryParameter(contentCategory);
  const queryClient = useQueryClient();
  // Provider matching applies to performers and studios; only administrators may filter by it.
  const matchKind = kind === 'tag' ? null : kind;
  const canFilterByMatch = hasAdminAccess(user) && matchKind !== null;
  const organization =
    canFilterByMatch && route.search.organization ? route.search.organization : undefined;
  const [filtersOpen, setFiltersOpen] = useState(false);
  const clientPolicy = useScopedClientPolicy(libraryId);
  const directoryRef = useRef<HTMLDivElement | null>(null);
  const pendingLetterJump = useRef(false);
  const directoryFilters = {
    ...(video ? { video } : {}),
    ...(category ? { category } : {}),
    ...(organization ? { organization } : {}),
    direction,
    ...(kind === 'performer'
      ? {
          gender: route.search.gender,
          country: route.search.country,
          ethnicity: route.search.ethnicity,
          eyeColor: route.search.eyeColor,
          hairColor: route.search.hairColor,
          activeOnly: route.search.activeOnly,
        }
      : {}),
  };
  // Core searches, filters and pages the directory 60 rows at a time; the A-Z index is Core's
  // letter starts, each a cursor. Nothing holds the whole directory.
  const letterFilters = {
    ...directoryFilters,
    ...(kind === 'studio' && parentMode !== 'all'
      ? { parent: parentMode === 'subsidiary' ? ('subsidiary' as const) : ('top' as const) }
      : {}),
  };
  const pageFilters = {
    ...letterFilters,
    sort: kind === 'performer' || sort !== 'birth_date' ? sort : ('name' as const),
  };
  const alphabetic = sort === 'name';
  const lettersQuery = useQuery({
    queryKey: queryKeys.entityDirectorySummary(libraryId, kind, {
      letters: true,
      ...letterFilters,
      q: query,
    }),
    queryFn: ({ signal }) =>
      listCatalogEntityDirectoryLetters(libraryId, kind, signal, { ...letterFilters, q: query }),
    enabled: Boolean(libraryId) && alphabetic,
    staleTime: 60_000,
  });
  const letterStarts = useMemo(
    () => new Map((lettersQuery.data ?? []).map((entry) => [entry.letter, entry.cursor ?? ''])),
    [lettersQuery.data]
  );
  // The directory position lives in the URL (`letter`), so returning to the list restores it.
  const jumping = alphabetic && Boolean(letter);
  const startCursor = jumping ? (letterStarts.get(letter) ?? '') : '';
  const pagesKey = queryKeys.entityDirectoryFiltered(libraryId, kind, {
    ...pageFilters,
    q: query,
    start: startCursor,
    pageSize: DIRECTORY_PAGE_SIZE,
  });
  const pagesQuery = useInfiniteQuery({
    queryKey: pagesKey,
    queryFn: ({ signal, pageParam }) =>
      listCatalogEntityDirectoryFullPage(libraryId, kind, signal, {
        ...pageFilters,
        q: query,
        limit: DIRECTORY_PAGE_SIZE,
        ...(pageParam ? { cursor: pageParam } : {}),
      }),
    initialPageParam: startCursor,
    getNextPageParam: (last) => last.nextCursor ?? null,
    enabled: Boolean(libraryId) && (!jumping || lettersQuery.isSuccess),
  });
  const sortingPending = !!pagesQuery.data?.pages[0]?.contentCategoriesPending;
  // While Core is still sorting the library into the chosen category (after an upgrade, or for
  // seconds after a write), the list and its A-Z index are read again from a rebuilt snapshot:
  // the letters first (which rebuilds it), then the walk from the jumped letter's new cursor, or
  // from the start again. Re-reading the pages from the old cursor would keep walking the old
  // snapshot, and the entities sorted in meanwhile would never appear. Once a read says sorting is
  // done, one more read takes a snapshot built after it, and the polling stops.
  const { refetch: refetchLetters } = lettersQuery;
  const { refetch: refetchPages, dataUpdatedAt: pagesUpdatedAt } = pagesQuery;
  const wasSorting = useRef(false);
  useEffect(() => {
    const refresh = async () => {
      const letters = alphabetic ? await refetchLetters() : undefined;
      // A jumped letter's new cursor is a new walk, which reads itself.
      if (
        !jumping ||
        letters?.data?.find((entry) => entry.letter === letter)?.cursor === startCursor
      )
        await refetchPages();
    };
    if (!sortingPending) {
      if (wasSorting.current) {
        wasSorting.current = false;
        void refresh();
      }
      return;
    }
    wasSorting.current = true;
    const timer = setTimeout(refresh, DIRECTORY_SORTING_REFETCH_MS);
    return () => clearTimeout(timer);
  }, [
    alphabetic,
    jumping,
    letter,
    pagesUpdatedAt,
    refetchLetters,
    refetchPages,
    sortingPending,
    startCursor,
  ]);
  const filterScope = JSON.stringify([
    libraryId,
    kind,
    query,
    letter,
    sort,
    direction,
    pageFilters,
  ]);
  // Scroll once the letter's first page is in, so the page settling above the list cannot push
  // the letter's heading under the page header.
  const directoryLoading = pagesQuery.isLoading;
  useEffect(() => {
    if (pendingLetterJump.current && !directoryLoading) {
      directoryRef.current?.scrollIntoView({ block: 'start' });
      pendingLetterJump.current = false;
    }
  }, [filterScope, directoryLoading]);
  const entities = useMemo(
    () => pagesQuery.data?.pages.flatMap((page) => page.items) ?? [],
    [pagesQuery.data]
  );
  const total = pagesQuery.data?.pages[0]?.total ?? 0;
  const isLoading = pagesQuery.isLoading || (jumping && lettersQuery.isLoading);
  // The A-Z index failing hides the index, not the list; only a letter jump needs it.
  // A page whose order is gone (the first, a later one, or a refetch) restarts the walk from a
  // rebuilt start: a letter jump reads the index again, which rebuilds the snapshot and gives the
  // letter's new cursor. Restarts are capped; then the expiry shows as an error.
  const restartWalk = useCallback(
    () =>
      restartDirectoryWalk(
        async () =>
          jumping
            ? ((await refetchLetters()).data?.find((entry) => entry.letter === letter)?.cursor ??
              '')
            : '',
        startCursor,
        () => queryClient.resetQueries({ queryKey: pagesKey, exact: true })
      ),
    // pagesKey is derived from the values below.
    // eslint-disable-next-line react-hooks/exhaustive-deps
    [jumping, refetchLetters, letter, startCursor, queryClient, filterScope]
  );
  const walkRestart = useDirectoryCursorRestart(pagesQuery, restartWalk, filterScope);
  const expired = isDirectoryCursorExpired(pagesQuery.error);
  const isError =
    (pagesQuery.isError && (!expired || walkRestart.exhausted)) ||
    (jumping && lettersQuery.isError);
  const retryActiveQuery = () => {
    if (expired) {
      walkRestart.retry();
      return;
    }
    void lettersQuery.refetch();
    void pagesQuery.refetch();
  };
  const hasNextPage = Boolean(pagesQuery.hasNextPage);
  const loadMore = useCallback(async () => {
    await pagesQuery.fetchNextPage();
  }, [pagesQuery]);
  const { sentinelRef, isAutoLoading } = useInfiniteScroll({
    loading: pagesQuery.isFetchingNextPage,
    // No more pages are asked for while a page failed or the walk restarts, so a dead cursor is
    // not requested again and again.
    hasMore:
      hasNextPage && !isLoading && !pagesQuery.isFetchNextPageError && !walkRestart.restarting,
    onLoadMore: loadMore,
  });
  // The current letter follows the scroll: the last letter header above the line under the
  // page header, else the first loaded entry's.
  const scrollSurface = useAppScrollSurface();
  const [scrolledLetter, setScrolledLetter] = useState('');
  useEffect(() => {
    const surface: HTMLElement | Window = scrollSurface ?? window;
    let frame = 0;
    const update = () => {
      frame = 0;
      const headers =
        directoryRef.current?.querySelectorAll<HTMLElement>('[data-directory-letter]');
      if (!headers?.length) return;
      let reached = headers[0].dataset.directoryLetter ?? '';
      for (const header of headers) {
        if (header.getBoundingClientRect().top > LETTER_LINE_PX) break;
        reached = header.dataset.directoryLetter ?? reached;
      }
      setScrolledLetter(reached);
    };
    const onScroll = () => {
      if (!frame) frame = requestAnimationFrame(update);
    };
    update();
    surface.addEventListener('scroll', onScroll, { passive: true });
    return () => {
      surface.removeEventListener('scroll', onScroll);
      if (frame) cancelAnimationFrame(frame);
    };
  }, [scrollSurface, entities]);
  const currentLetter = scrolledLetter || (entities[0] ? entityLetter(entities[0].name) : '');
  const jumpToLetter = (nextLetter: string) => {
    if (!alphabetic || !letterStarts.has(nextLetter)) return;
    if (nextLetter === letter) {
      directoryRef.current?.scrollIntoView({ block: 'start' });
      return;
    }
    pendingLetterJump.current = true;
    route.setSearch({ letter: nextLetter });
  };
  const applyFilters = (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    const form = new FormData(event.currentTarget);
    const nextQuery = form.get('q');
    const nextOrganization = form.get('organization');
    const nextSort = form.get('sort');
    const nextDirection = form.get('dir');
    const nextParent = form.get('parent');
    route.setSearch({
      q: typeof nextQuery === 'string' ? nextQuery.trim() : undefined,
      letter: undefined,
      sort: typeof nextSort === 'string' ? nextSort : undefined,
      dir: typeof nextDirection === 'string' ? nextDirection : undefined,
      ...(kind === 'studio'
        ? { parent: typeof nextParent === 'string' ? nextParent : undefined }
        : {}),
      // Ordinary users never see the field, so leave whatever the URL holds alone.
      ...(canFilterByMatch
        ? { organization: typeof nextOrganization === 'string' ? nextOrganization : undefined }
        : {}),
    });
  };
  const changeMetadataFilter = (key: string, values: string[]) =>
    route.setSearch({ [key]: values.join(','), letter: undefined });
  const countLabel =
    kind === 'performer'
      ? plural(total, { one: '# performer', other: '# performers' })
      : kind === 'studio'
        ? plural(total, { one: '# studio', other: '# studios' })
        : plural(total, { one: '# tag', other: '# tags' });

  if (route.isLoading) {
    return (
      <div
        role="status"
        className="px-4 py-12 text-center text-sm text-pearl-500"
      >{t`Loading…`}</div>
    );
  }
  if (route.isError) {
    return (
      <LoadErrorState
        title={t`The library could not be loaded.`}
        description={t`Check your connection and try again.`}
        retryLabel={t`Try again`}
        onRetry={() => void queryClient.refetchQueries({ queryKey: queryKeys.libraries() })}
      />
    );
  }

  return (
    <div className="mx-auto min-h-full max-w-7xl px-4 py-6 pb-32 sm:px-6 lg:px-8">
      <div className="relative sticky top-0 z-40">
        <BrowsePageHeader
          title={featured ? t`Categories` : kindTitle(kind)}
          countLabel={countLabel}
          filtersOpen={filtersOpen}
          onToggleFilters={() => setFiltersOpen((current) => !current)}
          actions={
            kind === 'performer' && !featured ? (
              <SaveSearchButton
                page="performers"
                search={rawSearch}
                settings={{ contentCategory, vrFilter }}
              />
            ) : kind === 'studio' && libraries.length > 1 ? (
              <select
                value={libraryId}
                aria-label={t`Library`}
                onChange={(event) => route.selectLibrary(event.target.value, { letter: undefined })}
                className="min-h-[44px] rounded-lg border border-noir-700 bg-noir-850 px-3 text-sm text-pearl-100"
              >
                {libraries.map((library) => (
                  <option key={library.id} value={library.id}>
                    {library.name}
                  </option>
                ))}
              </select>
            ) : null
          }
        />

        {filtersOpen && (
          <form
            key={JSON.stringify([
              query,
              organization,
              sort,
              direction,
              parentMode,
              route.search.activeOnly,
            ])}
            onSubmit={applyFilters}
            role="dialog"
            aria-label={t`Filters`}
            className="absolute end-0 top-full z-50 mt-2 flex max-h-[min(600px,calc(100dvh-10rem))] w-[min(20rem,calc(100vw-2rem))] flex-col gap-3 overflow-y-auto rounded-xl border border-noir-700 bg-noir-850 p-4 shadow-xl"
          >
            <h2 className="text-base font-semibold text-pearl-100">{t`Filters`}</h2>
            <label className="text-xs font-medium text-pearl-400">
              {t`Search`}
              <input
                type="search"
                name="q"
                defaultValue={query}
                placeholder={kindDescription(kind)}
                className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
              />
            </label>
            <label className="text-xs font-medium text-pearl-400">
              {t`Sort by`}
              <select
                name="sort"
                defaultValue={sort}
                className="mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
              >
                <option value="name">{t`Name`}</option>
                <option value="created_at">{t`Date added`}</option>
                {kind !== 'tag' && <option value="sceneCount">{t`Scene count`}</option>}
                {kind === 'performer' && <option value="birth_date">{t`Birth date`}</option>}
                {kind !== 'tag' && <option value="random">{t`Random`}</option>}
              </select>
            </label>
            <label className="text-xs font-medium text-pearl-400">
              {t`Direction`}
              <select
                name="dir"
                defaultValue={direction}
                disabled={sort === 'random'}
                className="mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
              >
                <option value="asc">{sort === 'name' ? t`A → Z` : t`Oldest or least first`}</option>
                <option value="desc">{sort === 'name' ? t`Z → A` : t`Newest or most first`}</option>
              </select>
            </label>
            {kind === 'studio' && (
              <label className="text-xs font-medium text-pearl-400">
                {t`Company type`}
                <select
                  name="parent"
                  defaultValue={parentMode}
                  className="mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
                >
                  <option value="all">{t`All studios`}</option>
                  <option value="parent">{t`Parent companies only`}</option>
                  <option value="subsidiary">{t`Subsidiaries only`}</option>
                </select>
              </label>
            )}
            {kind === 'performer' && (
              <div className="space-y-3 border-t border-noir-700 pt-3">
                <React.Suspense fallback={null}>
                  <DirectoryValuePicker
                    label={t`Gender`}
                    selected={route.search.gender}
                    options={getGenderOptions()}
                    onChange={(values) => changeMetadataFilter('gender', values)}
                  />
                  <DirectoryValuePicker
                    label={t`Country`}
                    selected={route.search.country}
                    onChange={(values) => changeMetadataFilter('country', values)}
                  />
                  <DirectoryValuePicker
                    label={t`Ethnicity`}
                    selected={route.search.ethnicity}
                    onChange={(values) => changeMetadataFilter('ethnicity', values)}
                  />
                  <DirectoryValuePicker
                    label={t`Eye color`}
                    selected={route.search.eyeColor}
                    options={getEyeColorOptions()}
                    onChange={(values) => changeMetadataFilter('eyeColor', values)}
                  />
                  <DirectoryValuePicker
                    label={t`Hair color`}
                    selected={route.search.hairColor}
                    options={getHairColorOptions()}
                    onChange={(values) => changeMetadataFilter('hairColor', values)}
                  />
                </React.Suspense>
                <label className="flex min-h-11 items-center gap-2 text-sm text-pearl-300">
                  <input
                    type="checkbox"
                    checked={route.search.activeOnly}
                    onChange={(event) =>
                      route.setSearch({
                        active: event.target.checked ? 'true' : undefined,
                        letter: undefined,
                      })
                    }
                    className="rounded border-noir-600 bg-noir-900 text-crimson-600"
                  />
                  {t`Active only (exclude deceased)`}
                </label>
              </div>
            )}
            {canFilterByMatch && (
              <label className="text-xs font-medium text-pearl-400">
                {t`Provider match`}
                <select
                  name="organization"
                  defaultValue={organization ?? ''}
                  className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100"
                >
                  <option value="">{t`All`}</option>
                  <option value="organized">{t`Matched`}</option>
                  <option value="unorganized">{t`Unmatched`}</option>
                </select>
              </label>
            )}
            <button className="min-h-[44px] self-end rounded-md bg-crimson-600 px-5 text-sm font-medium text-white hover:bg-crimson-500">
              {t`Apply filters`}
            </button>
          </form>
        )}
      </div>

      {featured && (
        <>
          {!query && (
            <React.Suspense fallback={null}>
              <FeaturedCategoryGrid libraryId={libraryId} />
            </React.Suspense>
          )}
          <h2 className="mt-8 text-lg font-semibold text-pearl-50">{t`All tags`}</h2>
        </>
      )}

      {sortingPending && (
        <p role="status" className="mt-4 text-sm text-pearl-400">
          {t`Sorting your library into content categories. This list may be incomplete for a moment.`}
        </p>
      )}

      <div
        ref={directoryRef}
        className={alphabetic && entities.length > 0 ? 'mt-6 scroll-mt-28' : ''}
      >
        {alphabetic && entities.length > 0 && (
          // Small screens keep the select; large ones get the rail beside the grid.
          <nav aria-label={t`A–Z`} className="mb-4 lg:hidden">
            <label className="flex min-h-11 items-center gap-3 text-sm text-pearl-400">
              {t`A–Z`}
              <select
                value={currentLetter}
                onChange={(event) => jumpToLetter(event.target.value)}
                className="min-h-11 flex-1 rounded-lg border border-noir-700 bg-noir-850 px-3 text-pearl-100"
              >
                {DIRECTORY_LETTERS.map((letter) => (
                  <option key={letter} value={letter} disabled={!letterStarts.has(letter)}>
                    {letter}
                  </option>
                ))}
              </select>
            </label>
          </nav>
        )}

        <div className="lg:flex lg:items-start lg:gap-4">
          <div className="min-w-0 lg:flex-1">
            {query && <p className="mt-5 text-sm text-pearl-400">{t`Results for “${query}”`}</p>}
            {isLoading && <EntityListSkeleton kind={kind} />}
            {isError && (
              <LoadErrorState
                title={t`The catalog could not be loaded.`}
                description={t`Check your connection and try again.`}
                retryLabel={t`Try again`}
                onRetry={retryActiveQuery}
              />
            )}
            {!isLoading && !isError && entities.length === 0 && (
              <div className="mt-12 py-10 text-center">
                <MagnifyingGlassIcon
                  className="mx-auto h-6 w-6 text-pearl-600"
                  aria-hidden="true"
                />
                <p className="mt-3 text-sm font-medium text-pearl-300">
                  {organization || video ? t`No catalog items match this view.` : emptyTitle(kind)}
                </p>
                {!organization && (
                  <p className="mx-auto mt-1 max-w-sm text-sm text-pearl-500">
                    {query
                      ? t`Try a different search.`
                      : t`They’ll appear here as your library is organized.`}
                  </p>
                )}
              </div>
            )}
            <ul
              className={
                kind === 'tag'
                  ? 'mt-6 flex flex-wrap gap-2'
                  : kind === 'performer'
                    ? 'mt-4 grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-4 lg:mt-0 lg:grid-cols-5 xl:grid-cols-6'
                    : 'mt-6 grid grid-cols-2 gap-3 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5'
              }
            >
              {entities.map((entity, index) => {
                const letter = entityLetter(entity.name);
                const previous = index === 0 ? '' : entityLetter(entities[index - 1].name);
                return (
                  <React.Fragment key={entity.id}>
                    {alphabetic && letter !== previous && (
                      <li
                        data-directory-letter={letter}
                        className={kind === 'tag' ? 'basis-full' : 'col-span-full'}
                      >
                        <h2 className="text-xs font-medium uppercase tracking-wide text-pearl-500">
                          {letter}
                        </h2>
                      </li>
                    )}
                    <li className="group relative">
                      {kind === 'tag' ? (
                        <EntityLink
                          entity={entity}
                          className="inline-flex min-h-11 items-center gap-2 rounded-lg border border-noir-700 bg-noir-800 px-3 py-2 transition-colors hover:border-crimson-500 hover:bg-crimson-600/80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-pearl-400"
                        >
                          <span className="text-sm font-medium text-pearl-100">{entity.name}</span>
                          <AlsoKnownAs
                            alias={entity.matchedAlias}
                            className="text-xs text-pearl-400"
                          />
                          <span className="rounded bg-noir-950/60 px-1.5 py-0.5 font-mono text-xs text-pearl-400">
                            {plural(entity.sceneCount, { one: '# scene', other: '# scenes' })}
                          </span>
                        </EntityLink>
                      ) : (
                        <EntityLink
                          entity={entity}
                          className="group block overflow-hidden rounded-lg border border-noir-700/60 bg-noir-850 transition-colors hover:border-noir-600 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-pearl-400"
                        >
                          <div
                            className={`relative overflow-hidden bg-noir-900 ${kind === 'performer' ? 'aspect-[2/3]' : 'aspect-video'}`}
                          >
                            {entity.artworkState === 'ready' && entity.artworkUrl ? (
                              kind === 'studio' ? (
                                <div className="flex h-full items-center justify-center p-3">
                                  <StudioLogo
                                    src={entity.artworkUrl}
                                    tone={entity.artworkTone}
                                    allowed={clientPolicy.imagesAllowed}
                                    alt=""
                                    loading="lazy"
                                    className="max-h-full max-w-full object-contain"
                                  />
                                </div>
                              ) : (
                                <PolicyImage
                                  src={entity.artworkUrl}
                                  allowed={clientPolicy.imagesAllowed}
                                  alt=""
                                  loading="lazy"
                                  className="h-full w-full object-cover transition-transform duration-300 group-hover:scale-[1.02] motion-reduced:transition-none"
                                />
                              )
                            ) : kind === 'studio' && entity.markUrl ? (
                              // A wide card keeps the logo; a studio with only a
                              // mark shows it letterboxed.
                              <div className="flex h-full items-center justify-center p-3">
                                <StudioArtwork
                                  studio={entity}
                                  size={96}
                                  surface="wide"
                                  allowed={clientPolicy.imagesAllowed}
                                  loading="lazy"
                                  className="h-full w-full"
                                />
                              </div>
                            ) : (
                              <div
                                className="flex h-full items-center justify-center"
                                aria-hidden="true"
                              >
                                <PhotoIcon className="h-6 w-6 text-pearl-600" />
                              </div>
                            )}
                            <div
                              className="pointer-events-none absolute inset-0 ring-1 ring-inset ring-white/5 transition-colors group-hover:ring-white/15"
                              aria-hidden="true"
                            />
                          </div>
                          <div className="p-3">
                            <div className="line-clamp-2 min-h-10 text-sm font-medium text-pearl-100 underline-offset-4 group-hover:text-pearl-50 group-hover:underline">
                              {entity.name}
                            </div>
                            <AlsoKnownAs alias={entity.matchedAlias} />
                            <p className="mt-1 text-xs text-pearl-500">
                              {plural(entity.sceneCount, { one: '# scene', other: '# scenes' })}
                            </p>
                            {kind !== 'performer' && entity.description && (
                              <p className="mt-1 line-clamp-2 text-xs text-pearl-500">
                                {entity.description}
                              </p>
                            )}
                          </div>
                        </EntityLink>
                      )}
                      {kind !== 'tag' && (
                        <EntityCardActions
                          kind={kind}
                          id={entity.id}
                          name={entity.name}
                          artwork={entity.artworkUrl}
                          libraryId={entity.libraryId}
                        />
                      )}
                    </li>
                  </React.Fragment>
                );
              })}
            </ul>
            {hasNextPage && !isLoading && (
              <div ref={sentinelRef} className="mt-6 flex justify-center">
                <p role="status" className="text-sm text-pearl-500">
                  {isAutoLoading ? t`Loading…` : null}
                </p>
              </div>
            )}
          </div>
          {alphabetic && entities.length > 0 && (
            <DirectoryLetterRail
              available={letterStarts}
              current={currentLetter}
              onJump={jumpToLetter}
            />
          )}
        </div>
      </div>
    </div>
  );
};

export default CanonicalEntities;
