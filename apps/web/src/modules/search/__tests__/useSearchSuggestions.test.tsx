import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import type { SearchSuggestionsResponse } from '../searchClient';
import { useSearchSuggestions } from '../useSearchSuggestions';

const fetchSearchSuggestions = vi.hoisted(() => vi.fn());
const settings = vi.hoisted(() => ({
  contentCategory: 'all' as string,
  excludedEntities: {
    scenes: [],
    performers: [] as { id: string; name: string }[],
    studios: [],
    tags: [],
  },
}));

vi.mock('../searchClient', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../searchClient')>()),
  fetchSearchSuggestions,
}));
vi.mock('../../../app/context/SettingsProvider', () => ({
  useSettings: () => settings,
}));
const libraries = vi.hoisted(() => ({ list: [{ id: 'library-a' }] }));
vi.mock('../../../platform/velvet/librarySelection', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../platform/velvet/librarySelection')>()),
  librariesQueryOptions: () => ({
    queryKey: ['velvet', 'libraries'],
    queryFn: async () => libraries.list,
  }),
}));

const DEBOUNCE_MS = 20;

const answer = (name: string): SearchSuggestionsResponse => ({
  scenes: [{ id: `${name}-scene`, title: name }],
  performers: [],
  studios: [],
  tags: [],
  top: { kind: 'scene', id: `${name}-scene`, name },
});

interface Deferred {
  query: string;
  signal: AbortSignal;
  resolve: () => void;
}

const renderSuggestions = (initialQuery: string) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return {
    client,
    ...renderHook(
      ({ query }: { query: string }) => useSearchSuggestions(query, { debounceMs: DEBOUNCE_MS }),
      { wrapper, initialProps: { query: initialQuery } }
    ),
  };
};

const topName = (state: { suggestions: SearchSuggestionsResponse | null }) =>
  state.suggestions?.top?.name ?? null;

describe('useSearchSuggestions', () => {
  let deferred: Deferred[];

  beforeEach(() => {
    deferred = [];
    libraries.list = [{ id: 'library-a' }];
    settings.contentCategory = 'all';
    settings.excludedEntities.performers = [];
    fetchSearchSuggestions.mockReset();
    fetchSearchSuggestions.mockImplementation(
      (query: string, { signal }: { signal: AbortSignal }) =>
        new Promise((resolve) =>
          deferred.push({ query, signal, resolve: () => resolve(answer(query)) })
        )
    );
  });

  const settle = async (query: string) => {
    await waitFor(() => expect(deferred.some((call) => call.query === query)).toBe(true));
    await act(async () => deferred.find((call) => call.query === query)!.resolve());
  };

  it('waits for typing to settle and sends only the last query', async () => {
    const { result, rerender } = renderSuggestions('');
    rerender({ query: 'a' });
    rerender({ query: 'ab' });
    rerender({ query: 'abc' });
    rerender({ query: 'abcd' });
    expect(result.current.isLoading).toBe(true);

    await settle('abcd');
    await waitFor(() => expect(topName(result.current)).toBe('abcd'));
    expect(fetchSearchSuggestions.mock.calls.map(([query]) => query)).toEqual(['abcd']);
    expect(result.current.isLoading).toBe(false);
  });

  it('answers an earlier query from cache', async () => {
    const { result, rerender } = renderSuggestions('alpha');
    await settle('alpha');
    rerender({ query: 'beta' });
    await settle('beta');
    await waitFor(() => expect(topName(result.current)).toBe('beta'));

    rerender({ query: 'alpha' });
    await waitFor(() => expect(topName(result.current)).toBe('alpha'));
    expect(fetchSearchSuggestions).toHaveBeenCalledTimes(2);
  });

  it('never lets a slow earlier answer replace a newer one', async () => {
    const { result, rerender } = renderSuggestions('alpha');
    await waitFor(() => expect(deferred).toHaveLength(1));
    rerender({ query: 'beta' });
    await settle('beta');
    await waitFor(() => expect(topName(result.current)).toBe('beta'));

    // The superseded request is cancelled and its late answer changes nothing.
    expect(deferred[0].signal.aborted).toBe(true);
    await act(async () => deferred[0].resolve());
    expect(topName(result.current)).toBe('beta');
  });

  it('keeps the last suggestions up while the next query loads', async () => {
    const { result, rerender } = renderSuggestions('alpha');
    await settle('alpha');
    await waitFor(() => expect(topName(result.current)).toBe('alpha'));

    rerender({ query: 'alphabet' });
    await waitFor(() => expect(deferred.some((call) => call.query === 'alphabet')).toBe(true));
    expect(topName(result.current)).toBe('alpha');
    expect(result.current.isLoading).toBe(true);

    await settle('alphabet');
    await waitFor(() => expect(topName(result.current)).toBe('alphabet'));
  });

  it('clears under two characters and never shows a cleared search again', async () => {
    const { result, rerender } = renderSuggestions('alpha');
    await settle('alpha');
    await waitFor(() => expect(topName(result.current)).toBe('alpha'));

    rerender({ query: 'a' });
    expect(result.current.suggestions).toBeNull();
    expect(result.current.isLoading).toBe(false);

    await new Promise((resolve) => setTimeout(resolve, DEBOUNCE_MS * 2));
    rerender({ query: 'zeta' });
    await waitFor(() => expect(deferred.some((call) => call.query === 'zeta')).toBe(true));
    expect(result.current.suggestions).toBeNull();
    await settle('zeta');
    await waitFor(() => expect(topName(result.current)).toBe('zeta'));
  });

  it('asks with the viewer scope and asks again when it changes', async () => {
    settings.contentCategory = 'gay';
    settings.excludedEntities.performers = [{ id: 'performer-x', name: 'X' }];
    const { rerender } = renderSuggestions('noir');
    await settle('noir');
    expect(fetchSearchSuggestions).toHaveBeenCalledWith('noir', {
      signal: expect.any(AbortSignal),
      scope: { category: 'gay', excludePerformerId: ['performer-x'] },
      libraryId: 'library-a',
    });
    // The same text under another category is another request, not the cached answer.
    settings.contentCategory = 'straight';
    rerender({ query: 'noir' });
    await waitFor(() =>
      expect(fetchSearchSuggestions).toHaveBeenLastCalledWith('noir', {
        signal: expect.any(AbortSignal),
        scope: { category: 'straight', excludePerformerId: ['performer-x'] },
        libraryId: 'library-a',
      })
    );
    expect(fetchSearchSuggestions).toHaveBeenCalledTimes(2);
  });

  it('asks again when the default library changes', async () => {
    const { client, result } = renderSuggestions('noir');
    await settle('noir');
    await waitFor(() => expect(topName(result.current)).toBe('noir'));
    const calls = fetchSearchSuggestions.mock.calls.length;
    expect(fetchSearchSuggestions).toHaveBeenLastCalledWith(
      'noir',
      expect.objectContaining({ libraryId: 'library-a' })
    );
    // The same text in another default library is another request, not the cached answer.
    libraries.list = [{ id: 'library-b' }];
    await act(async () => client.invalidateQueries({ queryKey: ['velvet', 'libraries'] }));
    await waitFor(() =>
      expect(fetchSearchSuggestions).toHaveBeenLastCalledWith(
        'noir',
        expect.objectContaining({ libraryId: 'library-b' })
      )
    );
    expect(fetchSearchSuggestions.mock.calls.length).toBe(calls + 1);
  });
});
