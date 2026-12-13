import SearchResultArtwork from './SearchResultArtwork';
import React from 'react';
import { MagnifyingGlassIcon } from '@heroicons/react/24/outline';
import PerformerResultsList from './PerformerResultsList';
import SearchSectionHeader from './SearchSectionHeader';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import { getSearchNavigationIntent, normalizeSearchResult } from '../searchContracts';

import { t } from '@lingui/core/macro';

const SearchEmptyState = React.lazy(() => import('./SearchEmptyState'));

const TopResultCard = React.lazy(() => import('./TopResultCard'));

const SceneResultsList = React.lazy(() => import('./SceneResultsList'));

const SearchResultsPanel: React.FC<any> = ({
  recentSearches,
  removeSearch,
  clearAll,
  setQuery,
  query,
  isOpen,
  isLoading,
  suggestions,
  hasResults,
  topResult,
  selectedIndex,
  setSelectedIndex,
  sceneBaseIndex,
  performerBaseIndex,
  studioBaseIndex,
  navigate,
  closeSearch,
  handleSearchAll,
  handleRecentSearchSelect,
  panelRef,
  panelId,
  optionIdPrefix,
  mobile,
}) => {
  const { locale } = useAppLocale();
  const showEmptyState = isOpen && query.length < 2;
  const showResults = isOpen && suggestions && hasResults;
  const showNoResults = isOpen && !isLoading && query.length >= 2 && suggestions && !hasResults;
  const statusMessage = React.useMemo(() => {
    if (isLoading) {
      return t`Searching content`;
    }

    if (showNoResults) {
      return t`No results for “${query}”`;
    }

    if (showResults) {
      return t`${getSuggestionsCount(suggestions) + (topResult ? 1 : 0)} results available for “${query}”`;
    }

    if (showEmptyState) {
      return t`Search suggestions ready`;
    }

    return '';
    // eslint-disable-next-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  }, [
    isLoading,
    locale,
    query,
    showEmptyState,
    showNoResults,
    showResults,
    suggestions,
    topResult,
  ]);
  const handleSelectRecent = React.useCallback(
    (recentQuery: string) => {
      if (handleRecentSearchSelect) {
        handleRecentSearchSelect(recentQuery);
        return;
      }

      setQuery?.(recentQuery);
    },
    [handleRecentSearchSelect, setQuery]
  );
  const panelBody = (
    <>
      <div className="sr-only" role="status" aria-live="polite">
        {statusMessage}
      </div>
      <React.Suspense fallback={<div className="p-3 text-sm text-pearl-400">{t`Loading…`}</div>}>
        {showEmptyState && (
          <SearchEmptyState
            recentSearches={recentSearches}
            onSelectRecent={handleSelectRecent}
            onRemoveRecent={removeSearch}
            onClearRecent={clearAll}
          />
        )}

        {showResults && (
          <div className="divide-y divide-noir-700/50">
            {topResult && (
              <div className="p-3">
                <div className="px-1 mb-2">
                  <SearchSectionHeader title={t`Top match`} compact />
                </div>
                <TopResultCard
                  item={topResult}
                  isSelected={selectedIndex === 0}
                  onMouseEnter={() => setSelectedIndex(0)}
                  id={optionIdPrefix + 0}
                  data-search-index={0}
                />
              </div>
            )}
            <SceneResultsList
              optionIdPrefix={optionIdPrefix}
              scenes={suggestions.scenes}
              selectedIndex={selectedIndex}
              baseIndex={sceneBaseIndex}
              onMouseEnter={setSelectedIndex}
              onSelect={closeSearch}
            />

            <PerformerResultsList
              optionIdPrefix={optionIdPrefix}
              performers={suggestions.performers}
              selectedIndex={selectedIndex}
              baseIndex={performerBaseIndex}
              onMouseEnter={setSelectedIndex}
              onSelect={closeSearch}
            />

            {suggestions.studios.length > 0 && (
              <div>
                <SearchSectionHeader title={t`Studios`} compact />
                {suggestions.studios.map((studio: any, i: number) => {
                  const gi = studioBaseIndex + i;
                  return (
                    <button
                      key={studio.id}
                      onClick={() => {
                        navigate(
                          getSearchNavigationIntent(
                            normalizeSearchResult({
                              kind: 'studio',
                              id: studio.id,
                              name: studio.name,
                            })
                          ).to
                        );
                        closeSearch();
                      }}
                      onMouseEnter={() => setSelectedIndex(gi)}
                      id={optionIdPrefix + gi}
                      data-search-index={gi}
                      role="option"
                      aria-selected={selectedIndex === gi}
                      className={`w-full flex items-center gap-3 px-3 py-2.5 min-h-[44px] text-start transition-all duration-150 ${selectedIndex === gi ? 'bg-noir-700' : 'hover:bg-noir-700/50'}`}
                    >
                      <SearchResultArtwork
                        id={studio.id}
                        kind="studio"
                        src={studio.image_path}
                        resolved={studio.artworkResolved}
                        className="w-8 h-8 rounded-md object-contain bg-noir-700 shrink-0"
                      />
                      <span className="text-sm text-pearl-100 truncate">
                        <bdi>{studio.name}</bdi>
                      </span>
                      <span className="text-xs text-pearl-500 flex-shrink-0 ms-auto">
                        {t`Studio`}
                      </span>
                    </button>
                  );
                })}
              </div>
            )}
            {suggestions.tags.length > 0 && (
              <div className="p-3">
                <div className="px-1 mb-2">
                  <SearchSectionHeader title={t`Tags`} compact />
                </div>
                <div className="flex flex-wrap gap-1.5">
                  {suggestions.tags.map((tag: any) => (
                    <button
                      key={tag.id}
                      onClick={() => {
                        navigate(
                          getSearchNavigationIntent(
                            normalizeSearchResult({ kind: 'tag', id: tag.id, name: tag.name })
                          ).to
                        );
                        closeSearch();
                      }}
                      className="px-2.5 py-1 text-xs text-pearl-300 bg-noir-700/60 hover:bg-noir-600/60 border border-noir-600/40 rounded-full transition-colors"
                    >
                      <bdi>{tag.name}</bdi>
                    </button>
                  ))}
                </div>
              </div>
            )}
            <div
              className={`${mobile ? 'px-3 py-2.5 bg-noir-900/30' : 'flex items-center justify-between px-3 py-2.5 bg-noir-900/30'}`}
            >
              <button
                onClick={handleSearchAll}
                className="flex items-center gap-2 text-sm text-pearl-400 hover:text-pearl-200 transition-colors"
              >
                <MagnifyingGlassIcon className="w-4 h-4" />
                {t`See all results for “`}
                {query}&rdquo;
              </button>
              {!mobile && (
                <div className="hidden sm:flex items-center gap-3 text-[11px] text-pearl-500">
                  <span>
                    <kbd className="px-1 py-0.5 bg-noir-700 rounded text-[10px]">↵</kbd>{' '}
                    {t`search all`}
                  </span>
                  <span>
                    <kbd className="px-1 py-0.5 bg-noir-700 rounded text-[10px]">↑↓</kbd>{' '}
                    {t`navigate`}
                  </span>
                  <span>
                    <kbd className="px-1 py-0.5 bg-noir-700 rounded text-[10px]">{t`esc`}</kbd>{' '}
                    {t`close`}
                  </span>
                </div>
              )}
            </div>
          </div>
        )}
      </React.Suspense>
      {showNoResults && (
        <div className={`${mobile ? 'flex items-center justify-center py-12' : 'p-6 text-center'}`}>
          <div>
            <p className="text-sm text-pearl-500">
              {t`No results for “`}
              {query}&rdquo;
            </p>
            {!mobile && (
              <button
                onClick={handleSearchAll}
                className="mt-2 text-sm text-crimson-400 hover:text-crimson-300 transition-colors"
              >
                {t`Try a broader search`}
              </button>
            )}
          </div>
        </div>
      )}
    </>
  );

  return mobile ? (
    <div
      id={panelId}
      ref={panelRef}
      role="listbox"
      aria-label={t`Search results`}
      className="flex-1 overflow-y-auto"
    >
      {panelBody}
    </div>
  ) : (
    <div
      ref={panelRef}
      id={panelId}
      role="listbox"
      aria-label={t`Search results`}
      className="fixed end-3 mt-2 bg-noir-850 border border-noir-700 rounded-xl shadow-2xl z-50 max-h-[70vh] overflow-y-auto animate-fade-in-down"
      style={{ width: '580px', maxWidth: 'calc(100vw - 1.5rem)', top: '3rem' }}
    >
      {panelBody}
    </div>
  );
};

export default SearchResultsPanel;

function getSuggestionsCount(suggestions: {
  scenes: unknown[];
  performers: unknown[];
  studios: unknown[];
  tags: unknown[];
}) {
  return (
    suggestions.scenes.length +
    suggestions.performers.length +
    suggestions.studios.length +
    suggestions.tags.length
  );
}
