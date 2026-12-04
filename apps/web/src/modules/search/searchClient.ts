export interface SearchSuggestion {
  id: string;
  name: string;
  image_path?: string;
  sceneCount?: number;
  gender?: string;
  /** The server answered this hit's card, so a missing image means none. */
  artworkResolved?: boolean;
}

export interface SearchSceneSuggestion {
  id: string;
  title: string;
  date?: string;
  screenshot?: string | null;
  studio_name?: string | null;
  duration?: number | null;
  artworkResolved?: boolean;
}

export interface SearchSuggestionsResponse {
  performers: SearchSuggestion[];
  studios: SearchSuggestion[];
  tags: SearchSuggestion[];
  scenes: SearchSceneSuggestion[];
}

export interface SearchPaginationState {
  scenes: { total: number; page: number; limit: number };
  performers: { total: number; page: number; limit: number };
  studios: { total: number; page: number; limit: number };
  tags: { total: number; page: number; limit: number };
}

export interface SearchResultsResponse {
  scenes: any[];
  performers: any[];
  studios: any[];
  tags: any[];
  pagination?: SearchPaginationState;
}

export interface TrendingSearchTag {
  id: string;
  name: string;
}

export const EMPTY_SEARCH_SUGGESTIONS: SearchSuggestionsResponse = {
  performers: [],
  studios: [],
  tags: [],
  scenes: [],
};

export const EMPTY_SEARCH_RESULTS: SearchResultsResponse = {
  scenes: [],
  performers: [],
  studios: [],
  tags: [],
};

function readArray<T>(value: unknown): T[] {
  return Array.isArray(value) ? (value as T[]) : [];
}

export function normalizeSearchSuggestions(input: unknown): SearchSuggestionsResponse {
  if (!input || typeof input !== 'object') {
    return EMPTY_SEARCH_SUGGESTIONS;
  }

  const record = input as Record<string, unknown>;
  return {
    performers: readArray<SearchSuggestion>(record.performers),
    studios: readArray<SearchSuggestion>(record.studios),
    tags: readArray<SearchSuggestion>(record.tags),
    scenes: readArray<SearchSceneSuggestion>(record.scenes ?? record.results),
  };
}

export function normalizeSearchResults(input: unknown): SearchResultsResponse {
  if (!input || typeof input !== 'object') {
    return EMPTY_SEARCH_RESULTS;
  }

  const record = input as Record<string, unknown>;
  return {
    scenes: readArray<any>(record.scenes),
    performers: readArray<any>(record.performers),
    studios: readArray<any>(record.studios),
    tags: readArray<any>(record.tags),
    pagination: record.pagination as SearchPaginationState | undefined,
  };
}

/** Whether a hit carries any of the card fields newer servers answer. */
function hasDiscoveryCard(item: CatalogDiscoveryResult): boolean {
  return (
    item.artworkUrl !== undefined ||
    item.sceneCount !== undefined ||
    item.gender !== undefined ||
    item.previewUrl !== undefined ||
    item.studioName !== undefined ||
    item.releaseDate !== undefined
  );
}

export async function fetchSearchSuggestions(
  query: string,
  {
    signal,
  }: {
    signal?: AbortSignal;
  } = {}
): Promise<SearchSuggestionsResponse> {
  if (query.trim().length < 2) {
    return EMPTY_SEARCH_SUGGESTIONS;
  }

  const libraryId = await getDefaultVelvetLibraryId(signal);
  const page = await searchVelvetCatalog(
    libraryId,
    { query, kinds: ['scene', 'performer', 'studio', 'tag'], limit: 50 },
    signal
  );
  const itemsFor = (kind: DiscoveryKind) => page.items.filter((item) => item.kind === kind);
  // Older servers answer identity only; their rows still resolve artwork one by one.
  const artworkResolved = page.items.some(hasDiscoveryCard);
  const entity = (item: CatalogDiscoveryResult): SearchSuggestion => ({
    id: item.id,
    name: item.title,
    ...(item.artworkUrl ? { image_path: item.artworkUrl } : {}),
    ...(item.sceneCount !== undefined ? { sceneCount: item.sceneCount } : {}),
    ...(item.gender ? { gender: item.gender } : {}),
    ...(artworkResolved ? { artworkResolved } : {}),
  });
  return {
    performers: itemsFor('performer').map(entity),
    studios: itemsFor('studio').map(entity),
    tags: itemsFor('tag').map(entity),
    scenes: itemsFor('scene').map((item) => ({
      id: item.id,
      title: item.title,
      ...(item.artworkUrl ? { screenshot: item.artworkUrl } : {}),
      ...(item.studioName ? { studio_name: item.studioName } : {}),
      ...(item.releaseDate ? { date: item.releaseDate } : {}),
      ...(artworkResolved ? { artworkResolved } : {}),
    })),
  };
}

export async function fetchSearchResults(
  {
    query,
    types,
    limit,
    page,
  }: {
    query: string;
    types: string[];
    limit: number;
    page: number;
  },
  {
    signal,
  }: {
    signal?: AbortSignal;
  } = {}
): Promise<SearchResultsResponse> {
  if (!query.trim()) {
    return EMPTY_SEARCH_RESULTS;
  }

  const libraryId = await getDefaultVelvetLibraryId(signal);
  const kinds = types
    .map((type) => type.replace(/s$/, ''))
    .filter((kind): kind is DiscoveryKind =>
      ['scene', 'performer', 'studio', 'tag'].includes(kind)
    );
  const boundedPage = Math.min(Math.max(1, page), 50);
  let result = await searchVelvetCatalog(libraryId, { query, kinds, limit }, signal);
  for (let current = 1; current < boundedPage && result.nextCursor; current += 1) {
    result = await searchVelvetCatalog(
      libraryId,
      { query, kinds, limit, cursor: result.nextCursor },
      signal
    );
  }
  const byKind = (kind: DiscoveryKind) =>
    result.items
      .filter((item) => item.kind === kind)
      .map((item) => ({ id: item.id, name: item.title, title: item.title, kind: item.kind }));
  const paginationFor = (kind: DiscoveryKind) => ({
    total: result.counts[kind] ?? 0,
    page: boundedPage,
    limit,
  });
  return {
    scenes: byKind('scene'),
    performers: byKind('performer'),
    studios: byKind('studio'),
    tags: byKind('tag'),
    pagination: {
      scenes: paginationFor('scene'),
      performers: paginationFor('performer'),
      studios: paginationFor('studio'),
      tags: paginationFor('tag'),
    },
  };
}

export async function fetchTrendingSearchTags({
  signal,
}: {
  signal?: AbortSignal;
} = {}): Promise<TrendingSearchTag[]> {
  const libraryId = await getDefaultVelvetLibraryId(signal);
  const page = await searchVelvetCatalog(
    libraryId,
    { kinds: ['tag'], sort: 'updated_at', direction: 'desc', limit: 20 },
    signal
  );
  return page.items.map((item) => ({ id: item.id, name: item.title }));
}
import {
  searchVelvetCatalog,
  type CatalogDiscoveryResult,
  type DiscoveryKind,
} from '../../platform/velvet/catalogDiscoverySdk';
import { getDefaultVelvetLibraryId } from '../../platform/velvet/catalogViewModels';
