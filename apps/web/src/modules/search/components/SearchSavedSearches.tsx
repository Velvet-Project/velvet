import React from 'react';
import { t } from '@lingui/core/macro';

import { useSettings } from '../../../app/context/SettingsProvider';
import SaveSearchButton from '../../../components/SaveSearchButton';
import type { DiscoveryKind } from '../../../platform/velvet/catalogDiscoverySdk';
import { useSearchSavedSearchesAvailable } from '../../../platform/query/savedSearchQueryOptions';
import { captureCatalogSearch } from '../../browse/savedSearchState';
import { useOpenSavedSearch } from '../../browse/useOpenSavedSearch';
import { useLocalSavedViewImport } from '../useLocalSavedViewImport';

/** Saving the current search and reopening saved ones; shown when the server stores them. */
const SearchSavedSearches: React.FC<{
  query: string;
  kind: DiscoveryKind | null;
  libraryId: string;
  sort: string;
  direction: string;
  queryMode: string;
  description: string;
}> = ({ query, kind, libraryId, sort, direction, queryMode, description }) => {
  const { available, query: saved } = useLocalSavedViewImport();
  const searchPage = useSearchSavedSearchesAvailable();
  const open = useOpenSavedSearch();
  const { contentCategory, vrFilter } = useSettings();
  if (!available) return null;
  return (
    <section aria-label={t`Saved searches`} className="mt-5 flex flex-wrap items-center gap-2">
      {searchPage === undefined ? null : searchPage ? (
        <SaveSearchButton
          captured={captureCatalogSearch(
            {
              query,
              kind,
              sort,
              direction,
              qMode: queryMode,
              description,
              library: libraryId || undefined,
            },
            { contentCategory }
          )}
        />
      ) : (
        // A server without the search page saves Scenes, or Performers for a performers search.
        <SaveSearchButton
          page={kind === 'performer' ? 'performers' : 'scenes'}
          search={{ q: query, library: libraryId || undefined }}
          settings={{ contentCategory, vrFilter }}
        />
      )}
      {saved.data?.map((search) => (
        <button
          key={search.id}
          type="button"
          onClick={() => open(search)}
          className="min-h-[44px] rounded-md border border-noir-700 px-3 text-sm text-pearl-300 hover:bg-noir-800"
        >
          {search.name}
        </button>
      ))}
    </section>
  );
};

export default SearchSavedSearches;
