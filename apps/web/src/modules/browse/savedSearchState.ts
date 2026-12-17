import { plural, t } from '@lingui/core/macro';

import type { ContentFilter, VRFilter, WatchedSceneVisibility } from '../../types/filters';

/**
 * A saved search is a browse page's exact state: its search text, the URL parameters the page
 * encodes, and the account settings the page reads. Core and the user-data plugin store it as is
 * and never interpret it; Android and Apple read the same record, so keys are the
 * page's own parameter names and every value is a string (or, from another client, a list of
 * strings).
 */
export type SavedSearchPage = 'scenes' | 'performers' | 'search';
export type SavedSearchFilters = Record<string, string | string[]>;
export interface CapturedSearch {
  page: SavedSearchPage;
  query: string;
  filters: SavedSearchFilters;
}

export interface PageSettings {
  contentCategory?: ContentFilter;
  vrFilter?: VRFilter;
  watchedSceneVisibility?: WatchedSceneVisibility;
}
type SettingKey = keyof PageSettings;

/** The account settings each page reads, saved with its search and applied when reopened. */
export const PAGE_SETTINGS: Record<SavedSearchPage, readonly SettingKey[]> = {
  scenes: ['contentCategory', 'vrFilter', 'watchedSceneVisibility'],
  // The performers directory lists performers by their scenes' category and video.
  performers: ['contentCategory', 'vrFilter'],
  // The search keeps to the viewer's category.
  search: ['contentCategory'],
};

const SETTING_VALUES: Record<SettingKey, readonly string[]> = {
  contentCategory: ['all', 'straight', 'gay', 'trans'],
  vrFilter: ['all', 'vr-only', 'no-vr', 'clips'],
  watchedSceneVisibility: ['show', 'hide'],
};

/** URL keys a saved search leaves out: the search text (saved as query) and paging, so a
 * reopened search starts at the top. */
const UNSAVED_KEYS = new Set(['q', 'cursor', 'page']);
const FILTER_KEY = /^[A-Za-z][A-Za-z0-9_.-]{0,63}$/;
export const MAXIMUM_SAVED_SEARCH_NAME = 200;

type SavedSearchRoute = '/films' | '/scenes' | '/performers' | '/search';
const ROUTES: Record<SavedSearchPage, SavedSearchRoute> = {
  scenes: '/scenes',
  performers: '/performers',
  search: '/search',
};

/**
 * A search page saves the catalog search's own parameters (kind, sort, direction, qMode,
 * description), so every client can send them as they are. Its URL names the one kind it shows
 * `tab`.
 */
const SEARCH_KIND_KEY = 'kind';
const SEARCH_TAB_KEY = 'tab';

const urlValue = (value: unknown): string | string[] | null => {
  if (typeof value === 'string') return value === '' ? null : value;
  if (typeof value === 'number' || typeof value === 'boolean') return String(value);
  if (Array.isArray(value)) {
    const values = value.filter((item): item is string => typeof item === 'string' && item !== '');
    return values.length > 0 ? values : null;
  }
  return null;
};

/** The saved form of a page's current URL search and settings. */
export function captureSavedSearch(
  page: SavedSearchPage,
  search: Record<string, unknown>,
  settings: PageSettings
): CapturedSearch {
  const filters: SavedSearchFilters = {};
  for (const key of Object.keys(search).sort()) {
    const value = urlValue(search[key]);
    if (UNSAVED_KEYS.has(key) || value === null || !FILTER_KEY.test(key)) continue;
    filters[key] = value;
  }
  for (const key of PAGE_SETTINGS[page]) {
    const value = settings[key];
    if (value !== undefined) filters[key] = value;
  }
  const sorted = Object.fromEntries(Object.entries(filters).sort(([a], [b]) => a.localeCompare(b)));
  return { page, query: typeof search.q === 'string' ? search.q : '', filters: sorted };
}

export interface RestoredSearch {
  to: SavedSearchRoute;
  search: Record<string, string>;
  settings: PageSettings;
}

/** Where a saved search reopens: its page, the URL search to navigate with, and the settings
 * to apply first. A setting value this client does not know is ignored. */
