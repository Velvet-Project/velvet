import React, { useCallback } from 'react';
import { t } from '@lingui/core/macro';

import { useInfiniteScroll } from '../../../hooks/useInfiniteScroll';

interface SearchLoadMoreProps {
  loading: boolean;
  onLoadMore: () => Promise<unknown>;
}

/** Loads the next page when the end of the results scrolls into view; the button is the fallback. */
const SearchLoadMore: React.FC<SearchLoadMoreProps> = ({ loading, onLoadMore }) => {
  const loadMore = useCallback(async () => {
    await onLoadMore();
  }, [onLoadMore]);
  const { sentinelRef } = useInfiniteScroll({ loading, hasMore: true, onLoadMore: loadMore });
  return (
    <div className="mt-6 flex flex-col items-center gap-2">
      <div ref={sentinelRef} aria-hidden="true" className="h-px w-full" />
      <button
        type="button"
        onClick={() => void onLoadMore()}
        disabled={loading}
        className="min-h-[44px] rounded-md border border-noir-600 px-5 text-sm text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
      >
        {loading ? t`Loading…` : t`Load more`}
      </button>
    </div>
  );
};

export default SearchLoadMore;
