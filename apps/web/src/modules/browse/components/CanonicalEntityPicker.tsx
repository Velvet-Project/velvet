import React, { useEffect, useMemo, useState } from 'react';
import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';

import { listCatalogEntityDirectorySummary } from '../../../platform/admin/catalogEntitiesApi';
import { queryKeys } from '../../../platform/query/keys';

interface EntityChoice {
  id: string;
  name: string;
}

interface CanonicalEntityPickerProps {
  label: string;
  libraryId: string;
  kind: 'performer' | 'studio' | 'tag';
  selectedIds: string[];
  onSelect: (entity: EntityChoice) => void;
  /** Takes no input, because nothing more can be selected. */
  disabled?: boolean;
  /** The element that says why. */
  describedBy?: string;
}

const PICKER_RESULTS = 12;

/**
 * A bounded typeahead over the canonical directory, shared by include and hide controls. It
 * searches on the server (summary rows, a dozen at a time) once there is text, rather than
 * holding the whole directory.
 */
const CanonicalEntityPicker: React.FC<CanonicalEntityPickerProps> = ({
  label,
  libraryId,
  kind,
  selectedIds,
  onSelect,
  disabled,
  describedBy,
}) => {
  const [query, setQuery] = useState('');
  const [search, setSearch] = useState('');
  useEffect(() => {
    const timer = window.setTimeout(() => setSearch(query.trim()), 200);
    return () => window.clearTimeout(timer);
  }, [query]);
  const results = useQuery({
    queryKey: queryKeys.entityDirectorySummary(libraryId, kind, {
      q: search,
      limit: Math.min(PICKER_RESULTS + selectedIds.length, 50),
    }),
    queryFn: ({ signal }) =>
      listCatalogEntityDirectorySummary(libraryId, kind, signal, {
        // One spare per selected entity, so the dozen shown stay full after they are dropped.
        limit: Math.min(PICKER_RESULTS + selectedIds.length, 50),
        q: search,
      }),
    enabled: Boolean(libraryId) && search !== '',
    staleTime: 60_000,
  });
  const matches = useMemo(() => {
    if (!query.trim()) return [];
    const selected = new Set(selectedIds);
    return (results.data?.items ?? [])
      .filter((entity) => !selected.has(entity.id))
      .slice(0, PICKER_RESULTS);
  }, [query, results.data, selectedIds]);
  const searching = query.trim() !== '' && (query.trim() !== search || results.isFetching);

  return (
    <div className="min-w-0 text-xs font-medium text-pearl-400">
      <label>
        {label}
        <input
          type="search"
          value={query}
          disabled={disabled}
          aria-describedby={describedBy}
          onChange={(event) => setQuery(event.target.value)}
          placeholder={t`Search…`}
          className="mt-1 min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 disabled:opacity-50"
        />
      </label>
      {query.trim() && !disabled && (
        <div className="mt-1 max-h-52 overflow-y-auto rounded-md border border-noir-700 bg-noir-900 p-1">
          {matches.length > 0 ? (
            matches.map((entity) => (
              <button
                key={entity.id}
                type="button"
                onClick={() => {
                  onSelect({ id: entity.id, name: entity.name });
                  setQuery('');
                }}
                className="block min-h-9 w-full rounded px-2 py-1 text-start text-sm font-normal text-pearl-100 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {entity.name}
              </button>
            ))
          ) : (
            <p className="px-2 py-2 font-normal text-pearl-500">
              {searching ? t`Searching…` : results.isError ? t`Search failed` : t`No matches`}
            </p>
          )}
        </div>
      )}
    </div>
  );
};

export default CanonicalEntityPicker;
