import { useCallback, useRef, useState } from 'react';
import {
  infiniteQueryOptions,
  keepPreviousData,
  type UseInfiniteQueryResult,
  type UseQueryResult,
} from '@tanstack/react-query';
import { useLocation, useNavigate, useSearch } from '@tanstack/react-router';

import { queryKeys } from '../../platform/query/keys';
import {
  listCatalogEntities,
  type CatalogEntityKind,
  type CatalogEntityOrganization,
  type CatalogEntityDirectoryFilters,
} from '../../platform/admin/catalogEntitiesApi';
import {
  searchVelvetCatalog,
  type CatalogDiscoveryRequest,
  type DiscoveryKind,
} from '../../platform/velvet/catalogDiscoverySdk';
import { useLibrarySelection, type LibrarySelection } from '../../platform/velvet/librarySelection';

// Browse Route State for the Velvet catalog surfaces: Images, Galleries, the performer /
// studio / tag directories (CanonicalEntities), and catalog Search. The URL holds the browse
// intent (library, query, the open item, the directory letter) so a reload or a return from a
// detail page restores the same view. `library` keeps its existing name and meaning.

const stringParam = (value: unknown): string => {
  if (Array.isArray(value)) return stringParam(value[0]);
  if (typeof value === 'number') return String(value);
  return typeof value === 'string' ? value.trim() : '';
};

export interface CatalogRouteSearch {
  /** Explicit library choice; empty means the default library. */
  library: string;
}

export interface ImagesRouteSearch extends CatalogRouteSearch {
  /** Image shown above the grid and preselected for editing. */
  image: string;
}

export interface GalleriesRouteSearch extends CatalogRouteSearch {
  /** The open gallery. */
  gallery: string;
  /** Only the named gallery may reopen its editor. */
  edit: string;
  /** Limits the list to galleries linked to a performer or studio. */
  entityId: string;
  /** Performer and source to return to when an album was opened from a profile. */
  performer: string;
  source: string;
}

export interface EntityDirectoryRouteSearch extends CatalogRouteSearch {
  query: string;
  /** Directory position: the letter the list starts at. */
  letter: string;
  /**
   * Administrator-only provider-match filter (`unorganized` = no metadata-provider match).
   * The page decides whether the viewer may apply it.
   */
  organization: CatalogEntityOrganization | '';
  sort: NonNullable<CatalogEntityDirectoryFilters['sort']>;
  direction: NonNullable<CatalogEntityDirectoryFilters['direction']>;
  gender: string[];
  country: string[];
  ethnicity: string[];
  eyeColor: string[];
  hairColor: string[];
  activeOnly: boolean;
  parentMode: 'all' | 'parent' | 'subsidiary';
}

/**
 * The /search filters by their searchCatalog names, each with its allowed values; the first is the
 * default, which the URL leaves out.
 */
export const SEARCH_FILTER_VALUES = {
  qMode: ['contains', 'prefix', 'equals'],
  description: ['any', 'present', 'missing'],
  sort: ['relevance', 'name', 'created_at', 'updated_at'],
  direction: ['asc', 'desc'],
} as const;
export type SearchFilterKey = keyof typeof SEARCH_FILTER_VALUES;
export type CatalogSearchFilters = {
  [K in SearchFilterKey]: (typeof SEARCH_FILTER_VALUES)[K][number];
};

/** The result types of /search. */
export const publicKinds: DiscoveryKind[] = [
  'scene',
  'image',
  'gallery',
  'performer',
  'studio',
  'tag',
  'group',
  'marker',
];
export const adminKinds: DiscoveryKind[] = [...publicKinds, 'file', 'folder'];

const searchFilter = <K extends SearchFilterKey>(
  key: K,
  value: unknown
): CatalogSearchFilters[K] => {
  const allowed: readonly string[] = SEARCH_FILTER_VALUES[key];
  const text = stringParam(value);
  return (allowed.includes(text) ? text : allowed[0]) as CatalogSearchFilters[K];
};

