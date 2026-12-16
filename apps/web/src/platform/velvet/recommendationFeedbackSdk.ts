import {
  getRecommendationFeedback,
  putRecommendationFeedback,
  type RecommendationFeedback,
  type RecommendationFeedbackCommand,
} from './generated';
import { callVelvetSdk, callVelvetSdkWithResponse } from './sdkTransport';
import { captureAccount } from '../../modules/user-data/accountSync';
export type { RecommendationFeedback, RecommendationFeedbackCommand };
export const readCoreRecommendationFeedback = () =>
  callVelvetSdkWithResponse(() => getRecommendationFeedback({ throwOnError: true }));
// A reset is the feedback clear: it sends no clear generation, names its account
// (expectedAccount) and is sent only while that account is current, and holds the category's
// writes back until the generation its answer reports is adopted. Every other action sends the
// recommendation_feedback generation (a clear made since refuses it: UserDataClearedError).
export const writeCoreRecommendationFeedback = async (
  command: RecommendationFeedbackCommand,
  account = captureAccount()
) => {
  const generations = await import('../../modules/user-data/clearGenerations');
  if (command.action === 'reset')
    return generations.whileClearing(
      ['recommendation_feedback'],
      ({ query, options }) =>
        callVelvetSdk(() =>
          putRecommendationFeedback({ body: command, query, ...options, throwOnError: true })
        ),
      account
    );
  // It names its account too (expectedAccount: Core refuses it for another one) and, like the
  // reset, is sent only while that account is current.
  return generations.withAccountBoundClearGeneration(
    'recommendation_feedback',
    (query, options) =>
      callVelvetSdk(() =>
        putRecommendationFeedback({ body: command, query, ...options, throwOnError: true })
      ),
    account
  );
};
