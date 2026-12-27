import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import Images from '../Images';
import {
  bulkUpdateCatalogImages,
  deleteCatalogImage,
  getCatalogImage,
  listCatalogImages,
  updateCatalogImage,
} from '../../../platform/velvet/imageGallerySdk';

const settings = vi.hoisted(() => ({ excludedEntities: undefined as unknown }));
vi.mock('../../context/SettingsProvider', () => ({ useSettings: () => settings }));
vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: { authDisabled: true } }),
}));
vi.mock('../../../platform/velvet/canonicalScenesSdk', () => ({
  listVelvetLibraries: vi.fn(async () => [{ id: 'library-1', name: 'Main library' }]),
}));
vi.mock('../../../platform/velvet/imageGallerySdk', () => ({
  listCatalogImages: vi.fn(),
  bulkUpdateCatalogImages: vi.fn(async () => undefined),
  updateCatalogImage: vi.fn(async () => image),
  createCatalogImage: vi.fn(),
  getCatalogImage: vi.fn(),
  deleteCatalogImage: vi.fn(async () => undefined),
}));

const image = {
  id: 'image-1',
  libraryId: 'library-1',
  blobId: 'blob-1',
  blobSha256: 'a'.repeat(64),
  identityNamespace: 'velvet-sha256',
  identityKey: 'a'.repeat(64),
  title: 'First image',
  description: '',
  capturedAt: null,
  width: 1920,
  height: 1080,
  assets: {
    original: { id: 'original-1', status: 'ready' as const, url: '/api/original-1' },
    thumbnail: { id: 'thumb-1', status: 'ready' as const, url: '/api/thumb-1' },
    clip: { id: '', status: 'missing' as const, url: '' },
  },
  artwork: { id: '', status: 'missing' as const, url: '' },
  relationships: [],
  relationshipEvidence: [],
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
};

const renderImages = (address = '/images') => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  // The page reads the settings again when this changes.
  let changeBlocks!: (excludedEntities: unknown) => void;
  const Page = () => {
    const [, render] = React.useReducer((count: number) => count + 1, 0);
    changeBlocks = (excludedEntities) => {
      settings.excludedEntities = excludedEntities;
      render();
    };
    return <Images />;
  };
  render(
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider initialEntries={[address]}>
        <Page />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
  return (excludedEntities: unknown) => act(() => changeBlocks(excludedEntities));
};

const blocked = { scenes: [], studios: [], tags: [], performers: [{ id: 'p', name: 'P' }] };
const nothingToSaveOrDelete = () => {
  expect(screen.queryByText('1 selected')).toBeNull();
  expect(screen.queryByRole('button', { name: 'Save selected' })).toBeNull();
  expect(screen.queryByRole('button', { name: 'Delete record' })).toBeNull();
};

describe('Images page', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    settings.excludedEntities = undefined;
    vi.mocked(listCatalogImages).mockResolvedValue({ items: [image], nextCursor: null });
  });

  it('selects the image of a link once it is read', async () => {
    vi.mocked(getCatalogImage).mockResolvedValue({ ...image, description: 'Kept' });
    renderImages('/images?image=image-1');

    await screen.findByText('1 selected');
    fireEvent.click(screen.getByRole('button', { name: 'Save selected' }));
    await waitFor(() =>
      expect(updateCatalogImage).toHaveBeenCalledWith(
        'library-1',
        'image-1',
        expect.objectContaining({ description: 'Kept' })
      )
    );
  });

  it('offers neither Save nor Delete for a link to a hidden image', async () => {
    settings.excludedEntities = blocked;
    vi.mocked(getCatalogImage).mockRejectedValue(new Error('Not found'));
    renderImages('/images?image=hidden');

    await screen.findByText('The selected image is unavailable.');
    await screen.findByRole('button', { name: 'Open First image' });
    nothingToSaveOrDelete();
  });

  it.each(['link', 'list'])(
    'offers neither once an image selected by %s is blocked',
    async (from) => {
      vi.mocked(getCatalogImage).mockResolvedValue({ ...image, description: 'Kept' });
      const changeBlocks = renderImages(from === 'link' ? '/images?image=image-1' : '/images');
      if (from === 'list')
        fireEvent.click(await screen.findByRole('checkbox', { name: 'Select First image' }));
      await screen.findByText('1 selected');

      vi.mocked(getCatalogImage).mockRejectedValue(new Error('Not found'));
      vi.mocked(listCatalogImages).mockResolvedValue({ items: [], nextCursor: null });
      changeBlocks(blocked);
      nothingToSaveOrDelete();
      await waitFor(() => expect(listCatalogImages).toHaveBeenCalledTimes(2));
      if (from === 'link') await screen.findByText('The selected image is unavailable.');
      nothingToSaveOrDelete();

      // Unblocked, the image of the link is read and selected again.
      vi.mocked(getCatalogImage).mockResolvedValue({ ...image, description: 'Kept' });
      changeBlocks(undefined);
      if (from === 'link') await screen.findByText('1 selected');
      else nothingToSaveOrDelete();
      expect(updateCatalogImage).not.toHaveBeenCalled();
      expect(bulkUpdateCatalogImages).not.toHaveBeenCalled();
      expect(deleteCatalogImage).not.toHaveBeenCalled();
    }
  );

  it('keeps a selection and what was typed when a settings sync brings the same list', async () => {
    settings.excludedEntities = blocked;
    const changeBlocks = renderImages('/images');
    fireEvent.click(await screen.findByRole('checkbox', { name: 'Select First image' }));
    await screen.findByText('1 selected');
    fireEvent.change(screen.getByLabelText('Description'), { target: { value: 'Typed' } });
    changeBlocks(structuredClone(blocked));
    expect(screen.getByText('1 selected')).toBeInTheDocument();
    expect(screen.getByLabelText('Description')).toHaveValue('Typed');
    expect(listCatalogImages).toHaveBeenCalledTimes(1);
  });

  it('browses the Velvet catalog and applies a reviewed image edit', async () => {
    renderImages();

    const imageButton = await screen.findByRole('button', { name: 'Open First image' });
    expect(imageButton.querySelector('img')?.getAttribute('src')).toBe('/api/thumb-1');
    expect(listCatalogImages).toHaveBeenCalledWith('library-1', null, expect.any(AbortSignal), {});
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select First image' }));
    fireEvent.change(screen.getByLabelText('Description'), { target: { value: 'Curated' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save selected' }));
    await waitFor(() =>
      expect(updateCatalogImage).toHaveBeenCalledWith('library-1', 'image-1', {
        title: 'First image',
        description: 'Curated',
        capturedAt: null,
        relationshipIds: [],
      })
    );
  });
});
