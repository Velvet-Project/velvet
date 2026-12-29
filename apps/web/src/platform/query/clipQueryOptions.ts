import { useCallback } from 'react';
import {
  queryOptions,
  useMutation,
  useQuery,
  useQueryClient,
  type MutateOptions,
} from '@tanstack/react-query';

import {
  deleteClip,
  listClips,
  newClipId,
  putClip,
  type Clip,
  type ClipInput,
} from '../velvet/clipsSdk';
import { captureAccount, type AccountToken } from '../../modules/user-data/accountState';
import {
  accountListKey,
  readingFor,
  useAccountKey,
  useAccountQueries,
  watchAccountQueries,
  type AccountKey,
} from './accountQueries';
import { queryClient } from './client';
import { queryKeys } from './keys';
import { useClipsAvailable } from './clipAvailability';

// Saved clips belong to one signed-in account: the list is keyed by the account and
// its epoch (see accountQueries), and every change is made for the account the person acted as.
watchAccountQueries(queryClient, queryKeys.clipsRoot());

export { clipsAvailableQueryOptions, useClipsAvailable } from './clipAvailability';

/** `account`'s clips, newest first. */
export const clipsQueryOptions = (account: AccountKey) =>
  queryOptions({
    queryKey: accountListKey(queryKeys.clipsRoot(), account),
    retry: false,
    queryFn: readingFor(account, async (token) =>
      (await listClips(token)).sort(
        (left, right) =>
          right.createdAt.localeCompare(left.createdAt) || left.id.localeCompare(right.id)
      )
    ),
  });

/**
 * The signed-in account's clips, read once the server is known to store them. `select` narrows
 * them (one scene's own clips).
 */
export const useAccountClips = (select?: (clips: Clip[]) => Clip[]) => {
  const available = useClipsAvailable();
  const account = useAccountKey();
  useAccountQueries(queryKeys.clipsRoot());
  const query = useQuery({
    ...clipsQueryOptions(account),
    enabled: available && account.subject !== null,
    select,
  });
  return { available, query };
};

/**
 * One scene's own clips, in the order of the person's list. Core answers every clip under the
 * scene it now reads as, so a clip saved before a scene identity merge is listed on the surviving
 * scene.
 */
export const useSceneClips = (sceneId: string) => {
  const select = useCallback(
    (clips: Clip[]) => clips.filter((clip) => clip.sceneId === sceneId),
    [sceneId]
  );
  const { available, query } = useAccountClips(select);
  return { available, clips: query.data ?? [], isError: query.isError };
};

const inputOf = (clip: ClipInput): ClipInput => ({
  sceneId: clip.sceneId,
  startMs: clip.startMs,
  endMs: clip.endMs,
  name: clip.name,
});

interface ForAccount<V> {
  variables: V;
  account: AccountToken;
}

/**
 * A clip change made for the account the person acted as: `mutate` captures it synchronously, as
 * the person acts (before any of the mutation's own awaits), and the change is made only for it.
 */
const useClipMutation = <V, R>(send: (variables: V, account: AccountToken) => Promise<R>) => {
  const client = useQueryClient();
  const mutation = useMutation({
    mutationFn: ({ variables, account }: ForAccount<V>) => send(variables, account),
    onSettled: (_data, _error, { account }) =>
      client.invalidateQueries({ queryKey: accountListKey(queryKeys.clipsRoot(), account) }),
  });
  const { mutate } = mutation;
  const mutateForAccount = useCallback(
    (variables: V, options?: MutateOptions<R, Error, ForAccount<V>>) =>
      mutate({ variables, account: captureAccount() }, options),
    [mutate]
  );
  return { ...mutation, mutate: mutateForAccount };
};

/** Saves a range of a scene as a new clip. */
export const useSaveClip = () =>
  useClipMutation((clip: ClipInput, account) => putClip(newClipId(), inputOf(clip), account));

/**
 * Renames a clip: the clip as Core answered it stored again with its new name. After a scene
 * identity merge that answer names the surviving scene, so the rename also re-keys the clip.
 */
export const useRenameClip = () =>
  useClipMutation(({ clip, name }: { clip: Clip; name: string }, account) =>
    putClip(clip.id, inputOf({ ...clip, name }), account)
  );

export const useDeleteClip = () =>
  useClipMutation((id: string, account) => deleteClip(id, account));
