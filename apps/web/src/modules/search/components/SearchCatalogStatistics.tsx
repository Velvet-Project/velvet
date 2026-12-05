import React from 'react';
import { t } from '@lingui/core/macro';
import { useQuery } from '@tanstack/react-query';

import { queryKeys } from '../../../platform/query/keys';
import { getVelvetCatalogStatistics } from '../../../platform/velvet/catalogDiscoverySdk';

/** The library's logical and physical totals, for administrators. */
const SearchCatalogStatistics: React.FC<{ libraryId: string }> = ({ libraryId }) => {
  const statistics = useQuery({
    queryKey: queryKeys.catalogStatistics(libraryId),
    queryFn: ({ signal }) => getVelvetCatalogStatistics(libraryId, signal),
    enabled: Boolean(libraryId),
  });
  if (statistics.isError) {
    return (
      <p role="alert" className="mt-5 text-sm text-crimson-300">
        {t`Catalog statistics are temporarily unavailable.`}
      </p>
    );
  }
  if (!statistics.data) return null;
  return (
    <aside className="mt-5 border-y border-noir-700 py-3 text-xs text-pearl-500">
      {t`${statistics.data.scenes} scenes · ${statistics.data.editions} editions · ${statistics.data.renditions} renditions · ${statistics.data.blobs} unique blobs · ${statistics.data.availableLocations} available locations`}
    </aside>
  );
};

export default SearchCatalogStatistics;
