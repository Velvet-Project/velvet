import { QueryObserver, type QueryClient } from '@tanstack/react-query';
import { accountCurrent, type AccountToken } from '../user-data/accountState';
import { playbackProgressStore } from './playbackProgressReporting';
import { sceneResumeQuery } from './scenePlayback';

/** Keep a fast response alive only until the player takes over. A normal
 * prefetch would be collected immediately, or retain stale progress on reopen. */
export function primeSceneResume(
  client: QueryClient,
  account: AccountToken,
  libraryId: string,
  sceneId: string
) {
  if (!account.settled || account.signal.aborted || !accountCurrent(account)) return;
  // On a quick reopen the last progress write can still be in flight.
  // Let the player read after navigation instead of keeping an older answer.
  const progress = playbackProgressStore.getSceneProgress(sceneId);
  if (progress && Date.now() / 1000 - progress.updatedAt < 10) return;
  const options = sceneResumeQuery(account, libraryId, sceneId);
  if (client.getQueryState(options.queryKey)) return;
  const observer = new QueryObserver(client, options);
  const query = observer.getCurrentQuery();
  const detach = observer.subscribe(({ data }) => {
    // A failed speculative read must not become the player's saved position.
    if (data?.kind === 'unknown') {
      release();
      if (!query.getObserversCount()) client.getQueryCache().remove(query);
    }
  });
  const unwatch = client.getQueryCache().subscribe((event) => {
    if (event.query === query && (event.type === 'observerAdded' || event.type === 'removed'))
      release();
  });
  const timer = setTimeout(release, 3000);
  account.signal.addEventListener('abort', release, { once: true });
  function release() {
    clearTimeout(timer);
    account.signal.removeEventListener('abort', release);
    unwatch();
    detach();
  }
}
