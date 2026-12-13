import { useEffect, useState } from 'react';
import type { ContentFilter } from '../../../types/filters';
import type { filterContent } from '../../../utils/contentCategory';

const unfiltered: typeof filterContent = (items) => items;

// Let server-filtered lists load immediately. Withhold local history until the
// browser has Core's Unicode rules, even when switching from All to a category.
export function useHomeContentFilter(category: ContentFilter) {
  const [matcher, setMatcher] = useState<typeof filterContent>();
  const [error, setError] = useState<Error>();
  const needed = category !== 'all';
  useEffect(() => {
    if (!needed || matcher) return;
    let active = true;
    void import('../../../utils/contentCategory').then(
      (module) => {
        if (active) setMatcher(() => module.filterContent);
      },
      (failure) => {
        if (active) setError(failure);
      }
    );
    return () => {
      active = false;
    };
  }, [needed, matcher]);
  if (needed && error) throw error;
  return needed ? matcher : unfiltered;
}
