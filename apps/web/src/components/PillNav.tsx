import { CatalogVisibility } from '../platform/velvet/catalogVisibility';
import React, { useEffect, useMemo, useRef } from 'react';
import { Link, useLocation } from '@tanstack/react-router';
import {
  HomeIcon,
  FilmIcon,
  VideoCameraIcon,
  UserGroupIcon,
  BuildingOffice2Icon,
  PhotoIcon,
  TagIcon,
  BookmarkIcon,
  ChevronDownIcon,
  EllipsisHorizontalIcon,
} from '@heroicons/react/24/outline';
import { useAppLocale } from '../i18n/LinguiAppProvider';
import { useCollectionsAvailability } from '../app/context/CollectionsProvider';
import { t } from '@lingui/core/macro';

type NavigationPath =
  | '/'
  | '/scenes'
  | '/films'
  | '/performers'
  | '/studios'
  | '/galleries'
  | '/categories'
  | '/collection'
  | '/favorites';

interface NavItem {
  path: NavigationPath;
  label: string;
  exact?: boolean;
  Icon: React.FC<{ className?: string }>;
  matchPaths?: string[]; // additional paths that count as "active"
}

interface PillNavProps {
  compactSearchOpen?: boolean;
}

const PillNav: React.FC<PillNavProps> = ({ compactSearchOpen = false }) => {
  const { scenes, films } = React.useContext(CatalogVisibility);
  const location = useLocation();
  const browseSearch =
    typeof location.search?.library === 'string' ? { library: location.search.library } : undefined;
  const { locale } = useAppLocale();
  const moreRef = useRef<HTMLDetailsElement>(null);

  const collections = useCollectionsAvailability();
  const showCollection = collections.available || collections.isLoading || !!collections.retry;

  const navItems = useMemo<NavItem[]>(() => {
    const items: NavItem[] = [
      { path: '/', label: t`Home`, exact: true, Icon: HomeIcon },
      { path: '/scenes', label: t`Scenes`, Icon: VideoCameraIcon },
      { path: '/films', label: t`Films`, Icon: FilmIcon },
      { path: '/performers', label: t`Performers`, Icon: UserGroupIcon },
      { path: '/studios', label: t`Studios`, Icon: BuildingOffice2Icon },
      {
        path: '/galleries',
        label: t`Galleries`,
        Icon: PhotoIcon,
        matchPaths: ['/galleries', '/images'],
      },
      {
        path: '/categories',
        label: t`Categories`,
        Icon: TagIcon,
        matchPaths: ['/categories', '/tags'],
      },
    ];

    return items.filter(
      (item) => (item.path !== '/scenes' || scenes) && (item.path !== '/films' || films)
    );
  }, [locale, scenes, films]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.

  const isActive = (item: NavItem) => {
    if (item.exact) return location.pathname === item.path;
    if (item.matchPaths) {
      return item.matchPaths.some((p) => location.pathname.startsWith(p));
    }
    return location.pathname.startsWith(item.path);
  };

  useEffect(() => {
    if (moreRef.current) moreRef.current.open = false;
  }, [location.pathname]);

  useEffect(() => {
    const closeMore = (event: PointerEvent | KeyboardEvent) => {
      const details = moreRef.current;
      if (!details?.open) return;

      if (event instanceof KeyboardEvent) {
        if (event.key !== 'Escape') return;
        details.open = false;
        details.querySelector('summary')?.focus();
        return;
      }

      if (!details.contains(event.target as Node)) details.open = false;
    };

    document.addEventListener('pointerdown', closeMore);
    document.addEventListener('keydown', closeMore);
    return () => {
      document.removeEventListener('pointerdown', closeMore);
      document.removeEventListener('keydown', closeMore);
    };
  }, []);

  const primaryItemCount = compactSearchOpen ? 1 : 3;
  const primaryItems = navItems.slice(0, primaryItemCount);
  const secondaryItems = navItems.slice(primaryItemCount);
  const secondaryActive = secondaryItems.some(isActive);

  const renderLink = (item: NavItem, menu = false) => (
    <Link
      viewTransition={false}
      key={item.path}
      to={item.path}
      title={item.label}
      search={item.path === '/films' || item.path === '/scenes' ? browseSearch : undefined}
      className={`flex min-h-11 items-center gap-1.5 whitespace-nowrap border-b-2 text-[13px] font-medium transition-colors duration-150 ${
        menu ? 'w-full px-3 py-2' : 'catalog-nav-primary py-1.5'
      } ${
        isActive(item)
          ? 'border-crimson-500 text-pearl-50'
          : 'border-transparent text-pearl-400 hover:text-pearl-200'
      }`}
    >
      <item.Icon className="h-3.5 w-3.5" />
      <span>{item.label}</span>
    </Link>
  );

  return (
    <nav
      data-help-tour="primary-nav"
      className="catalog-nav hidden min-w-0 flex-1 items-center gap-1 overflow-visible lg:flex"
      aria-label={t`Main navigation`}
    >
      {primaryItems.map((item) => renderLink(item))}

      {showCollection &&
        renderLink({
          path: '/collection',
          label: t`My Collection`,
          Icon: BookmarkIcon,
          matchPaths: ['/collection', '/favorites', '/playlists', '/playlist'],
        })}

      <div className="catalog-nav-links items-center gap-1">
        {secondaryItems.map((item) => renderLink(item))}
      </div>

      {secondaryItems.length > 0 ? (
        <details ref={moreRef} className="catalog-nav-more group relative">
          <summary
            className={`flex min-h-11 cursor-pointer list-none items-center gap-1.5 whitespace-nowrap border-b-2 px-3 py-1.5 text-[13px] font-medium transition-colors [&::-webkit-details-marker]:hidden ${
              secondaryActive
                ? 'border-crimson-500 text-pearl-50'
                : 'border-transparent text-pearl-400 hover:text-pearl-200'
            }`}
          >
            <EllipsisHorizontalIcon className="h-4 w-4" />
            {t`More`}
            <ChevronDownIcon className="h-3 w-3 transition-transform group-open:rotate-180" />
          </summary>
          <div className="absolute start-0 top-[calc(100%+8px)] z-[60] min-w-48 space-y-1 rounded-lg border border-noir-700 bg-noir-850 p-1.5 shadow-dropdown">
            {secondaryItems.map((item) => renderLink(item, true))}
          </div>
        </details>
      ) : null}
    </nav>
  );
};

export default PillNav;
