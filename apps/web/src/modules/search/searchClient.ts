import { libraryAssetUrl } from '../../platform/velvet/generatedAssetUrl';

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
  previewUrl?: string;
  contentType?: CatalogDiscoveryResult['contentType'];
  id: string;
  title: string;
  date?: string;
  screenshot?: string | null;
  studio_name?: string | null;
  duration?: number | null;
  artworkResolved?: boolean;
}

export type SearchSuggestionKind = 'scene' | 'performer' | 'studio' | 'tag';

/** The single best match of any kind: the first hit the server ranked. */
export interface SearchTopSuggestion {
  previewUrl?: string;
  contentType?: CatalogDiscoveryResult['contentType'];
  kind: SearchSuggestionKind;
  id: string;
  name: string;
  image_path?: string;
  artworkResolved?: boolean;
}

export interface SearchSuggestionsResponse {
  performers: SearchSuggestion[];
  studios: SearchSuggestion[];
  tags: SearchSuggestion[];
  scenes: SearchSceneSuggestion[];
  top?: SearchTopSuggestion;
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

/**
 * Whether a hit carries any of the card fields newer servers answer. A slow server may leave out all but a scene's
 * type; asking it for each cover on top would only slow it further.
 */
export function hasDiscoveryCard(item: CatalogDiscoveryResult): boolean {
  return (
    item.artworkUrl !== undefined ||
    item.sceneCount !== undefined ||
    item.gender !== undefined ||
    item.previewUrl !== undefined ||
    item.studioName !== undefined ||
    item.releaseDate !== undefined ||
    item.contentType !== undefined
  );
}

// A typeahead shows a few of each kind, best first.
export const SUGGESTIONS_PER_KIND = 6;
const SUGGESTION_KINDS: SearchSuggestionKind[] = ['scene', 'performer', 'studio', 'tag'];

export async function fetchSearchSuggestions(
  query: string,
  {
    signal,
    scope,
    libraryId: knownLibraryId,
  }: {
    signal?: AbortSignal;
    scope?: SearchScope;
    /** The default library when the caller knows it, so its cache key names the library searched. */
    libraryId?: string;
  } = {}
): Promise<SearchSuggestionsResponse> {
  if (query.trim().length < 2) {
    return EMPTY_SEARCH_SUGGESTIONS;
  }

  const libraryId = knownLibraryId || (await getDefaultVelvetLibraryId(signal));
  const page = await searchVelvetCatalog(
    libraryId,
    {
      ...scope,
      query,
      kinds: SUGGESTION_KINDS,
      sort: 'relevance',
      perKindLimit: SUGGESTIONS_PER_KIND,
      limit: SUGGESTIONS_PER_KIND * SUGGESTION_KINDS.length,
    },
    signal
  );
  // Discovery only offers flat generated clips, never a stereo-packed source.
  const preview = (item: CatalogDiscoveryResult) => {
    const previewUrl = item.kind === 'scene' && libraryAssetUrl(libraryId, item.previewUrl);
    return previewUrl ? { previewUrl } : {};
  };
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
  // Items arrive best first across kinds, so the first known kind is the top result.
  const best = page.items.find((item) =>
    SUGGESTION_KINDS.includes(item.kind as SearchSuggestionKind)
  );
  return {
    performers: itemsFor('performer').map(entity),
    studios: itemsFor('studio').map(entity),
    tags: itemsFor('tag').map(entity),
    scenes: itemsFor('scene').map((item) => ({
      id: item.id,
      title: item.title,
      ...preview(item),
      ...(item.contentType ? { contentType: item.contentType } : {}),
      ...(item.artworkUrl ? { screenshot: item.artworkUrl } : {}),
      ...(item.studioName ? { studio_name: item.studioName } : {}),
      ...(item.releaseDate ? { date: item.releaseDate } : {}),
      ...(artworkResolved ? { artworkResolved } : {}),
    })),
    ...(best
      ? {
          top: {
            kind: best.kind as SearchSuggestionKind,
            id: best.id,
            name: best.title,
            ...preview(best),
            ...(best.contentType ? { contentType: best.contentType } : {}),
            ...(best.artworkUrl ? { image_path: best.artworkUrl } : {}),
            ...(artworkResolved ? { artworkResolved } : {}),
          },
        }
      : {}),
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
import type { SearchScope } from './searchScope';
