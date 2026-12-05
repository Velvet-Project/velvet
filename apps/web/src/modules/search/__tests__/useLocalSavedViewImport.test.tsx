import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { savedSearchIdForLocalView, SAVED_VIEW_CONTRACT_VERSION, SAVED_VIEW_IMPORT_MARKER } from '../localSavedViews';
import { useLocalSavedViewImport } from '../useLocalSavedViewImport';

const collection = vi.hoisted(() => ({
  available: true,
  data: undefined as { name: string; query: string }[] | undefined,
}));
const putSavedSearch = vi.hoisted(() => vi.fn());

vi.mock('../../../platform/query/savedSearchQueryOptions', () => ({
  useAccountSavedSearches: () => ({
    available: collection.available,
    query: { data: collection.data },
  }),
}));
vi.mock('../../../platform/velvet/savedSearchesSdk', () => ({
  putSavedSearch,
}));
vi.mock('../../user-data/accountState', () => ({
  captureAccount: () => ({ subject: 'person', epoch: 1 }),
}));

const storeViews = () =>
  localStorage.setItem(
    'velvet.catalog-saved-views',
    JSON.stringify({
      version: SAVED_VIEW_CONTRACT_VERSION,
      views: [
        {
          id: 'view-1',
          name: 'Noir',
          libraryId: 'library-1',
          isDefault: false,
          query: { query: 'noir', kinds: ['scene'] },
        },
      ],
    })
  );

const renderImport = () => {
  const client = new QueryClient();
  const invalidate = vi.spyOn(client, 'invalidateQueries');
  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={client}>{children}</QueryClientProvider>
  );
  return { ...renderHook(() => useLocalSavedViewImport(), { wrapper }), invalidate };
};

describe('useLocalSavedViewImport', () => {
  beforeEach(() => {
    localStorage.clear();
    collection.available = true;
    collection.data = [];
    putSavedSearch.mockReset();
    putSavedSearch.mockResolvedValue({});
  });

  it('imports once the server list is known, for the account at that moment', async () => {
    storeViews();
    const { invalidate, rerender } = renderImport();

    await waitFor(() => expect(localStorage.getItem(SAVED_VIEW_IMPORT_MARKER)).not.toBeNull());
    // The view's own stable ID, so a repeat import overwrites instead of duplicating.
    expect(putSavedSearch).toHaveBeenCalledWith(
      savedSearchIdForLocalView({ id: 'view-1' }),
      { name: 'Noir', page: 'scenes', query: 'noir', filters: { library: 'library-1' } },
      { subject: 'person', epoch: 1 }
    );
    await waitFor(() => expect(invalidate).toHaveBeenCalledWith({ queryKey: ['saved-searches'] }));
    rerender();
    expect(putSavedSearch).toHaveBeenCalledTimes(1);
  });

  it('waits while the server does not store saved searches', async () => {
    storeViews();
    collection.available = false;
    renderImport();
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(putSavedSearch).not.toHaveBeenCalled();
    expect(localStorage.getItem(SAVED_VIEW_IMPORT_MARKER)).toBeNull();
  });

  it('keeps the local views for a later visit when a save fails', async () => {
    storeViews();
    putSavedSearch.mockRejectedValueOnce(new Error('offline'));
    renderImport();
    await waitFor(() => expect(putSavedSearch).toHaveBeenCalledTimes(1));
    await new Promise((resolve) => setTimeout(resolve, 20));
    expect(localStorage.getItem(SAVED_VIEW_IMPORT_MARKER)).toBeNull();
    expect(localStorage.getItem('velvet.catalog-saved-views')).not.toBeNull();
  });
});
