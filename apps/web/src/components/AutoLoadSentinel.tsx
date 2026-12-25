import React, { useCallback } from 'react';

import { useInfiniteScroll } from '../hooks/useInfiniteScroll';

export interface AutoLoadSentinelProps {
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  /** A page failed: stop loading on scroll; the button still loads. */
  paused?: boolean;
  onLoadMore: () => Promise<{ isError: boolean } | void>;
}

/**
 * Loads the next page about one screen before the end of a list comes into view. Pages load it
 * lazily next to their own Load more button, which works before it arrives and stays for
 * keyboards and browsers where the observer cannot fire.
 */
const AutoLoadSentinel: React.FC<AutoLoadSentinelProps> = ({
  hasNextPage,
  isFetchingNextPage,
  paused = false,
  onLoadMore,
}) => {
  const loadMore = useCallback(async () => {
    if (hasNextPage && !isFetchingNextPage) return onLoadMore();
  }, [hasNextPage, isFetchingNextPage, onLoadMore]);
  const { sentinelRef } = useInfiniteScroll({
    loading: isFetchingNextPage,
    hasMore: hasNextPage && !paused,
    onLoadMore: loadMore,
  });
  return <div ref={sentinelRef} aria-hidden="true" data-auto-load-sentinel className="h-px" />;
};

export default AutoLoadSentinel;
