import React, { useState } from 'react';
import { MagnifyingGlassIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

import { useAppLocale } from '../i18n/LinguiAppProvider';
import { MAXIMUM_SAVED_SEARCH_NAME } from '../modules/browse/savedSearchState';
import { useOpenSavedSearch } from '../modules/browse/useOpenSavedSearch';
import {
  useDeleteSavedSearch,
  useRenameSavedSearch,
  type useAccountSavedSearches,
} from '../platform/query/savedSearchQueryOptions';
import type { SavedSearch } from '../platform/velvet/savedSearchesSdk';

const pageLabel = (search: SavedSearch): string => {
  if (search.page === 'search') return t`Search`;
  return search.page === 'scenes' ? t`Scenes` : t`Performers`;
};

const actionClass =
  'min-h-[44px] rounded-md px-3 text-sm text-pearl-300 hover:bg-noir-800 hover:text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50';

const SavedSearchRow: React.FC<{ search: SavedSearch; onOpen: (search: SavedSearch) => void }> = ({
  search,
  onOpen,
}) => {
  const rename = useRenameSavedSearch();
  const remove = useDeleteSavedSearch();
  const [editing, setEditing] = useState(false);
  const [name, setName] = useState(search.name);
  const [confirmingDelete, setConfirmingDelete] = useState(false);
  const searchName = search.name;
  const trimmed = name.trim();

  return (
    <li className="flex flex-wrap items-center gap-x-3 gap-y-2 px-4 py-3">
      {editing ? (
        <form
          className="flex min-w-0 flex-1 flex-wrap items-center gap-2"
          onSubmit={(event) => {
            event.preventDefault();
            if (!trimmed || rename.isPending) return;
            rename.mutate({ search, name: trimmed }, { onSuccess: () => setEditing(false) });
          }}
        >
          <label className="sr-only" htmlFor={`saved-search-name-${search.id}`}>
            {t`Name of ${searchName}`}
          </label>
          <input
            id={`saved-search-name-${search.id}`}
            value={name}
            maxLength={MAXIMUM_SAVED_SEARCH_NAME}
            autoFocus
            disabled={rename.isPending}
            onChange={(event) => setName(event.target.value)}
            className="min-h-[44px] min-w-0 flex-1 rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus-visible:ring-2 focus-visible:ring-crimson-400"
          />
          <button type="submit" disabled={!trimmed || rename.isPending} className={actionClass}>
            {rename.isPending ? t`Saving…` : t`Save name`}
          </button>
          <button
            type="button"
            onClick={() => {
              setEditing(false);
              setName(search.name);
              rename.reset();
            }}
            className={actionClass}
          >
            {t`Cancel`}
          </button>
        </form>
      ) : (
        <button
          type="button"
          onClick={() => onOpen(search)}
          aria-label={t`Open ${searchName}`}
          className="min-h-[44px] min-w-0 flex-1 rounded-md text-start focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          <span className="block break-words font-medium text-pearl-100">{search.name}</span>
          <span className="block text-xs text-pearl-500">{pageLabel(search)}</span>
        </button>
      )}
      {!editing &&
        (confirmingDelete ? (
          <div className="flex items-center gap-1">
            <span className="text-sm text-pearl-300">{t`Delete this saved search?`}</span>
            <button
              type="button"
              disabled={remove.isPending}
              onClick={() => remove.mutate(search.id)}
              className={`${actionClass} text-crimson-300`}
            >
              {remove.isPending ? t`Deleting…` : t`Delete`}
            </button>
            <button
              type="button"
              onClick={() => setConfirmingDelete(false)}
              className={actionClass}
            >
              {t`Keep`}
            </button>
          </div>
        ) : (
          <div className="flex items-center gap-1">
            <button
              type="button"
              onClick={() => {
                setName(search.name);
                setEditing(true);
              }}
              aria-label={t`Rename ${searchName}`}
              className={actionClass}
            >
              {t`Rename`}
            </button>
            <button
              type="button"
              onClick={() => setConfirmingDelete(true)}
              aria-label={t`Delete ${searchName}`}
              className={actionClass}
            >
              {t`Delete`}
            </button>
          </div>
        ))}
      {(rename.isError || remove.isError) && (
        <p role="alert" className="basis-full text-sm text-crimson-300">
          {rename.isError
            ? t`The saved search could not be renamed. Try again.`
            : t`The saved search could not be deleted. Try again.`}
        </p>
      )}
    </li>
  );
};

/**
 * My Collection's saved searches: open, rename and delete. Shown only when the
 * server stores saved searches.
 */
const SavedSearchesSection: React.FC<{
  collection: ReturnType<typeof useAccountSavedSearches>;
}> = ({ collection: { available, query: searches } }) => {
  useAppLocale();
  const open = useOpenSavedSearch();
  if (!available) return null;

  return (
    <section aria-labelledby="saved-searches-heading" className="mb-8">
      <h2 id="saved-searches-heading" className="mb-3 font-display text-2xl text-pearl-50">
        {t`Saved searches`}
      </h2>
      <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-900/30">
        {searches.isPending ? (
          <p role="status" className="px-4 py-4 text-sm text-pearl-500">
            {t`Loading saved searches…`}
          </p>
        ) : searches.isError ? (
          <p role="alert" className="px-4 py-4 text-sm text-crimson-300">
            {t`Saved searches could not be loaded. Try refreshing.`}
          </p>
        ) : searches.data.length === 0 ? (
          <p className="flex items-center gap-2 px-4 py-4 text-sm text-pearl-500">
            <MagnifyingGlassIcon className="h-5 w-5 shrink-0" aria-hidden="true" />
            {t`Use Save search on Scenes or Performers to keep a search here.`}
          </p>
        ) : (
          <ul className="divide-y divide-noir-700">
            {searches.data.map((search) => (
              <SavedSearchRow key={search.id} search={search} onOpen={open} />
            ))}
          </ul>
        )}
      </div>
    </section>
  );
};

export default SavedSearchesSection;
