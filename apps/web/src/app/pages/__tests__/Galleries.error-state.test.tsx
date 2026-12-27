import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import Galleries from '../Galleries';
import { listCatalogGalleries } from '../../../platform/velvet/imageGallerySdk';

vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({ excludedEntities: undefined }),
}));
vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: null }),
}));
vi.mock('../../../platform/velvet/canonicalScenesSdk', () => ({
  listVelvetLibraries: vi.fn(async () => [{ id: 'library-1', name: 'Main library' }]),
}));
vi.mock('../../../platform/velvet/imageGallerySdk', () => ({
  listCatalogGalleries: vi.fn(async () => {
    throw new Error('Velvet Server could not complete the request.');
  }),
  getCatalogGallery: vi.fn(),
  updateCatalogGallery: vi.fn(),
  bulkUpdateCatalogGalleries: vi.fn(),
  deleteCatalogGallery: vi.fn(),
}));

describe('Galleries error hardening', () => {
  it('shows a safe retryable error state', async () => {
    const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={queryClient}>
        <TanStackRouterTestProvider initialEntries={['/galleries']}>
          <Galleries />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    expect(await screen.findByText('Velvet Server could not complete the request.')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Try again' }));
    expect(listCatalogGalleries).toHaveBeenCalledTimes(2);
    expect(screen.queryByText(/token=/i)).toBeNull();
  });
});
