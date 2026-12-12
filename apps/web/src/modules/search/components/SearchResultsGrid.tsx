import React from 'react';
import type {CatalogDiscoveryResult} from '../../../platform/velvet/catalogDiscoverySdk';
import SearchResultCard from './SearchResultCard';

const SearchResultsGrid = React.memo(function SearchResultsGrid({
  items,
  libraryId,
}: {
  items: CatalogDiscoveryResult[];
  libraryId: string;
}) {
  if (!items.length) return null;
  return (
    <ul className="mt-6 grid grid-cols-2 gap-3 sm:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5">
      {items.map((item) => (
        <li key={`${item.kind}:${item.id}`}>
          <SearchResultCard item={item} libraryId={libraryId} />
        </li>
      ))}
    </ul>
  );
});

export default SearchResultsGrid;
