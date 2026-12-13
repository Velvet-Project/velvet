import { getCachedFavoritesData, type FavoritesData } from './favorites';
import { getUserPreferences } from './userPreferences';
import { NO_RECOMMENDATION_SIGNALS, type RecommendationSignals } from './recommendationScoring';

function membership(items: readonly { id: string }[] = []) {
  const ids = new Set(items.map((item) => item.id));
  return (id: string) => ids.has(id);
}

// Each pass scores against one account snapshot, including when storage is unavailable.
export function readRecommendationSignals(
  favorites?: FavoritesData,
  enabled = getUserPreferences().recommendationMode !== 'off'
): RecommendationSignals {
  if (!enabled) return NO_RECOMMENDATION_SIGNALS;
  const snapshot = favorites ?? getCachedFavoritesData();
  return {
    collectionsEnabled: true,
    isSceneFavorited: membership(snapshot?.scenes),
    isPerformerFavorited: membership(snapshot?.performers),
    isStudioFavorited: membership(snapshot?.studios),
    isTagFavorited: membership(snapshot?.tags),
  };
}
