import {
  getSearchNavigationIntent,
  normalizeSearchResult,
  type SearchNavigationIntent,
} from './searchContracts';
import type {
  SearchSceneSuggestion,
  SearchSuggestion,
  SearchSuggestionsResponse,
  SearchTopSuggestion,
} from './searchClient';
import { t } from '@lingui/core/macro';

export type SearchSessionItemType =
  'topResult' | 'scene' | 'performer' | 'studio' | 'tag' | 'searchAll';

export interface SearchSessionTopResult {
  id: string;
  name: string;
  image_path?: string;
  artworkResolved?: boolean;
  type: SearchTopSuggestion['kind'];
  previewUrl?: string;
  contentType?: SearchTopSuggestion['contentType'];
}

export interface SearchSessionItem {
  type: SearchSessionItemType;
  id: string;
  rawId: string;
  index: number;
  label: string;
  thumbnailUrl?: string | null;
  result: unknown;
  suggestion?: SearchSuggestion | SearchSceneSuggestion;
}

export interface SearchSuggestionSessionOptions {
  query: string;
  suggestions: SearchSuggestionsResponse | null | undefined;
  includeScenes?: boolean;
  includeTopResult?: boolean;
  includeSearchAll?: boolean;
}

export interface SearchSuggestionSession {
  topResult: SearchSessionTopResult | null;
  /** The suggestions listed under the top result: the top result itself and hidden kinds left out. */
  sections: SearchSuggestionsResponse | null;
  items: SearchSessionItem[];
  hasResults: boolean;
  sectionIndexes: {
    sceneBaseIndex: number;
    performerBaseIndex: number;
    studioBaseIndex: number;
  };
  searchAllItem: SearchSessionItem | null;
}

export type SearchSelectionIntent =
  | { type: 'select'; selectedIndex: number }
  | { type: 'choose'; selectedIndex: number }
  | { type: 'search-all' }
  | { type: 'close' }
  | { type: 'none' };

export interface SearchSelectionInput {
  key: string;
  selectedIndex: number;
  itemCount: number;
}

export interface SearchUiState {
  query: string;
  isOpen: boolean;
  selectedIndex: number;
}

export type SearchUiEvent =
  | { type: 'open' }
  | { type: 'close' }
  | { type: 'set-open'; isOpen: boolean }
  | { type: 'set-query'; query: string }
  | { type: 'set-selected-index'; selectedIndex: number }
  | { type: 'reset-selection' };

export function createSearchUiState(): SearchUiState {
  return {
    query: '',
    isOpen: false,
    selectedIndex: -1,
  };
}

export function reduceSearchUiState(state: SearchUiState, event: SearchUiEvent): SearchUiState {
  switch (event.type) {
    case 'open':
      return { ...state, isOpen: true };
    case 'close':
      return { query: '', isOpen: false, selectedIndex: -1 };
    case 'set-open':
      return { ...state, isOpen: event.isOpen };
    case 'set-query':
      if (state.query === event.query) {
        return state;
      }
      return { ...state, query: event.query, selectedIndex: -1 };
    case 'set-selected-index':
      return { ...state, selectedIndex: event.selectedIndex };
    case 'reset-selection':
      return state.selectedIndex === -1 ? state : { ...state, selectedIndex: -1 };
    default:
      return state;
  }
}

function getTopResult(
  suggestions: SearchSuggestionsResponse | null | undefined,
  includeScenes: boolean
): SearchSessionTopResult | null {
  const top = suggestions?.top;
  if (!top || (top.kind === 'scene' && !includeScenes)) return null;
  const { kind, ...rest } = top;
  return { ...rest, type: kind };
}

/** Each section without the top result, so it is listed once. */
function getSections(
  suggestions: SearchSuggestionsResponse | null | undefined,
  topResult: SearchSessionTopResult | null,
  includeScenes: boolean
): SearchSuggestionsResponse | null {
  if (!suggestions) return null;
  const without = <T extends { id: string }>(items: T[], kind: SearchSessionTopResult['type']) =>
    topResult?.type === kind ? items.filter((item) => item.id !== topResult.id) : items;
  return {
    scenes: includeScenes ? without(suggestions.scenes, 'scene') : [],
    performers: without(suggestions.performers, 'performer'),
    studios: without(suggestions.studios, 'studio'),
    tags: without(suggestions.tags, 'tag'),
  };
}

