import { useEffect, useRef, useState } from 'react';
import {
  exposureStorageKey,
  markRecommendationVisible,
  readRecommendationExposure,
} from '../user-data/recommendationExposure';
import { resolveAccountBucket, lastAccountDigest } from '../user-data/accountBuckets';
import { captureAccount } from '../user-data/accountState';
import { useSessionAuth } from '../../app/context/SessionAuthProvider';
import { accountSubject } from '../../platform/query/accountSubject';
export function useRecommendationExposure(enabled: boolean, revision: string) {
  const { user } = useSessionAuth();
  const subject = accountSubject(user);
  const ref = useRef<HTMLDivElement>(null);
  const [seen, setSeen] = useState<Record<string, number>>({});
  useEffect(() => {
    let alive = true;
    let cleanup = () => {};
    setSeen({});
    if (!enabled) return;
    // Exposure is tab-local. Only observe the bucket already verified for this tab.
    const token = captureAccount();
    if (!token.settled || token.subject !== subject) return;
    void resolveAccountBucket(token)
      .then(({ digest }) => {
        if (!alive || token.signal.aborted || digest !== lastAccountDigest()) return;
        const key = exposureStorageKey();
        setSeen(readRecommendationExposure(key));
        if (!ref.current || typeof IntersectionObserver === 'undefined') return;
        const root = ref.current;
        const timers = new Map<Element, ReturnType<typeof setTimeout>>();
        const registered = new WeakSet<Element>();
        const observer = new IntersectionObserver(
          (entries) => {
            for (const entry of entries) {
              const timer = timers.get(entry.target);
              if (timer) clearTimeout(timer);
              timers.delete(entry.target);
              if (
                !entry.isIntersecting ||
                entry.intersectionRatio < 0.5 ||
                document.visibilityState === 'hidden'
              )
                continue;
              timers.set(
                entry.target,
                setTimeout(() => {
                  const element = entry.target as HTMLElement;
                  if (
                    alive &&
                    !token.signal.aborted &&
                    element.isConnected &&
                    document.visibilityState !== 'hidden' &&
                    element.dataset.sceneId &&
                    element.dataset.libraryId
                  )
                    markRecommendationVisible(
                      element.dataset.libraryId,
                      element.dataset.sceneId,
                      key
                    );
                  timers.delete(entry.target);
                }, 1000)
              );
            }
          },
          { threshold: [0, 0.5] }
        );
        const observe = () =>
          root.querySelectorAll('[data-recommendation-card]').forEach((element) => {
            if (!registered.has(element)) {
              registered.add(element);
              observer.observe(element);
            }
          });
        observe();
        const mutation = new MutationObserver(observe);
        mutation.observe(root, { childList: true, subtree: true });
        cleanup = () => {
          observer.disconnect();
          mutation.disconnect();
          timers.forEach(clearTimeout);
        };
      })
      .catch(() => undefined);
    return () => {
      alive = false;
      cleanup();
    };
  }, [enabled, subject, revision]);
  return { ref, seen };
}
