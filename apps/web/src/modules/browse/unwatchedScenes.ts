import {
  listCanonicalScenes,
  type CanonicalSceneListOptions,
  type CanonicalScenePage,
} from '../../platform/velvet/canonicalScenesSdk';
import { readUserDataStatus } from '../../platform/velvet/userDataCapability';
import { VelvetSdkError } from '../../platform/velvet/velvetSdkError';
import { AccountChangedError, accountCurrent, captureAccount } from '../user-data/accountState';
import {
  hydrateViewingHistory,
  readViewingHistory,
  viewingHistorySettled,
  viewingHistoryStoredOnCore,
} from '../user-data/viewingHistory';

export type UnwatchedScenePage = CanonicalScenePage & {
  /** This page still shows watched scenes: neither they nor the history could be read. */
  watchedShown?: true;
};

/** How long a server that could not leave watched scenes out is not asked again. */
const RETRY_AFTER_MS = 30_000;
const PATIENCE_MS = 1_500;
let notBefore = 0;

const atMost = (work: Promise<unknown>): Promise<unknown> =>
  Promise.race([work, new Promise((resolve) => setTimeout(resolve, PATIENCE_MS))]);

/**
 * One page of a scene list without the watched scenes. The server leaves out all of them where it
 * can (`watched=hide`); otherwise the newest history entries go with the request, as many as the
 * blocked scenes leave room for. Both page by position, so a list can go on with the other one.
 */
export const readUnwatchedScenes = async (
  libraryId: string,
  cursor: string | null,
  query: string | undefined,
  signal: AbortSignal,
  { watched, ...options }: CanonicalSceneListOptions,
  /** How many scenes a request may leave out. Importing it here would split a file of the app shell. */
  mostExcluded: number
): Promise<UnwatchedScenePage> => {
  const account = captureAccount();
  const read = async (change: CanonicalSceneListOptions): Promise<CanonicalScenePage> => {
    const page = await listCanonicalScenes(
      libraryId,
      cursor,
      query,
      signal,
      { ...options, ...change },
      { priority: 'high' }
    );
    if (!accountCurrent(account)) throw new AccountChangedError();
    return page;
  };
  // Coming back from a scene, its view may still be on its way.
  await atMost(viewingHistorySettled());
  const status = await readUserDataStatus(5 * 60_000).catch(() => null);
  if (Date.now() >= notBefore && status?.available && status.watchedFilterAvailable) {
    try {
      return await read({ watched });
    } catch (error) {
      if (!(error instanceof VelvetSdkError && error.code?.startsWith('user_data_'))) throw error;
      notBefore = Date.now() + RETRY_AFTER_MS;
    }
  }
  if (!readViewingHistory().length) await atMost(hydrateViewingHistory());
  // Without sync the browser's own history is all there is, so an empty one is no failure.
  const unknown =
    status?.available !== false && !viewingHistoryStoredOnCore() && !readViewingHistory().length;
  const page = await read({
    excludeSceneId: [
      ...new Set([
        ...(options.excludeSceneId ?? []),
        // History is oldest first; the latest views take the room the blocks leave.
        ...readViewingHistory()
          .map((entry) => entry.id)
          .reverse(),
      ]),
    ].slice(0, mostExcluded),
  });
  return unknown ? { ...page, watchedShown: true } : page;
};
