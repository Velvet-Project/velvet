import { QueryObserver, type QueryClient } from '@tanstack/react-query';
import { accountCurrent, type AccountToken } from '../user-data/accountState';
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
  const options = sceneResumeQuery(account, libraryId, sceneId);
  if (client.getQueryState(options.queryKey)) return;
  const observer = new QueryObserver(client, options);
  const query = observer.getCurrentQuery();
  const detach = observer.subscribe(() => {});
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
