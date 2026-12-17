import React, { useCallback, useState, useEffect, useMemo, useRef } from 'react';
import { Link, Outlet, useLocation, useNavigate } from '@tanstack/react-router';
import { useSessionAuth } from '../app/context/SessionAuthProvider';
import { ArrowRightOnRectangleIcon } from '@heroicons/react/24/outline';
import { CatalogVisibility, useCatalogVisibility } from '../platform/velvet/catalogVisibility';
import { loadConditionalVideoPlayer } from './playerChunks';
import PillNav from './PillNav';
import ContentCategoryDropdown from './ContentCategoryDropdown';
import QuickSettingsDropdown from './QuickSettingsDropdown';
import MobileTabBar from './MobileTabBar';
import UnifiedSearch from './UnifiedSearch';
import VideoTypeDropdown from './VideoTypeDropdown';
import { configService } from '../config/runtime';
import { resolveBranding } from '../config/branding';
import { useServerDisplayName } from '../platform/velvet/serverName';
import HelpLauncher from '../modules/help/HelpLauncher';
import {
  clearBrowseBackLitePosition,
  isBrowseBackLitePath,
  readBrowseBackLitePosition,
  saveBrowseBackLitePosition,
} from '../utils/browseBackLite';
import {
  PersistentMiniPlayerProvider,
  usePersistentMiniPlayer,
  usePersistentMiniPlayerActions,
} from '../app/context/PersistentMiniPlayerProvider';
import { EXACT_VIEWPORT_MODE, useExactViewportMode } from '../hooks/useExactViewportMode';
import { useMediaQuery } from '../hooks/useMediaQuery';
import { AppScrollSurfaceProvider } from '../app/context/AppScrollSurfaceProvider';
import { useHistoryAction } from '../platform/router/useHistoryAction';
import { APP_SCROLL_SURFACE_ID } from '../platform/router/appScrollRestoration';

import { t } from '@lingui/core/macro';
import OpenVRHubLink from '../modules/webxr/components/OpenVRHubLink';
import { hasAdminAccess } from '../platform/admin/access';
import { useRecordBackOrigins } from '../platform/router/backOrigin';

const PersistentMiniPlayerOverlay = React.lazy(() => import('./PersistentMiniPlayerOverlay'));

function MiniPlayerHost() {
  const { session } = usePersistentMiniPlayer();
  const hasSession = Boolean(session);
  useEffect(() => {
    // Warm the player chunk as soon as a continuity session exists so docking on
    // browse-away does not wait on a network fetch.
    if (hasSession) loadConditionalVideoPlayer().catch(() => undefined);
  }, [hasSession]);

  if (!session) return null;
  return (
    <React.Suspense fallback={null}>
      <PersistentMiniPlayerOverlay />
    </React.Suspense>
  );
}

const BackgroundTaskMonitor = React.lazy(() => import('./BackgroundTaskMonitor'));

const FirstRunPluginSetup = React.lazy(() => import('../app/pages/admin/FirstRunPluginSetup'));

// Between lg and xl the header shows the collapsed search button instead of a full field.
const COMPACT_SEARCH_QUERY = '(min-width: 1024px) and (max-width: 1279px)';

