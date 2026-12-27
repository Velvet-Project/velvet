// Kept out of viewingHistory, which every page loads: only the menu of a card and of the scene page needs this.
import { removeViewingHistoryEntry } from '../../platform/velvet/sceneWatchedSdk';
import { accountCurrent, captureAccount } from './accountSync';
import {
  CARRIED_ON_MS,
  dropFromHistory,
  heldAt,
  savedAt,
  viewingHistorySettled,
} from './viewingHistory';

/** Takes a scene out of the account's history in Core, where it is then unwatched too. */
export const markUnwatched = async (sceneId: string): Promise<void> => {
  const token = captureAccount();
  if (Date.now() - (savedAt.get(sceneId) ?? -Infinity) <= CARRIED_ON_MS)
    heldAt.set(sceneId, Date.now());
  try {
    await viewingHistorySettled();
    await removeViewingHistoryEntry(sceneId, token);
  } catch (error) {
    heldAt.delete(sceneId);
    throw error;
  }
  if (accountCurrent(token)) dropFromHistory(sceneId);
};
