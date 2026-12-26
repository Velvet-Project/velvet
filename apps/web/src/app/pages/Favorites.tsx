import { useBrowseReady } from '../../platform/performance/useJourney';
import React, { useEffect, useMemo, useRef, useState } from 'react';
import { clearCurrentAccountFavorites } from '../../utils/favorites';
import { useReducedMotion } from '../../platform/velvet/webMotionPolicy';
import { useSettings } from '../context/SettingsProvider';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { useAppScrollSurface } from '../context/AppScrollSurfaceContext';
import { useSessionHistory } from '../../hooks/useSessionHistory';
import { useFavorites } from '../../hooks/useFavorites';
import SavedSceneCard from '../../components/SavedSceneCard';
import PerformerAvatar from '../../components/PerformerAvatar';
import StudioAvatar from '../../components/StudioAvatar';
import {
  BookmarkIcon,
  TrashIcon,
  FilmIcon,
  MagnifyingGlassIcon,
  UserIcon,
  BuildingOfficeIcon,
  TagIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
} from '@heroicons/react/24/outline';
import { toCanonicalScene } from '../../components/sceneCardScene';
import { isVerticalScene } from '../../modules/browse/verticalVideo';
import { posterGridClassName, sceneGridClassName } from '../../components/sceneGridLayout';
import { Link, useLocation, useNavigate } from '@tanstack/react-router';

import { t } from '@lingui/core/macro';
import { useAppLocale } from '../../i18n/LinguiAppProvider';
import CollectionNavigation from '../../components/CollectionNavigation';

import { useAccountSavedSearches } from '../../platform/query/savedSearchQueryOptions';
import { useAccountClips } from '../../platform/query/clipQueryOptions';

import type { HistoryGridRow } from '../../components/HistoryGrid';
import { useHistorySceneSummaries } from '../../modules/user-data/useHistorySceneSummaries';
import {
  DEFAULT_EXCLUDED_ENTITIES,
  filterScenesByExcludedEntities,
} from '../../platform/settings/entityExclusions';
import { filterContent, filterVRContent } from '../../utils/contentCategory';

// Load each tab's rows when the viewer opens it.
const ClipsSection = React.lazy(() => import('../../components/ClipsSection'));
const SavedSearchesSection = React.lazy(() => import('../../components/SavedSearchesSection'));
const HistoryGrid = React.lazy(() => import('../../components/HistoryGrid'));

const favoriteTabs = ['all', 'scenes', 'performers', 'studios', 'tags', 'history'] as const;
type FavoriteTab = (typeof favoriteTabs)[number];
type CollectionTab = FavoriteTab | 'saved-searches' | 'clips';

const tabLabel = (tab: CollectionTab): string => {
  switch (tab) {
    case 'all':
      return t`All`;
    case 'scenes':
      return t`Scenes`;
    case 'performers':
      return t`Performers`;
    case 'studios':
      return t`Studios`;
    case 'tags':
      return t`Tags`;
    case 'history':
      return t`History`;
    case 'saved-searches':
      return t`Saved searches`;
    case 'clips':
      return t`Saved clips`;
  }
};

// One whole sentence per tab, so each language can word it its own way.
const emptyTabText = (tab: Exclude<FavoriteTab, 'all'>): { title: string; hint: string } => {
  switch (tab) {
    case 'scenes':
      return {
        title: t`No scenes saved yet`,
        hint: t`Save scenes while browsing and they will appear here.`,
      };
    case 'performers':
      return {
        title: t`No performers saved yet`,
        hint: t`Save performers while browsing and they will appear here.`,
      };
    case 'studios':
      return {
        title: t`No studios saved yet`,
        hint: t`Save studios while browsing and they will appear here.`,
      };
    case 'tags':
      return {
        title: t`No tags saved yet`,
        hint: t`Save tags while browsing and they will appear here.`,
      };
    case 'history':
      return {
        title: t`No viewing history yet`,
        hint: t`Scenes you watch will appear here.`,
      };
  }
};

