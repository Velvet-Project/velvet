/**
 * The /search URL: the query, the result kind tab, a pinned target, the library, and the filters
 * (their searchCatalog names; a default is left out).
 */
export interface SearchRouteSearchInput {
  q?: string;
  tab?: string;
  targetId?: string;
  library?: string;
  sort?: string;
  direction?: string;
  qMode?: string;
  description?: string;
}

const SEARCH_ROUTE_KEYS = [
  'q',
  'tab',
  'targetId',
  'library',
  'sort',
  'direction',
  'qMode',
  'description',
] as const;

const routeString = (value: unknown): string | undefined => {
  if (Array.isArray(value)) return routeString(value[0]);
  if (typeof value === 'number') return String(value);
  return typeof value === 'string' && value !== '' ? value : undefined;
};

/** Keeps the known /search params as strings and drops everything else. */
export const validateSearchRouteSearch = (
  search: Record<string, unknown>
): SearchRouteSearchInput => {
  const next: SearchRouteSearchInput = {};
  for (const key of SEARCH_ROUTE_KEYS) {
    const value = routeString(search[key]);
    if (value !== undefined) next[key] = value;
  }
  return next;
};
