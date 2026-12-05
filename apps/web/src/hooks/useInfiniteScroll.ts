import { useRef, useState, useEffect, useCallback } from 'react';

interface UseInfiniteScrollOptions {
  loading: boolean;
  hasMore: boolean;
  cooldownMs?: number;
  rootMargin?: string;
  root?: Element | null;
  onLoadMore: () => Promise<void>;
}

/**
 * Shared IntersectionObserver + cooldown hook for infinite scroll.
 * Uses a callback ref so the observer is created when the sentinel mounts,
 * and refs for volatile state so the observer stays stable across re-renders.
 */
export function useInfiniteScroll({
  loading,
  hasMore,
  cooldownMs = 800,
  rootMargin = '200px 0px',
  root = null,
  onLoadMore,
}: UseInfiniteScrollOptions) {
  // Callback ref: triggers effect when the sentinel mounts/unmounts.
  const [sentinelEl, setSentinelEl] = useState<HTMLDivElement | null>(null);
  const sentinelRef = useCallback((node: HTMLDivElement | null) => {
    setSentinelEl(node);
  }, []);

  const [isAutoLoading, setIsAutoLoading] = useState(false);
  const loadCooldownRef = useRef(false);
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

    const tryLoad = async () => {
      if (
        !active ||
        loadingRef.current ||
        !hasMoreRef.current ||
        isAutoLoadingRef.current ||
        loadCooldownRef.current
      ) {
        return;
      }

      isAutoLoadingRef.current = true;
      setIsAutoLoading(true);
      loadCooldownRef.current = true;
      const cycle = ++cycleRef.current;

      try {
        await onLoadMoreRef.current();
      } catch {
        // Failed loads use the same bounded cooldown before another attempt.
      } finally {
        if (active && cycle === cycleRef.current) {
          isAutoLoadingRef.current = false;
          setIsAutoLoading(false);
          cooldownTimerRef.current = setTimeout(() => {
            if (!active || cycle !== cycleRef.current) return;
            cooldownTimerRef.current = null;
            loadCooldownRef.current = false;
            reobserve();
          }, cooldownMs);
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
