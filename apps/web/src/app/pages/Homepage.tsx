import { homeColumns } from './homepageRail';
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
import { titleRail, selectTitleRails } from '../../modules/homepage/components/FilmRails';
import HomepageFeedSkeleton from '../../modules/homepage/components/HomepageFeedSkeleton';
import HomepageFeed from '../../modules/homepage/components/HomepageFeed';
import HomepageContinueWatchingSkeleton from '../../modules/homepage/components/HomepageContinueWatchingSkeleton';
import { SESSION_MODES } from '../../modules/user-data/sessionMode';
import { useHomepageRecommendations } from '../../modules/homepage/hooks/useHomepageRecommendations';
import { useHomepageFeaturedPerformer } from '../../modules/homepage/hooks/useHomepageFeaturedPerformer';
import { useHomepageFeed } from '../../modules/homepage/hooks/useHomepageFeed';
import { homepageFeedItems, homepageVisibleFeed } from '../../modules/homepage/homeFeedCore';
import { readRecommendationSignals } from '../../utils/recommendationSignals';
import { useInfiniteScroll } from '../../hooks/useInfiniteScroll';
import {
  getHomepageViewStateKey,
  readHomepageFeedPage,
  saveHomepageFeedPage,
} from '../../utils/homepageViewState';
import HomepageContinueWatchingSection from '../../modules/homepage/components/HomepageContinueWatchingSection';
import { useBrowseReady } from '../../platform/performance/useJourney';
import { t } from '@lingui/core/macro';

const EMPTY_FEED: FeedItem[] = [];

const HomepageRecommendationRail = React.lazy(
  () => import('../../modules/homepage/components/HomepageRecommendationRail')
);

