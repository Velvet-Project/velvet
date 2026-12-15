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
import { captureAccount } from '../../user-data/accountState';
import { inUserDataHome } from '../../user-data/userDataHome';
import { useHistorySceneSummaries } from '../../user-data/useHistorySceneSummaries';
import {
  listRecommendationCandidates,
  listAccountRecommendationCandidates,
  type RecommendationOptions,
} from '../../../platform/velvet/recommendationsSdk';
import { keepPreviousData, useQuery, useQueryClient } from '@tanstack/react-query';
import { useCallback, useEffect, useMemo, useRef, useState } from 'react';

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

interface ScopedCursor {
  scope: string;
  cursor: string | null;
}

type HomeVideo = 'vr' | 'flat' | undefined;
type HomeCategory = ReturnType<typeof contentCategoryParameter>;

const HOME_VIDEO_CHOICES: HomeVideo[] = [undefined, 'vr', 'flat'];
const EMPTY_CATALOG: RecommendationScene[] = [];
const EMPTY_CONTINUE_SCENES: SceneWithPlaybackProgress[] = [];
const EMPTY_HISTORY: ViewingHistory[] = [];
/** How long after Home settles the other VR choices load, when the browser has no idle callback. */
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
  priority?: RequestPriority
) => ({
  staleTime: 60_000,
  queryKey: queryKeys.homepageScenes(libraryId, video ?? 'all', category ?? 'all'),
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    listCanonicalScenes(
      libraryId,
      null,
      undefined,
      signal,
      {
        countMode: 'page',
        contentType: 'scene',
        ...(video ? { video } : {}),
        ...(category ? { category } : {}),
      },
      priority ? { priority } : {}
    ),
});

/**
 * Home's performer row: the newest 100 under the VR choice and content category, so a performer
 * shows only with a scene that passes both. Core sorts and limits, so 26k performers
 * stay on the server.
 */
