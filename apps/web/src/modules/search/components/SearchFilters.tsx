import React from 'react';
import { t } from '@lingui/core/macro';

import type { CatalogDiscoveryRequest } from '../../../platform/velvet/catalogDiscoverySdk';

type SearchQueryMode = NonNullable<CatalogDiscoveryRequest['queryMode']>;
type SearchDescription = NonNullable<CatalogDiscoveryRequest['description']>;
type SearchSort = NonNullable<CatalogDiscoveryRequest['sort']>;
type SearchDirection = NonNullable<CatalogDiscoveryRequest['direction']>;

interface SearchFiltersProps {
  query: string;
  queryMode: SearchQueryMode;
  setQueryMode: (value: SearchQueryMode) => void;
  description: SearchDescription;
  setDescription: (value: SearchDescription) => void;
  sort: SearchSort;
  setSort: (value: SearchSort) => void;
  direction: SearchDirection;
  setDirection: (value: SearchDirection) => void;
}

/** How the search matches, which descriptions it keeps, and its order. */
const SearchFilters: React.FC<SearchFiltersProps> = ({
  query,
  queryMode,
  setQueryMode,
  description,
  setDescription,
  sort,
  setSort,
  direction,
  setDirection,
}) => (
  <section aria-label={t`Search filters`} className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4">
    <label className="text-sm text-pearl-400">
      {t`Match`}
      <select
        value={queryMode}
        onChange={(event) => setQueryMode(event.target.value as SearchQueryMode)}
        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
      >
        <option value="contains">{t`Contains`}</option>
        <option value="prefix">{t`Starts with`}</option>
        <option value="equals">{t`Exact`}</option>
      </select>
    </label>
    <label className="text-sm text-pearl-400">
      {t`Description`}
      <select
        value={description}
        onChange={(event) => setDescription(event.target.value as SearchDescription)}
        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
      >
        <option value="any">{t`Any`}</option>
        <option value="present">{t`Present`}</option>
        <option value="missing">{t`Missing`}</option>
      </select>
    </label>
    <label className="text-sm text-pearl-400">
      {t`Sort`}
      <select
        value={sort}
        onChange={(event) => setSort(event.target.value as SearchSort)}
        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100"
      >
        <option value="relevance" disabled={!query}>{t`Best match`}</option>
        <option value="name">{t`Name`}</option>
        <option value="created_at">{t`Created`}</option>
        <option value="updated_at">{t`Updated`}</option>
      </select>
    </label>
    <label className="text-sm text-pearl-400">
      {t`Direction`}
      <select
        value={direction}
        disabled={sort === 'relevance'}
        onChange={(event) => setDirection(event.target.value as SearchDirection)}
        className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100 disabled:opacity-50"
      >
        <option value="asc">{t`Ascending`}</option>
        <option value="desc">{t`Descending`}</option>
      </select>
    </label>
  </section>
);

export default SearchFilters;
