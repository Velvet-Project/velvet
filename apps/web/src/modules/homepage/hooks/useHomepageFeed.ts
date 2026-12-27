import { preloadSceneGrid } from '../../../app/appShellPreload';
import { useHomeContentFilter } from './useHomeContentFilter';
import {
  userDataCapabilityQueryOptions,
  userDataStatusQueryOptions,
} from '../../../platform/velvet/userDataCapability';
import { useSessionAuth } from '../../../app/context/SessionAuthProvider';
import {
  accountListKey,
  readAccountQuery,
  useAccountKey,
} from '../../../platform/query/accountQueries';
import { accountSubject } from '../../../platform/query/accountSubject';
import { captureAccount, currentPin } from '../../user-data/accountState';
import { readRecommendationHome } from '../../user-data/userDataHome';
import { useHistorySceneSummaries } from '../../user-data/useHistorySceneSummaries';
import {
  listRecommendationCandidates,
  listAccountRecommendationCandidates,
  type RecommendationOptions,
} from '../../../platform/velvet/recommendationsSdk';
import {
  keepPreviousData,
  useInfiniteQuery,
  useQuery,
  useQueryClient,
  queryOptions,
} from '@tanstack/react-query';
import { useCallback, useEffect, useMemo, useState } from 'react';

import { listCanonicalScenes } from '../../../platform/velvet/canonicalScenesSdk';
import type { ContentFilter, VRFilter, WatchedSceneVisibility } from '../../../types/filters';
import type { ExcludedEntities } from '../../../platform/settings/entityExclusions';
import type {
  SessionMode,
  ViewingHistory,
  Scene as RecommendationScene,
} from '../../../utils/recommendations';
import { getSessionMode } from '../../../utils/recommendations';
import { useContinueWatching } from '../../../hooks/usePlaybackProgress';
import { canonicalVideoFilter } from '../../../utils/canonicalVideoFilter';
import { contentCategoryParameter } from '../../../utils/browseFilters';
import {
  CONTINUE_WATCHING_HISTORY_WINDOW,
  homepageContinueWatching,
  homepageRecentPool,
  latestViewingHistory,
  mergeHomepageContentPool,
  toRecommendationScene,
  type SceneWithPlaybackProgress,
} from '../homeFeedCore';
import { listEntityViews } from '../../../platform/velvet/catalogViewModels';
import { librariesQueryOptions, browseLibraryId } from '../../../platform/velvet/librarySelection';
import { HOME_CONTINUE_LIMIT } from '../../../platform/query/continueWatchingQueryOptions';
import { queryKeys } from '../../../platform/query/keys';
import { randomUUID } from '../../../utils/randomUUID';

type HomeVideo = 'vr' | 'flat' | undefined;
type HomeCategory = ReturnType<typeof contentCategoryParameter>;

const EMPTY_CATALOG: RecommendationScene[] = [];
const EMPTY_CONTINUE_SCENES: SceneWithPlaybackProgress[] = [];
const EMPTY_HISTORY: ViewingHistory[] = [];
/** How long after Home settles the scene grid code preloads, when the browser has no idle callback. */
export const HOME_PREFETCH_DELAY_MS = 1500;
/** How often Home reads again while Core is still sorting the library into categories. */
export const HOME_SORTING_REFETCH_MS = 5000;

/** Home's scene and performer reads poll faster while Core says the library is being sorted. */
const sortingRefetch =
  (settled: number | false) =>
  ({ state }: { state: { data?: { contentCategoriesPending?: boolean } } }) =>
    state.data?.contentCategoriesPending ? HOME_SORTING_REFETCH_MS : settled;

