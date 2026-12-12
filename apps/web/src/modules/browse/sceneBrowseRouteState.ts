import {
  getSelectedTagIdsFromSearchParams,
  normalizeLengthFilter,
  normalizeReleasePeriod,
  type LengthFilter,
  type ReleasePeriod,
} from './sceneBrowseQuery';

type ScenesDirection = 'ASC' | 'DESC';

export interface ScenesRouteSearch {
  query: string;
  sort: string;
  dir: ScenesDirection;
  period: ReleasePeriod;
  length: LengthFilter;
  performers: string[];
  studios: string[];
  tags: string[];
  /** A featured category's family, named by its tag: Core opens every member. */
  featuredCategory: string;
  interactive: boolean;
}

export interface ScenesRouteSearchInput extends Record<string, unknown> {
  q?: string;
  sort?: string;
  dir?: string;
  period?: string;
  length?: string;
  performers?: string | string[];
  studios?: string | string[];
  tags?: string | string[];
  tag?: string;
  featuredCategory?: string;
  interactive?: string | boolean;
}

export const validateScenesRouteSearch = (
  search: Record<string, unknown>
): ScenesRouteSearchInput => {
  // TanStack merges validated search over the URL. Override a stale filter
  // explicitly, but keep plain Scenes links free of redundant parameters.
  return 'contentType' in search ? { ...search, contentType: 'scene' } : search;
};

export const validateFilmsRouteSearch = (
  search: Record<string, unknown>
): ScenesRouteSearchInput => ({ ...search, contentType: 'film' });

const splitSearchList = (value: unknown): string[] => {
  if (Array.isArray(value)) {
    return value.flatMap(splitSearchList);
  }

  if (typeof value !== 'string' && typeof value !== 'number') {
    return [];
  }

  return String(value).split(',').filter(Boolean);
};

const getStringSearchValue = (value: unknown): string | undefined => {
  if (Array.isArray(value)) {
    return getStringSearchValue(value[0]);
  }

  return typeof value === 'string' ? value : undefined;
};

const normalizeDirection = (value: unknown): ScenesDirection => {
  const direction = getStringSearchValue(value)?.toUpperCase();
  return direction === 'ASC' || direction === 'DESC' ? direction : 'DESC';
};

const normalizeBoolean = (value: unknown): boolean => {
  if (typeof value === 'boolean') {
    return value;
  }

  return getStringSearchValue(value) === 'true';
};

export const parseScenesRouteSearch = (search: Record<string, unknown>): ScenesRouteSearch => {
  const searchParams = new URLSearchParams();
  const tags = splitSearchList(search.tags);
  const legacyTag = getStringSearchValue(search.tag);

  tags.forEach((tag) => searchParams.append('tags', tag));
  if (legacyTag) searchParams.set('tag', legacyTag);

  return {
    query: (getStringSearchValue(search.q) || '').trim(),
    sort: getStringSearchValue(search.sort) || 'date',
    dir: normalizeDirection(search.dir),
    period: normalizeReleasePeriod(getStringSearchValue(search.period) ?? null),
    length: normalizeLengthFilter(getStringSearchValue(search.length) ?? null),
    performers: splitSearchList(search.performers),
    studios: splitSearchList(search.studios),
    tags: getSelectedTagIdsFromSearchParams(searchParams),
    featuredCategory: (getStringSearchValue(search.featuredCategory) || '').trim(),
    interactive: normalizeBoolean(search.interactive),
  };
};

export const createScenesRouteSearchInput = (
  searchParams: URLSearchParams
): ScenesRouteSearchInput => {
  const search: ScenesRouteSearchInput = {};

  searchParams.forEach((value, key) => {
    const existing = search[key];
    if (Array.isArray(existing)) {
      search[key] = [...existing, value];
      return;
    }

    search[key] = existing === undefined ? value : [existing, value];
  });

  return search;
};

export const createScenesRouteSearchParams = (
  current: URLSearchParams,
  overrides: Record<string, string>
): URLSearchParams => {
  const next = new URLSearchParams(current);
  const overridesTags = Object.prototype.hasOwnProperty.call(overrides, 'tags');

  Object.entries(overrides).forEach(([key, value]) => {
    if (value) {
      next.set(key, value);
      return;
    }

    next.delete(key);
  });

  const tags = overridesTags
    ? (overrides.tags || '').split(',').filter(Boolean)
    : getSelectedTagIdsFromSearchParams(next);

  next.delete('tag');
  if (tags.length > 0) {
    next.set('tags', Array.from(new Set(tags)).join(','));
  } else {
    next.delete('tags');
  }

  return next;
};
