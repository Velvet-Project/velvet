import { useCallback, useEffect, useState } from 'react';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import {
  FEEDBACK_UPDATED,
  readRecommendationFeedback,
  updateRecommendationFeedback,
  type RecommendationFeedbackCommand,
} from '../user-data/recommendationFeedback';
import { useSettings } from '../../app/context/SettingsProvider';
import { useSessionAuth } from '../../app/context/SessionAuthProvider';
import {
  currentAccountKey,
  readAccountQuery,
  useAccountKey,
} from '../../platform/query/accountQueries';
import { queryKeys } from '../../platform/query/keys';

const EMPTY: Awaited<ReturnType<typeof readRecommendationFeedback>> = [];

export function useRecommendationFeedback() {
  const { recommendationMode } = useSettings();
  const { isLoading } = useSessionAuth();
  const account = useAccountKey();
  const client = useQueryClient();
  const key = queryKeys.recommendationFeedback(account);
  const enabled = recommendationMode !== 'off' && !isLoading;
  const query = useQuery({
    queryKey: key,
    queryFn: () => readAccountQuery(account, readRecommendationFeedback),
    enabled,
    staleTime: 30_000,
    retry: false,
  });
  const [undo, setUndo] = useState<RecommendationFeedbackCommand | null>(null);
  const [failure, setFailure] = useState(false);
  useEffect(() => {
    setUndo(null);
    setFailure(false);
  }, [account, enabled]);
  useEffect(() => {
    const update = () => {
      void client.invalidateQueries({ queryKey: queryKeys.recommendationFeedback(account) });
    };
    window.addEventListener(FEEDBACK_UPDATED, update);
    window.addEventListener('storage', update);
    return () => {
      window.removeEventListener(FEEDBACK_UPDATED, update);
      window.removeEventListener('storage', update);
    };
  }, [account, client]);
  const update = useCallback(
    async (command: RecommendationFeedbackCommand) => {
      if (!enabled || currentAccountKey() !== account) return;
      const previous = query.data?.find(
        (row) =>
          row.kind === command.kind && row.id === command.id && row.libraryId === command.libraryId
      );
      try {
        const next = await updateRecommendationFeedback(command);
        if (currentAccountKey() !== account) return;
        client.setQueryData(queryKeys.recommendationFeedback(account), next);
        setUndo(
          command.action === 'reset' || command.action === 'remove'
            ? null
            : previous
              ? {
                  action: previous.action,
                  kind: previous.kind,
                  id: previous.id,
                  libraryId: previous.libraryId,
                }
              : { ...command, action: 'remove' }
        );
        setFailure(false);
      } catch {
        if (currentAccountKey() === account) setFailure(true);
      }
    },
    [account, client, enabled, query.data]
  );
  return {
    pending: enabled && query.isLoading,
    items: enabled ? (query.data ?? EMPTY) : EMPTY,
    update,
    undo: undo ? () => update(undo) : null,
    error: failure,
    enabled,
    canChoose: enabled && query.isSuccess && !failure,
  };
}
