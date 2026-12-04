import { SESSION_MODES, type SessionMode } from '../../modules/user-data/sessionMode.ts';
import type { RecommendationMode } from '../../utils/userPreferences';

export interface PersonalizationTransitionInput {
  previousMode: RecommendationMode;
  nextMode: RecommendationMode;
  isAuthenticated: boolean;
}

export interface PersonalizationTransition {
  sessionMode: SessionMode;
  moveBrowserHistoryToCore: boolean;
  moveBrowserFavoritesToCore: boolean;
}

export interface ContinueWatchingVisibilityInput {
  recommendationMode: RecommendationMode | string;
  sessionMode: SessionMode | string;
  sceneCount: number;
}

export const getRecommendationSessionMode = (mode: RecommendationMode): SessionMode => {
  return mode === 'off' ? SESSION_MODES.GHOST : SESSION_MODES.LOCAL;
};

/**
 * What a change of personalization mode does. Switching off stops recording (ghost session) and
 * hides personalization; it never deletes the account's viewing history. Only an explicit
 * "clear all user data" deletes.
 */
export const getPersonalizationTransition = ({
  previousMode,
  nextMode,
  isAuthenticated,
}: PersonalizationTransitionInput): PersonalizationTransition => {
  const localToAccount = previousMode === 'local' && nextMode === 'account';

  return {
    sessionMode: getRecommendationSessionMode(nextMode),
    moveBrowserHistoryToCore: localToAccount && isAuthenticated,
    moveBrowserFavoritesToCore: localToAccount && isAuthenticated,
  };
};

export const shouldShowContinueWatching = ({
  recommendationMode,
  sessionMode,
  sceneCount,
}: ContinueWatchingVisibilityInput): boolean => {
  return recommendationMode !== 'off' && sessionMode !== SESSION_MODES.GHOST && sceneCount > 0;
};
