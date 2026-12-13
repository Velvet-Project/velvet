import { CatalogVisibility } from '../platform/velvet/catalogVisibility';
import React, { useState, useEffect } from 'react';
import { Link, useLocation } from '@tanstack/react-router';
import {
  HomeIcon,
  FilmIcon,
  VideoCameraIcon,
  MagnifyingGlassIcon,
  HeartIcon,
  Squares2X2Icon,
} from '@heroicons/react/24/outline';
import { useCollectionsAvailability } from '../app/context/CollectionsProvider';

import { t } from '@lingui/core/macro';

const MobileMoreSheet = React.lazy(() => import('./MobileMoreSheet'));

const MobileTabBar: React.FC = () => {
  const { scenes, films } = React.useContext(CatalogVisibility);
  const location = useLocation();
  const browseSearch =
    typeof location.search?.library === 'string' ? { library: location.search.library } : undefined;
  const [moreOpen, setMoreOpen] = useState(false);

  // Close sheet on route change
  useEffect(() => {
    setMoreOpen(false);
  }, [location.pathname]);

  const isActive = (path: string) => {
    if (path === '/') return location.pathname === '/';
    return location.pathname.startsWith(path);
  };

  const collections = useCollectionsAvailability();
  const showSaved = collections.available || collections.isLoading || !!collections.retry;

  // "More" is active when on a route not represented by the primary tabs
  const primaryPaths = [
    '/',
    '/scenes',
    '/films',
    '/collection',
    '/favorites',
    '/playlist',
    ...(!showSaved ? ['/performers'] : []),
  ];
  const isMoreActive =
    moreOpen || (!primaryPaths.some((p) => isActive(p)) && location.pathname !== '/');

  const tabClass = (active: boolean) =>
    `flex flex-col items-center justify-center gap-0.5 min-w-[48px] py-1.5 transition-colors duration-150 ${
      active ? 'text-crimson-300 underline underline-offset-4' : 'text-pearl-500'
    }`;

  return (
    <>
      {/* Backdrop overlay for More sheet */}
      {moreOpen && (
        <div
          className="lg:hidden fixed inset-0 z-40 bg-black/40"
          onClick={() => setMoreOpen(false)}
        />
      )}

      <nav
        data-help-tour="mobile-primary-nav"
        className="app-material lg:hidden fixed bottom-0 inset-x-0 z-50 bg-noir-900/95 backdrop-blur-md border-t border-noir-700/50"
        role="navigation"
        aria-label={t`Mobile navigation`}
        style={{
          paddingLeft: 'env(safe-area-inset-left, 0px)',
          paddingRight: 'env(safe-area-inset-right, 0px)',
          // Its height is the shared --mobile-tab-bar-height (index.css), which what sits on the
          // tab bar reads too, plus the bottom safe-area inset.
          height: 'calc(var(--mobile-tab-bar-height) + env(safe-area-inset-bottom, 0px))',
        }}
      >
        {/* More sheet — slides up above tab bar */}
        {moreOpen && (
          <React.Suspense fallback={<span role="status" className="sr-only">{t`Loading…`}</span>}>
            <MobileMoreSheet isOpen onClose={() => setMoreOpen(false)} />
          </React.Suspense>
        )}

        {/* Tab row */}
        <div
          className="flex items-center justify-around px-2 pt-2"
          style={{ paddingBottom: 'calc(env(safe-area-inset-bottom, 0px) + 0.5rem)' }}
        >
          {/* Home */}
          <Link
            to="/"
            activeOptions={{ exact: true }}
            className={tabClass(location.pathname === '/')}
          >
            <HomeIcon className="h-5 w-5" />
            <span className="text-xs font-medium leading-tight">{t`Home`}</span>
          </Link>

          {/* Scenes */}
          {scenes && (
            <Link to="/scenes" search={browseSearch} className={tabClass(isActive('/scenes'))}>
              <VideoCameraIcon className="h-5 w-5" />
              <span className="text-xs font-medium leading-tight">{t`Scenes`}</span>
            </Link>
          )}

          {films && (
            <Link to="/films" search={browseSearch} className={tabClass(isActive('/films'))}>
              <FilmIcon className="h-5 w-5" />
              <span className="text-xs font-medium leading-tight">{t`Films`}</span>
            </Link>
          )}

          {/* Search */}
          <button
            className={tabClass(false)}
            aria-label={t`Open search`}
            onClick={() => window.dispatchEvent(new CustomEvent('openSearch'))}
          >
            <MagnifyingGlassIcon className="h-5 w-5" />
            <span className="text-xs font-medium leading-tight">{t`Search`}</span>
          </button>

          {/* Saved (collections) or Performers */}
          {showSaved ? (
            <Link
              to="/collection"
              aria-label={t`My Collection`}
              className={tabClass(
                isActive('/collection') || isActive('/favorites') || isActive('/playlist')
              )}
            >
              <HeartIcon className="h-5 w-5" />
              {/* Short visible label fits the tab bar; the link keeps the full name. */}
              <span aria-hidden="true" className="text-xs font-medium leading-tight">
                {t`Collection`}
              </span>
            </Link>
          ) : (
            <Link to="/performers" className={tabClass(isActive('/performers'))}>
              <HeartIcon className="h-5 w-5" />
              <span className="text-xs font-medium leading-tight">{t`Performers`}</span>
            </Link>
          )}

          {/* More */}
          <button
            onClick={() => setMoreOpen((prev) => !prev)}
            className={tabClass(isMoreActive)}
            aria-label={t`More navigation options`}
            aria-current={isMoreActive && !moreOpen ? 'location' : undefined}
            aria-expanded={moreOpen}
          >
            <Squares2X2Icon className="h-5 w-5" />
            <span className="text-xs font-medium leading-tight">{t`More`}</span>
          </button>
        </div>
      </nav>
    </>
  );
};

export default MobileTabBar;
