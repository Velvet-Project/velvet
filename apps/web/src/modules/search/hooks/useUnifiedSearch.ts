import { useCallback, useEffect, useId, useLayoutEffect, useMemo, useRef, useState } from 'react';
import { useNavigate } from '@tanstack/react-router';
import { useReducedMotion } from '../../../platform/velvet/webMotionPolicy';
import { useIsMobile } from '../../../hooks/useMediaQuery';
import { useRecentSearches } from '../../../hooks/useRecentSearches';
import { useUnifiedSearchKeyboard } from './useUnifiedSearchKeyboard';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import {
  createSearchUiState,
  createSearchSuggestionSession,
  getSearchSessionNavigationIntent,
  reduceSearchUiState,
  type SearchSessionItem,
} from '../searchSession';
import { useSearchSuggestions } from '../useSearchSuggestions';

export function useUnifiedSearch({
  externalOpen,
  onClose,
}: {
  externalOpen?: boolean;
  onClose?: () => void;
}) {
  const navigate = useNavigate();
  const isMobile = useIsMobile();
  const reducedMotion = useReducedMotion();
  const { locale } = useAppLocale();
  const { searches: recentSearches, addSearch, removeSearch, clearAll } = useRecentSearches();
  const [searchUiState, setSearchUiState] = useState(createSearchUiState);
  const { query, isOpen, selectedIndex } = searchUiState;
  const inputRef = useRef<HTMLInputElement>(null);
  const panelRef = useRef<HTMLDivElement>(null);
  const openerRef = useRef<HTMLElement | null>(null);
  const wasOpenRef = useRef(false);
  const searchId = useId();
  const panelId = `${searchId}results`;
  const optionIdPrefix = `${searchId}item-`;

  const setQuery = useCallback((nextQuery: React.SetStateAction<string>) => {
    setSearchUiState((state) =>
      reduceSearchUiState(state, {
        type: 'set-query',
        query: typeof nextQuery === 'function' ? nextQuery(state.query) : nextQuery,
      })
    );
  }, []);

  // Remember what opened the search so closing can return focus there.
  const rememberOpener = useCallback(() => {
    if (wasOpenRef.current) return;
    const active = document.activeElement;
    const ownsFocus =
      active instanceof HTMLElement &&
      (active === inputRef.current || Boolean(panelRef.current?.contains(active)));
    openerRef.current =
      active instanceof HTMLElement && active !== document.body && !ownsFocus ? active : null;
  }, []);

  const setIsOpen = useCallback(
    (nextIsOpen: React.SetStateAction<boolean>) => {
      if (nextIsOpen === true) rememberOpener();
      setSearchUiState((state) =>
        reduceSearchUiState(state, {
          type: 'set-open',
          isOpen: typeof nextIsOpen === 'function' ? nextIsOpen(state.isOpen) : nextIsOpen,
        })
      );
    },
    [rememberOpener]
  );

  const setSelectedIndex = useCallback((nextIndex: React.SetStateAction<number>) => {
    setSearchUiState((state) =>
      reduceSearchUiState(state, {
        type: 'set-selected-index',
        selectedIndex: typeof nextIndex === 'function' ? nextIndex(state.selectedIndex) : nextIndex,
      })
    );
  }, []);

  const resetSuggestionSelection = useCallback(() => {
    setSearchUiState((state) => reduceSearchUiState(state, { type: 'reset-selection' }));
  }, []);
  const { suggestions, isLoading } = useSearchSuggestions(query);
  // New or cleared suggestions start without a selection.
  useEffect(() => resetSuggestionSelection(), [resetSuggestionSelection, suggestions]);

  useEffect(() => {
    if (externalOpen) {
      setSearchUiState((state) => reduceSearchUiState(state, { type: 'open' }));
      setTimeout(() => inputRef.current?.focus(), 50);
    }
  }, [externalOpen]);

  const searchSession = useMemo(
    () =>
      createSearchSuggestionSession({
        query,
        suggestions,
        includeScenes: true,
        includeTopResult: true,
        includeSearchAll: true,
      }),
    [query, suggestions, locale] // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  );
  const { topResult, hasResults } = searchSession;
  const navItems = searchSession.items;

  useEffect(() => {
    if (selectedIndex < 0) return;
    const panel = panelRef.current;
    if (!panel) return;
    const selected = panel.querySelector(`[data-search-index="${selectedIndex}"]`);
    selected?.scrollIntoView({ block: 'nearest', behavior: reducedMotion ? 'auto' : 'smooth' });
  }, [reducedMotion, selectedIndex]);

  // Result rows mark their position with data-search-index; give each a per-instance id so
  // aria-activedescendant references a real option.
  useLayoutEffect(() => {
    const panel = panelRef.current;
    if (!panel) return;
    panel.querySelectorAll<HTMLElement>('[data-search-index]').forEach((option) => {
      option.id = `${optionIdPrefix}${option.dataset.searchIndex}`;
    });
  });

  // Return focus to the opener if closing the search left focus nowhere.
  useEffect(() => {
    if (!isOpen && wasOpenRef.current) {
      const opener = openerRef.current;
      openerRef.current = null;
      const focusLost = !document.activeElement || document.activeElement === document.body;
      if (opener?.isConnected && focusLost) opener.focus();
    }
    wasOpenRef.current = isOpen;
  }, [isOpen]);

  useEffect(() => {
    if (isMobile && isOpen) {
      document.body.style.overflow = 'hidden';
      return () => {
        document.body.style.overflow = '';
      };
    }
  }, [isMobile, isOpen]);

  useEffect(() => {
    const handler = () => {
      rememberOpener();
      setSearchUiState((state) => reduceSearchUiState(state, { type: 'open' }));
      setTimeout(() => inputRef.current?.focus(), 50);
    };
    window.addEventListener('openSearch', handler);
    return () => window.removeEventListener('openSearch', handler);
  }, [rememberOpener]);

  useEffect(() => {
    if (isMobile) return;
    const handleClickOutside = (e: MouseEvent) => {
      if (
        panelRef.current &&
        !panelRef.current.contains(e.target as Node) &&
        inputRef.current &&
        !inputRef.current.contains(e.target as Node)
      ) {
        setIsOpen(false);
      }
    };
    document.addEventListener('mousedown', handleClickOutside);
    return () => document.removeEventListener('mousedown', handleClickOutside);
  }, [isMobile, setIsOpen]);

  const closeSearch = useCallback(() => {
    setSearchUiState((state) => reduceSearchUiState(state, { type: 'close' }));
    inputRef.current?.blur();
    onClose?.();
  }, [onClose]);

  const handleSearchAll = useCallback(() => {
    if (searchSession.searchAllItem) {
      addSearch(query.trim());
      closeSearch();
      navigate(getSearchSessionNavigationIntent(searchSession.searchAllItem));
    }
  }, [query, addSearch, closeSearch, navigate, searchSession.searchAllItem]);

  const handleRecentSearchSelect = useCallback(
    (recentQuery: string) => {
      const trimmedQuery = recentQuery.trim();
      if (!trimmedQuery) return;

      addSearch(trimmedQuery);
      closeSearch();
      navigate({ to: '/search', search: { q: trimmedQuery } });
    },
    [addSearch, closeSearch, navigate]
  );

  const handleNavItemSelect = useCallback(
    (navItem: SearchSessionItem) => {
      closeSearch();
      if (navItem.type === 'searchAll') {
        addSearch(query.trim());
      }
      navigate(getSearchSessionNavigationIntent(navItem));
    },
    [addSearch, closeSearch, navigate, query]
  );

  const handleKeyDown = useUnifiedSearchKeyboard({
    inputRef,
    navItems,
    selectedIndex,
    setSelectedIndex,
    handleNavItemSelect,
    handleSearchAll,
    closeSearch,
    setIsOpen,
    isMobile,
  });

  const { sceneBaseIndex, performerBaseIndex, studioBaseIndex } = searchSession.sectionIndexes;

  return {
    isMobile,
    recentSearches,
    addSearch,
    removeSearch,
    clearAll,
    query,
    setQuery,
    suggestions: searchSession.sections,
    isOpen,
    setIsOpen,
    isLoading,
    selectedIndex,
    setSelectedIndex,
    inputRef,
    panelRef,
    topResult,
    handleSearchAll,
    handleRecentSearchSelect,
    handleNavItemSelect,
    handleKeyDown,
    closeSearch,
    sceneBaseIndex,
    performerBaseIndex,
    studioBaseIndex,
    hasResults,
    panelId,
    optionIdPrefix,
  };
}
