import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { useCatalogVisibility } from '../catalogVisibility';
import { queryKeys } from '../../query/keys';

const list = vi.hoisted(() => vi.fn());
vi.mock('../canonicalScenesSdk', () => ({
  listCanonicalScenes: list,
  listVelvetLibraries: async () => [
    { id: 'main', name: 'Main Library' },
    { id: 'other', name: 'Archive' },
  ],
}));

it('hides only confirmed empty types per library and restores them after an import', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let imported = false;
  list.mockImplementation(async (id, cursor, text, signal, options) => {
    expect(cursor).toBeNull();
    expect(text).toBeUndefined();
    expect(options).toEqual({ limit: 1, contentType: expect.stringMatching(/^(film|scene)$/) });
    const present =
      id === 'main' ? options.contentType === 'scene' || imported : options.contentType === 'film';
    return present ? { total: 4, items: [{}] } : { total: 0, items: [] };
  });
  const { result, rerender, unmount } = renderHook(
    (library: string) => useCatalogVisibility(true, 'viewer', library),
    {
      initialProps: '',
      wrapper: ({ children }) => (
        <QueryClientProvider client={client}>{children}</QueryClientProvider>
      ),
    }
  );
  expect(result.current).toEqual({ scenes: true, films: true });
  await waitFor(() => expect(result.current).toEqual({ scenes: true, films: false }));
  imported = true;
  await client.invalidateQueries({
    queryKey: queryKeys.catalogVisibility('main', 'viewer', 'film'),
  });
  await waitFor(() => expect(result.current.films).toBe(true));
  rerender('other');
  await waitFor(() => expect(result.current).toEqual({ scenes: false, films: true }));
  list.mockRejectedValue(new Error('offline'));
  await client.invalidateQueries({
    queryKey: queryKeys.catalogVisibility('other', 'viewer', 'scene'),
  });
  await waitFor(() => expect(result.current.scenes).toBe(true));
  unmount();
  client.clear();
});
