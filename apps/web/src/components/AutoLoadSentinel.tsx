import React, { useCallback } from 'react';

import { useAppScrollSurface } from '../app/context/AppScrollSurfaceContext';
import { useInfiniteScroll } from '../hooks/useInfiniteScroll';

export interface AutoLoadSentinelProps {
  hasNextPage: boolean;
  isFetchingNextPage: boolean;
  /** A page failed: stop loading on scroll; the button still loads. */
  paused?: boolean;
  onLoadMore: () => Promise<unknown>;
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
  // The app scrolls inside <main>; a margin on the viewport would be clipped by it.
  const root = useAppScrollSurface();
  const loadMore = useCallback(async () => {
    if (hasNextPage && !isFetchingNextPage) await onLoadMore();
  }, [hasNextPage, isFetchingNextPage, onLoadMore]);
  const { sentinelRef } = useInfiniteScroll({
    loading: isFetchingNextPage,
    hasMore: hasNextPage && !paused,
    root,
    rootMargin: '100% 0px',
    onLoadMore: loadMore,
  });
  return <div ref={sentinelRef} aria-hidden="true" data-auto-load-sentinel className="h-px" />;
};

export default AutoLoadSentinel;
