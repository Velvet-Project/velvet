import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { useCatalogVisibility } from '../catalogVisibility';
import { queryKeys } from '../../query/keys';

const list = vi.hoisted(() => vi.fn());
vi.mock('../canonicalScenesSdk', () => ({
  getCatalogVisibility: list,
  listVelvetLibraries: async () => [
    { id: 'main', name: 'Main Library' },
    { id: 'other', name: 'Archive' },
  ],
}));

it('hides only confirmed empty types per library and restores them after an import', async () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  let imported = false;
  list.mockImplementation(async (id, signal) => {
    expect(signal).toBeDefined();
    return { scenes: id === 'main', films: id !== 'main' || imported };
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
  expect(list).toHaveBeenCalledTimes(1);
  imported = true;
  await client.invalidateQueries({
    queryKey: queryKeys.catalogVisibility('main', 'viewer'),
  });
  await waitFor(() => expect(result.current.films).toBe(true));
  rerender('other');
  await waitFor(() => expect(result.current).toEqual({ scenes: false, films: true }));
  list.mockResolvedValue({ scenes: false });
  await client.invalidateQueries({ queryKey: queryKeys.catalogVisibility('other', 'viewer') });
  await waitFor(() => expect(result.current).toEqual({ scenes: true, films: true }));
  list.mockResolvedValue({ scenes: false, films: false, pending: true });
  await client.invalidateQueries({ queryKey: queryKeys.catalogVisibility('other', 'viewer') });
  expect(result.current).toEqual({ scenes: true, films: true });
  list.mockResolvedValue({ scenes: false, films: true });
  await client.invalidateQueries({ queryKey: queryKeys.catalogVisibility('other', 'viewer') });
  await waitFor(() => expect(result.current.scenes).toBe(false));
  list.mockRejectedValue(new Error('offline'));
  await client.invalidateQueries({
    queryKey: queryKeys.catalogVisibility('other', 'viewer'),
  });
  await waitFor(() => expect(result.current.scenes).toBe(true));
  unmount();
  client.clear();
});
