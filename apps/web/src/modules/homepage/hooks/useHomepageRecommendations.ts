import { useHomeContentFilter } from './useHomeContentFilter';
import { useMemo } from 'react';
import type { ContentFilter, VRFilter } from '../../../types/filters';
import type { RecommendationMode } from '../../../utils/userPreferences';
import type { Scene as RecommendationScene, ViewingHistory } from '../../../utils/recommendations';
import {
  HOMEPAGE_HISTORY_WINDOW,
  homePerformerPicks,
  homepagePersonalHistory,
  homepageRecommendations,
  latestViewingHistory,
} from '../homeFeedCore';
import { readRecommendationSignals } from '../../../utils/recommendationSignals';

interface HomepagePerformer {
  id: string;
  name: string;
  sceneCount: number;
  image_path?: string;
  gender?: string;
  tags?: Array<{ id: string; name: string }>;
}

interface HomepagePerformersData {
  findPerformers?: {
    performers?: HomepagePerformer[];
  };
}

interface UseHomepageRecommendationsOptions {
  signals?: ReturnType<typeof readRecommendationSignals>;
  history: ViewingHistory[];
  contentCategory: ContentFilter;
  vrFilter: VRFilter;
  recommendationMode: RecommendationMode;
  performersData: HomepagePerformersData | undefined;
  newContentPool: RecommendationScene[];
}

export function useHomepageRecommendations({
  history,
  contentCategory,
  vrFilter,
  recommendationMode,
  performersData,
  newContentPool,
  signals,
}: UseHomepageRecommendationsOptions) {
  const filterContent = useHomeContentFilter(contentCategory);
  const latestHistory = useMemo(
    () => (recommendationMode === 'off' ? [] : latestViewingHistory(history, history.length)),
    [history, recommendationMode]
  );

  // Viewing history is the account's own record, not a Core list, so the browser applies its copy
  // of Core's content category rule to it.
  const filteredHistory = useMemo(
    () =>
      !filterContent
        ? []
        : homepagePersonalHistory(
            {
              latestHistory: latestHistory.slice(0, HOMEPAGE_HISTORY_WINDOW),
              contentCategory,
              vrFilter,
              recommendationMode,
            },
            filterContent
          ),
    [filterContent, latestHistory, contentCategory, vrFilter, recommendationMode]
  );

  const directory = performersData?.findPerformers?.performers;
  const picks = useMemo(
    () => homePerformerPicks(filteredHistory, directory ?? [], newContentPool, Date.now()),
    [directory, filteredHistory, newContentPool]
  );

  const recommendations = useMemo(
    () =>
      homepageRecommendations(
        newContentPool,
        filteredHistory,
        signals ?? readRecommendationSignals(),
        Date.now()
      ),
    [newContentPool, filteredHistory, signals]
  );

  return {
    latestHistory,
    filteredHistory,
    performerList: picks.length ? picks : (directory ?? []),
    strongestPerformer: picks[0] ?? null,
    recommendations,
  };
}