const LayoutShell: React.FC<{ children?: React.ReactNode }> = ({ children }) => {
  const { isAuthenticated, logout, user } = useSessionAuth();
  const location = useLocation();
  const navigate = useNavigate();
  const pathname = location.pathname;
  const routeLocation = useMemo(() => ({ ...location, search: location.searchStr }), [location]);
  const navType = useHistoryAction();
  // Back links name the page a person came from.
  useRecordBackOrigins();
  const { handleRouteChange, handleViewportChange } = usePersistentMiniPlayerActions();
  const isExactViewportMode = useExactViewportMode();
  const cfg = configService.getConfigSync();
  const branding = resolveBranding(cfg);

  const [searchOpen, setSearchOpen] = useState(false);
  const isCompactSearch = useMediaQuery(COMPACT_SEARCH_QUERY);
  const mainContentRef = useRef<HTMLElement | null>(null);
  const [mainContentElement, setMainContentElement] = useState<HTMLElement | null>(null);
  const setMainContentRef = useCallback((element: HTMLElement | null) => {
    mainContentRef.current = element;
    setMainContentElement(element);
  }, []);

  const authDisabled = cfg.VITE_DISABLE_AUTH === 'true';
  const visibility = useCatalogVisibility(
    isAuthenticated || authDisabled,
    user?.id ?? '',
    typeof location.search?.library === 'string' ? location.search.library : undefined
  );
  const hideLogoutButton = cfg.VITE_HIDE_LOGOUT_BUTTON;

  // The top bar names this server when an administrator named it.
  const displayName = useServerDisplayName(branding.appName, isAuthenticated);

  useEffect(() => {
    const mainContentElement = mainContentRef.current;
    let cancelPendingRestore: (() => void) | undefined;

    if (navType === 'POP' && isBrowseBackLitePath(pathname)) {
      const restoredScrollTop = readBrowseBackLitePosition(routeLocation);

      if (restoredScrollTop !== null && mainContentElement) {
        const scrollElement = mainContentElement;
        const targetScrollTop = restoredScrollTop;
        let isCancelled = false;
        let frameId: number | null = null;
        let attempts = 0;
        const maxAttempts = 90;
        const ResizeObserverCtor = window.ResizeObserver;
        const resizeObserver =
          typeof ResizeObserverCtor === 'function'
            ? new ResizeObserverCtor(() => {
                if (!isCancelled && frameId === null) {
                  frameId = window.requestAnimationFrame(restoreWhenReady);
                }
              })
            : null;

        const finishRestore = () => {
          if (isCancelled) return;
          isCancelled = true;
          clearBrowseBackLitePosition(routeLocation);
          resizeObserver?.disconnect();
          if (frameId !== null) {
            window.cancelAnimationFrame(frameId);
            frameId = null;
          }
        };

        function restoreWhenReady() {
          frameId = null;
          if (isCancelled) return;

          attempts += 1;
          const hasMeasuredHeight =
            scrollElement.scrollHeight > 0 && scrollElement.clientHeight > 0;
          const maxScrollTop = Math.max(0, scrollElement.scrollHeight - scrollElement.clientHeight);
          const canReachScrollTop =
            !hasMeasuredHeight || targetScrollTop <= maxScrollTop || attempts >= maxAttempts;

          if (canReachScrollTop) {
            scrollElement.scrollTop = targetScrollTop;

            if (
              !hasMeasuredHeight ||
              attempts >= maxAttempts ||
              Math.abs(scrollElement.scrollTop - targetScrollTop) < 2
            ) {
              finishRestore();
              return;
            }
          }

          frameId = window.requestAnimationFrame(restoreWhenReady);
        }

        resizeObserver?.observe(scrollElement);
        frameId = window.requestAnimationFrame(restoreWhenReady);
        cancelPendingRestore = () => {
          isCancelled = true;
          resizeObserver?.disconnect();
          if (frameId !== null) {
            window.cancelAnimationFrame(frameId);
            frameId = null;
          }
        };
      }
    }

    return () => {
      cancelPendingRestore?.();

      if (!mainContentElement || !isBrowseBackLitePath(pathname)) {
        return;
      }

      saveBrowseBackLitePosition(routeLocation, mainContentElement.scrollTop);
    };
  }, [navType, pathname, routeLocation]);

  useEffect(() => {
    handleRouteChange(pathname);
  }, [handleRouteChange, pathname]);

  useEffect(() => {
    const root = document.documentElement;

    if (isExactViewportMode) {
      root.setAttribute('data-viewport-mode', EXACT_VIEWPORT_MODE);
      return () => root.removeAttribute('data-viewport-mode');
    }

    root.removeAttribute('data-viewport-mode');

    return undefined;
  }, [isExactViewportMode]);

  useEffect(() => {
    const handleResize = () => {
      handleViewportChange({
        isMobile: window.innerWidth < 768,
        isExactViewportMode,
      });
    };

    handleResize();
    window.addEventListener('resize', handleResize);
    return () => window.removeEventListener('resize', handleResize);
  }, [handleViewportChange, isExactViewportMode]);

  return (
    <CatalogVisibility.Provider value={visibility}>
      <div className="h-screen supports-[height:100dvh]:h-[100dvh] flex flex-col bg-noir-950 overflow-hidden px-safe">
        <a
          href="#main-content"
          className="sr-only absolute start-4 top-4 z-[60] rounded-md bg-noir-900 px-3 py-2 text-sm text-pearl-50 focus:not-sr-only"
        >
          {t`Skip to main content`}
        </a>

        {/* ── Header ── */}
        <header
          className="z-50 flex-shrink-0 px-2 pt-2 sm:px-3 sm:pt-3 lg:px-4 lg:pt-4"
          role="banner"
        >
          <div className="mx-auto max-w-[1920px]">
            <div className="app-material relative flex h-12 items-center gap-2 rounded-xl border border-noir-800 bg-noir-900/92 px-3 shadow-[0_10px_30px_rgba(0,0,0,0.24)] backdrop-blur-md sm:px-4 lg:h-14 lg:gap-3 lg:px-5">
              {/* Logo */}
              <Link
                to="/"
                aria-label={displayName}
                data-help-tour="home"
                className="flex min-w-0 flex-shrink-0 items-center gap-2 rounded-lg px-1 py-1 text-lg font-bold tracking-tight text-pearl-50 font-display"
              >
                {/* Operator branding, not library media: a plain <img> like the Velvet mark. */}
                {branding.logoUrl ? (
                  <img
                    src={branding.logoUrl}
                    alt=""
                    className="h-7 w-auto max-w-[7rem] object-contain"
                  />
                ) : (
                  <img src="/velvet-logo.svg" alt="" className="h-7 w-auto" />
                )}
                <span dir="auto" className="hidden max-w-40 truncate xs:inline">
                  {displayName}
                </span>
              </Link>

              {/* Desktop pill nav */}
              <PillNav compactSearchOpen={isCompactSearch && searchOpen} />

              {/* One search owner for every breakpoint, so a single instance handles global open,
                  focus, scroll lock and requests, and keeps its draft when the viewport changes.
                  Below md it takes over the screen; between lg and xl it collapses. */}
              <div
                data-help-tour="search"
                className="flex items-center lg:block lg:flex-shrink-0 xl:w-72 2xl:w-80"
              >
                <UnifiedSearch compact={isCompactSearch} onOpenChange={setSearchOpen} />
              </div>

              {hasAdminAccess(user) && (
                <React.Suspense fallback={null}>
                  <BackgroundTaskMonitor />
                </React.Suspense>
              )}

              <OpenVRHubLink />

              {/* Right actions */}
              <div className="hidden items-center gap-1 lg:flex">
                <div data-help-tour="content-category">
                  <ContentCategoryDropdown />
                </div>
              </div>
              <div data-help-tour="video-type">
                <VideoTypeDropdown
                  showClips={pathname !== '/films'}
                  clipsActive={pathname === '/scenes' && location.search.orientation === 'portrait'}
                  clearOrientation={() => {
                    void navigate({
                      to: '/scenes',
                      replace: true,
                      search: {
                        ...location.search,
                        orientation: undefined,
                        cursor: undefined,
                        page: undefined,
                      },
                    });
                  }}
                />
              </div>

              <div className="hidden items-center gap-1 lg:flex">
                <div className="mx-1 h-6 w-px bg-noir-700" aria-hidden="true" />

                <div data-help-tour="quick-settings">
                  <QuickSettingsDropdown />
                </div>

                <HelpLauncher />

                {isAuthenticated && !authDisabled && !hideLogoutButton && (
                  <button
                    onClick={logout}
                    className="hidden min-h-[40px] min-w-[40px] items-center justify-center rounded-lg text-pearl-400 transition-colors duration-150 hover:bg-noir-800 hover:text-pearl-100 sm:flex"
                    aria-label={t`Log out`}
                  >
                    <ArrowRightOnRectangleIcon className="rtl:-scale-x-100 h-4 w-4" />
                  </button>
                )}
              </div>
            </div>
          </div>
        </header>

        {/* ── Main Content ── */}
        <main
          id="main-content"
          data-scroll-restoration-id={APP_SCROLL_SURFACE_ID}
          ref={setMainContentRef}
          role="main"
          className="flex-1 overflow-y-auto lg:px-4"
        >
          <AppScrollSurfaceProvider scrollElement={mainContentElement}>
            <div className="mx-auto min-h-full max-w-[1920px]">
              {children ?? <Outlet />}
              <div aria-hidden="true" className="h-8 lg:hidden" />
              {/* The room the mobile tab bar covers, as content rather than the surface's bottom
                  padding: browsers disagree on whether a sticky element's bottom inset counts
                  from inside that padding, so with none they all place the unsaved-changes bar on
                  the tab bar. Both spacers sit inside the min-height wrapper, so a
                  page shorter than the screen does not scroll by them. */}
              <div aria-hidden="true" className="pb-safe-nav lg:hidden" />
            </div>
          </AppScrollSurfaceProvider>
        </main>

        {/* ── Mobile Bottom Tab Bar ── */}
        <MobileTabBar />
      </div>

      <MiniPlayerHost />
      {hasAdminAccess(user) && (
        <React.Suspense fallback={null}>
          <FirstRunPluginSetup />
        </React.Suspense>
      )}
    </CatalogVisibility.Provider>
  );
};

const Layout: React.FC<{ children?: React.ReactNode }> = ({ children }) => {
  return (
    <PersistentMiniPlayerProvider>
      <LayoutShell>{children}</LayoutShell>
    </PersistentMiniPlayerProvider>
  );
};

export default Layout;
