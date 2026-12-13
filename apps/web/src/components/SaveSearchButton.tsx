import React, { useState } from 'react';
import { Link } from '@tanstack/react-router';
import { BookmarkSquareIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

import { browseActionClassName } from './browseActionClassName';
import ModalDialogShell from './ModalDialogShell';
import { useAppLocale } from '../i18n/LinguiAppProvider';
import {
  captureSavedSearch,
  defaultSavedSearchName,
  MAXIMUM_SAVED_SEARCH_NAME,
  type CapturedSearch,
  type PageSettings,
  type SavedSearchPage,
} from '../modules/browse/savedSearchState';
import {
  useSaveSearch,
  useSavedSearchesAvailable,
} from '../platform/query/savedSearchQueryOptions';
import { collectionLimit } from '../platform/velvet/collectionLimit';

type SaveSearchButtonProps = (
  | {
      page: SavedSearchPage;
      /** The page's current URL search. */
      search: Record<string, unknown>;
      /** The account settings the page reads. */
      settings: PageSettings;
      captured?: never;
    }
  | {
      /** The page's state already in its saved form. */
      captured: CapturedSearch;
      page?: never;
      search?: never;
      settings?: never;
    }
) & {
  /** Names of the performers, studios and tags the search picks, when the page knows them. */
  entityNames?: string[];
  compact?: boolean;
};

/**
 * Saves the browse page as it is now. Shown only when the server stores saved
 * searches; the name defaults to a readable summary the person can change.
 */
const SaveSearchButton: React.FC<SaveSearchButtonProps> = ({
  page,
  search,
  settings,
  captured: given,
  entityNames = [],
  compact = false,
}) => {
  useAppLocale();
  const available = useSavedSearchesAvailable();
  const save = useSaveSearch();
  const [open, setOpen] = useState(false);
  const [name, setName] = useState('');
  if (!available) return null;

  const captured = given ?? captureSavedSearch(page, search, settings);
  const close = () => {
    setOpen(false);
    save.reset();
  };
  const trimmed = name.trim();
  const limit = collectionLimit(save.error, 'saved_search_limit_reached');

  return (
    <>
      <button
        type="button"
        onClick={() => {
          setName(defaultSavedSearchName(captured, entityNames));
          save.reset();
          setOpen(true);
        }}
        title={compact ? t`Save search` : undefined}
        className={browseActionClassName(compact)}
      >
        <BookmarkSquareIcon className="h-5 w-5" aria-hidden="true" />
        <span className={compact ? 'sr-only sm:not-sr-only' : undefined}>{t`Save search`}</span>
      </button>
      <ModalDialogShell
        native
        isOpen={open}
        title={t`Save search`}
        subtitle={t`Saved searches appear in My Collection.`}
        closeLabel={t`Close save search`}
        closeDisabled={save.isPending}
        onClose={close}
        maxWidthClass="max-w-lg"
      >
        <form
          className="px-4 py-5 sm:px-6"
          onSubmit={(event) => {
            event.preventDefault();
            if (!trimmed || save.isPending || save.isSuccess) return;
            save.mutate({ name: trimmed, captured });
          }}
        >
          <label className="block text-sm text-pearl-200">
            {t`Name`}
            <input
              value={name}
              onChange={(event) => setName(event.target.value)}
              disabled={save.isPending || save.isSuccess}
              maxLength={MAXIMUM_SAVED_SEARCH_NAME}
              autoFocus
              className="mt-2 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-100 focus-visible:ring-2 focus-visible:ring-crimson-400"
            />
          </label>
          {save.isError && (
            <p role="alert" className="mt-4 text-sm text-crimson-300">
              {limit !== undefined
                ? t`You already have ${limit} saved searches, the most an account can keep. Delete one in My Collection to save this one.`
                : t`The search could not be saved. Try again.`}
            </p>
          )}
          {save.isSuccess && (
            <p role="status" className="mt-4 text-sm text-emerald-300">
              {t`Search saved.`}{' '}
              <Link to="/collection" className="text-pearl-100 underline underline-offset-4">
                {t`Open My Collection`}
              </Link>
            </p>
          )}
          <div className="mt-5 flex justify-end gap-2">
            {save.isSuccess ? (
              <button
                type="button"
                onClick={close}
                className="min-h-[44px] rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500 focus-visible:ring-2 focus-visible:ring-crimson-300"
              >
                {t`Done`}
              </button>
            ) : (
              <button
                type="submit"
                disabled={!trimmed || save.isPending}
                className="min-h-[44px] rounded-md bg-crimson-600 px-4 text-sm font-medium text-pearl-50 hover:bg-crimson-500 focus-visible:ring-2 focus-visible:ring-crimson-300 disabled:opacity-50"
              >
                {save.isPending ? t`Saving…` : t`Save`}
              </button>
            )}
          </div>
        </form>
      </ModalDialogShell>
    </>
  );
};

export default SaveSearchButton;
