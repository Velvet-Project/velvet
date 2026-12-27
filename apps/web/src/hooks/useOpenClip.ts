import {
  useCallback,
  useEffect,
  useLayoutEffect,
  useRef,
  useState,
  useSyncExternalStore,
} from 'react';
import { accountState, subscribeAccountState } from '../modules/user-data/accountState';

/**
 * The clip viewer opened from a list. While it is open the list keeps what it was built from,
 * `live` at that moment: watching a clip records a view, which would otherwise take the clip out
 * of the list and close the viewer. It closes, and the kept list goes, when the account changes
 * and when the history is cleared; the list's owner closes it when its `scope` changes.
 */
export function useOpenClip<L extends { history: readonly unknown[] }>(live: L) {
  const account = useSyncExternalStore(subscribeAccountState, accountState, accountState);
  const [open, setOpen] = useState<{ id: string; scope: string; account: number; list: L }>();
  // One open callback for every card, whatever the list does.
  const latest = useRef(live);
  useLayoutEffect(() => {
    latest.current = live;
  });
  const openClip = useCallback(
    (id: string, scope: string) => setOpen({ id, scope, account, list: latest.current }),
    [account]
  );
  const closeClip = useCallback(() => setOpen(undefined), []);
  const empty = live.history.length === 0;
  useEffect(closeClip, [account, closeClip]);
  // Only a history that becomes empty was cleared: a first clip can be opened with none.
  useEffect(() => {
    if (empty) closeClip();
  }, [empty, closeClip]);
  const kept =
    open?.account === account && !(empty && open.list.history.length > 0) ? open : undefined;
  return { clip: kept, list: kept?.list ?? live, openClip, closeClip };
}
