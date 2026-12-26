import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';

import { librariesQueryOptions } from '../../../platform/velvet/librarySelection';

/** Stands in until the library is known: it loads, could not be loaded, or does not exist yet. */
export default function NoSelectedLibrary() {
  const libraries = useQuery(librariesQueryOptions());
  return (
    <p className="text-sm text-pearl-400">
      {libraries.isError
        ? t`The library could not be loaded.`
        : libraries.data?.length === 0
          ? t`Add a library in Administration first.`
          : t`Loading library…`}
    </p>
  );
}
