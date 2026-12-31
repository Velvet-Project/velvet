import { CatalogVisibility } from '../../platform/velvet/catalogVisibility';
import React, { useEffect, useEffectEvent, useMemo, useRef, useState } from 'react';
import { Link, useLocation } from '@tanstack/react-router';
import {
  AdjustmentsHorizontalIcon,
  ArrowPathIcon,
  ArrowUpRightIcon,
  MagnifyingGlassIcon,
} from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useInfiniteQuery, useQuery } from '@tanstack/react-query';

import { useSessionAuth } from '../context/SessionAuthProvider';
import { hasAdminAccess } from '../../platform/admin/access';
import { queryKeys } from '../../platform/query/keys';
import {
  searchVelvetCatalog,
  type CatalogDiscoveryRequest,
  type DiscoveryKind,
} from '../../platform/velvet/catalogDiscoverySdk';
import { useLibraryPresence } from '../../platform/velvet/useLibraryPresence';
import { useSearchScope } from '../../modules/search/searchScope';
import { searchKindLabel } from '../../modules/search/searchKindLabel';
import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { startJourney } from '../../platform/performance/journeys';
import { useAppReadyWhen, useCompleteJourneyWhen } from '../../platform/performance/useJourney';
import {
  adminKinds,
  catalogDiscoveryQuery,
  parseCatalogSearchRouteSearch,
  publicKinds,
  useCatalogBrowseRoute,
  useSearchRetry,
} from '../../modules/browse/catalogBrowseRouteState';

const SEARCH_PAGE_DEBOUNCE_MS = 300;

type SearchSort = NonNullable<CatalogDiscoveryRequest['sort']>;

/**
 * The search box. It owns the typed text so typing re-renders only this field; the settled text
 * goes to the URL, which drives the results. Back, forward and links update the field.
 */
const SearchQueryInput: React.FC<{
  query: string;
  onQueryChange: (query: string, options?: { push?: boolean }) => void;
}> = ({ query, onQueryChange }) => {
  const [input, setInput] = useState(query);
  const settled = useDebouncedValue(input.trim(), SEARCH_PAGE_DEBOUNCE_MS);
  // The query this field last sent; a different URL query came from navigation.
  const sent = useRef(query);

  useEffect(() => {
    if (query === sent.current) return;
    sent.current = query;
    setInput(query);
  }, [query]);

  // Settled typing replaces history. Enter sends the current text immediately.
  const send = (next: string, push?: boolean) => {
    if (next === sent.current) return;
    sent.current = next;
    startJourney('search_results');
    onQueryChange(next, { push });
  };
  // A new tab changes the callback but must not re-send the old text.
  const onSettled = useEffectEvent(send);
  useEffect(() => onSettled(settled), [settled]);

  return (
    <form
      role="search"
      className="relative flex min-w-0 flex-1 items-center"
      onSubmit={(event) => {
        event.preventDefault();
        send(input.trim(), true);
      }}
    >
      <MagnifyingGlassIcon className="pointer-events-none absolute start-3 h-5 w-5 text-pearl-400" />
      <input
        id="catalog-search"
        aria-label={t`Search catalog`}
        name="query"
        type="search"
        value={input}
        onChange={(event) => setInput(event.target.value)}
        placeholder={t`Search titles, performers, studios, tags, codes and file names`}
        autoComplete="off"
        className="min-h-11 w-full truncate rounded-lg border border-noir-600 bg-noir-850 pe-3 ps-10 text-pearl-100 placeholder:text-pearl-500"
      />
    </form>
  );
};

const SearchResultsGrid = React.lazy(
  () => import('../../modules/search/components/SearchResultsGrid')
);