function createSceneItem(scene: SearchSceneSuggestion, index: number): SearchSessionItem {
  return {
    type: 'scene',
    id: `scene-${scene.id}`,
    rawId: scene.id,
    index,
    label: scene.title,
    thumbnailUrl: scene.screenshot ?? null,
    suggestion: scene,
    result: {
      kind: 'scene',
      contentType: scene.contentType,
      id: scene.id,
      title: scene.title,
      screenshot: scene.screenshot,
    },
  };
}

function createSuggestionItem(
  type: 'performer' | 'studio' | 'tag',
  suggestion: SearchSuggestion,
  index: number
): SearchSessionItem {
  return {
    type,
    id: `${type}-${suggestion.id}`,
    rawId: suggestion.id,
    index,
    label: suggestion.name,
    thumbnailUrl: suggestion.image_path ?? null,
    suggestion,
    result: {
      kind: type,
      id: suggestion.id,
      name: suggestion.name,
      image_path: suggestion.image_path,
    },
  };
}

function createTopResultItem(topResult: SearchSessionTopResult, index: number): SearchSessionItem {
  return {
    type: 'topResult',
    id: `top-${topResult.id}`,
    rawId: topResult.id,
    index,
    label: topResult.name,
    thumbnailUrl: topResult.image_path ?? null,
    result: {
      kind: topResult.type,
      contentType: topResult.contentType,
      id: topResult.id,
      name: topResult.name,
      image_path: topResult.image_path,
    },
  };
}

function createSearchAllItem(query: string, index: number): SearchSessionItem {
  const trimmedQuery = query.trim();
  return {
    type: 'searchAll',
    id: 'search-all',
    rawId: 'search-all',
    index,
    label: trimmedQuery ? t`Search all for ${trimmedQuery}` : t`Search all`,
    result: {
      kind: 'search-all',
      id: 'search-all',
      query: trimmedQuery,
      label: trimmedQuery ? t`Search all for ${trimmedQuery}` : t`Search all`,
    },
  };
}

export function createSearchSuggestionSession({
  query,
  suggestions,
  includeScenes = true,
  includeTopResult = true,
  includeSearchAll = true,
}: SearchSuggestionSessionOptions): SearchSuggestionSession {
  const topResult = includeTopResult ? getTopResult(suggestions, includeScenes) : null;
  const sections = getSections(suggestions, topResult, includeScenes);
  const items: SearchSessionItem[] = [];
  let index = 0;

  if (topResult) {
    items.push(createTopResultItem(topResult, index++));
  }

  const sceneBaseIndex = index;
  for (const scene of sections?.scenes ?? []) {
    items.push(createSceneItem(scene, index++));
  }

  const performerBaseIndex = index;
  for (const performer of sections?.performers ?? []) {
    items.push(createSuggestionItem('performer', performer, index++));
  }

  const studioBaseIndex = index;
  for (const studio of sections?.studios ?? []) {
    items.push(createSuggestionItem('studio', studio, index++));
  }

  for (const tag of sections?.tags ?? []) {
    items.push(createSuggestionItem('tag', tag, index++));
  }

  const hasResults = Boolean(topResult) || items.length > 0;
  const searchAllItem = includeSearchAll && query.trim() ? createSearchAllItem(query, index) : null;

  if (searchAllItem) {
    items.push(searchAllItem);
  }

  return {
    topResult,
    sections,
    items,
    hasResults,
    sectionIndexes: {
      sceneBaseIndex,
      performerBaseIndex,
      studioBaseIndex,
    },
    searchAllItem,
  };
}

export function getSearchSessionNavigationIntent(item: SearchSessionItem): SearchNavigationIntent {
  return getSearchNavigationIntent(normalizeSearchResult(item.result));
}

export function getSearchSelectionIntent({
  key,
  selectedIndex,
  itemCount,
}: SearchSelectionInput): SearchSelectionIntent {
  switch (key) {
    case 'ArrowDown':
      return {
        type: 'select',
        selectedIndex:
          itemCount > 0 && selectedIndex < itemCount - 1 ? selectedIndex + 1 : selectedIndex,
      };
    case 'ArrowUp':
      return {
        type: 'select',
        selectedIndex: selectedIndex > 0 ? selectedIndex - 1 : -1,
      };
    case 'Enter':
      if (selectedIndex >= 0 && selectedIndex < itemCount) {
        return { type: 'choose', selectedIndex };
      }
      return { type: 'search-all' };
    case 'Escape':
      return { type: 'close' };
    default:
      return { type: 'none' };
  }
}
