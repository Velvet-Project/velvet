import { useEffect, useRef } from 'react';
import { useQuery } from '@tanstack/react-query';

import { useDebouncedValue } from '../../hooks/useDebouncedValue';
import { startJourney } from '../../platform/performance/journeys';
import { useCompleteJourneyWhen } from '../../platform/performance/useJourney';
import { queryKeys } from '../../platform/query/keys';
import { librariesQueryOptions, resolveLibraryId } from '../../platform/velvet/librarySelection';
import { fetchSearchSuggestions, type SearchSuggestionsResponse } from './searchClient';
import { useSearchScope } from './searchScope';
import { SEARCH_TYPING_MIN_LENGTH } from './searchTyping';

export const SEARCH_SUGGESTION_DEBOUNCE_MS = 250;
const SUGGESTION_STALE_MS = 60_000;

interface UseSearchSuggestionsOptions {
  minLength?: number;
  debounceMs?: number;
}

export interface SearchSuggestionsState {
  /** Suggestions for the latest settled query (kept while a newer one loads); null when cleared. */
  suggestions: SearchSuggestionsResponse | null;
  /** The typed query has no answer yet (waiting for the debounce or the server). */
  isLoading: boolean;
  error: string | null;
}

/**
 * Typeahead suggestions on the query cache: one request per debounced query and scope, earlier
 * queries answered from cache, and an older response never replaces a newer one.
 */
export function useSearchSuggestions(
  query: string,
  {
    minLength = SEARCH_TYPING_MIN_LENGTH,
    debounceMs = SEARCH_SUGGESTION_DEBOUNCE_MS,
  }: UseSearchSuggestionsOptions = {}
): SearchSuggestionsState {
  const scope = useSearchScope();
  // Suggestions come from the default library, so a change of library is a new query. They wait
  // for the library list (usually cached already); a failed list leaves the lookup to the request.
  const libraries = useQuery(librariesQueryOptions());
  const libraryId = resolveLibraryId(libraries.data);
  const typed = query.trim();
  const active = typed.length >= minLength;
  // Clearing settles at once, so a new search never starts from an old query.
  const debounced = useDebouncedValue(active ? typed : '', active ? debounceMs : 0);
  const enabled = active && debounced.length >= minLength && !libraries.isPending;
  // What this search session last showed; only that may stay up while a newer query loads.
  const shown = useRef<SearchSuggestionsResponse | null>(null);
  const result = useQuery({
    queryKey: queryKeys.searchSuggestions(debounced, scope, libraryId),
    queryFn: ({ signal }) => {
      // A server request is the search intent; it completes once its results render.
      startJourney('search_results');
      return fetchSearchSuggestions(debounced, {
        signal,
        scope,
        libraryId: libraryId || undefined,
      });
    },
    enabled,
    placeholderData: (previous) => (previous && previous === shown.current ? previous : undefined),
    staleTime: SUGGESTION_STALE_MS,
    retry: false,
  });
  const suggestions = enabled && !result.isError ? (result.data ?? null) : null;
  useEffect(() => {
    shown.current = suggestions;
  }, [suggestions]);
  const settled = debounced === typed && !libraries.isPending && !result.isFetching;
  useCompleteJourneyWhen('search_results', suggestions !== null && settled, suggestions);

  return {
    suggestions,
    isLoading: active && !settled,
    error: active && result.isError ? 'Search is temporarily unavailable' : null,
  };
}