// Saved searches load on their own; the results never wait for them.
const SearchSavedSearches = React.lazy(
  () => import('../../modules/search/components/SearchSavedSearches')
);
// The filters load when opened; only a search with another page loads scrolling; only
// administrators load statistics.
const SearchFilters = React.lazy(() => import('../../modules/search/components/SearchFilters'));
const SearchLoadMore = React.lazy(() => import('../../modules/search/components/SearchLoadMore'));
const Search: React.FC = () => {
  const route = useCatalogBrowseRoute(parseCatalogSearchRouteSearch);
  const { libraries, setSearch } = route;
  // An address can name a library that is gone: search one that exists, as the picker shows.
  const presence = useLibraryPresence(route.libraryId);
  const libraryId = (presence === 'gone' && libraries[0]?.id) || route.libraryId;
  const { user } = useSessionAuth();
  const isAdmin = hasAdminAccess(user);
  const scope = useSearchScope();
  const { films } = React.useContext(CatalogVisibility);
  const availableKinds = isAdmin ? adminKinds : publicKinds;
  // The filters live in the URL, so back, forward and a reopened saved search restore them.
  const {
    query,
    targetId,
    tab: requestedKind,
    qMode: queryMode,
    description,
    sort,
    direction,
  } = route.search;
  const activeKind = availableKinds.includes(requestedKind as DiscoveryKind)
    ? (requestedKind as DiscoveryKind)
    : null;

  // Restored filters start expanded. Collapsing the controls keeps the URL intact.
  const [filtersShown, setFiltersShown] = useState<boolean>();
  const filterCount = [
    queryMode !== 'contains',
    description !== 'any',
    sort !== 'relevance',
    direction !== 'asc',
  ].filter(Boolean).length;
  const filtersOpen = filtersShown ?? filterCount > 0;
  // Best match needs search text; without it the list is by name.
  const effectiveSort: SearchSort = !query && sort === 'relevance' ? 'name' : sort;
  const request: CatalogDiscoveryRequest = {
    ...scope,
    query,
    targetId,
    queryMode,
    description,
    kinds: activeKind ? [activeKind] : availableKinds,
    sort: effectiveSort,
    ...(effectiveSort === 'relevance' ? {} : { direction }),
  };
  const explicitAll = useLocation({ select: (location) => location.search.tab === 'all' });
  const requested = Boolean(query || targetId || activeKind || explicitAll || filterCount);
  // Relevance searches share their match work. Browsing can paint the first
  // page without counting the library, and later pages never recount it.
  const split = !query && !targetId;
  const results = useInfiniteQuery({
    ...catalogDiscoveryQuery(libraryId, split ? { ...request, resultMode: 'items' } : request),
    enabled: Boolean(libraryId && requested),
  });
  const countRequest: CatalogDiscoveryRequest = {
    ...scope,
    kinds: request.kinds,
    description,
    resultMode: 'counts',
  };
  const totals = useQuery({
    queryKey: queryKeys.catalogDiscovery(libraryId, countRequest),
    queryFn: ({ signal }) => searchVelvetCatalog(libraryId, countRequest, signal),
    enabled: Boolean(libraryId && requested && split),
    placeholderData: undefined,
  });
  const waiting = requested && (results.isPending || results.isPlaceholderData);
  const pageReady = requested && results.isSuccess && !results.isPlaceholderData;
  const showCounts = pageReady && (!split || (totals.isSuccess && !totals.isPlaceholderData));
  const items = useMemo(
    () => results.data?.pages.flatMap((page) => page.items) ?? [],
    [results.data]
  );
  const counts = (split ? totals.data?.counts : results.data?.pages[0]?.counts) ?? {};
  const total = Object.values(counts).reduce((sum, count) => sum + (count ?? 0), 0);
  const resultTypes = [null, ...availableKinds].map((kind) => ({
    kind,
    selected: requested && activeKind === kind,
    label: kind ? searchKindLabel(kind) : t`All`,
    count:
      showCounts && (!activeKind || kind === activeKind)
        ? kind
          ? counts[kind]
          : total
        : undefined,
  }));
  const status = !requested
    ? t`Enter a search or choose a result type to browse.`
    : waiting
      ? t`Searching catalog…`
      : pageReady && !items.length && !results.hasNextPage
        ? t`No catalog items match this view.`
        : null;
  const resultsRendered = results.isSuccess && !results.isFetching;
  useCompleteJourneyWhen('search_results', resultsRendered, results.data);
  useAppReadyWhen(resultsRendered || (!requested && !route.isLoading));

  const setRouteSearch = (
    nextQuery: string,
    nextKind: DiscoveryKind | null,
    options?: { push?: boolean }
  ) =>
    setSearch(
      {
        q: nextQuery.trim() || undefined,
        tab: nextKind ?? (!nextQuery.trim() && options?.push ? 'all' : undefined),
        targetId: undefined,
        library: libraryId || undefined,
      },
      options
    );

  const { fetchNextPage, hasNextPage, isFetchingNextPage } = results;

  const { retrying, retry, retryButton, resultsRegion } = useSearchRetry(
    libraryId,
    request,
    results,
    split ? totals : undefined
  );

  if (route.isLoading || presence === 'checking') {
    return (
      <div
        role="status"
        className="px-4 py-12 text-center text-sm text-pearl-500"
      >{t`Loading library…`}</div>
    );
  }
  if (route.isError) {
    return (
      <div role="alert" className="px-4 py-12 text-center text-sm text-crimson-300">
        {t`The library could not be loaded.`} {t`Check your connection and try again.`}
      </div>
    );
  }

  return (
    <div className="mx-auto min-h-full max-w-7xl px-4 pb-6 pt-3 sm:px-6 lg:px-8">
      <header>
        <div className="flex flex-wrap items-center gap-x-4 gap-y-1">
          <h1 className="me-auto text-2xl font-semibold tracking-tight text-pearl-50">{t`Search`}</h1>
          {films && (
            <Link
              to="/films"
              search={{ q: query, library: libraryId || undefined }}
              className="inline-flex min-h-11 items-center gap-1 text-sm text-crimson-300 hover:text-crimson-200"
            >
              {t`Search films`}
              <ArrowUpRightIcon className="h-4 w-4 rtl:-scale-x-100" />
            </Link>
          )}
          {libraries.length > 1 && (
            <label className="flex w-full min-w-0 items-center gap-2 text-sm text-pearl-400 sm:w-auto">
              {t`Library`}
              <select
                value={libraryId}
                onChange={(event) => route.selectLibrary(event.target.value)}
                className="min-h-11 min-w-0 flex-auto truncate rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100 sm:max-w-48"
              >
                {libraries.map((library) => (
                  <option key={library.id} value={library.id}>
                    {library.name}
                  </option>
                ))}
              </select>
            </label>
          )}
        </div>
        <div className="mt-3 flex gap-2 sm:gap-3">
          <SearchQueryInput
            query={query}
            onQueryChange={(text, options) => setRouteSearch(text, activeKind, options)}
          />
          <button
            type="button"
            aria-expanded={filtersOpen}
            aria-label={t`Filters`}
            aria-description={filterCount ? String(filterCount) : undefined}
            onClick={() => setFiltersShown(!filtersOpen)}
            className={`inline-flex min-h-11 items-center gap-2 rounded-lg border px-3 text-sm font-medium hover:bg-noir-800 sm:px-4 ${filtersOpen ? 'border-crimson-400 bg-crimson-900/50 text-crimson-200' : 'border-noir-600 text-pearl-200'}`}
          >
            <AdjustmentsHorizontalIcon className="h-5 w-5" />
            <span className="sr-only sm:not-sr-only">{t`Filters`}</span>
            {filterCount > 0 && (
              <span className="rounded-full bg-crimson-600 px-1.5 text-xs leading-5 text-white">
                {filterCount}
              </span>
            )}
          </button>
        </div>
        {filtersOpen && (
          <React.Suspense fallback={null}>
            <SearchFilters
              adminLibraryId={isAdmin ? libraryId : undefined}
              query={query}
              queryMode={queryMode}
              description={description}
              sort={effectiveSort}
              direction={direction}
              setSearch={setSearch}
            />
          </React.Suspense>
        )}
      </header>

      <nav
        aria-label={t`Result type`}
        className="mt-2 flex flex-wrap items-center gap-x-4 lg:border-b lg:border-noir-700"
      >
        <select
          aria-label={t`Result type`}
          className="min-h-11 min-w-0 flex-1 rounded-md border border-noir-700 bg-noir-850 px-2 text-sm lg:hidden"
          value={requested ? (activeKind ?? 'all') : ''}
          onChange={(event) => {
            const kind = availableKinds.find((k) => k === event.target.value) ?? null;
            setRouteSearch(query, kind, { push: true });
          }}
        >
          {!requested && <option disabled value="">{t`Result type`}</option>}
          {resultTypes.map(({ kind, label, count }) => (
            <option key={kind ?? 'all'} value={kind ?? 'all'}>
              {label}
              {count != null ? ` · ${count}` : ''}
            </option>
          ))}
        </select>
        {resultTypes.map(({ kind, label, count, selected }) => (
          <button
            key={kind ?? 'all'}
            type="button"
            onClick={() => setRouteSearch(query, kind, { push: true })}
            aria-label={label}
            aria-description={count?.toString()}
            aria-pressed={selected}
            className={`hidden min-h-11 min-w-11 items-center justify-center gap-1 border-b-2 text-sm lg:flex ${selected ? 'border-crimson-400 font-semibold text-crimson-200' : 'border-transparent text-pearl-200 hover:text-crimson-200'}`}
          >
            {label}
            {count != null && (
              <span className="text-xs font-normal tabular-nums text-pearl-400">{count}</span>
            )}
          </button>
        ))}
      </nav>

      <React.Suspense fallback={null}>
        <SearchSavedSearches
          query={query}
          kind={activeKind}
          libraryId={libraryId}
          sort={effectiveSort}
          direction={direction}
          queryMode={queryMode}
          description={description}
        />
      </React.Suspense>

      <p
        role="status"
        className={status ? 'mt-4 flex items-center gap-2 text-sm text-pearl-400' : 'sr-only'}
      >
        {waiting && <ArrowPathIcon className="h-4 w-4 animate-spin text-crimson-300" />}
        {status}
      </p>

      {requested && results.isFetchNextPageError && (
        // The results stay, and Load more below them repeats the page that failed.
        <div
          role="alert"
          className="py-12 text-center text-sm text-crimson-300"
        >{t`We couldn’t finish the search. Try again.`}</div>
      )}
      {requested && (retrying || (results.isError && !results.isFetchNextPageError)) && (
        <div className="py-12 text-center text-sm">
          {/* Emptied during a retry, so that a second failure is announced again. */}
          <p role="alert" className="min-h-5 text-crimson-300">
            {retrying ? null : t`Search failed`}
          </p>
          <button
            ref={retryButton}
            type="button"
            // Not disabled: that would drop the focus.
            aria-disabled={retrying}
            onClick={() => void retry()}
            className="mt-2 min-h-[44px] rounded-md px-3 text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 aria-disabled:opacity-50"
          >
            {retrying ? t`Searching catalog…` : t`Try again`}
          </button>
        </div>
      )}

      <div
        ref={resultsRegion}
        role={requested ? 'region' : undefined}
        aria-label={requested ? t`Search results` : undefined}
        tabIndex={-1}
        aria-busy={waiting}
        className={`outline-none ${results.isPlaceholderData ? 'opacity-70' : ''}`}
      >
        {requested && items.length > 0 && (
          <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
            <SearchResultsGrid items={items} libraryId={libraryId} />
          </React.Suspense>
        )}
      </div>
      {requested && hasNextPage && !results.isPlaceholderData && (
        <React.Suspense fallback={null}>
          <SearchLoadMore loading={isFetchingNextPage} onLoadMore={fetchNextPage} />
        </React.Suspense>
      )}
    </div>
  );
};

export default Search;
