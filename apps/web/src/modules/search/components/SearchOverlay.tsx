import React from 'react';
import { MagnifyingGlassIcon } from '@heroicons/react/24/outline';
import SearchResultsPanel from './SearchResultsPanel';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';

import { t } from '@lingui/core/macro';

const SearchOverlay: React.FC<any> = ({
  isMobile,
  compact,
  isOpen,
  inputRef,
  query,
  setQuery,
  handleKeyDown,
  selectedIndex,
  isLoading,
  setIsOpen,
  closeSearch,
  panelId,
  optionIdPrefix,
  ...panelProps
}) => {
  const { locale } = useAppLocale();
  const mobileSearchPlaceholder = React.useMemo(() => t`Search...`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  const desktopSearchPlaceholder = React.useMemo(() => t`Search... (⌘K)`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  const searchContentLabel = React.useMemo(() => t`Search content`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  const openSearchLabel = React.useMemo(() => t`Open search`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  const cancelLabel = React.useMemo(() => t`Cancel`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  const loadingLabel = React.useMemo(() => t`Loading…`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.

  if (isMobile) {
    return (
      <>
        <button
          onClick={() => {
            setIsOpen(true);
            setTimeout(() => inputRef.current?.focus(), 50);
          }}
          className="flex h-11 w-11 items-center justify-center text-pearl-400 hover:text-pearl-200 transition-colors"
          aria-label={openSearchLabel}
        >
          <MagnifyingGlassIcon className="w-5 h-5" />
        </button>
        {isOpen && (
          <div className="fixed inset-0 bg-noir-900 z-50 flex flex-col animate-fade-in">
            <div className="flex items-center gap-2 p-3 border-b border-noir-700">
              <div className="relative flex-1">
                <MagnifyingGlassIcon className="absolute start-2.5 top-1/2 -translate-y-1/2 w-4 h-4 text-pearl-500" />
                <input
                  ref={inputRef}
                  type="text"
                  value={query}
                  onChange={(e) => setQuery(e.target.value)}
                  onKeyDown={handleKeyDown}
                  placeholder={mobileSearchPlaceholder}
                  role="combobox"
                  aria-expanded={isOpen}
                  aria-controls={panelId}
                  aria-label={searchContentLabel}
                  aria-activedescendant={
                    selectedIndex >= 0 ? `${optionIdPrefix}${selectedIndex}` : undefined
                  }
                  aria-autocomplete="list"
                  className="w-full h-10 ps-9 pe-3 bg-noir-800 border border-noir-700 text-pearl-100 text-sm rounded-lg placeholder-pearl-500 focus:outline-none focus:border-crimson-600 transition-colors"
                  autoComplete="off"
                  spellCheck={false}
                  autoFocus
                />

                {isLoading && (
                  // The results panel below owns the live status; this cue is visual only.
                  <div aria-hidden="true" className="absolute end-3 top-1/2 -translate-y-1/2">
                    <div className="w-4 h-4 border-2 border-noir-600 border-t-crimson-500 rounded-full animate-spin motion-reduced:hidden" />
                    <span className="hidden motion-reduced:inline text-xs text-pearl-400">
                      {loadingLabel}
                    </span>
                  </div>
                )}
              </div>
              <button
                onClick={closeSearch}
                className="text-sm text-pearl-400 hover:text-pearl-200 px-2 py-2 transition-colors"
              >
                {cancelLabel}
              </button>
            </div>
            <SearchResultsPanel
              mobile={true}
              isOpen={isOpen}
              query={query}
              panelId={panelId}
              {...panelProps}
            />
          </div>
        )}
      </>
    );
  }

  const showPanel =
    isOpen &&
    (query.length < 2 ||
      panelProps.hasResults ||
      (!isLoading && query.length >= 2 && panelProps.suggestions));

  return (
    <div
      className={
        compact
          ? `relative h-9 flex-shrink-0 transition-[width] duration-200 ease-smooth ${isOpen ? 'w-72' : 'w-9'}`
          : 'relative'
      }
    >
      {compact && !isOpen ? (
        <button
          type="button"
          onClick={() => {
            setIsOpen(true);
            setTimeout(() => inputRef.current?.focus(), 50);
          }}
          className="flex h-9 w-full items-center justify-center rounded-lg border border-noir-700/60 bg-noir-800/80 text-pearl-400 transition-colors hover:bg-noir-800 hover:text-pearl-200"
          aria-label={openSearchLabel}
        >
          <MagnifyingGlassIcon className="h-4 w-4" />
        </button>
      ) : (
        <form
          onSubmit={(e) => {
            e.preventDefault();
            panelProps.handleSearchAll();
          }}
          className="relative z-50 w-full"
        >
          <MagnifyingGlassIcon className="absolute start-3 top-1/2 -translate-y-1/2 w-4 h-4 text-pearl-500" />
          <input
            ref={inputRef}
            type="text"
            value={query}
            onChange={(e) => setQuery(e.target.value)}
            onKeyDown={handleKeyDown}
            onFocus={() => setIsOpen(true)}
            placeholder={desktopSearchPlaceholder}
            role="combobox"
            aria-expanded={isOpen}
            aria-controls={panelId}
            aria-label={searchContentLabel}
            aria-activedescendant={
              selectedIndex >= 0 ? `${optionIdPrefix}${selectedIndex}` : undefined
            }
            aria-autocomplete="list"
            className="w-full h-9 ps-9 pe-3 bg-noir-800/80 border border-noir-700/60 text-pearl-200 text-sm rounded-lg placeholder-pearl-500 focus:outline-none focus:border-pearl-600/40 focus:bg-noir-800 transition-all duration-150"
            autoComplete="off"
            spellCheck={false}
          />

          {isLoading && (
            // Announce only while the results panel (and its own status) is not shown.
            <div
              role={showPanel ? undefined : 'status'}
              aria-hidden={showPanel ? true : undefined}
              className="absolute end-3 top-1/2 -translate-y-1/2"
            >
              <div
                aria-hidden="true"
                className="w-3.5 h-3.5 border-2 border-noir-600 border-t-crimson-500 rounded-full animate-spin motion-reduced:hidden"
              />
              <span className="sr-only motion-reduced:not-sr-only text-xs text-pearl-400">
                {loadingLabel}
              </span>
            </div>
          )}
        </form>
      )}
      {showPanel && (
        <>
          <div
            className="fixed inset-0 bg-black/50 z-40 animate-fade-in"
            onClick={() => setIsOpen(false)}
          />

          <SearchResultsPanel
            mobile={false}
            isOpen={isOpen}
            query={query}
            panelId={panelId}
            {...panelProps}
          />
        </>
      )}
    </div>
  );
};

export default SearchOverlay;