const Homepage: React.FC = () => {
  const tablet = useSharedMediaQuery('(min-width: 768px)');
  const desktop = useSharedMediaQuery('(min-width: 1024px)');
  const posterThree = useSharedMediaQuery('(min-width: 360px)');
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
  const columns = homeColumns(thumbnailSize, tablet, desktop);
  const pageSize = columns * 3;
  const filmSize = wide ? pageSize : (desktop ? 4 : posterThree ? 3 : 2) * 3;
  const { favorites, favoritePerformers, initialLoadPending: favoritesPending } = useFavorites();
  const signals = useMemo(
    () => readRecommendationSignals(favorites, recommendationMode !== 'off'),
    [favorites, recommendationMode]
  );

  const feedState = useHomepageFeed({
    recommendationMode,
    history,
    contentCategory,
    vrFilter,
    watchedSceneVisibility,
    excludedEntities,
  });

  // Home rails with content are the first meaningful paint for the default route.
  // A pending account or candidate read is not evidence of an empty recommendation list.
  const continueWatchingEligible =
    !feedState.userDataUnavailable &&
    recommendationMode !== 'off' &&
    feedState.sessionMode !== SESSION_MODES.GHOST;
  const awaitingResume = continueWatchingEligible && feedState.continueWatchingPending;
  const rankingPending = Boolean(
    feedState.isLoading ||
    feedState.discoveryPending ||
    (continueWatchingEligible && favoritesPending) ||
    awaitingResume ||
    feedback.pending
  );
  const pending = rankingPending || feedState.filmsPending;

  const exposure = useRecommendationExposure(
    feedback.enabled,
    `${feedState.candidateSeed}:${feedState.libraryId}`
  );
  const candidates = useMemo(() => {
    if (rankingPending) return [];
    const resuming = new Set(feedState.continueWatchingScenes.map(({ id }) => id));
    return applyRecommendationFeedback(feedState.newContentPool, feedback.items).filter(
      ({ id }) => !resuming.has(id)
    );
  }, [rankingPending, feedState.newContentPool, feedState.continueWatchingScenes, feedback.items]);
  const recommendationState = useHomepageRecommendations({
    signals,
    history,
    contentCategory,
    vrFilter,
    recommendationMode,
    performersData: feedState.performersData,
    newContentPool: candidates,
  });

  const featuredPerformerState = useHomepageFeaturedPerformer({
    favoritePerformers,
    performerList: recommendationState.performerList,
    strongestPerformer: recommendationState.strongestPerformer,
    recommendationMode,
    newContentPool: candidates,
    thumbnailSize,
    pageSize,
  });

  const revealedCount = useRef(pageSize);
  const deliveredFeed = useRef<{ key: string; items: FeedItem[] }>({ key: '', items: [] });
  const delivery = useMemo(() => {
    // Nothing below the rails is shown yet. Avoid ranking each partial answer
    // and freezing an order the viewer never saw into the delivered prefix.
    if (pending) return null;
    const next = homepageFeedItems({
      recentPool: feedState.recentContentPool,
      recommendations: recommendationState.recommendations,
      pool: feedState.newContentPool,
      personalHistory: recommendationState.filteredHistory,
      thumbnailSize,
      feedback: feedback.items,
      seen: exposure.seen,
      signals,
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
    return { key, items };
  }, [
    pending,
    exposure.seen,
    signals,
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
  const fullFeed = delivery?.items ?? EMPTY_FEED;
  React.useLayoutEffect(() => {
    revealedCount.current = feedPage * pageSize;
    if (delivery) deliveredFeed.current = delivery;
  }, [feedPage, pageSize, delivery]);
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

  const titleRows = useMemo(
    () =>
      selectTitleRails({
        pageSize,
        filmSize,
        candidates,
        recommendations:
          recommendationMode !== 'off' &&
          feedState.sessionMode !== SESSION_MODES.GHOST &&
          recommendationState.filteredHistory.length
            ? recommendationState.recommendations
            : [],
        excluded: featuredPerformerState.performerRailIds,
        continuing: feedState.continueWatchingScenes,
      }),
    [
      pageSize,
      filmSize,
      candidates,
      feedState.continueWatchingScenes,
      feedState.sessionMode,
      recommendationMode,
      recommendationState.filteredHistory,
      recommendationState.recommendations,
      featuredPerformerState.performerRailIds,
    ]
  );

  // Section headings are assigned on this final order (after the rail's scenes leave the feed).
  const filteredFeed = useMemo(
    () => homepageVisibleFeed(fullFeed, titleRows.railIds, thumbnailSize, pageSize),
    [fullFeed, titleRows.railIds, thumbnailSize, pageSize]
  );
  const { films, scenes } = useMemo(() => {
    const history = recommendationState.filteredHistory;
    if (!titleRows.recommended.length && !titleRows.scenes.length) return { films: [], scenes: [] };
    const affinity = calculateUserAffinityScores(history, Date.now());

    const explain = (scene: (typeof titleRows.recommended)[number]) => {
      const reason = assignFeedReason(scene, history, affinity, signals);
      const feedReason: FeedReason =
        reason.type === 'new_release' ? { type: 'recommendation', because: '' } : reason;
      return { ...scene, feedReason };
    };
    return { films: titleRows.recommended.map(explain), scenes: titleRows.scenes.map(explain) };
  }, [titleRows, recommendationState.filteredHistory, signals]);
  const hasTitleRails =
    films.length + scenes.length + titleRows.newFilms.length + titleRows.newScenes.length > 0;
  const visibleFeed = useMemo(
    () => filteredFeed.slice(0, feedPage * pageSize),
    [filteredFeed, feedPage, pageSize]
  );

  useBrowseReady(
    (continueWatchingEligible && !awaitingResume && feedState.continueWatchingScenes.length > 0) ||
      (!rankingPending && (hasTitleRails || (!pending && visibleFeed.length > 0)))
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
    hasMore: hasMoreFeed && !pending,
    onLoadMore: handleLoadMore,
  });

  const continueWatchingExpected =
    continueWatchingEligible &&
    (feedState.continueWatchingPending || feedState.continueWatchingScenes.length > 0);

  const vote = feedback.canChoose ? feedback.update : undefined;
  const performerPlaceholder = (
    <div
      aria-hidden="true"
      className="mb-8 h-40 rounded-lg bg-noir-900 motion-allowed:animate-pulse"
    />
  );
  const discovery = rankingPending ? (
    performerPlaceholder
  ) : (
    <HomepageRecommendationRail
      libraryId={feedState.libraryId}
      recommendationMode={recommendationMode}
      performerList={feedState.performersPending ? [] : recommendationState.performerList}
      featuredPerformer={
        feedState.performersPending ? null : featuredPerformerState.featuredPerformer
      }
      featuredPerformerHeading={featuredPerformerState.featuredPerformerHeading}
      performerRailScenes={featuredPerformerState.performerRailScenes}
      thumbnailSize={thumbnailSize}
    >
      {feedState.performersPending && performerPlaceholder}
      {feedState.filmsPending ? (
        <HomepageContinueWatchingSkeleton columns={columns} thumbnailSize={thumbnailSize} />
      ) : (
        titleRail(
          films.length ? t`Recommended Films` : t`New Films`,
          films.length ? films : titleRows.newFilms,
          feedState.libraryId,
          thumbnailSize,
          films.length ? vote : undefined,
          wide,
          feedback.items,
          !continueWatchingExpected ? columns : 0,
          films.length > 0 && films.length < columns
        )
      )}
      {titleRail(
        scenes.length ? t`Recommended Scenes` : t`New Scenes`,
        scenes.length ? scenes : titleRows.newScenes,
        feedState.libraryId,
        thumbnailSize,
        scenes.length ? vote : undefined,
        true,
        feedback.items,
        (feedState.filmsPending || (!films.length && !titleRows.newFilms.length)) &&
          !continueWatchingExpected
          ? columns
          : 0,
        scenes.length > 0 && scenes.length < columns
      )}
    </HomepageRecommendationRail>
  );
  const waiting = (
    <>
      <HomepageContinueWatchingSkeleton columns={columns} thumbnailSize={thumbnailSize} />
      {performerPlaceholder}
    </>
  );
  return (
    <div className="min-h-screen bg-noir-950">
      <div className="max-w-7xl mx-auto px-4 sm:px-6 lg:px-8 py-6">
        <React.Suspense
          fallback={
            <>
              {continueWatchingExpected ? waiting : performerPlaceholder}
              <HomepageFeedSkeleton columns={columns} thumbnailSize={thumbnailSize} />
            </>
          }
        >
          {awaitingResume ? (
            waiting
          ) : (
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
            >
              <React.Suspense fallback={performerPlaceholder}>{discovery}</React.Suspense>
            </HomepageContinueWatchingSection>
          )}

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
              columns={columns}
              thumbnailSize={thumbnailSize}
              recommendationFeedback={feedback.items}
              onRecommendationFeedback={vote}
              prioritizeArtwork={!continueWatchingExpected && !hasTitleRails}
              hasFilmRails={hasTitleRails}
              visibleFeed={visibleFeed}
              hasMoreFeed={hasMoreFeed}
              sentinelRef={sentinelRef}
              isLoading={pending}
              loadError={feedState.librariesError}
              onRetry={() => void feedState.retryLibraries()}
              noLibraries={feedState.noLibraries}
              isAdmin={feedState.isAdmin}
            />
          </div>
        </React.Suspense>
      </div>
    </div>
  );
};

export default Homepage;
