import { inUserDataHome, readRecommendationHome } from './userDataHome';
import { accountStorageKey, ensureBucketCurrent, type AccountBucket } from './accountBuckets';
import {
  readCoreRecommendationFeedback,
  writeCoreRecommendationFeedback,
  type RecommendationFeedback,
  type RecommendationFeedbackCommand,
} from '../../platform/velvet/recommendationFeedbackSdk';

import { captureAccount } from './accountState';
export type { RecommendationFeedback, RecommendationFeedbackCommand };
const KEY = 'velvet.recommendationFeedback.v1';
export const FEEDBACK_UPDATED = 'recommendationFeedbackUpdated';
const identifier = /^[A-Za-z0-9][A-Za-z0-9-]{0,63}$/;
export function validateFeedbackCommand(command: RecommendationFeedbackCommand): void {
  if (command.action === 'reset' && !command.kind && !command.id && !command.libraryId) return;
  if (
    !identifier.test(command.id ?? '') ||
    !identifier.test(command.libraryId ?? '') ||
    !['scene', 'performer', 'studio', 'tag'].includes(command.kind ?? '') ||
    !(
      command.action === 'remove' ||
      ((command.action === 'dismiss' || command.action === 'more') && command.kind === 'scene') ||
      (command.action === 'less' && command.kind !== 'scene')
    )
  )
    throw new Error('The recommendation choice is invalid.');
}
const readBrowser = (key: string): RecommendationFeedback[] => {
  const raw = localStorage.getItem(key);
  if (!raw) return [];
  if (raw.length > 128 * 1024) throw new Error('Recommendation feedback is too large.');
  const rows: RecommendationFeedback[] = JSON.parse(raw);
  if (!Array.isArray(rows) || rows.length > 500)
    throw new Error('Recommendation feedback could not be read.');
  rows.forEach((row) => {
    validateFeedbackCommand(row);
    if (
      !Number.isFinite(Date.parse(row.updatedAt)) ||
      !['dismiss', 'more', 'less'].includes(row.action)
    )
      throw new Error('Recommendation feedback could not be read.');
  });
  return rows;
};
export const readRecommendationFeedback = (
  token?: ReturnType<typeof captureAccount>
): Promise<RecommendationFeedback[]> =>
  readRecommendationHome(
    token,
    async () => {
      const { data, response } = await readCoreRecommendationFeedback();
      return { data: data.items, response };
    },
    ({ account }) => readBrowser(accountStorageKey(KEY, account)),
    'recommendation_feedback'
  );
export const updateRecommendationFeedback = async (
  command: RecommendationFeedbackCommand
): Promise<RecommendationFeedback[]> => {
  const token = captureAccount();
  validateFeedbackCommand(command);
  const result = await inUserDataHome(
    async () => (await writeCoreRecommendationFeedback(command, token)).items,
    ({ account }) => {
      const key = accountStorageKey(KEY, account);
      let items = readBrowser(key);
      if (command.action === 'reset') items = [];
      else {
        items = items.filter(
          (row) =>
            row.libraryId !== command.libraryId ||
            row.kind !== command.kind ||
            row.id !== command.id
        );
        if (command.action !== 'remove') {
          if (items.length >= 500)
            throw new Error('You can save up to 500 recommendation choices.');
          items.push({
            action: command.action,
            kind: command.kind!,
            id: command.id!,
            libraryId: command.libraryId!,
            updatedAt: new Date().toISOString(),
          });
        }
      }
      localStorage.setItem(key, JSON.stringify(items));
      return items;
    },
    { fresh: true, fallback: 'error', collection: 'recommendation_feedback', account: token }
  );
  window.dispatchEvent(new Event(FEEDBACK_UPDATED));
  return result;
};
export { applyRecommendationFeedback, feedbackMatches } from '../recommendations/feedbackOrder';

/** Removes one account's browser recommendation feedback: the bucket it names, while that
 * account is still the current one (AccountChangedError otherwise, removing nothing). */
export function clearBrowserRecommendationFeedback(bucket: AccountBucket): void {
  ensureBucketCurrent(bucket);
  localStorage.removeItem(accountStorageKey(KEY, bucket.digest));
  window.dispatchEvent(new Event(FEEDBACK_UPDATED));
}
