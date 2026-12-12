import React from 'react';
import { useQuery } from '@tanstack/react-query';
import { Link, useNavigate, useSearch } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';

import { librariesQueryOptions } from '../../platform/velvet/librarySelection';

// The library Administration opens first (LibrarySourcesAdmin).
const PerformerReviewQueue = React.lazy(() => import('./admin/PerformerReviewQueue'));

const DEFAULT_LIBRARY_ID = '00000000-0000-4000-8000-000000000001';

/**
 * Administration → Performers → Review: the possible-same-performer review queue on
 * its own full-width page, for the library the address names (Administration's library by default).
 */
const AdminPerformerReview: React.FC = () => {
  const search = useSearch({ strict: false }) as { library?: unknown };
  const navigate = useNavigate();
  const libraries = useQuery(librariesQueryOptions());
  const requested = typeof search.library === 'string' ? search.library : '';
  const libraryId =
    (requested && libraries.data?.some((library) => library.id === requested) ? requested : '') ||
    (libraries.data?.find((library) => library.id === DEFAULT_LIBRARY_ID) ?? libraries.data?.[0])
      ?.id ||
    '';

  return (
    <div className="min-h-full bg-noir-950 px-4 pb-10 sm:px-6 lg:px-8">
      <header className="border-b border-noir-700 py-4">
        <Link
          to="/admin"
          className="inline-flex min-h-[44px] items-center text-sm text-pearl-400 underline-offset-4 hover:text-pearl-100 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          <span aria-hidden="true">← </span>
          {t`Administration`}
        </Link>
        <div className="flex flex-wrap items-end justify-between gap-3">
          <div className="min-w-0">
            <p className="text-sm text-pearl-500">{t`Performers`}</p>
            <h1 className="text-2xl font-semibold tracking-tight text-pearl-50">
              {t`Possible same performers`}
            </h1>
            <p className="mt-1 max-w-3xl text-sm text-pearl-500">
              {t`Performers that might be one person, where StashDB has not said so. Velvet follows StashDB: two StashDB performers are merged only when StashDB merges them.`}
            </p>
          </div>
          {(libraries.data?.length ?? 0) > 1 ? (
            <label className="flex items-center gap-2 text-sm text-pearl-300">
              {t`Library`}
              <select
                className="min-h-[44px] rounded-md border border-noir-600 bg-noir-900 px-3 text-sm text-pearl-200 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                value={libraryId}
                onChange={(event) =>
                  void navigate({
                    to: '/admin/performers/review',
                    search: { library: event.target.value },
                  })
                }
              >
                {libraries.data?.map((library) => (
                  <option key={library.id} value={library.id}>
                    {library.name}
                  </option>
                ))}
              </select>
            </label>
          ) : null}
        </div>
      </header>
      <div className="py-5">
        {libraries.isError ? (
          <p role="alert" className="text-sm text-crimson-300">
            {t`The libraries could not be loaded.`}
          </p>
        ) : libraryId ? (
          <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
            <PerformerReviewQueue key={libraryId} libraryId={libraryId} />
          </React.Suspense>
        ) : libraries.isPending ? (
          <p role="status" className="text-sm text-pearl-400">
            {t`Loading…`}
          </p>
        ) : (
          <p className="text-sm text-pearl-400">{t`Add a library in Administration first.`}</p>
        )}
      </div>
    </div>
  );
};

export default AdminPerformerReview;
