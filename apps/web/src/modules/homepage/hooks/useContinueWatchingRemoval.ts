import { useRef, useState } from 'react';

import { useAccountKey } from '../../../platform/query/accountQueries';
import { queryClient } from '../../../platform/query/client';
import type { ContinueWatchingProgress } from '../../../platform/query/continueWatchingQueryOptions';
import { queryKeys } from '../../../platform/query/keys';
import {
  hideContinueItem,
  putSceneResume,
  type ResumeInput,
} from '../../../platform/velvet/accountStateSdk';
import { accountCurrent, captureAccount, type AccountToken } from '../../user-data/accountState';
import {
  accountBoundRequest,
  heldClearGeneration,
  UserDataClearedError,
} from '../../user-data/clearGenerations';

interface Removal {
  account: AccountToken;
  sceneId: string;
  libraryId: string;
  resume: ResumeInput;
  generation: number;
}

export function useContinueWatchingRemoval() {
  const { epoch } = useAccountKey();
  const active = useRef<number | null>(null);
  const [pendingEpoch, setPendingEpoch] = useState<number | null>(null);
  const [lastRemoval, setLastRemoval] = useState<Removal | null>(null);
  const [failure, setFailure] = useState<{ epoch: number; action: 'remove' | 'undo' } | null>(null);

  const begin = (account: AccountToken) => {
    if (
      !account.subject ||
      !account.settled ||
      !accountCurrent(account) ||
      active.current === account.epoch
    )
      return false;
    active.current = account.epoch;
    setPendingEpoch(account.epoch);
    setFailure(null);
    return true;
  };

  const finish = async (account: AccountToken) => {
    if (accountCurrent(account)) {
      await queryClient.invalidateQueries({
        queryKey: queryKeys.continueWatchingForSource('core'),
      });
    }
    if (active.current === account.epoch) {
      active.current = null;
      setPendingEpoch(null);
    }
  };

  const remove = async (sceneId: string, libraryId: string) => {
    const account = captureAccount();
    if (!begin(account)) return;
    const key = queryKeys.continueWatching('core', undefined, account);
    const query = { queryKey: key, exact: true };
    let previous: ContinueWatchingProgress[] | undefined;
    let optimistic: ContinueWatchingProgress[] | undefined;
    try {
      await queryClient.cancelQueries(query);
      if (!accountCurrent(account)) return;
      previous = queryClient.getQueryData<ContinueWatchingProgress[]>(key);
      const item = previous?.find(
        (entry) => entry.sceneId === sceneId && entry.scene?.libraryId === libraryId
      );
      if (!previous || !item) return;
      const resume = {
        positionMs: Math.round(item.positionSeconds * 1000),
        durationMs: Math.round(item.durationSeconds * 1000),
      };
      optimistic = queryClient.setQueryData<ContinueWatchingProgress[]>(
        key,
        previous.filter((entry) => entry !== item)
      );
      const generation = await hideContinueItem(libraryId, sceneId, accountBoundRequest(account));
      if (accountCurrent(account))
        setLastRemoval({ account, sceneId, libraryId, resume, generation });
    } catch {
      if (!accountCurrent(account)) return;
      if (optimistic && queryClient.getQueryData(key) === optimistic)
        queryClient.setQueryData(key, previous);
      setFailure({ epoch: account.epoch, action: 'remove' });
    } finally {
      await finish(account);
    }
  };

  const undo = async () => {
    if (!lastRemoval || !begin(lastRemoval.account)) return;
    const { account, sceneId, libraryId, resume, generation } = lastRemoval;
    const bound = accountBoundRequest(account);
    // Undo stays offered after a failure that a retry could fix.
    let settled = false;
    try {
      const result = await putSceneResume(libraryId, sceneId, resume, {
        ...bound,
        ensureCurrent: () => {
          bound.ensureCurrent();
          // Undo belongs to the original hide and must not bring a cleared position back.
          if (heldClearGeneration(account.subject, 'resume') !== generation)
            throw new UserDataClearedError('resume');
        },
      });
      settled = result !== 'unavailable';
      if (result !== 'saved' && accountCurrent(account))
        setFailure({ epoch: account.epoch, action: 'undo' });
    } catch (error) {
      settled = error instanceof UserDataClearedError;
      if (accountCurrent(account)) setFailure({ epoch: account.epoch, action: 'undo' });
    } finally {
      if (settled && accountCurrent(account)) setLastRemoval(null);
      await finish(account);
    }
  };

  return {
    remove,
    undo,
    pending: pendingEpoch === epoch,
    canUndo: lastRemoval?.account.epoch === epoch,
    error: failure?.epoch === epoch ? failure.action : null,
  };
}
