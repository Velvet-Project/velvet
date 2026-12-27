// The watched mark of one scene. Apart from accountCollectionsSdk, which every page loads.
import type { AccountToken } from '../../modules/user-data/accountSync';
import { call, readBound, writeForAccount } from './accountCollectionsSdk';
import {
  getSceneWatched as sdkGetSceneWatched,
  removeViewingHistoryEntry as sdkRemoveViewingHistoryEntry,
} from './generated';
import type { AccountBoundRequest } from './sdkTransport';

/** Whether the account has the scene marked as watched, also long after its history entry is gone. */
export const isSceneWatched = async (
  sceneId: string,
  bound: AccountBoundRequest
): Promise<boolean> =>
  (
    await readBound(bound, (options) =>
      sdkGetSceneWatched({ path: { sceneId }, ...options, throwOnError: true })
    )
  ).watched;

/** Takes a scene out of the history and marks it as unwatched (home-rails.v13). */
export const removeViewingHistoryEntry = (sceneId: string, account: AccountToken): Promise<void> =>
  call(() =>
    writeForAccount('history', account, (query, options) =>
      sdkRemoveViewingHistoryEntry({ path: { sceneId }, query, ...options, throwOnError: true })
    )
  ).then(() => undefined);
