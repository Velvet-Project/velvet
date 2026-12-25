import { useRef, useState, useEffect, useCallback } from 'react';

import { useAppScrollSurface } from '../app/context/AppScrollSurfaceContext';

// The gateway allows a client 300 browse requests a minute (server/api-admission.js), shared by
// every list, and Home can send two per page. Ten pages at once, then one per 600 ms, is at most
// about 110 pages or 220 requests a minute, which leaves room for the page's other requests.
const PAGE_BURST = 10;
const PAGE_INTERVAL_MS = 600;
// When the burst is whole again; each page start moves it one interval later.
let burstFullAt = 0;

/** Milliseconds until the next page may start. */
const pageWait = () => burstFullAt - (PAGE_BURST - 1) * PAGE_INTERVAL_MS - performance.now();
const countPageStart = () => {
  burstFullAt = Math.max(burstFullAt, performance.now()) + PAGE_INTERVAL_MS;
};

/** Forgets the pages loaded so far (tests). */
export const resetPagePace = () => {
  burstFullAt = 0;
};

interface UseInfiniteScrollOptions {
  loading: boolean;
  hasMore: boolean;
  cooldownMs?: number;
  rootMargin?: string;
  root?: Element | null;
  /** Rejects, or resolves with `isError` as TanStack Query does, when the page failed. */
  onLoadMore: () => Promise<{ isError: boolean } | void>;
}

/**
 * Shared IntersectionObserver hook for infinite scroll. Loads one page at a time, about a screen
 * ahead. The next page follows at once if the last one made the list longer; after a failed or
 * empty page it waits `cooldownMs`, so neither turns into a stream of requests. A long run of pages
 * is paced to stay within the gateway's request budget.
 * Uses a callback ref so the observer is created when the sentinel mounts,
 * and refs for volatile state so the observer stays stable across re-renders.
 */
export function useInfiniteScroll({
  loading,
  hasMore,
  cooldownMs = 800,
  rootMargin = '100% 0px',
  root: givenRoot,
  onLoadMore,
}: UseInfiniteScrollOptions) {
  // The app scrolls inside <main>, which would clip a margin on the viewport.
  const surface = useAppScrollSurface();
  const root = givenRoot === undefined ? surface : givenRoot;
  // Callback ref: triggers effect when the sentinel mounts/unmounts.
  const [sentinelEl, setSentinelEl] = useState<HTMLDivElement | null>(null);
  const sentinelRef = useCallback((node: HTMLDivElement | null) => {
    setSentinelEl(node);
  }, []);

  const [isAutoLoading, setIsAutoLoading] = useState(false);
  const loadCooldownRef = useRef(false);
  // Where the list ended when the last load started; Infinity once that load failed.
  const listEndRef = useRef(0);
  const cycleRef = useRef(0);
  const cooldownTimerRef = useRef<ReturnType<typeof setTimeout> | null>(null);

  const retireCycle = useCallback(() => {
    cycleRef.current += 1;
    if (cooldownTimerRef.current !== null) clearTimeout(cooldownTimerRef.current);
    cooldownTimerRef.current = null;
    isAutoLoadingRef.current = false;
    loadCooldownRef.current = false;
  }, []);

  // Keep volatile state in refs so the observer callback always sees current
  // values without needing to disconnect/reconnect on every state change.
  const onLoadMoreRef = useRef(onLoadMore);
  const loadingRef = useRef(loading);
  const hasMoreRef = useRef(hasMore);
  const isAutoLoadingRef = useRef(false);
  const observerRef = useRef<IntersectionObserver | null>(null);

  useEffect(() => {
    onLoadMoreRef.current = onLoadMore;
  }, [onLoadMore]);
  useEffect(() => {
    hasMoreRef.current = hasMore;
  }, [hasMore]);

  /** Re-observe the sentinel so the observer fires a fresh intersection check. */
  const reobserve = useCallback(() => {
    const obs = observerRef.current;
    if (sentinelEl && obs) {
      obs.unobserve(sentinelEl);
      obs.observe(sentinelEl);
    }
  }, [sentinelEl]);

  // When loading transitions true → false, re-check sentinel visibility
  useEffect(() => {
    const wasLoading = loadingRef.current;
    loadingRef.current = loading;
    if (wasLoading && !loading) reobserve();
  }, [loading, reobserve]);

  // Create / recreate the observer when the sentinel element or rootMargin changes.
  useEffect(() => {
    // Without an observer the page's own button loads more.
    if (!sentinelEl || typeof IntersectionObserver === 'undefined') return;
    setIsAutoLoading(false);
    let active = true;

    const listEnd = () =>
      sentinelEl.getBoundingClientRect().top + (root ? root.scrollTop : window.scrollY);

    const tryLoad = async () => {
      if (!active || loadingRef.current || !hasMoreRef.current || isAutoLoadingRef.current) {
        return;
      }
      const end = listEnd();
      if (loadCooldownRef.current && end <= listEndRef.current) return;

      if (cooldownTimerRef.current !== null) clearTimeout(cooldownTimerRef.current);
      cooldownTimerRef.current = null;
      const wait = pageWait();
      if (wait > 0) {
        loadCooldownRef.current = false;
        cooldownTimerRef.current = setTimeout(() => {
          cooldownTimerRef.current = null;
          reobserve();
        }, wait);
        return;
      }
      countPageStart();
      listEndRef.current = end;
      isAutoLoadingRef.current = true;
      setIsAutoLoading(true);
      loadCooldownRef.current = true;
      const cycle = ++cycleRef.current;

      let failed = false;
      try {
        failed = (await onLoadMoreRef.current())?.isError ?? false;
      } catch {
        failed = true;
      } finally {
        if (active && cycle === cycleRef.current) {
          if (failed) listEndRef.current = Infinity;
          isAutoLoadingRef.current = false;
          setIsAutoLoading(false);
          cooldownTimerRef.current = setTimeout(() => {
            if (!active || cycle !== cycleRef.current) return;
            cooldownTimerRef.current = null;
            loadCooldownRef.current = false;
            reobserve();
          }, cooldownMs);
          if (!failed) reobserve();
        }
      }
    };

    const observer = new IntersectionObserver(
      (entries) => {
        entries.forEach((entry) => {
          if (entry.isIntersecting) {
            void tryLoad();
          }
        });
      },
      { root, rootMargin }
    );

    observerRef.current = observer;
    observer.observe(sentinelEl);
    return () => {
      active = false;
      retireCycle();
      observer.disconnect();
      observerRef.current = null;
    };
  }, [sentinelEl, root, rootMargin, cooldownMs, reobserve, retireCycle]);

  const reset = useCallback(() => {
    retireCycle();
    setIsAutoLoading(false);
  }, [retireCycle]);

  return { sentinelRef, isAutoLoading, reset };
}