export function restoreSavedSearch(saved: CapturedSearch): RestoredSearch {
  const settingKeys: readonly string[] = PAGE_SETTINGS[saved.page];
  const search: Record<string, string> = {};
  const settings: PageSettings = {};
  if (saved.query) search.q = saved.query;
  for (const [key, raw] of Object.entries(saved.filters ?? {})) {
    if (saved.page === 'search' && key === SEARCH_KIND_KEY) {
      // The page shows all kinds or one; a search of several kinds reopens all of them.
      const kinds = Array.isArray(raw) ? raw : raw.split(',');
      if (kinds.length === 1 && kinds[0]) search[SEARCH_TAB_KEY] = kinds[0];
      continue;
    }
    const value = Array.isArray(raw) ? raw.join(',') : raw;
    if (settingKeys.includes(key)) {
      const setting = key as SettingKey;
      if (SETTING_VALUES[setting].includes(value)) Object.assign(settings, { [setting]: value });
      continue;
    }
    if (!UNSAVED_KEYS.has(key) && value !== '') search[key] = value;
  }
  if (saved.page === 'scenes') {
    const to = search.contentType === 'film' ? '/films' : '/scenes';
    delete search.contentType;
    return { to, search, settings };
  }
  return { to: ROUTES[saved.page] ?? '/scenes', search, settings };
}

export interface CatalogSearchState {
  query: string;
  /** The one kind shown, or null for every kind. */
  kind: string | null;
  sort: string;
  direction: string;
  qMode: string;
  description: string;
  library?: string;
}

/** The defaults a saved catalog search leaves out. */
const CATALOG_SEARCH_DEFAULTS = {
  sort: 'relevance',
  direction: 'asc',
  qMode: 'contains',
  description: 'any',
} as const;

/** The Scenes search a search page is saved as where the server has no search page. */
export function scenesFallbackOf(captured: CapturedSearch): CapturedSearch {
  const { library, contentCategory } = captured.filters;
  return captureSavedSearch(
    'scenes',
    { q: captured.query, library },
    typeof contentCategory === 'string' ? { contentCategory: contentCategory as ContentFilter } : {}
  );
}

/** The saved form of the search page: its text, its searchCatalog parameters, and its settings. */
export function captureCatalogSearch(
  state: CatalogSearchState,
  settings: PageSettings
): CapturedSearch {
  const search: Record<string, unknown> = {
    q: state.query,
    [SEARCH_KIND_KEY]: state.kind ? [state.kind] : undefined,
    library: state.library,
  };
  for (const key of Object.keys(
    CATALOG_SEARCH_DEFAULTS
  ) as (keyof typeof CATALOG_SEARCH_DEFAULTS)[]) {
    if (state[key] !== CATALOG_SEARCH_DEFAULTS[key]) search[key] = state[key];
  }
  // Direction means nothing to a best-match order.
  if (state.sort === 'relevance') delete search.direction;
  return captureSavedSearch('search', search, settings);
}

const listLength = (value: string | string[] | undefined): number =>
  value === undefined
    ? 0
    : (Array.isArray(value) ? value : value.split(',')).filter(Boolean).length;

/**
 * A readable default name: the search text, the category and VR choice, and the scenes' chosen
 * tags, performers and studios (their names when the page knows them, else counts). An empty
 * search is named after its page.
 */
export function defaultSavedSearchName(captured: CapturedSearch, entityNames: string[]): string {
  const { filters } = captured;
  const parts: string[] = [];
  if (captured.query.trim()) parts.push(`“${captured.query.trim()}”`);
  const category = filters.contentCategory;
  if (category === 'straight') parts.push(t`Straight`);
  if (category === 'gay') parts.push(t`Gay`);
  if (category === 'trans') parts.push(t`Trans`);
  if (filters.vrFilter === 'vr-only') parts.push(t`VR`);
  if (filters.vrFilter === 'no-vr') parts.push(t`Standard`);
  if (filters.vrFilter === 'clips') parts.push(t`Verticals`);
  if (captured.page === 'scenes') {
    if (entityNames.length > 0) {
      parts.push(entityNames.slice(0, 3).join(', '));
    } else {
      const tags = listLength(filters.tags);
      const performers = listLength(filters.performers);
      const studios = listLength(filters.studios);
      if (tags) parts.push(plural(tags, { one: '# tag', other: '# tags' }));
      if (performers) parts.push(plural(performers, { one: '# performer', other: '# performers' }));
      if (studios) parts.push(plural(studios, { one: '# studio', other: '# studios' }));
    }
  } else if (captured.page === 'performers' && typeof filters.letter === 'string') {
    parts.push(filters.letter);
  }
  if (parts.length === 0) {
    if (captured.page === 'scenes' && filters.contentType === 'film') return t`All films`;
    if (captured.page === 'search') return t`All results`;
    return captured.page === 'scenes' ? t`All scenes` : t`All performers`;
  }
  if (captured.page === 'scenes' && filters.contentType === 'film') parts.unshift(t`Films`);
  if (captured.page === 'performers') parts.unshift(t`Performers`);
  return parts.join(' · ').slice(0, MAXIMUM_SAVED_SEARCH_NAME);
}