const homePerformersQuery = (
  video: HomeVideo,
  category: HomeCategory,
  priority?: RequestPriority
) => ({
  staleTime: 60_000,
  queryKey: queryKeys.homepagePerformers('created_at', category ?? 'all', video ?? 'all'),
  queryFn: ({ signal }: { signal: AbortSignal }) =>
    listEntityViews('performer', null, signal, 100, undefined, 'created_at', {
      category,
      ...(video ? { video } : {}),
      ...(priority ? { priority } : {}),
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
  const [candidateSeed] = useState(() => crypto.randomUUID());
  const [extraState, setExtraState] = useState<{ scope: string; scenes: RecommendationScene[] }>({
    scope: '',
    scenes: [],
  });
  const [loadingMore, setLoadingMore] = useState(false);
  // Set once load-more has fetched past the first page of catalog scenes, or of recommendation
  // candidates, for a scope. From then on load-more owns that cursor, so a background refetch of
  // the first page must not rewind it.
  const [pagedCursor, setPagedCursor] = useState<ScopedCursor | null>(null);
  const [pagedCandidateCursor, setPagedCandidateCursor] = useState<ScopedCursor | null>(null);
  const librariesQuery = useQuery(librariesQueryOptions());
  const libraryId = browseLibraryId(librariesQuery.data);
  const video = canonicalVideoFilter(vrFilter);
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
  const candidateScope = `${libraryId}:${video ?? 'all'}:${category ?? 'all'}:${personalAccount ?? 'catalog'}:${account.epoch}`;
  const extraScenes = useMemo(
    () => (extraState.scope === candidateScope ? extraState.scenes : []),
    [extraState, candidateScope]
  );
  const activeScope = useRef(candidateScope);
  activeScope.current = candidateScope;
  const loadGeneration = useRef(0);
  const loadingRef = useRef(false);
  const loadCandidates = useCallback(
    (options: RecommendationOptions, signal?: AbortSignal) => {
      const generic = () => listRecommendationCandidates(libraryId, options, signal);
      if (!personalAccount) return generic();
      const token = captureAccount();
      if (token.subject !== personalAccount)
        return Promise.reject(new Error('The recommendation account changed.'));
      return inUserDataHome(
        () => listAccountRecommendationCandidates(libraryId, options, signal),
        generic,
        { fresh: true, fallback: 'error', account: token }
      );
    },
    [libraryId, personalAccount]
  );
  const queryClient = useQueryClient();
  // A VR or category switch keeps the previous page on screen until the new one arrives
  // (keepPreviousData), and the superseded read, left without an observer, is aborted.
  const scenesQuery = useQuery({
    ...homeScenesQuery(libraryId, video, category),
    enabled: Boolean(libraryId),
    refetchInterval: sortingRefetch(60_000),
    placeholderData: keepPreviousData,
  });
  // A film-only library can have results before a single scene is indexed.
  const filmsQuery = useQuery({
    queryKey: queryKeys.homepageFilms(libraryId, video ?? 'all', category ?? 'all'),
    enabled: Boolean(
      libraryId &&
      !scenesQuery.isPlaceholderData &&
      (scenesQuery.data?.items[0]?.contentType || scenesQuery.data?.total === 0)
    ),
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
        { priority: 'low' }
      ),
    staleTime: 60_000,
    refetchInterval: sortingRefetch(60_000),
  });
  const candidatesQuery = useQuery({
    queryKey: queryKeys.recommendationCandidates(
      libraryId,
      video ?? 'all',
      candidateSeed,
      account,
      personalAccount !== null,
      category ?? 'all'
    ),
    queryFn: ({ signal }) =>
      readAccountQuery(account, async () => {
        const page = await loadCandidates(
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
    enabled:
      Boolean(libraryId) &&
      !(initialUserDataPending && recommendationMode === 'off') &&
      (recommendationMode !== 'account' || (!authLoading && !capability.isPending)),
    staleTime: Infinity,
    retry: false,
    placeholderData: (previous, query) =>
      [
        ...accountListKey(queryKeys.recommendationCandidatesRoot(), account),
        personalAccount !== null,
      ].every((part, index) => query?.queryKey[index] === part)
        ? previous
        : undefined,
  });
  useEffect(() => {
    loadGeneration.current++;
    loadingRef.current = false;
    setLoadingMore(false);
  }, [libraryId, video, personalAccount, candidateScope]);
  const performersQuery = useQuery({
    ...homePerformersQuery(video, category),
    refetchInterval: sortingRefetch(false),
    placeholderData: keepPreviousData,
  });
  // Core is still sorting the library into content categories: a list under a
  // category or VR choice can be short until it finishes.
  const contentCategoriesPending = Boolean(
    (!scenesQuery.isPlaceholderData && scenesQuery.data?.contentCategoriesPending) ||
    (!performersQuery.isPlaceholderData && performersQuery.data?.contentCategoriesPending)
  );

  // Once Home shows this choice's own first pages, the other VR choices for the same category load
  // in the background at low priority, so switching VR, flat and All is instant. A fresh page is
  // not read again (staleTime), and a change of choice before the browser is idle cancels it.
  const settled =
    !authLoading &&
    !initialUserDataPending &&
    !continueWatchingLoading &&
    Boolean(libraryId) &&
    scenesQuery.isSuccess &&
    !scenesQuery.isPlaceholderData &&
    !scenesQuery.isFetching &&
    performersQuery.isSuccess &&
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
      for (const other of HOME_VIDEO_CHOICES) {
        if (other === video) continue;
        void queryClient.prefetchQuery(homeScenesQuery(libraryId, other, category, 'low'));
        void queryClient.prefetchQuery(homePerformersQuery(other, category, 'low'));
      }
    });
  }, [settled, libraryId, video, category, queryClient]);

  useEffect(() => {
    setExtraState({ scope: candidateScope, scenes: [] });
  }, [libraryId, video, personalAccount, candidateScope]);

  // A new scope starts again from page 1, and so does a later return to an old scope.
  if (pagedCursor && pagedCursor.scope !== candidateScope) setPagedCursor(null);
  if (pagedCandidateCursor && pagedCandidateCursor.scope !== candidateScope)
    setPagedCandidateCursor(null);
  // Derived during render, so the render that first shows page 1 can already load page 2.
  // A previous choice's page shown while this one loads has the previous choice's cursors, so
  // loading more waits for this choice's own first page.
  const paged = pagedCursor?.scope === candidateScope ? pagedCursor : null;
  const scenesPage = scenesQuery.isPlaceholderData ? undefined : scenesQuery.data;
  const candidatesPage = candidatesQuery.isPlaceholderData ? undefined : candidatesQuery.data;
  const cursor = paged ? paged.cursor : (scenesPage?.nextCursor ?? null);
  const catalogExhausted = paged ? !paged.cursor : Boolean(scenesPage && !scenesPage.nextCursor);
  const pagedCandidates =
    pagedCandidateCursor?.scope === candidateScope ? pagedCandidateCursor : null;
  const candidateCursor = pagedCandidates
    ? pagedCandidates.cursor
    : (candidatesPage?.nextCursor ?? null);

  const newContentPool = useMemo(
    () =>
      mergeHomepageContentPool({
        libraryId,
        catalog: [
          ...(scenesQuery.data?.items ?? []),
          ...(filmsQuery.data?.items.filter((item) => item.contentType === 'film') ?? []),
        ].map(toRecommendationScene),
        candidates:
          candidatesQuery.data?.items.map((item) => ({
            ...toRecommendationScene(item.scene),
            recommendationSources: item.sources,
          })) ?? [],
        extra: extraScenes,
        history,
        watchedSceneVisibility,
        excludedEntities,
      }),
    [
      libraryId,
      candidatesQuery.data,
      excludedEntities,
      extraScenes,
      history,
      scenesQuery.data,
      filmsQuery.data,
      watchedSceneVisibility,
    ]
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

  const fetchMoreFromServer = useCallback(async () => {
    if (!libraryId || (!cursor && !candidateCursor) || loadingRef.current) return [];
    const generation = ++loadGeneration.current;
    const current = () =>
      generation === loadGeneration.current && activeScope.current === candidateScope;
    loadingRef.current = true;
    setLoadingMore(true);
    try {
      if (candidateCursor) {
        try {
          const page = await loadCandidates({
            seed: candidateSeed,
            cursor: candidateCursor,
            limit: 100,
            ...(video ? { video } : {}),
            ...(category ? { category } : {}),
          });
          if (!current()) return [];
          const scenes = page.items.map((item) => ({
            ...toRecommendationScene(item.scene),
            recommendationSources: item.sources,
          }));
          setPagedCandidateCursor({ scope: candidateScope, cursor: page.nextCursor });
          setExtraState((current) => ({
            scope: candidateScope,
            scenes: [...(current.scope === candidateScope ? current.scenes : []), ...scenes],
          }));
          return scenes;
        } catch {
          if (!current()) return [];
          setPagedCandidateCursor({ scope: candidateScope, cursor: null });
        }
      }
      if (!cursor) return [];
      const page = await listCanonicalScenes(libraryId, cursor, undefined, undefined, {
        countMode: 'page',
        contentType: 'scene',
        ...(video ? { video } : {}),
        ...(category ? { category } : {}),
      });
      if (!current()) return [];
      const scenes = page.items.map(toRecommendationScene);
      setExtraState((current) => ({
        scope: candidateScope,
        scenes: [...(current.scope === candidateScope ? current.scenes : []), ...scenes],
      }));
      setPagedCursor({ scope: candidateScope, cursor: page.nextCursor });
      return scenes;
    } catch {
      return [];
    } finally {
      if (current()) {
        loadingRef.current = false;
        setLoadingMore(false);
      }
    }
  }, [
    cursor,
    candidateCursor,
    libraryId,
    video,
    category,
    candidateSeed,
    loadCandidates,
    candidateScope,
  ]);

  const performersData = useMemo(
    () => ({ findPerformers: { performers: performersQuery.data?.entities ?? [] } }),
    [performersQuery.data]
  );
  const sessionMode: SessionMode = getSessionMode();
  const isLoading =
    !filterContent ||
    librariesQuery.isPending ||
    (Boolean(libraryId) && (scenesQuery.isPending || candidatesQuery.isPending));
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
    candidateScope,
    performersData,
    filmsPending: filmsQuery.isLoading,
    performersPending: Boolean(
      libraryId && (performersQuery.isLoading || performersQuery.isPlaceholderData)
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
    loadingMore,
    serverExhausted: catalogExhausted && !candidateCursor,
    recentContentPool: homepageRecentPool(newContentPool),
    recommendationFallback: candidatesQuery.isError,
    retryRecommendations: candidatesQuery.refetch,
    candidateSeed,
    fetchMoreFromServer,
  };
}
