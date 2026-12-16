import React from 'react';
import { FunnelIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

import { browseActionClassName } from './browseActionClassName';

const filterIcon = <FunnelIcon className="h-5 w-5" aria-hidden="true" />;
const loadFilters = () => import('./BrowseFilterPanel');
const LazyFilters = React.lazy(loadFilters);
const warmFilters = () => {
  void loadFilters().catch(() => undefined);
};

export function BrowseFilterPanel(props: React.ComponentProps<typeof LazyFilters>) {
  return (
    <React.Suspense fallback={<span role="status" className="sr-only">{t`Loading…`}</span>}>
      <LazyFilters {...props} />
    </React.Suspense>
  );
}

interface BrowsePageHeaderProps {
  title: string;
  compact?: boolean;
  countLabel?: string;
  filterButton?: React.Ref<HTMLButtonElement>;
  filtersOpen?: boolean;
  onToggleFilters?: () => void;
  actions?: React.ReactNode;
}

const BrowsePageHeader: React.FC<BrowsePageHeaderProps> = ({
  title,
  compact = false,
  countLabel,
  filterButton,
  filtersOpen = false,
  onToggleFilters,
  actions,
}) => (
  <header
    className={
      compact
        ? 'py-2'
        : 'sticky top-0 z-30 -mx-4 border-b border-noir-800/60 bg-noir-950/95 px-4 py-4 backdrop-blur-md sm:-mx-6 sm:px-6 lg:-mx-8 lg:px-8'
    }
  >
    <div className="flex flex-wrap items-center justify-between gap-3">
      <div className={compact ? 'min-w-0 sm:flex sm:items-baseline sm:gap-3' : 'min-w-0'}>
        <h1
          className={`font-semibold tracking-tight text-pearl-50 ${compact ? 'text-xl sm:text-2xl' : 'text-2xl sm:text-3xl'}`}
        >
          {title}
        </h1>
        {countLabel && (
          <p
            className={
              compact
                ? 'text-xs tabular-nums text-pearl-400 sm:text-sm'
                : 'mt-1 text-sm text-pearl-500'
            }
          >
            {countLabel}
          </p>
        )}
      </div>
      <div className="flex flex-wrap items-center justify-end gap-2">
        {actions}
        {onToggleFilters && (
          <button
            type="button"
            ref={filterButton}
            onFocus={warmFilters}
            onPointerEnter={warmFilters}
            aria-haspopup="dialog"
            aria-expanded={filtersOpen}
            onClick={onToggleFilters}
            title={compact ? t`Filters` : undefined}
            className={browseActionClassName(compact)}
          >
            {filterIcon}
            <span className={compact ? 'sr-only sm:not-sr-only' : undefined}>{t`Filters`}</span>
          </button>
        )}
      </div>
    </div>
  </header>
);

export default BrowsePageHeader;
