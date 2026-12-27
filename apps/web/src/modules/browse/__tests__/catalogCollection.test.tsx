import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { queryKeys } from '../../../platform/query/keys';
import {
  MAX_BULK_SELECTION,
  catalogGalleriesSource,
  catalogImagesSource,
  refreshCatalogGalleries,
  useBulkSelection,
  useCatalogCollection,
} from '../catalogCollection';

const listCatalogImages = vi.fn();
const bulkUpdateCatalogImages = vi.fn();
const listCatalogGalleries = vi.fn();

const settings = vi.hoisted(() => ({ excludedEntities: undefined as unknown }));
vi.mock('../../../app/context/SettingsProvider', () => ({ useSettings: () => settings }));
vi.mock('../../../platform/velvet/imageGallerySdk', () => ({
  listCatalogImages: (...args: unknown[]) => listCatalogImages(...args),
  bulkUpdateCatalogImages: (...args: unknown[]) => bulkUpdateCatalogImages(...args),
  listCatalogGalleries: (...args: unknown[]) => listCatalogGalleries(...args),
  bulkUpdateCatalogGalleries: vi.fn(),
  getCatalogImage: vi.fn(),
  getCatalogGallery: vi.fn(),
}));

const page = (ids: string[], nextCursor: string | null, total = ids.length) => ({
  items: ids.map((id) => ({ id, description: '' })),
  total,
  targets: [],
  nextCursor,
});

let client: QueryClient;
const wrapper: React.FC<{ children: React.ReactNode }> = ({ children }) => (
  <QueryClientProvider client={client}>{children}</QueryClientProvider>
);

beforeEach(() => {
  vi.clearAllMocks();
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
});

describe('useBulkSelection', () => {
  it('caps the selection at what one bulk edit accepts', () => {
    const { result } = renderHook(() => useBulkSelection(2));
    act(() => {
      result.current.toggle('a', true);
      result.current.toggle('b', true);
      result.current.toggle('c', true);
    });
    expect([...result.current.ids]).toEqual(['a', 'b']);
    expect(result.current.canSelect('c')).toBe(false);
    expect(result.current.canSelect('a')).toBe(true);
    act(() => result.current.toggle('a', false));
    expect(result.current.canSelect('c')).toBe(true);
    expect(MAX_BULK_SELECTION).toBe(100);
  });
});

describe('useCatalogCollection', () => {
  it('pages through the collection and reports the server total', async () => {
    listCatalogImages
      .mockResolvedValueOnce(page(['a', 'b'], 'next', 3))
      .mockResolvedValueOnce(page(['c'], null, 3));
    const { result } = renderHook(
      () => useCatalogCollection(catalogImagesSource, { libraryId: 'library-1' }),
      { wrapper }
    );

    await waitFor(() => expect(result.current.items.map((item) => item.id)).toEqual(['a', 'b']));
    expect(result.current.total).toBe(3);
    await act(() => result.current.query.fetchNextPage());
    await waitFor(() =>
      expect(result.current.items.map((item) => item.id)).toEqual(['a', 'b', 'c'])
    );
    expect(listCatalogImages).toHaveBeenLastCalledWith(
      'library-1',
      'next',
      expect.any(AbortSignal),
      {}
    );
  });

  it('bulk-saves the description, then clears the selection and refreshes the list', async () => {
    listCatalogImages.mockResolvedValue(page(['a', 'b'], null));
    bulkUpdateCatalogImages.mockResolvedValue(undefined);
    const { result } = renderHook(
      () => useCatalogCollection(catalogImagesSource, { libraryId: 'library-1' }),
      { wrapper }
    );
    await waitFor(() => expect(result.current.items).toHaveLength(2));

    act(() => {
      result.current.selection.toggle('a', true);
      result.current.selection.toggle('b', true);
      result.current.setDescription('Curated');
    });
    await act(() => result.current.saveSelection.mutateAsync());

    expect(bulkUpdateCatalogImages).toHaveBeenCalledWith('library-1', {
      items: [
        { id: 'a', description: 'Curated' },
        { id: 'b', description: 'Curated' },
      ],
    });
    expect(result.current.selection.size).toBe(0);
    expect(result.current.description).toBe('');
    expect(listCatalogImages).toHaveBeenCalledTimes(2);
  });

  it('saves the selection through a caller write when given one', async () => {
    listCatalogImages.mockResolvedValue(page(['a'], null));
    const write = vi.fn(async () => undefined);
    const { result } = renderHook(
      () => useCatalogCollection(catalogImagesSource, { libraryId: 'library-1' }),
      { wrapper }
    );
    await waitFor(() => expect(result.current.items).toHaveLength(1));
    act(() => result.current.selection.toggle('a', true));

    await act(() => result.current.saveSelection.mutateAsync(write));

    expect(write).toHaveBeenCalledWith('library-1', ['a']);
    expect(bulkUpdateCatalogImages).not.toHaveBeenCalled();
  });

  it('reads galleries for an entity scope and leaves the read off until enabled', async () => {
    listCatalogGalleries.mockResolvedValue(page(['g1'], null));
    const { result, rerender } = renderHook(
      ({ enabled }) =>
        useCatalogCollection(catalogGalleriesSource, {
          libraryId: 'library-1',
          scope: 'performer-1',
          enabled,
        }),
      { wrapper, initialProps: { enabled: false } }
    );
    expect(listCatalogGalleries).not.toHaveBeenCalled();

    rerender({ enabled: true });
    await waitFor(() => expect(result.current.items).toHaveLength(1));
    expect(listCatalogGalleries).toHaveBeenCalledWith(
      'library-1',
      null,
      expect.any(AbortSignal),
      'performer-1',
      {}
    );
  });

  it('starts over without what the viewer blocks meanwhile, and refreshes that list too', async () => {
    listCatalogImages.mockImplementation(async (...args: unknown[]) =>
      page((args[3] as { excludeTagId?: string[] }).excludeTagId ? ['b'] : ['a', 'b'], null)
    );
    const { result, rerender } = renderHook(
      () => useCatalogCollection(catalogImagesSource, { libraryId: 'library-1' }),
      { wrapper }
    );
    await waitFor(() => expect(result.current.total).toBe(2));
    settings.excludedEntities = {
      scenes: [],
      studios: [],
      performers: [],
      tags: [{ id: 't', name: 'T' }],
    };
    rerender();
    await waitFor(() => expect(result.current.total).toBe(1));
    expect(listCatalogImages).toHaveBeenLastCalledWith('library-1', null, expect.any(AbortSignal), {
      excludeTagId: ['t'],
    });
    const reads = listCatalogImages.mock.calls.length;
    await act(() => result.current.refresh());
    expect(listCatalogImages).toHaveBeenCalledTimes(reads + 1);
    settings.excludedEntities = undefined;
  });
});

it('a gallery write refreshes every gallery list and open gallery in the library only', async () => {
  const keys = [
    queryKeys.catalogGalleries('library-1', ''),
    queryKeys.catalogGalleries('library-1', 'performer-1'),
    queryKeys.catalogGallery('library-1', 'g1'),
  ];
  const otherLibrary = queryKeys.catalogGalleries('library-2', '');
  [...keys, otherLibrary].forEach((key) => client.setQueryData(key, 'seeded'));

  await refreshCatalogGalleries(client, 'library-1');

  expect(keys.map((key) => client.getQueryState(key)?.isInvalidated)).toEqual([true, true, true]);
  expect(client.getQueryState(otherLibrary)?.isInvalidated).toBe(false);
});
