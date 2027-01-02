import { verticalPlaceholder } from '../../modules/homepage/components/verticalShelfLayout';
import { homeColumns } from './homepageRail';
import { useFilmLayout } from '../../hooks/useFilmLayout';
import { useRecommendationExposure } from '../../modules/recommendations/useRecommendationExposure';
import { useRecommendationFeedback } from '../../modules/recommendations/useRecommendationFeedback';
import RecommendationFeedbackStatus from '../../modules/recommendations/RecommendationFeedbackStatus';
import { applyRecommendationFeedback } from '../../modules/user-data/recommendationFeedback';
import { useInfiniteScroll } from '../../hooks/useInfiniteScroll';
import {
  dashboardSections,
  homePageSize,
  moreSections,
  reserveWatchMatches,
} from '../../modules/homepage/dashboard';
import {
  assignFeedReason,
  calculateUserAffinityScores,
  type FeedReason,
} from '../../utils/recommendations';
import { useSharedMediaQuery } from '../../hooks/useSharedMediaQuery';
import React, { useMemo } from 'react';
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

import { readRecommendationSignals } from '../../utils/recommendationSignals';
import HomepageContinueWatchingSection from '../../modules/homepage/components/HomepageContinueWatchingSection';
import { useBrowseReady } from '../../platform/performance/useJourney';
import { t } from '@lingui/core/macro';

const HomepageRecommendationRail = React.lazy(
  () => import('../../modules/homepage/components/HomepageRecommendationRail')
);

import { VerticalPlayback } from '../../modules/homepage/verticalPlayback';
import { verticalVideoCandidates } from '../../modules/browse/verticalVideo';
import { toCanonicalScene } from '../../components/sceneCardScene';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';
const ClipViewer = React.lazy(() => import('./ClipViewer'));
const VerticalShelf = React.lazy(() => import('../../modules/homepage/components/VerticalShelf'));

// Avoid competing with the initial recommendation and resume requests.
function NearbyVerticals(props: React.ComponentProps<typeof VerticalShelf>) {
  const [near, setNear] = React.useState(typeof IntersectionObserver === 'undefined');
  const observe = React.useCallback((node: HTMLDivElement | null) => {
    if (!node) return;
    const observer = new IntersectionObserver(
      ([entry]) => {
        if (entry.isIntersecting) setNear(true);
      },
      { rootMargin: '500px 0px' }
    );
    observer.observe(node);
    return () => observer.disconnect();
  }, []);
  return near ? <VerticalShelf {...props} /> : <div ref={observe}>{verticalPlaceholder}</div>;
}