export interface CatalogSearchRouteSearch extends CatalogRouteSearch, CatalogSearchFilters {
  query: string;
  tab: string;
  targetId: string;
}

const DIRECTORY_LETTERS = new Set(['#', ...'ABCDEFGHIJKLMNOPQRSTUVWXYZ']);

export const parseImagesRouteSearch = (search: Record<string, unknown>): ImagesRouteSearch => ({
  library: stringParam(search.library),
  image: stringParam(search.image),
});

export const parseGalleriesRouteSearch = (
  search: Record<string, unknown>
): GalleriesRouteSearch => ({
  library: stringParam(search.library),
  gallery: stringParam(search.gallery),
  edit: stringParam(search.edit),
  entityId: stringParam(search.entityId),
  performer: stringParam(search.performer),
  source: stringParam(search.source),
});

export const parseEntityDirectoryRouteSearch = (
  search: Record<string, unknown>
): EntityDirectoryRouteSearch => {
  const letter = stringParam(search.letter).toUpperCase();
  const organization = stringParam(search.organization);
  const sort = stringParam(search.sort);
  const direction = stringParam(search.dir);
  const parentMode = stringParam(search.parent);
  const values = (key: string): string[] => {
    const raw = search[key];
    return (
      Array.isArray(raw)
        ? raw.flatMap((item) => stringParam(item).split(','))
        : stringParam(raw).split(',')
    )
      .map((item) => item.trim())
      .filter(Boolean)
      .slice(0, 10);
  };
  return {
    library: stringParam(search.library),
    query: stringParam(search.q),
    letter: DIRECTORY_LETTERS.has(letter) ? letter : '',
    organization:
      organization === 'organized' || organization === 'unorganized' ? organization : '',
    sort:
      sort === 'created_at' || sort === 'sceneCount' || sort === 'birth_date' || sort === 'random'
        ? sort
        : 'name',
    direction: direction === 'desc' ? 'desc' : 'asc',
    gender: values('gender'),
    country: values('country'),
    ethnicity: values('ethnicity'),
    eyeColor: values('eyeColor'),
    hairColor: values('hairColor'),
    activeOnly: search.active === true || stringParam(search.active) === 'true',
    parentMode: parentMode === 'parent' || parentMode === 'subsidiary' ? parentMode : 'all',
  };
};

export const parseCatalogSearchRouteSearch = (
  search: Record<string, unknown>
): CatalogSearchRouteSearch => ({
  library: stringParam(search.library),
  query: stringParam(search.q),
  tab: stringParam(search.tab) || 'all',
  targetId: stringParam(search.targetId),
  sort: searchFilter('sort', search.sort),
  direction: searchFilter('direction', search.direction),
  qMode: searchFilter('qMode', search.qMode),
  description: searchFilter('description', search.description),
});

/**
 * Applies updates to the current route search. An empty or undefined value removes the param;
 * params not named in `updates` are kept.
 */
export const updateCatalogRouteSearch = (
  current: Record<string, unknown>,
  updates: Record<string, string | undefined>
): Record<string, unknown> => {
  const next: Record<string, unknown> = { ...current };
  Object.entries(updates).forEach(([key, value]) => {
    if (value) next[key] = value;
    else delete next[key];
  });
  return next;
};

export interface CatalogBrowseRoute<TSearch extends CatalogRouteSearch> extends LibrarySelection {
  search: TSearch;
  /** Replaces the current history entry with updated search params (or adds one with push). */
  setSearch: (updates: Record<string, string | undefined>, options?: { push?: boolean }) => void;
  /**
   * Picks a library and records it in the URL. Other params named in `alsoUpdate` change in
   * the same navigation (for example closing an item that belongs to the old library).
   */
  selectLibrary: (libraryId: string, alsoUpdate?: Record<string, string | undefined>) => void;
}

