import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { Link } from '@tanstack/react-router';
import { MagnifyingGlassIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useInfiniteQuery } from '@tanstack/react-query';

import { useSessionAuth } from '../context/SessionAuthProvider';
import { hasAdminAccess } from '../../platform/admin/access';
import type {
  CatalogDiscoveryRequest,
  CatalogDiscoveryResult,
  DiscoveryKind,
} from '../../platform/velvet/catalogDiscoverySdk';
import { useSearchScope } from '../../modules/search/searchScope';
import SearchResultCard from '../../modules/search/components/SearchResultCard';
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
const physicalKinds: DiscoveryKind[] = ['file', 'folder'];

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

  // The latest callback, so a new tab never re-sends text the URL has since replaced.
  const onQueryChangeRef = useRef(onQueryChange);
  useEffect(() => {
    onQueryChangeRef.current = onQueryChange;
  }, [onQueryChange]);
  // Settled typing replaces the history entry; pressing Enter before the text settles adds one.
  const send = useCallback((next: string, push?: boolean) => {
    if (next === sent.current) return;
    sent.current = next;
    startJourney('search_results');
    onQueryChangeRef.current(next, { push });
  }, []);
  // Only a change of the settled text sends it.
  useEffect(() => send(settled), [send, settled]);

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

const SearchResultsGrid = React.memo(function SearchResultsGrid({
  items,
  libraryId,
}: {
  items: CatalogDiscoveryResult[];
  libraryId: string;
}) {
  if (items.length === 0) return null;
  return (
    <ul className="mt-6 grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5">
      {items.map((item) => (
        <li key={`${item.kind}:${item.id}`}>
          <SearchResultCard item={item} libraryId={libraryId} />
        </li>
      ))}
    </ul>
  );
});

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
  const { libraryId, libraries, setSearch } = route;
  const { user } = useSessionAuth();
  const isAdmin = hasAdminAccess(user);
  const scope = useSearchScope();
  const availableKinds = useMemo(
    () => (isAdmin ? [...publicKinds, ...physicalKinds] : publicKinds),
    [isAdmin]
  );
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
  const [filtersShown, setFiltersShown] = useState(false);
  const filtersOpen =
    filtersShown ||
    queryMode !== 'contains' ||
    description !== 'any' ||
    sort !== 'relevance' ||
    direction !== 'asc';
  // Best match needs search text; without it the list is by name.
  const effectiveSort: SearchSort = !query && sort === 'relevance' ? 'name' : sort;
  const kinds = useMemo(
    () => (activeKind ? [activeKind] : availableKinds),
    [activeKind, availableKinds]
  );
  const request = useMemo<CatalogDiscoveryRequest>(
    () => ({
      ...scope,
      query,
      targetId,
      queryMode,
      description,
      kinds,
      sort: effectiveSort,
      ...(effectiveSort === 'relevance' ? {} : { direction }),
    }),
    [scope, query, targetId, queryMode, description, kinds, effectiveSort, direction]
  );
  const results = useInfiniteQuery(catalogDiscoveryQuery(libraryId, request));
  const items = useMemo(
    () => results.data?.pages.flatMap((page) => page.items) ?? [],
    [results.data]
  );
  const counts = results.data?.pages[0]?.counts ?? {};
  const total = Object.values(counts).reduce((sum, count) => sum + (count ?? 0), 0);
  const resultsRendered = results.isSuccess && !results.isFetching;
  useCompleteJourneyWhen('search_results', resultsRendered, results.data);
  useAppReadyWhen(resultsRendered);

  const setRouteSearch = useCallback(
    (
      nextQuery: string,
      nextKind: DiscoveryKind | null,
      options?: { push?: boolean; targetId?: string }
    ) =>
      setSearch(
        {
          q: nextQuery.trim() || undefined,
          tab: nextKind ?? undefined,
          targetId: options?.targetId || undefined,
          library: libraryId || undefined,
        },
        { push: options?.push }
      ),
    [libraryId, setSearch]
  );
  const onQueryChange = useCallback(
    (nextQuery: string, options?: { push?: boolean }) =>
      setRouteSearch(nextQuery, activeKind, options),
    [activeKind, setRouteSearch]
  );

  const { fetchNextPage, hasNextPage, isFetchingNextPage } = results;

  if (route.isLoading) {
    return (
      <div
        role="status"
        className="px-4 py-12 text-center text-sm text-pearl-500"
      >{t`Loading libraries…`}</div>
    );
  }
  if (route.isError) {
    return (
      <div role="alert" className="px-4 py-12 text-center text-sm text-crimson-300">
        {t`We couldn’t load the available libraries. Try again.`}
      </div>
    );
  }

  return (
    <main className="mx-auto min-h-full max-w-7xl px-4 py-6 sm:px-6 lg:px-8">
      <header className="border-b border-noir-700 pb-5">
        <div className="flex flex-col gap-4 lg:flex-row lg:items-end lg:justify-between">
          <h1 className="text-2xl font-semibold tracking-tight text-pearl-50">{t`Search`}</h1>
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
        </div>
        <SearchQueryInput query={query} onQueryChange={onQueryChange} />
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
        className="mt-5 flex flex-wrap gap-1 border-b border-noir-700 pb-2"
      >
        {[null, ...availableKinds].map((kind) => (
          <button
            key={kind ?? 'all'}
            type="button"
            onClick={() => setRouteSearch(query, kind, { push: true })}
            aria-pressed={activeKind === kind}
            className={`min-h-[40px] rounded-md px-3 text-sm ${activeKind === kind ? 'bg-crimson-600 text-white' : 'text-pearl-400 hover:bg-noir-800'}`}
          >
            {kind ? searchKindLabel(kind) : t`All`}{' '}
            <span aria-hidden="true">{kind ? (counts[kind] ?? 0) : total}</span>
          </button>
        ))}
        <Link
          to="/films"
          search={{ q: query, library: libraryId }}
          className="inline-flex min-h-[40px] items-center rounded-md px-3 text-sm text-pearl-400 hover:bg-noir-800"
        >{t`Search films`}</Link>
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
        <React.Suspense fallback={null}>
          <SearchCatalogStatistics libraryId={libraryId} />
        </React.Suspense>
      )}

      {results.isLoading && (
        <div
          role="status"
          className="py-12 text-center text-sm text-pearl-500"
        >{t`Searching catalog…`}</div>
      )}
      {results.isError && (
        <div
          role="alert"
          className="py-12 text-center text-sm text-crimson-300"
        >{t`We couldn’t finish the search. Try again.`}</div>
      )}
      {!results.isLoading && !results.isError && items.length === 0 && (
        <div className="mt-8 rounded-lg border border-noir-700 bg-noir-850 p-8 text-center">
          <MagnifyingGlassIcon className="mx-auto h-6 w-6 text-pearl-600" />
          <p className="mt-3 text-sm text-pearl-400">{t`No catalog items match this view.`}</p>
        </div>
      )}

      <div
        aria-busy={results.isPlaceholderData}
        className={results.isPlaceholderData ? 'opacity-70' : undefined}
      >
        <SearchResultsGrid items={items} libraryId={libraryId} />
      </div>
      {hasNextPage && !results.isPlaceholderData && (
        <React.Suspense fallback={null}>
          <SearchLoadMore loading={isFetchingNextPage} onLoadMore={fetchNextPage} />
        </React.Suspense>
      )}
    </main>
  );
};

export default Search;
