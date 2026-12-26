import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';

import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

const linkClass =
  'text-pearl-100 underline underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400';

/** Stands in until the library is known: it loads, could not be loaded, or does not exist yet. */
export default function NoSelectedLibrary() {
  const libraries = useQuery(librariesQueryOptions());
  if (libraries.isError)
    return (
      <div role="alert" className="text-sm text-crimson-300">
        {t`The library could not be loaded.`}{' '}
        <button
          type="button"
          disabled={libraries.isFetching}
          onClick={() => void libraries.refetch()}
          className={`min-h-[44px] disabled:opacity-50 ${linkClass}`}
        >
          {t`Try again`}
        </button>
      </div>
    );
  return (
    <p role="status" className="text-sm text-pearl-400">
      {libraries.data?.length === 0 ? (
        <>
          {t`Add a library in`}{' '}
          <a href="#libraries" className={linkClass}>
            {t`Library`}
          </a>
        </>
      ) : (
        t`Loading library…`
      )}
    </p>
  );
}
