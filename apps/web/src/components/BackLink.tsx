import React, { useMemo, useSyncExternalStore } from 'react';
import { Link, useLocation, useRouter } from '@tanstack/react-router';
import { ArrowLeftIcon } from '@heroicons/react/24/outline';

import { historyEntryOf } from '../platform/router/backOrigin';
import { backOriginBefore, subscribeBackOrigins } from '../platform/router/backOriginTitles';
import { backOriginLabel } from '../platform/router/backOriginLabel';

type FallbackTo = '/performers' | '/studios' | '/scenes' | '/films';

interface BackLinkProps {
  /** Where the link goes, and what it says, when the person arrived here directly. */
  fallbackTo: FallbackTo;
  /** The library the fallback list opens on. */
  fallbackLibrary?: string;
  fallbackLabel: string;
  className?: string;
  showIcon?: boolean;
}

/**
 * The page's back link. When the person came here from another page of the app, it names that
 * page and goes back in history, so the page returns as they left it: its list position and
 * scroll, its filters and its tab. When they arrived directly (a fresh load, a pasted link, a new
 * tab), it goes to the fallback list page. Middle-click and "open in new tab" use the fallback.
 */
const BackLink: React.FC<BackLinkProps> = ({
  fallbackTo,
  fallbackLibrary,
  fallbackLabel,
  className,
  showIcon = true,
}) => {
  const router = useRouter();
  // Only the history index: a search or hash change on the same entry renders nothing here.
  const index = useLocation({ select: (location) => historyEntryOf(location.state).index });
  const search = useMemo(
    () => (fallbackLibrary ? { library: fallbackLibrary } : undefined),
    [fallbackLibrary]
  );
  const origin = useSyncExternalStore(
    subscribeBackOrigins,
    () => {
      const found = backOriginBefore(index);
      return found ? `${found.pathname}\u0000${found.title ?? ''}` : '';
    },
    () => ''
  );
  const [pathname, title] = origin ? origin.split('\u0000') : ['', ''];
  const label = origin
    ? backOriginLabel(title ? { pathname, title } : { pathname })
    : fallbackLabel;
  return (
    <Link
      to={fallbackTo}
      search={search}
      onClick={(event) => {
        if (!origin || event.defaultPrevented || event.button !== 0) return;
        if (event.metaKey || event.ctrlKey || event.shiftKey || event.altKey) return;
        event.preventDefault();
        router.history.back();
      }}
      className={className}
    >
      {showIcon && <ArrowLeftIcon className="rtl:-scale-x-100 h-4 w-4" aria-hidden="true" />}
      {label}
    </Link>
  );
};

// Memoized with primitive props: the pages that hold it re-render as each of their reads answers,
// and the link and its origin change only with history.
export default React.memo(BackLink);
