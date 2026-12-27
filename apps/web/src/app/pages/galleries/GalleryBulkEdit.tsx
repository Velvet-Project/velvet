import React from 'react';
import { t } from '@lingui/core/macro';

import {
  MAX_BULK_SELECTION,
  type CatalogCollection,
  type CatalogPage,
} from '../../../modules/browse/catalogCollection';

interface GalleryBulkEditProps {
  collection: Pick<
    CatalogCollection<CatalogPage>,
    'selection' | 'description' | 'setDescription' | 'saveSelection'
  >;
}

/** One description for every selected gallery. */
const GalleryBulkEdit: React.FC<GalleryBulkEditProps> = ({
  collection: { selection, description, setDescription, saveSelection },
}) => (
  <section
    className="mt-5 rounded-lg border border-noir-700 bg-noir-850 p-4"
    aria-label={t`Bulk gallery edit`}
  >
    <p className="text-sm font-medium text-pearl-100">{t`${selection.size} selected`}</p>
    {selection.size >= MAX_BULK_SELECTION && (
      <p role="status" className="mt-1 text-xs text-amber-200">
        {t`The server accepts at most 100 galleries in one bulk edit.`}
      </p>
    )}
    <div className="mt-3 flex flex-col gap-3 sm:flex-row">
      <label className="flex-1 text-sm text-pearl-400">
        {t`Description`}
        <input
          value={description}
          onChange={(event) => setDescription(event.target.value)}
          maxLength={4000}
          className="mt-1 min-h-[44px] w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-100"
        />
      </label>
      <button
        type="button"
        onClick={() => saveSelection.mutate()}
        disabled={saveSelection.isPending}
        className="min-h-[44px] self-end rounded-md bg-crimson-700 px-4 text-sm text-pearl-50 hover:bg-crimson-600 disabled:opacity-50"
      >
        {t`Save selected`}
      </button>
    </div>
    {saveSelection.isError && (
      <p role="alert" className="mt-3 text-sm text-crimson-300">
        {saveSelection.error.message}
      </p>
    )}
  </section>
);

export default GalleryBulkEdit;