const Favorites: React.FC = () => {
  const savedSearches = useAccountSavedSearches();
  const clips = useAccountClips();
  const {
    search: { tab: requestedTab },
  } = useLocation();
  const activeTab =
    (requestedTab === 'saved-searches' && savedSearches.available) ||
    (requestedTab === 'clips' && clips.available)
      ? requestedTab
      : (favoriteTabs.find((tab) => tab === requestedTab) ?? 'all');
  const { locale } = useAppLocale();
  const activeTabLink = useRef<HTMLAnchorElement>(null);
  useEffect(() => {
    const link = activeTabLink.current;
    const strip = link?.parentElement;
    if (!link || !strip || strip.scrollWidth <= strip.clientWidth) return;
    const tab = link.getBoundingClientRect();
    const viewport = strip.getBoundingClientRect();
    // Both DOM rectangles and scrollBy use physical coordinates. In RTL a tab
    // clipped on the left already yields the negative delta needed to reveal it.
    const left =
      tab.left < viewport.left ? tab.left - viewport.left : Math.max(0, tab.right - viewport.right);
    if (left !== 0) strip.scrollBy({ left });
  }, [activeTab, locale]);
  const [pagination, setPagination] = useState<{ tab: CollectionTab; page: number }>({
    tab: activeTab,
    page: 1,
  });
  const requestedPage = pagination.tab === activeTab ? pagination.page : 1;
  const {
    thumbnailSize,
    contentCategory,
    vrFilter,
    excludedEntities = DEFAULT_EXCLUDED_ENTITIES,
  } = useSettings();
  const { user, isAuthenticated } = useSessionAuth();
  const { favorites, initialLoadPending, isLoading } = useFavorites();
  const totalSavedItems =
    favorites.scenes.length +
    favorites.performers.length +
    favorites.studios.length +
    favorites.tags.length;
  // Only a completely empty saved collection needs history for its empty state.
  const showHistory =
    activeTab === 'history' ||
    activeTab === 'all' ||
    (!initialLoadPending &&
      totalSavedItems === 0 &&
      activeTab !== 'saved-searches' &&
      activeTab !== 'clips');
  const { history } = useSessionHistory(true, showHistory);
  const scrollSurface = useAppScrollSurface();
  const reducedMotion = useReducedMotion();
  const { summaries, loading: historyLoading } = useHistorySceneSummaries(
    showHistory ? history : []
  );
  const historyItems = useMemo(() => {
    if (!showHistory || historyLoading) return [];

    const blockedIds = new Set(excludedEntities.scenes.map(({ id }) => id));
    const rows: HistoryGridRow[] = history
      .filter((entry) => !blockedIds.has(entry.id))
      .map((entry) => ({
        entry,
        scene: entry.unavailable ? undefined : summaries ? summaries.get(entry.id) : entry,
      }));
    const scenes = rows.flatMap(({ scene }) => (scene ? [scene] : []));
    const visible = new Set(
      filterScenesByExcludedEntities(
        filterVRContent(filterContent(scenes, contentCategory), vrFilter),
        excludedEntities
      )
    );

    // Keep catalog omissions as date-only rows. Filter before counting or slicing the timeline.
    return rows
      .filter(({ scene }) => !scene || visible.has(scene))
      .sort((a, b) => b.entry.viewedAt - a.entry.viewedAt);
  }, [
    showHistory,
    history,
    historyLoading,
    summaries,
    contentCategory,
    vrFilter,
    excludedEntities,
  ]);
  const hasAnyCollectionContent = totalSavedItems > 0 || historyItems.length > 0;

  // Get display name for the header
  const getFavoritesTitle = () => {
    if (isAuthenticated && user?.profile) {
      // Try different fields in order of preference
      const profile = user.profile as any; // OIDC profile can have various fields
      const name =
        profile.name ||
        profile.preferred_username ||
        profile.given_name ||
        profile.email?.split('@')[0] ||
        'Your';

      // Capitalize first letter if needed
      const displayName = name.charAt(0).toUpperCase() + name.slice(1);

      // Add possessive form
      return displayName.endsWith('s') ? `${displayName}'` : `${displayName}'s`;
    }
    return 'My';
  };

  // Items per page based on content type and thumbnail size
  const getItemsPerPage = (type: string) => {
    if (type === 'tags') return 100; // Show more tags as requested
    if (type === 'scenes' || type === 'history') {
      switch (thumbnailSize) {
        case 'small':
          return 42; // 6 columns * 7 rows
        case 'large':
          return 16; // 4 columns * 4 rows
        default:
          return 30; // 5 columns * 6 rows
      }
    }
    // For performers and studios
    switch (thumbnailSize) {
      case 'small':
        return 36; // 6 columns * 6 rows
      case 'large':
        return 16; // 4 columns * 4 rows
      default:
        return 24; // 6 columns * 4 rows
    }
  };

  // Get grid classes based on thumbnail size for scenes
  const verticalFavorites =
    favorites.scenes.length > 0 &&
    favorites.scenes.every((scene) =>
      isVerticalScene(scene.width === undefined ? toCanonicalScene(scene) : scene)
    );
  const getSceneGridClasses = (vertical = verticalFavorites) =>
    vertical
      ? posterGridClassName
      : thumbnailSize === 'large'
        ? 'grid grid-cols-1 gap-5 sm:grid-cols-2 md:grid-cols-3 xl:grid-cols-4'
        : thumbnailSize === 'small'
          ? 'grid grid-cols-2 gap-3 sm:grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6 2xl:grid-cols-7'
          : sceneGridClassName;

  const getPerformerGridClasses = () => {
    switch (thumbnailSize) {
      case 'small':
        return 'grid grid-cols-3 md:grid-cols-4 lg:grid-cols-6 gap-3';
      case 'large':
        return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-4';
      default:
        return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-5 gap-3'; // standard
    }
  };

  // Get grid classes based on thumbnail size for studios
  const getStudioGridClasses = () => {
    switch (thumbnailSize) {
      case 'small':
        return 'grid grid-cols-3 md:grid-cols-4 lg:grid-cols-5 xl:grid-cols-6 gap-4';
      case 'large':
        return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-4';
      default:
        return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-6 gap-4'; // standard
    }
  };

  const tabItems =
    activeTab === 'history'
      ? historyItems
      : activeTab === 'all' || activeTab === 'saved-searches' || activeTab === 'clips'
        ? null
        : favorites[activeTab];
  const itemsPerPage = getItemsPerPage(activeTab);
  const totalPages = tabItems ? Math.ceil(tabItems.length / itemsPerPage) : 1;
  const currentPage =
    activeTab === 'history' ? Math.min(requestedPage, Math.max(1, totalPages)) : requestedPage;

  // Pagination navigation
  const goToPage = (page: number) => {
    setPagination({ tab: activeTab, page });
    // The app shell scrolls inside its main element, not the window.
    (scrollSurface ?? window).scrollTo({ top: 0, behavior: reducedMotion ? 'auto' : 'smooth' });
  };

  const navigate = useNavigate();
  const tabs = (
    [
      {
        key: 'all',
        label: tabLabel('all'),
        icon: BookmarkIcon,
        count:
          favorites.scenes.length +
          favorites.performers.length +
          favorites.studios.length +
          favorites.tags.length,
      },
      {
        key: 'scenes',
        label: tabLabel('scenes'),
        icon: FilmIcon,
        count: favorites.scenes.length,
      },
      {
        key: 'performers',
        label: tabLabel('performers'),
        icon: UserIcon,
        count: favorites.performers.length,
      },
      {
        key: 'studios',
        label: tabLabel('studios'),
        icon: BuildingOfficeIcon,
        count: favorites.studios.length,
      },
      {
        key: 'tags',
        label: tabLabel('tags'),
        icon: TagIcon,
        count: favorites.tags.length,
      },
      {
        key: 'history',
        label: tabLabel('history'),
        icon: FilmIcon,
        count: !showHistory || historyLoading ? undefined : historyItems.length,
      },
      {
        key: 'saved-searches',
        label: tabLabel('saved-searches'),
        icon: MagnifyingGlassIcon,
        count: savedSearches.query.data?.length,
        available: savedSearches.available,
      },
      {
        key: 'clips',
        label: tabLabel('clips'),
        icon: FilmIcon,
        count: clips.query.data?.length,
        available: clips.available,
      },
    ] as const
  ).filter((tab) => !('available' in tab) || tab.available);

  const handleClearAll = async () => {
    if (
      window.confirm(
        t`Are you sure you want to clear all saved items? This action cannot be undone.`
      )
    ) {
      try {
        await clearCurrentAccountFavorites();
      } catch (e) {
        // The account changed meanwhile: nothing of the new account was touched.
        console.warn('Saved items were not cleared:', e);
      }
    }
  };

  useBrowseReady(
    !(initialLoadPending ?? isLoading) &&
      (activeTab !== 'history' || !historyLoading) &&
      (activeTab !== 'saved-searches' || !savedSearches.query.isLoading) &&
      (activeTab !== 'clips' || !clips.query.isLoading)
  );
  if (initialLoadPending ?? isLoading) {
    return (
      <div className="min-h-screen bg-noir-950 text-pearl-100">
        <div className="max-w-7xl mx-auto px-4 py-8">
          <div className="flex items-center justify-center min-h-[400px]">
            <div className="text-center">
              <div className="mx-auto mb-4 h-12 w-12 animate-spin rounded-full border-2 border-noir-700 border-t-crimson-500"></div>
              <p className="text-pearl-400">{t`Loading collection...`}</p>
            </div>
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="min-h-screen bg-noir-950 text-pearl-100">
      <div className="max-w-7xl mx-auto px-4 pt-2 sm:pt-4 pb-24 sm:px-6 lg:px-8">
        {/* Header */}
        <div className="mb-2 flex flex-wrap items-center justify-between gap-2 sm:mb-4">
          <div className="flex items-center gap-3">
            <BookmarkIcon className="hidden h-6 w-6 text-crimson-400 min-[360px]:block" />
            <div>
              <h1 className="font-display text-lg sm:text-2xl text-pearl-50">
                {getFavoritesTitle()} {t`Collection`}
              </h1>
              <p className="mt-1 text-sm text-pearl-400">
                {totalSavedItems} {t`items saved`}
              </p>
            </div>
          </div>

          {totalSavedItems > 0 && (
            <details className="relative">
              <summary className="min-h-[44px] cursor-pointer py-3 text-sm text-pearl-300">{t`Manage`}</summary>
              <button
                onClick={handleClearAll}
                className="absolute end-0 z-40 inline-flex min-h-[44px] items-center gap-2 whitespace-nowrap rounded-lg border border-noir-700 bg-noir-850 px-3 py-1.5 text-sm text-pearl-300 transition-colors duration-150 hover:border-crimson-700/50 hover:text-pearl-100"
              >
                <TrashIcon className="h-4 w-4" />
                {t`Clear All`}
              </button>
            </details>
          )}
        </div>

        <CollectionNavigation active="collection" />

        <nav aria-label={t`Collection`} className="mb-2 sm:mb-6 border-b border-noir-700">
          <select
            aria-label={t`Collection`}
            value={activeTab}
            className="mb-2 min-h-[44px] w-full rounded-lg border border-noir-700 bg-noir-850 px-3 xl:hidden"
            onChange={(event) => {
              const tab = tabs.find((item) => item.key === event.target.value)?.key;
              if (!tab) return;
              setPagination({ tab, page: 1 });
              void navigate({
                to: '/collection',
                search: { tab: tab === 'all' ? undefined : tab },
                resetScroll: false,
              });
            }}
          >
            {tabs.map(({ key, label, count }) => (
              <option key={key} value={key}>
                {label}
                {count === undefined ? '' : ' · ' + count}
              </option>
            ))}
          </select>
          <div className="hidden min-w-0 gap-0.5 overflow-x-auto xl:flex">
            {tabs.map((tab) => (
              <Link
                key={tab.key}
                to="/collection"
                search={{ tab: tab.key === 'all' ? undefined : tab.key }}
                activeOptions={{ exact: true, includeSearch: true }}
                aria-current={activeTab === tab.key ? 'page' : undefined}
                ref={activeTab === tab.key ? activeTabLink : undefined}
                resetScroll={false}
                onClick={() => setPagination({ tab: tab.key, page: 1 })}
                className={`relative flex shrink-0 items-center gap-2 whitespace-nowrap rounded-xl border px-3 py-3 text-sm font-medium transition-all duration-150 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400 sm:rounded-none sm:border-0 sm:px-3 sm:py-2.5 ${
                  activeTab === tab.key
                    ? 'border-crimson-500/30 bg-crimson-600/15 text-pearl-50 sm:bg-transparent sm:text-pearl-50'
                    : 'border-noir-700 bg-noir-850 text-pearl-400 hover:text-pearl-200'
                }`}
              >
                <span className="flex items-center gap-1.5 min-w-0">
                  <tab.icon className="h-4 w-4 flex-shrink-0" />
                  <span className="truncate">{tab.label}</span>
                </span>{' '}
                {tab.count !== undefined && (
                  <span
                    className={`shrink-0 rounded-full px-2 py-0.5 text-xs ${
                      activeTab === tab.key
                        ? 'bg-crimson-600/80 text-pearl-50'
                        : 'bg-noir-800 text-pearl-500'
                    }`}
                  >
                    {tab.count}
                  </span>
                )}
                {/* Active indicator bar */}
                {activeTab === tab.key && (
                  <span className="absolute bottom-0.5 inset-x-2 border-b-2 border-crimson-500 sm:bottom-0" />
                )}
              </Link>
            ))}
          </div>
        </nav>

        {/* Content */}
        {activeTab === 'saved-searches' ? (
          <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
            <SavedSearchesSection collection={savedSearches} />
          </React.Suspense>
        ) : activeTab === 'clips' ? (
          <React.Suspense fallback={<p role="status">{t`Loading clips…`}</p>}>
            <ClipsSection collection={clips} />
          </React.Suspense>
        ) : activeTab === 'history' && historyLoading ? (
          <p role="status">{t`Loading…`}</p>
        ) : !hasAnyCollectionContent && activeTab !== 'history' ? (
          <div className="flex min-h-[300px] flex-col items-center justify-center rounded-lg border border-noir-700 bg-noir-850 px-6 text-center">
            <BookmarkIcon className="mb-4 h-12 w-12 text-pearl-500" />
            <h2 className="mb-2 text-lg font-medium text-pearl-50">{t`No collection items yet`}</h2>
            <p className="max-w-md text-sm text-pearl-500">
              {t`Click the bookmark icon on content you want to save. Your items will appear here.`}
            </p>
          </div>
        ) : (
          <div>
            {activeTab !== 'all' && (
              <div className="mb-6 flex items-center justify-between text-sm text-pearl-400">
                <span className="text-pearl-400">{t`Viewing: ${tabLabel(activeTab)}`}</span>
                <span className="text-xs text-pearl-500">
                  {t`Page`} {currentPage} {t`of`} {Math.max(1, totalPages)}
                </span>
              </div>
            )}

            {/* All Tab - Show all items */}
            {activeTab === 'all' && (
              <div>
                {/* Scenes */}
                {favorites.scenes.length > 0 && (
                  <div className="mb-8">
                    <h3 className="mb-1 sm:mb-4 font-display text-lg sm:text-2xl text-pearl-50">{t`Scenes`}</h3>
                    <div className={getSceneGridClasses()}>
                      {favorites.scenes.map((scene) => (
                        <SavedSceneCard
                          key={scene.id}
                          scene={scene}
                          verticalPoster={verticalFavorites}
                          compactPoster
                        />
                      ))}
                    </div>
                  </div>
                )}

                {/* Performers */}
                {favorites.performers.length > 0 && (
                  <div className="mb-8">
                    <h3 className="mb-1 sm:mb-4 font-display text-lg sm:text-2xl text-pearl-50">{t`Performers`}</h3>
                    <div className={getPerformerGridClasses()} data-testid="performer-grid">
                      {favorites.performers.map((performer) => (
                        <Link
                          key={performer.id}
                          to="/performer/$id"
                          params={{ id: performer.id }}
                          className="group block transition-colors duration-150"
                        >
                          <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-850 transition-all duration-150 hover:border-noir-600 hover:shadow-card-hover">
                            <div className="relative aspect-[3/4]">
                              <PerformerAvatar
                                performer={performer}
                                className="w-full h-full"
                                fallbackClassName="flex h-full w-full items-center justify-center bg-noir-800"
                              />

                              <div className="absolute inset-0 bg-gradient-to-t from-noir-950 via-transparent to-transparent" />
                            </div>
                            <div className="p-4">
                              <h3 className="mb-2 truncate font-display text-lg text-pearl-50">
                                <bdi>{performer.name}</bdi>
                              </h3>
                              <div className="text-xs text-pearl-400">
                                {performer.sceneCount && performer.sceneCount > 0 && (
                                  <span>
                                    {performer.sceneCount} {t`scenes`}
                                  </span>
                                )}
                              </div>
                            </div>
                          </div>
                        </Link>
                      ))}
                    </div>
                  </div>
                )}

                {/* Studios */}
                {favorites.studios.length > 0 && (
                  <div className="mb-8">
                    <h3 className="mb-1 sm:mb-4 font-display text-lg sm:text-2xl text-pearl-50">{t`Studios`}</h3>
                    <div className={getStudioGridClasses()}>
                      {favorites.studios.map((studio) => (
                        <Link
                          key={studio.id}
                          to="/studio/$id"
                          params={{ id: studio.id }}
                          className="group block transition-colors duration-150"
                        >
                          <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-850 transition-all duration-150 hover:border-noir-600 hover:shadow-card-hover">
                            <div className="relative aspect-square">
                              <StudioAvatar
                                studio={studio}
                                className="w-full h-full"
                                fallbackClassName="flex h-full w-full items-center justify-center bg-noir-800"
                              />

                              <div className="absolute inset-0 bg-gradient-to-t from-noir-950 via-transparent to-transparent" />
                            </div>
                            <div className="p-4">
                              <h3 className="mb-2 truncate font-display text-lg text-pearl-50">
                                <bdi>{studio.name}</bdi>
                              </h3>
                              <div className="text-xs text-pearl-400">
                                {studio.sceneCount && studio.sceneCount > 0 && (
                                  <span>
                                    {studio.sceneCount} {t`scenes`}
                                  </span>
                                )}
                              </div>
                            </div>
                          </div>
                        </Link>
                      ))}
                    </div>
                  </div>
                )}

                {/* Tags */}
                {favorites.tags.length > 0 && (
                  <div className="mb-8">
                    <h3 className="mb-1 sm:mb-4 font-display text-lg sm:text-2xl text-pearl-50">{t`Tags`}</h3>
                    <div className="flex flex-wrap gap-2">
                      {favorites.tags.map((tag) => (
                        <Link
                          key={tag.id}
                          to="/scenes"
                          search={{ tags: tag.id }}
                          className="inline-flex items-center gap-1.5 rounded-md border border-noir-700 bg-noir-800 px-3 py-1.5 text-sm font-medium text-pearl-200 transition-colors duration-150 hover:border-crimson-600 hover:text-pearl-50"
                        >
                          <bdi>{tag.name}</bdi>
                          {tag.sceneCount && tag.sceneCount > 0 && (
                            <span className="rounded-md bg-noir-700 px-1.5 py-0.5 text-xs text-pearl-400">
                              {tag.sceneCount}
                            </span>
                          )}
                        </Link>
                      ))}
                    </div>
                  </div>
                )}
              </div>
            )}

            {/* Individual Tabs with Pagination */}
            {activeTab !== 'all' &&
              (() => {
                const currentItems = tabItems?.slice(
                  (currentPage - 1) * itemsPerPage,
                  currentPage * itemsPerPage
                );

                if (!currentItems || currentItems.length === 0) {
                  const empty = emptyTabText(activeTab);
                  return (
                    <div className="rounded-lg border border-noir-700 bg-noir-850 px-6 py-12 text-center">
                      <div className="mb-2 text-lg font-medium text-pearl-100">{empty.title}</div>
                      <p className="text-sm text-pearl-500">{empty.hint}</p>
                    </div>
                  );
                }

                return (
                  <div>
                    {/* Scenes Tab */}
                    {activeTab === 'scenes' && (
                      <div className={getSceneGridClasses()}>
                        {currentItems.map((scene: any) => (
                          <SavedSceneCard
                            key={scene.id}
                            scene={scene}
                            verticalPoster={verticalFavorites}
                            compactPoster
                          />
                        ))}
                      </div>
                    )}

                    {/* Performers Tab */}
                    {activeTab === 'performers' && (
                      <div className={getPerformerGridClasses()} data-testid="performer-grid">
                        {currentItems.map((performer: any) => (
                          <Link
                            key={performer.id}
                            to="/performer/$id"
                            params={{ id: performer.id }}
                            className="group block transition-colors duration-150"
                          >
                            <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-850 transition-all duration-150 hover:border-noir-600 hover:shadow-card-hover">
                              <div className="relative aspect-[3/4]">
                                <PerformerAvatar
                                  performer={performer}
                                  className="w-full h-full"
                                  fallbackClassName="flex h-full w-full items-center justify-center bg-noir-800"
                                />

                                <div className="absolute inset-0 bg-gradient-to-t from-noir-950 via-transparent to-transparent" />
                              </div>
                              <div className="p-4">
                                <h3 className="mb-2 truncate font-display text-lg text-pearl-50">
                                  <bdi>{performer.name}</bdi>
                                </h3>
                                <div className="text-xs text-pearl-400">
                                  {performer.sceneCount && performer.sceneCount > 0 && (
                                    <span>
                                      {performer.sceneCount} {t`scenes`}
                                    </span>
                                  )}
                                </div>
                              </div>
                            </div>
                          </Link>
                        ))}
                      </div>
                    )}

                    {activeTab === 'history' && (
                      <React.Suspense fallback={<p role="status">{t`Loading…`}</p>}>
                        <HistoryGrid
                          rows={currentItems as HistoryGridRow[]}
                          vertical={vrFilter === 'clips'}
                          className={getSceneGridClasses(vrFilter === 'clips')}
                        />
                      </React.Suspense>
                    )}

                    {/* Studios Tab */}
                    {activeTab === 'studios' && (
                      <div className={getStudioGridClasses()}>
                        {currentItems.map((studio: any) => (
                          <Link
                            key={studio.id}
                            to="/studio/$id"
                            params={{ id: studio.id }}
                            className="group block transition-colors duration-150"
                          >
                            <div className="overflow-hidden rounded-lg border border-noir-700 bg-noir-850 transition-all duration-150 hover:border-noir-600 hover:shadow-card-hover">
                              <div className="relative aspect-square">
                                <StudioAvatar
                                  studio={studio}
                                  className="w-full h-full"
                                  fallbackClassName="flex h-full w-full items-center justify-center bg-noir-800"
                                />

                                <div className="absolute inset-0 bg-gradient-to-t from-noir-950 via-transparent to-transparent" />
                              </div>
                              <div className="p-4">
                                <h3 className="mb-2 truncate font-display text-lg text-pearl-50">
                                  <bdi>{studio.name}</bdi>
                                </h3>
                                <div className="text-xs text-pearl-400">
                                  {studio.sceneCount && studio.sceneCount > 0 && (
                                    <span>
                                      {studio.sceneCount} {t`scenes`}
                                    </span>
                                  )}
                                </div>
                              </div>
                            </div>
                          </Link>
                        ))}
                      </div>
                    )}

                    {/* Tags Tab */}
                    {activeTab === 'tags' && (
                      <div className="flex flex-wrap gap-2">
                        {currentItems.map((tag: any) => (
                          <Link
                            key={tag.id}
                            to="/scenes"
                            search={{ tags: tag.id }}
                            className="inline-flex items-center gap-1.5 rounded-md border border-noir-700 bg-noir-800 px-3 py-1.5 text-sm font-medium text-pearl-200 transition-colors duration-150 hover:border-crimson-600 hover:text-pearl-50"
                          >
                            <bdi>{tag.name}</bdi>
                            {tag.sceneCount && tag.sceneCount > 0 && (
                              <span className="rounded-md bg-noir-700 px-1.5 py-0.5 text-xs text-pearl-400">
                                {tag.sceneCount}
                              </span>
                            )}
                          </Link>
                        ))}
                      </div>
                    )}

                    {/* Pagination Controls */}
                    {totalPages > 1 && (
                      <div className="mt-8 flex justify-center">
                        <div className="flex items-center gap-2 rounded-lg border border-noir-700 bg-noir-850 p-1.5">
                          <button
                            onClick={() => goToPage(currentPage - 1)}
                            disabled={currentPage === 1}
                            className="flex min-h-[36px] items-center gap-2 rounded-md bg-noir-800 px-3 py-2 text-sm font-medium text-pearl-100 transition-colors duration-150 hover:bg-noir-700 disabled:cursor-not-allowed disabled:bg-noir-800/50 disabled:text-pearl-600"
                          >
                            <ChevronLeftIcon
                              className="h-4 w-4 rtl:-scale-x-100"
                              aria-hidden="true"
                            />
                            {t`Previous`}
                          </button>

                          <div className="px-3 py-1.5 text-sm text-pearl-100">
                            <span className="font-medium">
                              {t`Page`} {currentPage}
                            </span>
                            <span className="mx-1 text-pearl-500">{t`of`}</span>
                            <span className="font-medium">{totalPages}</span>
                          </div>

                          <button
                            onClick={() => goToPage(currentPage + 1)}
                            disabled={currentPage >= totalPages}
                            className="flex min-h-[36px] items-center gap-2 rounded-md bg-noir-800 px-3 py-2 text-sm font-medium text-pearl-100 transition-colors duration-150 hover:bg-noir-700 disabled:cursor-not-allowed disabled:bg-noir-800/50 disabled:text-pearl-600"
                          >
                            {t`Next`}
                            <ChevronRightIcon
                              className="h-4 w-4 rtl:-scale-x-100"
                              aria-hidden="true"
                            />
                          </button>
                        </div>
                      </div>
                    )}
                  </div>
                );
              })()}
          </div>
        )}
      </div>
    </div>
  );
};

export default Favorites;
