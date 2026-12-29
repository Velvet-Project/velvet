import { CatalogVisibility } from '../../platform/velvet/catalogVisibility';
import React, { useEffect, useEffectEvent, useMemo, useRef, useState } from 'react';
import { Link, useLocation } from '@tanstack/react-router';
import { MagnifyingGlassIcon } from '@heroicons/react/24/outline';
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
  catalogDiscoveryQuery,
  parseCatalogSearchRouteSearch,
  useCatalogBrowseRoute,
} from '../../modules/browse/catalogBrowseRouteState';

const publicKinds: DiscoveryKind[] = [
  'scene',
  'image',
  'gallery',
  'performer',
  'studio',
  'tag',
  'group',
  'marker',
];
const adminKinds: DiscoveryKind[] = [...publicKinds, 'file', 'folder'];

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
      className="mt-5 flex gap-2"
      onSubmit={(event) => {
        event.preventDefault();
        send(input.trim(), true);
      }}
    >
      <label className="sr-only" htmlFor="catalog-search">{t`Search catalog`}</label>
      <input
        id="catalog-search"
        name="query"
        type="search"
        value={input}
        onChange={(event) => setInput(event.target.value)}
        placeholder={t`Search titles, performers, studios, tags, codes and file names`}
        autoComplete="off"
        className="min-h-[44px] min-w-0 flex-1 rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100 placeholder:text-pearl-500"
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
const SearchCatalogStatistics = React.lazy(
  () => import('../../modules/search/components/SearchCatalogStatistics')
);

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

  // The filters stay open while any differs from its default, so no filter is ever hidden.
  const [showStatistics, setShowStatistics] = useState(false);
  const [filtersShown, setFiltersShown] = useState(false);
  const filtersOpen =
    filtersShown ||
    queryMode !== 'contains' ||
    description !== 'any' ||
    sort !== 'relevance' ||
    direction !== 'asc';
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
  const requested = Boolean(
    query ||
    targetId ||
    activeKind ||
    explicitAll ||
    queryMode !== 'contains' ||
    description !== 'any' ||
    sort !== 'relevance' ||
    direction !== 'asc'
  );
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
  const showCounts =
    requested &&
    results.isSuccess &&
    !results.isPlaceholderData &&
    (!split || (totals.isSuccess && !totals.isPlaceholderData));
  const items = useMemo(
    () => results.data?.pages.flatMap((page) => page.items) ?? [],
    [results.data]
  );
  const counts = (split ? totals.data?.counts : results.data?.pages[0]?.counts) ?? {};
  const total = Object.values(counts).reduce((sum, count) => sum + (count ?? 0), 0);
  const countFor = (kind: DiscoveryKind | null) =>
    showCounts && (!activeKind || kind === activeKind) ? (kind ? counts[kind] : total) : undefined;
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

  // A retry belongs to the search it was asked for. While it runs the error keeps its place, so the button keeps the
  // focus; when the search is there, a focus still on the button moves on to the results.
  const searchKey = JSON.stringify([libraryId, request]);
  const [retriedKey, setRetriedKey] = useState<string | null>(null);
  const retrying = retriedKey === searchKey;
  const retryButton = useRef<HTMLButtonElement>(null);
  const resultsRegion = useRef<HTMLDivElement>(null);
  const retry = async () => {
    if (retrying) return;
    setRetriedKey(searchKey);
    // A second click joins the running reads.
    if (split && totals.isError) void totals.refetch({ cancelRefetch: false });
    const { isSuccess } = await results.refetch({ cancelRefetch: false });
    if (isSuccess && retryButton.current && document.activeElement === retryButton.current) {
      resultsRegion.current?.focus({ preventScroll: true });
    }
    setRetriedKey((key) => (key === searchKey ? null : key));
  };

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
    <div className="mx-auto min-h-full max-w-7xl px-4 py-6 sm:px-6 lg:px-8">
      <header className="border-b border-noir-700 pb-5">
        <div className="flex flex-col gap-4 lg:flex-row lg:items-end lg:justify-between">
          <h1 className="text-2xl font-semibold tracking-tight text-pearl-50">{t`Search`}</h1>
          {libraries.length > 1 ? (
            <label className="text-sm text-pearl-400">
              {t`Library`}
              <select
                value={libraryId}
                onChange={(event) => route.selectLibrary(event.target.value)}
                className="ms-3 min-h-[44px] rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
              >
                {libraries.map((library) => (
                  <option key={library.id} value={library.id}>
                    {library.name}
                  </option>
                ))}
              </select>
            </label>
          ) : null}
        </div>
        <SearchQueryInput
          query={query}
          onQueryChange={(text, options) => setRouteSearch(text, activeKind, options)}
        />
        <p role="status" className="mt-1 min-h-5 text-sm text-pearl-400">
          {waiting
            ? t`Searching catalog…`
            : !requested
              ? t`Enter a search or choose a result type to browse.`
              : null}
        </p>
      </header>

      <div className="mt-5">
        <button
          type="button"
          aria-expanded={filtersOpen}
          onClick={() => setFiltersShown(!filtersOpen)}
          className="min-h-[40px] rounded-md border border-noir-600 px-3 text-sm text-pearl-300 hover:bg-noir-800"
        >{t`Filters`}</button>
        {filtersOpen && (
          <React.Suspense fallback={null}>
            <SearchFilters
              query={query}
              queryMode={queryMode}
              description={description}
              sort={effectiveSort}
              direction={direction}
              setSearch={setSearch}
            />
          </React.Suspense>
        )}
      </div>

      <nav
        aria-label={t`Result type`}
        className="mt-3 flex items-center gap-1 border-b border-noir-700 pb-2 lg:flex-wrap"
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
          {[null, ...availableKinds].map((kind) => (
            <option key={kind ?? 'all'} value={kind ?? 'all'}>
              {kind ? searchKindLabel(kind) : t`All`}
              {countFor(kind) != null ? ` · ${countFor(kind)}` : ''}
            </option>
          ))}
        </select>
        {[null, ...availableKinds].map((kind) => (
          <button
            key={kind ?? 'all'}
            type="button"
            onClick={() => setRouteSearch(query, kind, { push: true })}
            aria-pressed={requested && activeKind === kind}
            className={`hidden lg:block min-h-[44px] rounded-md px-3 text-sm ${requested && activeKind === kind ? 'bg-crimson-600 text-white' : 'text-pearl-400 hover:bg-noir-800'}`}
          >
            {kind ? searchKindLabel(kind) : t`All`}{' '}
            {requested && (
              <span aria-hidden="true" className="inline-block min-w-[7ch] text-end tabular-nums">
                {countFor(kind) ?? '–'}
              </span>
            )}
          </button>
        ))}
        {films && (
          <Link
            to="/films"
            search={{ q: query, library: libraryId || undefined }}
            className="inline-flex min-h-[44px] items-center rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800"
          >{t`Search films`}</Link>
        )}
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

      {isAdmin && (
        <details
          onToggle={(event) => setShowStatistics(event.currentTarget.open)}
          className="my-2 text-sm text-pearl-400"
        >
          <summary className="cursor-pointer py-3">{t`Catalog statistics`}</summary>
          <React.Suspense fallback={null}>
            {showStatistics && <SearchCatalogStatistics libraryId={libraryId} />}
          </React.Suspense>
        </details>
      )}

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
        aria-busy={results.isPlaceholderData}
        className={`outline-none ${results.isPlaceholderData ? 'opacity-70' : ''}`}
      >
        {showCounts && items.length === 0 && (
          <div className="mt-8 rounded-lg border border-noir-700 bg-noir-850 p-8 text-center">
            <MagnifyingGlassIcon className="mx-auto h-6 w-6 text-pearl-600" />
            <p className="mt-3 text-sm text-pearl-400">{t`No catalog items match this view.`}</p>
          </div>
        )}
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