const Homepage: React.FC = () => {
  const [playing, setPlaying] = React.useState<{
    initial: CanonicalSceneListItem;
    queue: CanonicalSceneListItem[];
  }>();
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
    thumbnailSize: preferredSize,
    excludedEntities,
  } = useSettings();
  const thumbnailSize = vrFilter === 'clips' ? 'vertical' : preferredSize;
  const tablet = useSharedMediaQuery(
    vrFilter === 'clips' ? '(min-width: 640px)' : '(min-width: 768px)'
  );
  const columns = homeColumns(thumbnailSize, tablet, desktop);
  const pageSize = homePageSize(columns);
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

  const showFeature =
    !feedState.performersPending &&
    !feedState.scenesPending &&
    !feedState.filmsPending &&
    featuredPerformerState.performerRailScenes.length >= columns;
  const { watched, affinity } = useMemo(
    () => ({
      watched: new Set(recommendationState.filteredHistory.map((item) => item.id)),
      affinity: calculateUserAffinityScores(recommendationState.filteredHistory, Date.now()),
    }),
    [recommendationState.filteredHistory]
  );
  const { titleRows, films, scenes, visibleFeed, reasonFor } = useMemo(() => {
    const history = recommendationState.filteredHistory;
    const personalized = continueWatchingEligible && history.length > 0;
    const recommendations = personalized ? recommendationState.recommendations : [];

    const reasons = new Map<string, FeedReason>();
    const reasonFor = (scene: (typeof candidates)[number]): FeedReason => {
      if (!personalized) return { type: 'discovery' };
      let reason = reasons.get(scene.id);
      if (!reason) {
        reason = assignFeedReason(scene, history, affinity, signals, 'individual');
        reasons.set(scene.id, reason);
      }
      return reason;
    };
    const excluded = showFeature ? featuredPerformerState.performerRailIds : new Set<string>();
    const reserved = personalized
      ? reserveWatchMatches(candidates, recommendations, columns, excluded, watched, reasonFor)
      : new Set<string>();
    const titleRows = selectTitleRails({
      pageSize,
      filmSize,
      candidates: candidates.filter((item) => !reserved.has(item.id)),
      recommendations: recommendations.filter((item) => !reserved.has(item.id)),
      excluded,
      continuing: feedState.continueWatchingScenes,
    });
    const explain = (scene: (typeof candidates)[number]) => {
      const reason = reasonFor(scene);
      const feedReason: FeedReason =
        reason.type === 'new_release' ? { type: 'recommendation', because: '' } : reason;
      return { ...scene, feedReason };
    };
    return {
      titleRows,
      reasonFor,
      films: titleRows.recommended.map(explain),
      scenes: titleRows.scenes.map(explain),
      visibleFeed: dashboardSections(
        candidates,
        titleRows.railIds,
        columns,
        feedState.candidateSeed,
        exposure.seen,
        reasonFor,
        watched
      ),
    };
  }, [
    recommendationState.filteredHistory,
    recommendationState.recommendations,
    watched,
    affinity,
    continueWatchingEligible,
    signals,
    showFeature,
    featuredPerformerState.performerRailIds,
    candidates,
    columns,
    pageSize,
    filmSize,
    feedState.continueWatchingScenes,
    feedState.candidateSeed,
    exposure.seen,
  ]);
  const displayed = useMemo(
    () => new Set([...titleRows.railIds, ...visibleFeed.map((item) => item.id)]),
    [titleRows, visibleFeed]
  );
  const { feed, counts } = useMemo(() => {
    const pages = feedState.extraPages ?? [];
    if (!pages.length) return { feed: visibleFeed, counts: [] };
    const performers = new Set<string>();
    if (continueWatchingEligible) {
      for (const performer of favoritePerformers) performers.add(performer.id);
      for (const scene of recommendationState.filteredHistory)
        for (const performer of scene.performers ?? []) performers.add(performer.id);
    }
    const extra = moreSections(
      pages.map((page) => applyRecommendationFeedback(page, feedback.items)),
      new Set([...displayed, ...feedState.resumingSceneIds]),
      columns,
      reasonFor,
      new Set(recommendationState.latestHistory.map((item) => item.id)),
      performers
    );
    return { feed: visibleFeed.concat(extra.feed), counts: extra.counts };
  }, [
    feedState.extraPages,
    feedState.resumingSceneIds,
    visibleFeed,
    displayed,
    feedback.items,
    columns,
    reasonFor,
    recommendationState.filteredHistory,
    recommendationState.latestHistory,
    favoritePerformers,
    continueWatchingEligible,
  ]);
  // Keep the original rail order when progress updates reorder Continue Watching.
  const openVertical = React.useCallback(
    (initial: CanonicalSceneListItem) => {
      const rows = [
        ...(continueWatchingEligible ? feedState.continueWatchingScenes : []),
        ...scenes,
        ...titleRows.newScenes,
        ...(showFeature ? featuredPerformerState.performerRailScenes : []),
        ...feed,
      ];
      const queue = verticalVideoCandidates(
        rows.map((row) => ('artworkUrl' in row ? row : toCanonicalScene(row)))
      );
      if (!queue.some((item) => item.id === initial.id)) queue.unshift(initial);
      setPlaying({ initial, queue });
    },
    [
      continueWatchingEligible,
      feedState.continueWatchingScenes,
      scenes,
      titleRows.newScenes,
      showFeature,
      featuredPerformerState.performerRailScenes,
      feed,
    ]
  );
  const verticalItems = useMemo(() => {
    if (!playing || vrFilter !== 'clips' || playing.initial.libraryId !== feedState.libraryId)
      return [];
    return verticalVideoCandidates([...playing.queue, ...feed.map((row) => toCanonicalScene(row))]);
  }, [playing, vrFilter, feedState.libraryId, feed]);
  const canLoad =
    feedState.hasMore && !rankingPending && !feedState.scenesPending && !feedState.filmsPending;
  // Don't drain a heavily filtered library while the sentinel stays in view.
  const stalled = counts.length >= 2 && counts.at(-1) === 0 && counts.at(-2) === 0;
  const { sentinelRef } = useInfiniteScroll({
    hasMore: canLoad && !feedState.moreError && !stalled,
    loading: feedState.loadingMore,
    rootMargin: '600px 0px',
    onLoadMore: feedState.loadMore,
  });
  const hasTitleRails =
    films.length + scenes.length + titleRows.newFilms.length + titleRows.newScenes.length > 0;
  useBrowseReady(
    (continueWatchingEligible && !awaitingResume && feedState.continueWatchingScenes.length > 0) ||
      (!rankingPending && (hasTitleRails || visibleFeed.length > 0))
  );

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
  const catalogPending = Boolean(feedState.scenesPending || feedState.filmsPending);
  const performerPending = feedState.performersPending || feedState.discoveryPending;
  const { newScenes, newFilms } = titleRows;
  const firstTitles =
    !continueWatchingExpected &&
    [
      !feedState.scenesPending && scenes,
      !feedState.filmsPending && films,
      !feedState.scenesPending && newScenes,
      !feedState.filmsPending && newFilms,
    ].find((items) => items && items.length);
  const titles = (
    heading: string,
    items: Parameters<typeof titleRail>[1],
    landscape: boolean,
    onVote?: typeof vote
  ) =>
    titleRail(
      heading,
      items,
      feedState.libraryId,
      thumbnailSize,
      onVote,
      landscape,
      feedback.items,
      items === firstTitles ? columns : 0
    );
  const personalized = continueWatchingEligible && recommendationState.filteredHistory.length > 0;
  const pendingScenes = !rankingPending && feedState.scenesPending && (
    <HomepageFeedSkeleton columns={columns} thumbnailSize={thumbnailSize} />
  );
  const pendingFilms = !rankingPending && feedState.filmsPending && (
    <HomepageFeedSkeleton columns={filmSize / 3} thumbnailSize={thumbnailSize} />
  );
  const discovery = (
    <>
      {performerPending && performerPlaceholder}
      <HomepageRecommendationRail
        recommendationMode={recommendationMode}
        performerList={performerPending ? [] : recommendationState.performerList}
        featuredPerformer={showFeature ? featuredPerformerState.featuredPerformer : null}
        featuredPerformerHeading={featuredPerformerState.featuredPerformerHeading}
        performerRailScenes={featuredPerformerState.performerRailScenes}
        thumbnailSize={thumbnailSize}
      >
        {feedState.scenesPending
          ? personalized && pendingScenes
          : titles(t`Recommended Scenes`, scenes, true, vote)}
        {!rankingPending &&
          feedState.libraryId &&
          vrFilter !== 'vr-only' &&
          vrFilter !== 'clips' && (
            <React.Suspense fallback={verticalPlaceholder}>
              <NearbyVerticals
                key={feedState.libraryId}
                libraryId={feedState.libraryId}
                displayed={displayed}
                feed={feed}
                feedback={feedback.items}
              />
            </React.Suspense>
          )}
        {feedState.filmsPending
          ? personalized && pendingFilms
          : titles(t`Recommended Films`, films, wide, vote)}
        {feedState.scenesPending
          ? !personalized && pendingScenes
          : titles(t`New Scenes`, newScenes, true)}
        {feedState.filmsPending
          ? !personalized && pendingFilms
          : titles(t`New Films`, newFilms, wide)}
      </HomepageRecommendationRail>
    </>
  );
  const waiting = (
    <>
      <HomepageContinueWatchingSkeleton columns={columns} thumbnailSize={thumbnailSize} />
      {performerPlaceholder}
    </>
  );
  return (
    <VerticalPlayback.Provider value={vrFilter === 'clips' ? openVertical : undefined}>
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
                personalHistory={recommendationState.latestHistory.filter(
                  (item) => !displayed.has(item.id)
                )}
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
                hasFilmRails={hasTitleRails || canLoad}
                visibleFeed={feed}
                isLoading={rankingPending || catalogPending}
                loadError={feedState.librariesError}
                onRetry={() => void feedState.retryLibraries()}
                noLibraries={feedState.noLibraries}
                isAdmin={feedState.isAdmin}
              />
              {canLoad && (
                <div ref={sentinelRef} className="flex justify-center py-4">
                  <button
                    type="button"
                    disabled={feedState.loadingMore}
                    className="min-h-11 rounded-lg px-5 text-crimson-300 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400"
                    onClick={() => void feedState.loadMore()}
                  >
                    {feedState.loadingMore
                      ? t`Loading…`
                      : feedState.moreError
                        ? t`Try again`
                        : t`Load more`}
                  </button>
                </div>
              )}
            </div>
          </React.Suspense>
        </div>
      </div>
      {playing && verticalItems.length > 0 && (
        <React.Suspense fallback={<p role="status">{t`Loading player…`}</p>}>
          <ClipViewer
            initialId={playing.initial.id}
            items={verticalItems}
            onClose={() => setPlaying(undefined)}
            pending={feedState.loadingMore}
            hasNext={canLoad}
            nextFailed={!!feedState.moreError}
            loadNext={feedState.loadMore}
          />
        </React.Suspense>
      )}
    </VerticalPlayback.Provider>
  );
};

export default Homepage;
