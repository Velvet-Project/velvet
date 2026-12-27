import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// Thumbnail and clip generation are administrator actions, so their calls load on the first one.

vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({ excludedEntities: undefined }),
}));
vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: { authDisabled: true } }),
}));
vi.mock('../../../platform/velvet/canonicalScenesSdk', () => ({
  listVelvetLibraries: vi.fn(async () => [{ id: 'library-1', name: 'Main library' }]),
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

vi.mock('../../../platform/velvet/imageGallerySdk', () => ({
  listCatalogImages: vi.fn(async () => ({ items: [image], nextCursor: null })),
  bulkUpdateCatalogImages: vi.fn(async () => undefined),
  updateCatalogImage: vi.fn(async () => image),
  createCatalogImage: vi.fn(),
  deleteCatalogImage: vi.fn(async () => undefined),
}));

const chunk = {
  loads: 0,
  fail: false,
  gate: Promise.resolve(),
  release: () => undefined as void,
};
const generation = {
  startThumbnailGeneration: vi.fn(async () => ({ id: 'job-1' })),
  startClipGeneration: vi.fn(async () => ({ id: 'job-2' })),
};

// Registered per test (doMock): a module graph evaluates its factory once.
const mockGenerationSdk = () =>
  vi.doMock('../../../platform/velvet/generatedAssetsSdk', async () => {
    chunk.loads += 1;
    await chunk.gate;
    if (chunk.fail) throw new Error('chunk failed');
    return generation;
  });

const hold = () => {
  chunk.gate = new Promise<void>((resolve) => {
    chunk.release = resolve;
  });
};

// A fresh module graph per test, so each test loads the generation code again.
const renderImages = async () => {
  const [{ default: Images }, { TanStackRouterTestProvider }] = await Promise.all([
    import('../Images'),
    import('../../../test/TanStackRouterTestProvider'),
  ]);
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = render(
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider initialEntries={['/images']}>
        <Images />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
  fireEvent.click(await screen.findByRole('checkbox', { name: 'Select First image' }));
  return view;
};

describe('Images generation', () => {
  beforeEach(() => {
    vi.resetModules();
    mockGenerationSdk();
    Object.assign(chunk, { loads: 0, fail: false, gate: Promise.resolve() });
    generation.startThumbnailGeneration.mockClear();
    generation.startClipGeneration.mockClear();
  });

  afterEach(() => {
    chunk.release();
    vi.restoreAllMocks();
  });

  it('loads the generation calls only when an administrator generates', async () => {
    await renderImages();
    expect(chunk.loads).toBe(0);

    fireEvent.click(screen.getByRole('button', { name: 'Generate thumbnail' }));
    await waitFor(() =>
      expect(generation.startThumbnailGeneration).toHaveBeenCalledWith('library-1', {
        blobId: 'blob-1',
        idempotencyKey: expect.any(String),
        width: 1280,
        height: 720,
        timestampMs: 0,
      })
    );
    expect(chunk.loads).toBe(1);
  });

  it('says the generation failed, and allows another try, when its code cannot load', async () => {
    chunk.fail = true;
    await renderImages();
    fireEvent.click(screen.getByRole('button', { name: 'Generate clip' }));

    // The alert shows the import's own error, as it shows a failed request's.
    expect(await screen.findByRole('alert')).not.toBeEmptyDOMElement();
    expect(screen.getByRole('button', { name: 'Generate clip' })).toBeEnabled();
    expect(generation.startClipGeneration).not.toHaveBeenCalled();
  });

  it('still starts a generation asked for just before the page closed', async () => {
    hold();
    const errors = vi.spyOn(console, 'error');
    const { unmount } = await renderImages();
    fireEvent.click(screen.getByRole('button', { name: 'Generate clip' }));
    await waitFor(() => expect(chunk.loads).toBe(1));
    unmount();

    await act(async () => chunk.release());
    await waitFor(() => expect(generation.startClipGeneration).toHaveBeenCalledTimes(1));
    expect(generation.startClipGeneration).toHaveBeenCalledWith(
      'library-1',
      expect.objectContaining({ blobId: 'blob-1', startMs: 0, durationMs: 3000 })
    );
    expect(errors).not.toHaveBeenCalled();
  });
});
