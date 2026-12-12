import { useFilmLayout } from '../../hooks/useFilmLayout';
import { useRecommendationExposure } from '../../modules/recommendations/useRecommendationExposure';
import { useRecommendationFeedback } from '../../modules/recommendations/useRecommendationFeedback';
import RecommendationFeedbackStatus from '../../modules/recommendations/RecommendationFeedbackStatus';
import { applyRecommendationFeedback } from '../../modules/user-data/recommendationFeedback';
import { appendStableFeed, HOMEPAGE_DISCOVERY_SEED } from '../../modules/recommendations/feed';
import {
  assignFeedReason,
  calculateUserAffinityScores,
  type FeedItem,
  type FeedReason,
} from '../../utils/recommendations';
import { useSharedMediaQuery } from '../../hooks/useSharedMediaQuery';
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { useSessionHistory } from '../../hooks/useSessionHistory';
import { useSettings } from '../context/SettingsProvider';
import { useFavorites } from '../../hooks/useFavorites';
import {
  distributeFilmPicks,
  filmRail,
  selectFilmRails,
} from '../../modules/homepage/components/FilmRails';
import HomepageFeed from '../../modules/homepage/components/HomepageFeed';
import HomepageContinueWatchingSkeleton from '../../modules/homepage/components/HomepageContinueWatchingSkeleton';
import { SESSION_MODES } from '../../modules/user-data/sessionMode';
import { useHomepageRecommendations } from '../../modules/homepage/hooks/useHomepageRecommendations';
import { useHomepageFeaturedPerformer } from '../../modules/homepage/hooks/useHomepageFeaturedPerformer';
import { useHomepageFeed } from '../../modules/homepage/hooks/useHomepageFeed';
import {
  HOMEPAGE_FEED_PAGE_SIZE,
  homepageFeedItems,
  homepageVisibleFeed,
} from '../../modules/homepage/homeFeed';
import { readRecommendationSignals } from '../../utils/recommendationSignals';
import { useInfiniteScroll } from '../../hooks/useInfiniteScroll';
import {
  getHomepageViewStateKey,
  readHomepageFeedPage,
  saveHomepageFeedPage,
} from '../../utils/homepageViewState';
import { useAppReadyWhen } from '../../platform/performance/useJourney';
import { t } from '@lingui/core/macro';

const HomepageRecommendationRail = React.lazy(
  () => import('../../modules/homepage/components/HomepageRecommendationRail')
);
const FEED_PAGE_SIZE = HOMEPAGE_FEED_PAGE_SIZE;
const HomepageContinueWatchingSection = React.lazy(
  () => import('../../modules/homepage/components/HomepageContinueWatchingSection')
);