/** Home's first page of catalog scenes for a VR choice and content category. */
const homeScenesQuery = (
  libraryId: string,
  video: HomeVideo,
  category: HomeCategory,
  clips: boolean
) => ({
  staleTime: 60_000,
  queryKey: queryKeys.homepageScenes(
    libraryId,
    clips ? 'clips' : (video ?? 'all'),
    category ?? 'all'
  ),
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    listCanonicalScenes(
      libraryId,
      null,
      undefined,
      signal,
      {
        countMode: 'page',
        contentType: 'scene',
        ...(clips ? { orientation: 'portrait' as const } : {}),
        limit: 48,
        ...(video ? { video } : {}),
        ...(category ? { category } : {}),
      },
      { priority: 'high' }
    ),
});

/**
 * Home's performer row: the newest 100 under the VR choice and content category, so a performer
 * shows only with a scene that passes both. Core sorts and limits, so 26k performers
 * stay on the server.
 */
const homePerformersQuery = (libraryId: string, video: HomeVideo, category: HomeCategory) => ({
  staleTime: 60_000,
  queryKey: queryKeys.homepagePerformers(
    'created_at',
    category ?? 'all',
    video ?? 'all',
    libraryId
  ),
  enabled: Boolean(libraryId),
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    listEntityViews('performer', null, signal, 100, undefined, 'created_at', {
      libraryId,
      category,
      ...(video ? { video } : {}),
    }),
});

// An idle callback can run immediately while Home is waiting on network I/O.
// Give the visible cards a head start before scheduling speculative grid reads.
const whenIdle = (work: () => void): (() => void) => {
  let idle: number | undefined;
  const timer = setTimeout(() => {
    if (window.requestIdleCallback)
      idle = window.requestIdleCallback(work, { timeout: HOME_PREFETCH_DELAY_MS });
    else work();
  }, HOME_PREFETCH_DELAY_MS);
  return () => {
    clearTimeout(timer);
    if (idle !== undefined) window.cancelIdleCallback(idle);
  };
};

interface UseHomepageFeedOptions {
  recommendationMode?: 'off' | 'local' | 'account';
  history: ViewingHistory[];
  contentCategory: ContentFilter;
  vrFilter: VRFilter;
  watchedSceneVisibility: WatchedSceneVisibility;
  excludedEntities?: ExcludedEntities;
}

