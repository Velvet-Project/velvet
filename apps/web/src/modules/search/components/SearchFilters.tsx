import React from 'react';
import { t } from '@lingui/core/macro';

import { SEARCH_FILTER_VALUES, type SearchFilterKey } from '../../browse/catalogBrowseRouteState';

interface SearchFiltersProps {
  query: string;
  queryMode: string;
  description: string;
  sort: string;
  direction: string;
  /** Replaces the URL search with the updates (a default value is left out). */
  setSearch: (updates: Record<string, string | undefined>) => void;
}

/** How the search matches, which descriptions it keeps, and its order. */
const SearchFilters: React.FC<SearchFiltersProps> = ({
  query,
  queryMode,
  description,
  sort,
  direction,
  setSearch,
}) => {
  const set = (key: SearchFilterKey) => (event: React.ChangeEvent<HTMLSelectElement>) =>
    setSearch({
      [key]: event.target.value === SEARCH_FILTER_VALUES[key][0] ? undefined : event.target.value,
    });
  return (
    <section
      aria-label={t`Search filters`}
      className="mt-3 grid gap-3 sm:grid-cols-2 lg:grid-cols-4"
    >
      <label className="text-sm text-pearl-400">
        {t`Match`}
        <select
          value={queryMode}
          onChange={set('qMode')}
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
          onChange={set('description')}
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
          onChange={set('sort')}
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
          onChange={set('direction')}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-850 px-3 text-pearl-100 disabled:opacity-50"
        >
          <option value="asc">{t`Ascending`}</option>
          <option value="desc">{t`Descending`}</option>
        </select>
      </label>
    </section>
  );
};

export default SearchFilters;