const Homepage: React.FC = () => {
  const mobileFilms = useSharedMediaQuery('(max-width: 1023px)');
  const phone = useSharedMediaQuery('(max-width: 767px)');
  const { history, historyStoredOnCore } = useSessionHistory();
  const feedback = useRecommendationFeedback();
  const { wide } = useFilmLayout();
  const {
    contentCategory,
    vrFilter,
    watchedSceneVisibility,
    recommendationMode,
    thumbnailSize,
    excludedEntities,
  } = useSettings();
  const density = phone ? 0 : mobileFilms ? 1 : 2;
  const columns = !wide
    ? [3, 3, 4]
    : thumbnailSize === 'large'
      ? [1, 2, 3]
      : thumbnailSize === 'small'
        ? [2, 4, 6]
        : [2, 3, 4];
  const columnCount = columns[density];
  const { favoritePerformers } = useFavorites();

  const feedState = useHomepageFeed({
    recommendationMode,
    history,
    contentCategory,
    vrFilter,
    watchedSceneVisibility,
    excludedEntities,
  });

  const exposure = useRecommendationExposure(
    feedback.enabled,
    `${feedState.candidateSeed}:${feedState.libraryId}`
  );
  const recommendationState = useHomepageRecommendations({
    history,
    contentCategory,
    vrFilter,
    recommendationMode,
    performersData: feedState.performersData,
    newContentPool: applyRecommendationFeedback(feedState.newContentPool, feedback.items),
  });

  const featuredPerformerState = useHomepageFeaturedPerformer({
    favoritePerformers,
    performerList: recommendationState.performerList,
    strongestPerformer: recommendationState.strongestPerformer,
    recommendationMode,
    newContentPool: applyRecommendationFeedback(feedState.newContentPool, feedback.items),
    thumbnailSize,
  });

  const revealedCount = useRef(FEED_PAGE_SIZE);
  const deliveredFeed = useRef<{ key: string; items: FeedItem[] }>({ key: '', items: [] });
  const fullFeed = useMemo(() => {
    const next = homepageFeedItems({
      recentPool: feedState.recentContentPool,
      recommendations: recommendationState.recommendations,
      pool: feedState.newContentPool,
      personalHistory: recommendationState.filteredHistory,
      thumbnailSize,
      feedback: feedback.items,
      seen: exposure.seen,
      signals: readRecommendationSignals(),
      now: Date.now(),
      discoverySeed: HOMEPAGE_DISCOVERY_SEED,
    });
    const key = `${feedState.candidateScope}:${feedState.libraryId}:${feedState.candidateSeed}:${contentCategory}:${vrFilter}:${recommendationMode}:${JSON.stringify(feedback.items)}`;
    const items = appendStableFeed(
      deliveredFeed.current.key === key
        ? deliveredFeed.current.items.slice(0, revealedCount.current)
        : [],
      next
    );
    if (!feedState.isLoading) deliveredFeed.current = { key, items };
    return items;
  }, [
    feedState.isLoading,
    exposure.seen,
    feedState.libraryId,
    feedState.candidateScope,
    feedback.items,
    contentCategory,
    vrFilter,
    recommendationMode,
    feedState.candidateSeed,
    feedState.recentContentPool,
    feedState.newContentPool,
    recommendationState.recommendations,
    recommendationState.filteredHistory,
    thumbnailSize,
  ]);

  const homepageViewStateKey = useMemo(
    () =>
      getHomepageViewStateKey({
        contentCategory,
        vrFilter,
        recommendationMode,
        thumbnailSize,
      }),
    [contentCategory, recommendationMode, thumbnailSize, vrFilter]
  );

  const [feedPage, setFeedPage] = useState(() => readHomepageFeedPage(homepageViewStateKey));
  revealedCount.current = feedPage * FEED_PAGE_SIZE;
  const homepageViewStateKeyRef = useRef(homepageViewStateKey);

  useEffect(() => {
    if (homepageViewStateKeyRef.current === homepageViewStateKey) {
      return;
    }

    homepageViewStateKeyRef.current = homepageViewStateKey;
    setFeedPage(readHomepageFeedPage(homepageViewStateKey));
  }, [homepageViewStateKey]);

  useEffect(() => {
    saveHomepageFeedPage(homepageViewStateKey, feedPage);
  }, [feedPage, homepageViewStateKey]);

  const filmRows = useMemo(
    () =>
      selectFilmRails({
        mobile: mobileFilms,
        recent: feedState.recentFilms ?? [],
        recommendations:
          recommendationMode !== 'off' &&
          feedState.sessionMode !== SESSION_MODES.GHOST &&
          recommendationState.filteredHistory.length
            ? recommendationState.recommendations
            : [],
        excluded: featuredPerformerState.performerRailIds,
        continuing: feedState.continueWatchingScenes,
        feedback: feedback.items,
      }),
    [
      mobileFilms,
      feedState.recentFilms,
      feedState.continueWatchingScenes,
      feedState.sessionMode,
      recommendationMode,
      recommendationState.filteredHistory,
      recommendationState.recommendations,
      featuredPerformerState.performerRailIds,
      feedback.items,
    ]
  );

  // Section headings are assigned on this final order (after the rail's scenes leave the feed).
  const { feed: filteredFeed, picks } = useMemo(() => {
    const feed = homepageVisibleFeed(fullFeed, filmRows.railIds, thumbnailSize);
    const history = recommendationState.filteredHistory;
    if (!filmRows.recommended.length) return { feed, picks: [] };
    const affinity = calculateUserAffinityScores(history, Date.now());
    const signals = readRecommendationSignals();
    const picks = filmRows.recommended.map((scene) => {
      const reason = assignFeedReason(scene, history, affinity, signals);
      const feedReason: FeedReason =
        reason.type === 'new_release' ? { type: 'recommendation', because: '' } : reason;
      return { ...scene, feedReason };
    });
    return distributeFilmPicks(feed, picks, columnCount);
  }, [fullFeed, filmRows, thumbnailSize, recommendationState.filteredHistory, columnCount]);

  const visibleFeed = useMemo(
    () => filteredFeed.slice(0, feedPage * FEED_PAGE_SIZE),
    [filteredFeed, feedPage]
  );

  // Home rails with content are the first meaningful paint for the default route.
  useAppReadyWhen(
    visibleFeed.length > 0 || filmRows.recent.length > 0 || filmRows.recommended.length > 0
  );

  const hasMoreFeed = visibleFeed.length < filteredFeed.length || !feedState.serverExhausted;
  const hasMoreClientFeed = visibleFeed.length < filteredFeed.length;

  const handleLoadMore = useCallback(async () => {
    if (hasMoreClientFeed) {
      setFeedPage((prev) => prev + 1);
    } else if (!feedState.serverExhausted && !feedState.loadingMore) {
      await feedState.fetchMoreFromServer();
      setFeedPage((prev) => prev + 1);
    }
  }, [hasMoreClientFeed, feedState]);

  // Page-next intent waits for the active result; it never extends an obsolete feed.
  const { sentinelRef } = useInfiniteScroll({
    loading: false,
    hasMore: hasMoreFeed && !feedState.isLoading,
    onLoadMore: handleLoadMore,
  });

  // Reserve the hero only when it can still appear, so Ghost/off/unavailable modes stay collapsed.
  const continueWatchingEligible =
    !feedState.userDataUnavailable &&
    recommendationMode !== 'off' &&
    feedState.sessionMode !== SESSION_MODES.GHOST;
  const continueWatchingExpected =
    continueWatchingEligible &&
    (feedState.continueWatchingPending || feedState.continueWatchingScenes.length > 0);

  return (
    <div className="min-h-screen bg-noir-950">
      <div className="max-w-7xl mx-auto px-4 sm:px-6 lg:px-8 py-6">
        {continueWatchingEligible && feedState.continueWatchingPending ? (
          <HomepageContinueWatchingSkeleton />
        ) : (
          <React.Suspense
            fallback={continueWatchingExpected ? <HomepageContinueWatchingSkeleton /> : null}
          >
            <HomepageContinueWatchingSection
              recommendationMode={recommendationMode}
              sessionMode={feedState.sessionMode}
              continueWatchingScenes={feedState.continueWatchingScenes}
              continueHide={feedState.continueHide}
              resumingSceneIds={feedState.resumingSceneIds}
              personalHistory={recommendationState.latestHistory}
              excludedEntities={excludedEntities}
              historyStoredOnCore={historyStoredOnCore}
              contentCategory={contentCategory}
              vrFilter={vrFilter}
              thumbnailSize={thumbnailSize}
              userDataUnavailable={feedState.userDataUnavailable}
              isAdmin={feedState.isAdmin}
            />
          </React.Suspense>
        )}

        {filmRail(
          t`Recently added films`,
          filmRows.recent,
          feedState.libraryId,
          thumbnailSize,
          undefined,
          wide
        )}
        {filmRail(
          t`Films for you`,
          picks,
          feedState.libraryId,
          thumbnailSize,
          feedback.canChoose ? (command) => feedback.update(command) : undefined,
          wide,
          feedback.items
        )}
        <React.Suspense fallback={null}>
          <HomepageRecommendationRail
            libraryId={feedState.libraryId}
            recommendationMode={recommendationMode}
            performerList={recommendationState.performerList}
            featuredPerformer={featuredPerformerState.featuredPerformer}
            featuredPerformerHeading={featuredPerformerState.featuredPerformerHeading}
            performerRailScenes={featuredPerformerState.performerRailScenes}
            thumbnailSize={thumbnailSize}
          />
        </React.Suspense>

        {feedState.contentCategoriesPending && (
          <div role="status" className="mb-4 text-sm text-pearl-400">
            {t`Sorting your library into content categories. Some scenes may not show here yet.`}
          </div>
        )}
        {feedState.recommendationFallback && (
          <div role="status" className="mb-4 text-sm text-pearl-400">
            {t`Some recommendations are unavailable. Showing recently added scenes.`}
            <button
              type="button"
              className="min-h-[44px] px-3 text-pearl-100 underline underline-offset-4 focus-visible:ring-2 focus-visible:ring-crimson-400"
              onClick={() => void feedState.retryRecommendations()}
            >{t`Try again`}</button>
          </div>
        )}
        <RecommendationFeedbackStatus feedback={feedback} />
        <div ref={exposure.ref}>
          <HomepageFeed
            thumbnailSize={thumbnailSize}
            recommendationFeedback={feedback.items}
            onRecommendationFeedback={
              feedback.canChoose ? (command) => void feedback.update(command) : undefined
            }
            hasFilmRails={filmRows.recent.length > 0 || filmRows.recommended.length > 0}
            visibleFeed={visibleFeed}
            hasMoreFeed={hasMoreFeed}
            sentinelRef={sentinelRef}
            isLoading={feedState.isLoading}
            loadError={feedState.librariesError}
            onRetry={() => void feedState.retryLibraries()}
            noLibraries={feedState.noLibraries}
            isAdmin={feedState.isAdmin}
          />
        </div>
      </div>
    </div>
  );
};

export default Homepage;
