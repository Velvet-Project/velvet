import { useEffect } from 'react';
import { useLocation } from '@tanstack/react-router';

import { historyEntryOf, recordedHistoryEntry, resetHistoryEntriesForTest } from './backOrigin';

/**
 * The titles back links name: each page names its own history entry, so the page
 * after it can say "Back to <title>". Memory only, never storage or the document title, which
 * discreet mode keeps neutral. Loaded with the pages that show a back link, not the app shell.
 */

const titles = new Map<string, string>();
const listeners = new Set<() => void>();

/** Names a history entry (the page's own title) for the back link of the page after it. */
export const setHistoryEntryTitle = (key: string, title: string): void => {
  const trimmed = title.trim();
  if (!key || (titles.get(key) ?? '') === trimmed) return;
  if (trimmed) titles.set(key, trimmed);
  else titles.delete(key);
  listeners.forEach((listener) => listener());
};

export const subscribeBackOrigins = (listener: () => void): (() => void) => {
  listeners.add(listener);
  return () => listeners.delete(listener);
};

export interface BackOrigin {
  pathname: string;
  title?: string;
}

/** The entry before the one at index, when the app showed it. */
export const backOriginBefore = (index: number): BackOrigin | null => {
  const previous = index > 0 ? recordedHistoryEntry(index - 1) : undefined;
  if (!previous) return null;
  const title = titles.get(previous.key);
  return title ? { pathname: previous.pathname, title } : { pathname: previous.pathname };
};

/** Names the page now showing for the back link of the next page: a scene, film or entity name. */
export const useBackOriginTitle = (title: string | undefined): void => {
  // Only the entry key, so the page holding this renders for nothing else in the location.
  const key = useLocation({ select: (location) => historyEntryOf(location.state).key });
  useEffect(() => {
    if (key && title) setHistoryEntryTitle(key, title);
  }, [key, title]);
};

/** Clears every record and title, for tests. */
export const resetBackOriginsForTest = (): void => {
  resetHistoryEntriesForTest();
  titles.clear();
};