/**
 * Reads a catalog surface's browse intent from the URL and resolves its library through
 * librarySelection. All writes go back to the URL, so the view restores from it.
 */
export function useCatalogBrowseRoute<TSearch extends CatalogRouteSearch>(
  parse: (search: Record<string, unknown>) => TSearch
): CatalogBrowseRoute<TSearch> {
  const raw = useSearch({ strict: false }) as Record<string, unknown>;
  const pathname = useLocation({ select: (location) => location.pathname });
  const navigate = useNavigate();
  const search = parse(raw);
  const selection = useLibrarySelection(search.library);

  const setSearch = useCallback(
    (updates: Record<string, string | undefined>, options?: { push?: boolean }) => {
      void navigate({
        to: pathname,
        search: ((current: Record<string, unknown>) =>
          updateCatalogRouteSearch(current, updates)) as never,
        replace: !options?.push,
      });
    },
    [navigate, pathname]
  );

  const selectLibrary = useCallback(
    (libraryId: string, alsoUpdate: Record<string, string | undefined> = {}) =>
      setSearch({ ...alsoUpdate, library: libraryId }),
    [setSearch]
  );

  return { ...selection, search, setSearch, selectLibrary };
}

// Reads owned by these surfaces (images and galleries live in catalogCollection).

/**
 * Server-paged entity list filtered by provider match. It shares the directory key prefix so
 * anything that refreshes the directory refreshes this list too.
 */
export const entityProviderMatchQuery = (
  libraryId: string,
  kind: Extract<CatalogEntityKind, 'performer' | 'studio'>,
  query: string,
  organization: CatalogEntityOrganization | undefined
) =>
  infiniteQueryOptions({
    queryKey: queryKeys.entityProviderMatch(libraryId, kind, organization, query),
    queryFn: ({ signal, pageParam }) =>
      listCatalogEntities(libraryId, kind, pageParam, signal, 60, query, { organization }),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.nextCursor ?? null,
    enabled: Boolean(libraryId && organization),
  });

export const catalogDiscoveryQuery = (libraryId: string, request: CatalogDiscoveryRequest) =>
  infiniteQueryOptions({
    // Typing changes the request; the last results stay up until the new ones arrive.
    placeholderData: keepPreviousData,
    queryKey: queryKeys.catalogDiscovery(libraryId, request),
    queryFn: ({ signal, pageParam }) =>
      searchVelvetCatalog(libraryId, { ...request, cursor: pageParam }, signal),
    initialPageParam: null as string | null,
    getNextPageParam: (page) => page.nextCursor,
    enabled: Boolean(libraryId),
  });

/**
 * Trying a failed search again. A retry belongs to the search it was asked for. While it runs the error keeps its
 * place, so the button keeps the focus; when the search is there, a focus still on the button moves on to the results.
 */
export function useSearchRetry(
  libraryId: string,
  request: CatalogDiscoveryRequest,
  results: Pick<UseInfiniteQueryResult, 'refetch'>,
  totals: Pick<UseQueryResult, 'isError' | 'refetch'> | undefined
) {
  const searchKey = JSON.stringify([libraryId, request]);
  const [retriedKey, setRetriedKey] = useState<string | null>(null);
  const retrying = retriedKey === searchKey;
  const retryButton = useRef<HTMLButtonElement>(null);
  const resultsRegion = useRef<HTMLDivElement>(null);
  const retry = async () => {
    if (retrying) return;
    setRetriedKey(searchKey);
    // A second click joins the running reads.
    if (totals?.isError) void totals.refetch({ cancelRefetch: false });
    const { isSuccess } = await results.refetch({ cancelRefetch: false });
    if (isSuccess && retryButton.current && document.activeElement === retryButton.current) {
      resultsRegion.current?.focus({ preventScroll: true });
    }
    setRetriedKey((key) => (key === searchKey ? null : key));
  };
  return { retrying, retry, retryButton, resultsRegion };
}
