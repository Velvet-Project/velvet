import React from 'react';
import { t } from '@lingui/core/macro';

import { useSettings } from '../../../app/context/SettingsProvider';
import SaveSearchButton from '../../../components/SaveSearchButton';
import type { DiscoveryKind } from '../../../platform/velvet/catalogDiscoverySdk';
import { useOpenSavedSearch } from '../../browse/useOpenSavedSearch';
import { useLocalSavedViewImport } from '../useLocalSavedViewImport';

/** Saving the current search and reopening saved ones; shown when the server stores them. */
const SearchSavedSearches: React.FC<{
  query: string;
  kind: DiscoveryKind | null;
  libraryId: string;
}> = ({ query, kind, libraryId }) => {
  const { available, query: saved } = useLocalSavedViewImport();
  const open = useOpenSavedSearch();
  const { contentCategory, vrFilter } = useSettings();
  if (!available) return null;
  // Saved searches reopen Scenes or Performers; a performers search reopens Performers.
  const page = kind === 'performer' ? 'performers' : 'scenes';
  return (
    <section aria-label={t`Saved searches`} className="mt-5 flex flex-wrap items-center gap-2">
      <SaveSearchButton
        page={page}
        search={{ q: query, library: libraryId || undefined }}
        settings={{ contentCategory, vrFilter }}
      />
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
