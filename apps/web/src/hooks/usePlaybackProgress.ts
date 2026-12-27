import { useEffect } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSessionAuth } from '../app/context/SessionAuthProvider';
import {
  continueWatchingQueryOptions,
  HOME_CONTINUE_LIMIT,
  type ContinueWatchingProgress,
} from '../platform/query/continueWatchingQueryOptions';
import {
  clearPlaybackProgressCache,
  mergePlaybackProgressItems,
  reportPlaybackStarted,
  reportPlaybackStopped,
  savePlaybackProgress,
} from '../modules/playback/playbackProgressReporting';
import { isJellyfinSessionMode } from '../modules/jellyfin/jellyfinSession';
import { isUserDataUnavailableForPrincipal } from '../modules/user-data/userDataAvailability';
import { hasAdminAccess } from '../platform/admin/access';
import { currentAccountKey, useAccountKey } from '../platform/query/accountQueries';

const EMPTY_PLAYBACK_PROGRESS: ContinueWatchingProgress[] = [];

export type { PlaybackProgress } from './playbackProgressStore';
export {
  clearPlaybackProgressCache as clearProgressCache,
  reportPlaybackStarted,
  reportPlaybackStopped,
  savePlaybackProgress,
};

export function useContinueWatching(): {
  scenes: ContinueWatchingProgress[];
  isLoading: boolean;
  /** The server holds no Continue/Favorites for this sign-in (not just an empty rail). */
  userDataUnavailable: boolean;
  isAdmin: boolean;
  refresh: () => Promise<void>;
} {
  // TV mode (the in-app Jellyfin sign-in) reads Continue like every other Web session: from Core
  // for a signed-in browser, and without a browser session from the progress its playback saved
  // in this browser, as card progress does. The query picks Core or this browser.
  const { isAuthenticated: hasAuth, user, isLoading: authLoading } = useSessionAuth();
  const railShown = hasAuth || isJellyfinSessionMode();
  const account = useAccountKey();
  const continueWatchingQuery = useQuery({
    ...continueWatchingQueryOptions({ source: 'core' }, account),
    enabled: railShown && !authLoading,
  });
  const unavailable = hasAuth && isUserDataUnavailableForPrincipal(continueWatchingQuery.error);
  const scenes =
    railShown && !authLoading && !unavailable
      ? continueWatchingQuery.data || EMPTY_PLAYBACK_PROGRESS
      : EMPTY_PLAYBACK_PROGRESS;

  useEffect(() => {
    if (currentAccountKey() === account && scenes.length > 0)
      mergePlaybackProgressItems(scenes.slice(0, HOME_CONTINUE_LIMIT));
  }, [account, scenes]);

  const refresh = async () => {
    const result = await continueWatchingQuery.refetch();
    if (currentAccountKey() === account && result.data)
      mergePlaybackProgressItems(result.data.slice(0, HOME_CONTINUE_LIMIT));
  };

  return {
    scenes,
    isLoading: railShown && (authLoading || continueWatchingQuery.isLoading),
    userDataUnavailable: unavailable,
    isAdmin: hasAdminAccess(user),
    refresh,
  };
}
