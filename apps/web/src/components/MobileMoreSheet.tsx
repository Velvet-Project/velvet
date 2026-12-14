import React from 'react';
import { Link, useLocation } from '@tanstack/react-router';
import {
  UserGroupIcon,
  BuildingOffice2Icon,
  TagIcon,
  HeartIcon,
  QueueListIcon,
  PhotoIcon,
  CogIcon,
  WrenchScrewdriverIcon,
  ArrowRightOnRectangleIcon,
} from '@heroicons/react/24/outline';
import { useSessionAuth } from '../app/context/SessionAuthProvider';
import { useCollectionsAvailability } from '../app/context/CollectionsProvider';
import { configService } from '../config/runtime';
import { t } from '@lingui/core/macro';
import { hasAdminAccess } from '../platform/admin/access';
import { useFocusTrap } from '../hooks/useFocusTrap';

interface MobileMoreSheetProps {
  isOpen: boolean;
  onClose: () => void;
}

const MobileMoreSheet: React.FC<MobileMoreSheetProps> = ({ isOpen, onClose }) => {
  const location = useLocation();
  const { isAuthenticated, logout, user } = useSessionAuth();

  const cfg = configService.getConfigSync();
  const authDisabled = cfg.VITE_DISABLE_AUTH === 'true';
  const hideLogoutButton = cfg.VITE_HIDE_LOGOUT_BUTTON;

  const collections = useCollectionsAvailability();
  const showCollections = collections.available || collections.isLoading || !!collections.retry;
  // Focus moves into the sheet, Tab stays inside, Escape closes, and focus returns to the opener.
  const { containerRef } = useFocusTrap(isOpen, onClose);

  const isActive = (path: string) => location.pathname.startsWith(path);

  const linkClass = (path: string) =>
    `flex items-center gap-3 px-3 py-3 min-h-[44px] rounded-lg transition-all duration-150 ${
      isActive(path)
        ? 'bg-pearl-50/[0.08] text-pearl-50'
        : 'text-pearl-400 active:bg-pearl-50/[0.04]'
    }`;

  if (!isOpen) return null;

  return (
    <div
      ref={containerRef}
      role="dialog"
      aria-modal="true"
      aria-label={t`More navigation`}
      className="absolute bottom-full inset-x-0 max-h-[calc(100dvh-var(--mobile-tab-bar-height)-env(safe-area-inset-bottom,0px)-env(safe-area-inset-top,0px))] overflow-y-auto overscroll-contain bg-noir-900 border-t border-noir-700/50 shadow-dropdown animate-fade-in-up"
    >
      <div className="px-3 py-2 space-y-0.5">
        {/* Performers */}
        <Link
          viewTransition={false}
          to="/performers"
          onClick={onClose}
          className={linkClass('/performers')}
        >
          <UserGroupIcon className="h-5 w-5 flex-shrink-0" />
          <span className="text-sm font-medium">{t`Performers`}</span>
        </Link>

        {/* Studios */}
        <Link
          viewTransition={false}
          to="/studios"
          onClick={onClose}
          className={linkClass('/studios')}
        >
          <BuildingOffice2Icon className="h-5 w-5 flex-shrink-0" />
          <span className="text-sm font-medium">{t`Studios`}</span>
        </Link>

        <Link
          viewTransition={false}
          to="/galleries"
          onClick={onClose}
          className={linkClass('/galleries')}
        >
          <PhotoIcon className="h-5 w-5 flex-shrink-0" />
          <span className="text-sm font-medium">{t`Galleries`}</span>
        </Link>

        {/* Categories (the tag browse page), after Galleries as in the main menu */}
        <Link
          viewTransition={false}
          to="/categories"
          onClick={onClose}
          className={linkClass('/categories')}
        >
          <TagIcon className="h-5 w-5 flex-shrink-0" />
          <span className="text-sm font-medium">{t`Categories`}</span>
        </Link>

        {/* Divider before collections */}
        {showCollections && (
          <>
            <div className="h-px bg-noir-700/50 my-1" />

            {/* Saved Items */}
            <Link
              viewTransition={false}
              to="/collection"
              onClick={onClose}
              className={linkClass('/collection')}
            >
              <HeartIcon className="h-5 w-5 flex-shrink-0" />
              <span className="text-sm font-medium">{t`My Collection`}</span>
            </Link>

            {/* Playlists */}
            <Link
              viewTransition={false}
              to="/playlists"
              onClick={onClose}
              className={linkClass('/playlists')}
            >
              <QueueListIcon className="h-5 w-5 flex-shrink-0" />
              <span className="text-sm font-medium">{t`Lists`}</span>
            </Link>
          </>
        )}

        {/* Settings */}
        <div className="h-px bg-noir-700/50 my-1" />
        <Link
          viewTransition={false}
          to="/settings"
          onClick={onClose}
          className={linkClass('/settings')}
        >
          <CogIcon className="h-5 w-5 flex-shrink-0" />
          <span className="text-sm font-medium">{t`Settings`}</span>
        </Link>

        {hasAdminAccess(user) && (
          <Link
            viewTransition={false}
            to="/admin"
            onClick={onClose}
            className={linkClass('/admin')}
          >
            <WrenchScrewdriverIcon className="h-5 w-5 flex-shrink-0" />
            <span className="text-sm font-medium">{t`Administration`}</span>
          </Link>
        )}

        {/* Logout */}
        {isAuthenticated && !authDisabled && !hideLogoutButton && (
          <>
            <div className="h-px bg-noir-700/50 my-1" />
            <button
              onClick={() => {
                onClose();
                logout();
              }}
              className="w-full flex items-center gap-3 px-3 py-2.5 min-h-[44px] rounded-lg text-crimson-400 active:bg-crimson-500/10 transition-all duration-150"
            >
              <ArrowRightOnRectangleIcon className="rtl:-scale-x-100 h-5 w-5 flex-shrink-0" />
              <span className="text-sm font-medium">{t`Log Out`}</span>
            </button>
          </>
        )}
      </div>
    </div>
  );
};

export default MobileMoreSheet;