export function useHomepageFeed({
  recommendationMode = 'off',
  history,
  contentCategory,
  vrFilter,
  watchedSceneVisibility,
  excludedEntities,
}: UseHomepageFeedOptions) {
  const {
    scenes: continueWatchingProgress,
    isLoading: continueWatchingLoading,
    userDataUnavailable,
    isAdmin,
  } = useContinueWatching();
  // Every unfinished resume, before Continue's display threshold and cap: Watch again must not show
  // a scene the viewer has restarted, even one too barely started to list.
  const resumingSceneIds = useMemo(
    () =>
      new Set(
        continueWatchingProgress
          .filter((entry) => !entry.completed && entry.positionSeconds > 0)
          .map((entry) => entry.sceneId)
      ),
    [continueWatchingProgress]
  );
  const [candidateSeed] = useState(() => randomUUID());
  const librariesQuery = useQuery(librariesQueryOptions());
  const libraryId = browseLibraryId(librariesQuery.data);
  const video = canonicalVideoFilter(vrFilter);
  // Only the catalog can filter orientation before pagination.
  const clips = vrFilter === 'clips';
  const videoKey = clips ? 'clips' : (video ?? 'all');
  // Core drops what the content category hides from every list below, so pages stay full.
  const filterContent = useHomeContentFilter(contentCategory);
  const category = contentCategoryParameter(contentCategory);
  const {
    user,
    isAuthenticated,
    isLoading: authLoading,
    initialUserDataPending,
  } = useSessionAuth();
  const account = useAccountKey();
  const signedIn = isAuthenticated && !authLoading && account.subject !== null;
  const userDataStatus = useQuery({
    ...userDataStatusQueryOptions(),
    enabled: signedIn && continueWatchingProgress.length > 0,
  });
  const continueHide = signedIn && userDataStatus.data?.continueHide === true;
  const capability = useQuery({
    ...userDataCapabilityQueryOptions(),
    enabled: recommendationMode === 'account',
    refetchInterval: 30_000,
  });
  const personalAccount =
    recommendationMode === 'account' && !authLoading && capability.data === true
      ? accountSubject(user)
      : null;
  const client = useQueryClient();
  const loadCandidates = useCallback(
    (id: string, options: RecommendationOptions, signal?: AbortSignal) => {
      const generic = async () => {
        const actual =
          id === 'default' ? browseLibraryId(await client.fetchQuery(librariesQueryOptions())) : id;
        if (!actual) throw new Error('No browse library available.');
        const page = await listRecommendationCandidates(actual, options, signal);
        return { ...page, libraryId: actual };
      };
      if (!personalAccount) return generic();
      const token = captureAccount();
      if (token.subject !== personalAccount)
        return Promise.reject(new Error('The recommendation account changed.'));
      return readRecommendationHome(
        token,
        () => listAccountRecommendationCandidates(id, options, signal),
        generic
      );
    },
    [personalAccount, client]
  );

  const openingQuery = useCallback(
    (id: string) =>
      queryOptions({
        staleTime: Infinity,
        retry: false,
        queryKey: queryKeys.recommendationCandidates(
          id,
          videoKey,
          candidateSeed,
          account,
          personalAccount !== null,
          category ?? 'all'
        ),
        queryFn: ({ signal }) =>
          readAccountQuery(account, async () => {
            const page = await loadCandidates(
              id,
              {
                seed: candidateSeed,
                // Rank up to 20 picks alongside the recent catalog. Leave the
                // larger 100-item reads for explicit cursor pagination.
                limit: 48,
                ...(video ? { video } : {}),
                ...(category ? { category } : {}),
              },
              signal
            );
            if (!Array.isArray(page?.items))
              throw new Error('Recommendation candidates are unavailable.');
            return page;
          }),
      }),
    [account, candidateSeed, category, loadCandidates, personalAccount, video, videoKey]
  );
  // A pinned account can start before the library list arrives. Keep the
  // speculative page isolated until both sides select the same library.
  const early = useQuery({
    ...openingQuery('default'),
    enabled: (query) =>
      Boolean(
        !clips &&
        personalAccount &&
        currentPin() &&
        (librariesQuery.isPending || (libraryId && query.state.data?.libraryId === libraryId))
      ),
    gcTime: 0,
  });
  const useEarly = Boolean(
    personalAccount &&
    ((!early.data && early.isFetching) || (libraryId && early.data?.libraryId === libraryId))
  );
  // Older servers and a changed default fall back to the explicit library.
  const explicit = useQuery({
    ...openingQuery(libraryId),
    enabled:
      !clips &&
      !useEarly &&
      Boolean(libraryId) &&
      !(initialUserDataPending && recommendationMode === 'off') &&
      (recommendationMode !== 'account' || (!authLoading && !capability.isPending)),

    placeholderData: (previous, query) =>
      !clips &&
      [
        ...accountListKey(queryKeys.recommendationCandidatesRoot(), account),
        personalAccount !== null,
      ].every((part, index) => query?.queryKey[index] === part)
        ? previous
        : undefined,
  });
  const candidatesQuery = useEarly ? early : explicit;
  // A VR or category switch keeps the previous page on screen until the new one arrives
  // (keepPreviousData), and the superseded read, left without an observer, is aborted.
  const scenesQuery = useQuery({
    ...homeScenesQuery(libraryId, video, category, clips),
    enabled: Boolean(libraryId),
    refetchInterval: sortingRefetch(60_000),
    placeholderData: clips ? undefined : keepPreviousData,
  });
  // A film-only library can have results before a single scene is indexed.
  const filmsQuery = useQuery({
    queryKey: queryKeys.homepageFilms(libraryId, videoKey, category ?? 'all'),
    enabled: !clips && Boolean(libraryId),
    queryFn: ({ signal }) =>
      listCanonicalScenes(
        libraryId,
        null,
        undefined,
        signal,
        {
          countMode: 'page',
          contentType: 'film',
          sort: 'created_at',
          direction: 'desc',
          limit: 24,
          ...(video ? { video } : {}),
          ...(category ? { category } : {}),
        },
        { priority: 'auto' }
      ),
    staleTime: 60_000,
    refetchInterval: sortingRefetch(60_000),
  });
  // Later pages are independent of the opening pool. Appending a page must
  // never re-rank a card above the viewer or invalidate the initial cursors.
  const firstPage = {
    picks: candidatesQuery.data?.nextCursor ?? null,
    scene: scenesQuery.data?.nextCursor ?? null,
    film: filmsQuery.data?.nextCursor ?? null,
  };
  const more = useInfiniteQuery({
    queryKey: queryKeys.recommendationCandidates(
      libraryId,
      videoKey,
      candidateSeed,
      account,
      personalAccount !== null,
      category ?? 'all',
      'more'
    ),
    enabled: false,
    retry: false,
    gcTime: 0,
    initialPageParam: firstPage,
    queryFn: ({ pageParam, signal }) =>
      readAccountQuery(account, async () => {
        const filters = { video, category, limit: 48 };
        if (pageParam.picks) {
          const page = await loadCandidates(
            libraryId,
            { ...filters, seed: candidateSeed, cursor: pageParam.picks },
            signal
          );
          return {
            items: page.items.map((item) => ({
              ...toRecommendationScene(item.scene),
              recommendationSources: item.sources,
            })),
            next: { ...pageParam, picks: page.nextCursor ?? null },
          };
        }
        const next = { ...pageParam };
        const pages = await Promise.all(
          (['scene', 'film'] as const).map(async (contentType) => {
            const cursor = pageParam[contentType];
            if (!cursor) return [];
            const page = await listCanonicalScenes(libraryId, cursor, undefined, signal, {
              ...filters,
              ...(clips ? { orientation: 'portrait' as const } : {}),
              contentType,
              countMode: 'page',
              ...(contentType === 'film'
                ? { sort: 'created_at' as const, direction: 'desc' as const, limit: 24 }
                : {}),
            });
            next[contentType] = page.nextCursor ?? null;
            return page.items.map(toRecommendationScene);
          })
        );
        return { items: pages.flat(), next };
      }),
    getNextPageParam: ({ next }, _pages, last, previous) => {
      const cursor = { ...next };
      const consumed = last.picks ? (['picks'] as const) : (['scene', 'film'] as const);
      for (const kind of consumed)
        if (previous.some((page) => page[kind] === cursor[kind])) cursor[kind] = null;
      return cursor.picks || cursor.scene || cursor.film ? cursor : undefined;
    },
  });
  const extraPages = useMemo(
    () =>
      more.data?.pages.map((page) =>
        mergeHomepageContentPool({
          libraryId,
          catalog: [],
          candidates: [],
          extra: page.items,
          history,
          watchedSceneVisibility,
          excludedEntities,
        })
      ) ?? [],
    [more.data, libraryId, history, watchedSceneVisibility, excludedEntities]
  );
  const performersQuery = useQuery({
    ...homePerformersQuery(libraryId, video, category),
    enabled: !clips && Boolean(libraryId),
    refetchInterval: sortingRefetch(false),
    placeholderData: (previous, query) =>
      query?.queryKey.at(-1) === libraryId ? previous : undefined,
  });
  // Core is still sorting the library into content categories: a list under a
  // category or VR choice can be short until it finishes.
  const contentCategoriesPending = Boolean(
    (!scenesQuery.isPlaceholderData && scenesQuery.data?.contentCategoriesPending) ||
    (!performersQuery.isPlaceholderData && performersQuery.data?.contentCategoriesPending)
  );

  // Warm the grid code only. Other video filters fetch on demand.
  const settled =
    !authLoading &&
    !initialUserDataPending &&
    !continueWatchingLoading &&
    Boolean(libraryId) &&
    scenesQuery.isSuccess &&
    !scenesQuery.isPlaceholderData &&
    !scenesQuery.isFetching &&
    (clips || performersQuery.isSuccess) &&
    !performersQuery.isPlaceholderData &&
    !performersQuery.isFetching &&
    !candidatesQuery.isFetching;
  useEffect(() => {
    if (
      !settled ||
      (navigator as Navigator & { connection?: { saveData?: boolean } }).connection?.saveData
    )
      return;
    return whenIdle(() => {
      if (document.hidden) return;
      preloadSceneGrid();
    });
  }, [settled]);

  const catalog = useMemo(
    () =>
      [
        ...(scenesQuery.data?.items ?? []),
        ...(filmsQuery.data?.items.filter((item) => item.contentType === 'film') ?? []),
      ].map(toRecommendationScene),
    [scenesQuery.data, filmsQuery.data]
  );
  const newContentPool = useMemo(
    () =>
      mergeHomepageContentPool({
        libraryId,
        catalog,
        candidates:
          candidatesQuery.data?.items.map((item) => ({
            ...toRecommendationScene(item.scene),
            recommendationSources: item.sources,
          })) ?? [],
        extra: EMPTY_CATALOG,
        history,
        watchedSceneVisibility,
        excludedEntities,
      }),
    [libraryId, candidatesQuery.data, excludedEntities, history, catalog, watchedSceneVisibility]
  );
  // Core includes current summaries. Keep this rail independent of recommendation,
  // film and catalog updates unless a local progress entry needs a lookup.
  const fallbackCatalog = continueWatchingProgress.some(({ scene }) => !scene)
    ? newContentPool
    : EMPTY_CATALOG;
  const continueCatalog = useMemo(
    () => [
      ...fallbackCatalog,
      ...continueWatchingProgress.flatMap(({ scene }) =>
        scene ? [toRecommendationScene(scene)] : []
      ),
    ],
    [continueWatchingProgress, fallbackCatalog]
  );
  const continueHistory = useMemo(() => {
    if (recommendationMode === 'off' || !continueWatchingProgress.length || !history.length) {
      return EMPTY_HISTORY;
    }
    const needsSummary = new Set(
      continueWatchingProgress
        .filter(
          ({ scene, completed, positionSeconds }) => !scene && !completed && positionSeconds > 0
        )
        .map(({ sceneId }) => sceneId)
    );
    if (!needsSummary.size) return EMPTY_HISTORY;
    return latestViewingHistory(history, CONTINUE_WATCHING_HISTORY_WINDOW).filter(({ id }) =>
      needsSummary.has(id)
    );
  }, [continueWatchingProgress, history, recommendationMode]);
  const { summaries: continueSummaries, loading: continueSummariesLoading } =
    useHistorySceneSummaries(continueHistory);

  const continueWatchingScenes = useMemo(() => {
    if (!filterContent || continueWatchingProgress.length === 0) return EMPTY_CONTINUE_SCENES;
    // Redirect a merged item's card for this render while keeping its stored position and scene ID.
    const requested = new Set(continueHistory.map(({ id }) => id));
    const progress = continueSummaries
      ? continueWatchingProgress.flatMap((entry) => {
          if (!requested.has(entry.sceneId)) return [entry];
          const survivor = continueSummaries.get(entry.sceneId);
          return survivor ? [{ ...entry, sceneId: survivor.id }] : [];
        })
      : continueWatchingProgress;
    const known = new Set(continueCatalog.map(({ id }) => id));
    const items = homepageContinueWatching(
      {
        progress,
        pool: continueSummaries
          ? [...continueCatalog, ...Array.from(continueSummaries.values(), toRecommendationScene)]
          : continueCatalog,
        latestHistory:
          continueSummaries || continueSummariesLoading
            ? EMPTY_HISTORY
            : continueHistory.filter(({ id }) => !known.has(id)),
        contentCategory,
        vrFilter,
        excludedEntities,
      },
      filterContent
    );
    if (!continueSummaries) return items.slice(0, HOME_CONTINUE_LIMIT);

    const displayed = new Set<string>();
    return items
      .filter(({ id }) => {
        if (displayed.has(id)) return false;
        displayed.add(id);
        return true;
      })
      .slice(0, HOME_CONTINUE_LIMIT);
  }, [
    contentCategory,
    filterContent,
    continueCatalog,
    continueHistory,
    continueSummaries,
    continueSummariesLoading,
    continueWatchingProgress,
    excludedEntities,
    vrFilter,
  ]);

  // Blocked performers are left out here, because the read is the same for everyone. The row of up to 100 gets shorter.
  const performersData = useMemo(() => {
    const blocked = new Set(excludedEntities?.performers.map(({ id }) => id));
    const performers = clips ? [] : (performersQuery.data?.entities ?? []);
    return { findPerformers: { performers: performers.filter(({ id }) => !blocked.has(id)) } };
  }, [clips, performersQuery.data, excludedEntities]);
  const sessionMode: SessionMode = getSessionMode();
  const isLoading =
    !filterContent ||
    librariesQuery.isPending ||
    (Boolean(libraryId) &&
      (clips
        ? scenesQuery.isPending
        : candidatesQuery.isPending || (scenesQuery.isPending && filmsQuery.isPending)));
  // A failed libraries read is not "no libraries" and not an empty filter result.
  const librariesError = librariesQuery.isError && !librariesQuery.data;
  const noLibraries = librariesQuery.isSuccess && !libraryId;
  const { refetch: refetchLibraries } = librariesQuery;
  const retryLibraries = useCallback(async () => {
    await refetchLibraries();
  }, [refetchLibraries]);
  // Saved progress exists but its scenes are not resolved yet, so the rail may still appear.
  const continueWatchingPending =
    continueWatchingLoading ||
    (continueWatchingScenes.length === 0 &&
      (isLoading || continueSummariesLoading) &&
      continueWatchingProgress.some(
        (progress) => !progress.completed && progress.positionSeconds > 0
      ));

  return {
    libraryId,

    extraPages,
    hasMore: more.data
      ? more.hasNextPage
      : Boolean(firstPage.picks || firstPage.scene || firstPage.film),
    loadingMore: more.isFetching,
    moreError: more.isError,
    loadMore: async () => {
      await more.fetchNextPage({ cancelRefetch: false });
    },
    performersData,
    scenesPending: scenesQuery.isLoading,
    filmsPending: filmsQuery.isLoading,
    performersPending: Boolean(
      !clips && libraryId && (performersQuery.isLoading || performersQuery.isPlaceholderData)
    ),
    discoveryPending: Boolean(
      libraryId &&
      (authLoading ||
        scenesQuery.isPlaceholderData ||
        candidatesQuery.isPlaceholderData ||
        // The startup preference is off until the account read resolves.
        initialUserDataPending)
    ),
    newContentPool,
    contentCategoriesPending,
    continueWatchingScenes,
    continueHide,
    resumingSceneIds,
    userDataUnavailable,
    isAdmin,
    continueWatchingPending,
    // Background refetches keep the current feed on screen; only the first load blocks it.
    isLoading,
    librariesError,
    noLibraries,
    retryLibraries,
    sessionMode,
    recentContentPool: homepageRecentPool(newContentPool),
    recommendationFallback: candidatesQuery.isError,
    retryRecommendations: candidatesQuery.refetch,
    candidateSeed,
  };
}
