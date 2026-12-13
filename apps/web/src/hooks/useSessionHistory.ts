import { useCallback, useEffect, useMemo, useState, useSyncExternalStore } from 'react';
import { accountState, subscribeAccountState } from '../modules/user-data/accountState';
import {
  readViewingHistory,
  VIEWING_HISTORY_UPDATED_EVENT,
  viewingHistoryStoredOnCore,
  type ViewingHistory,
} from '../modules/user-data/viewingHistory';

const sameHistory = (a: ViewingHistory[], b: ViewingHistory[]): boolean =>
  JSON.stringify(a) === JSON.stringify(b);

const EMPTY_HISTORY: ViewingHistory[] = [];

const readHistory = (includeUnavailable: boolean) => ({
  account: accountState(),
  history: readViewingHistory(includeUnavailable),
  storedOnCore: viewingHistoryStoredOnCore(),
});

// Viewing history and its storage source for the current session.
export const useSessionHistory = (includeUnavailable = false, enabled = true) => {
  const account = useSyncExternalStore(subscribeAccountState, accountState, accountState);
  const [snapshot, setSnapshot] = useState(() =>
    enabled ? readHistory(includeUnavailable) : null
  );
  const [refreshCount, setRefreshCount] = useState(0);

  useEffect(() => {
    if (!enabled) {
      setSnapshot(null);
      return;
    }
    const syncViewingHistory = () => {
      const next = readHistory(includeUnavailable);
      setSnapshot((prev) =>
        prev?.account === next.account &&
        prev.storedOnCore === next.storedOnCore &&
        sameHistory(prev.history, next.history)
          ? prev
          : next
      );
    };

    syncViewingHistory();
    window.addEventListener('storage', syncViewingHistory);
    window.addEventListener(VIEWING_HISTORY_UPDATED_EVENT, syncViewingHistory);
    window.addEventListener('userPreferencesChanged', syncViewingHistory);

    return () => {
      window.removeEventListener('storage', syncViewingHistory);
      window.removeEventListener(VIEWING_HISTORY_UPDATED_EVENT, syncViewingHistory);
      window.removeEventListener('userPreferencesChanged', syncViewingHistory);
    };
  }, [account, includeUnavailable, enabled]);

  const refreshHistory = useCallback(async () => {
    setSnapshot(readHistory(includeUnavailable));
    setRefreshCount((count) => count + 1);
  }, [includeUnavailable]);

  // Account changes can render before the effect has read the new account's history.
  const history = enabled && snapshot?.account === account ? snapshot.history : EMPTY_HISTORY;
  const historyStoredOnCore = enabled && snapshot?.account === account && snapshot.storedOnCore;
  return useMemo(
    () => ({ history, historyStoredOnCore, refreshHistory, refreshCount }),
    [history, historyStoredOnCore, refreshCount, refreshHistory]
  );
};
