import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { useLocation } from '@tanstack/react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import Galleries from '../Galleries';
import {
  exportImageGalleryCatalog,
  getCatalogGallery,
  listCatalogGalleries,
  updateCatalogGallery,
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
  listCatalogGalleries: vi.fn(),
  getCatalogGallery: vi.fn(),
  updateCatalogGallery: vi.fn(async () => undefined),
  bulkUpdateCatalogGalleries: vi.fn(async () => undefined),
  deleteCatalogGallery: vi.fn(async () => undefined),
  createCatalogGallery: vi.fn(async () => undefined),
  exportImageGalleryCatalog: vi.fn(async () => ({ images: [], galleries: [] })),
  importImageGalleryCatalog: vi.fn(async () => undefined),
}));

const image = {
  id: 'image-1',
  libraryId: 'library-1',
  blobId: 'blob-1',
  blobSha256: 'a'.repeat(64),
  identityNamespace: 'velvet-sha256',
  identityKey: 'a'.repeat(64),
  title: 'Gallery shot',
  description: '',
  capturedAt: null,
  width: 1200,
  height: 800,
  assets: {
    original: { id: 'original-1', status: 'ready' as const, url: '/api/original-1' },
    thumbnail: { id: 'thumb-1', status: 'ready' as const, url: '/api/thumb-1' },
    clip: { id: '', status: 'missing' as const, url: '' },
  },
  artwork: { id: 'image-artwork-1', status: 'ready' as const, url: '/api/thumb-1' },
  relationships: [],
  relationshipEvidence: [],
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
};
const gallery = {
  id: 'gallery-1',
  libraryId: 'library-1',
  identityNamespace: 'velvet-manual',
  identityKey: 'gallery-1',
  name: 'Gallery One',
  description: '',
  originDigest: 'b'.repeat(64),
  kind: 'manual' as const,
  coverImageId: image.id,
  artwork: { id: '', status: 'missing' as const, url: '' },
  chapters: [{ index: 0, title: 'Chapter One' }],
  items: [{ image, position: 0, chapterIndex: 0 }],
  scenes: [],
  relationships: [],
  relationshipEvidence: [],
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
};

const CurrentRoute = () => <output aria-label="Current route">{useLocation().href}</output>;

/** What a settings sync does: the page reads the settings again. */
let readSettingsAgain: () => void;
const Page = () => {
  [, readSettingsAgain] = React.useReducer((count: number) => count + 1, 0);
  return <Galleries />;
};

const renderGalleries = (cacheLegacyArtwork = false, initialEntry = '/galleries') => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false, staleTime: Infinity } },
  });
  if (cacheLegacyArtwork)
    queryClient.setQueryData(['velvet', 'galleries', 'library-1', ''], {
      pages: [
        {
          items: [{ ...gallery, id: 'old-folder', name: 'Studio thumbnails', kind: 'folder' }],
          total: 1,
          nextCursor: null,
        },
      ],
      pageParams: [null],
    });
  return render(
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider initialEntries={[initialEntry]}>
        <Page />
        <CurrentRoute />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
};

describe('Galleries page', () => {
  beforeEach(() => {
    settings.excludedEntities = undefined;
    vi.mocked(listCatalogGalleries).mockResolvedValue({ items: [gallery], nextCursor: null });
    vi.mocked(getCatalogGallery).mockResolvedValue({
      ...gallery,
      artwork: { id: 'gallery-artwork-1', status: 'ready' as const, url: '/api/gallery-cover' },
    });
  });

  it('opens the requested album editor only for a matching gallery and clears edit intent on return', async () => {
    renderGalleries();
    fireEvent.click(await screen.findByRole('button', { name: 'More actions for Gallery One' }));
    const dialog = await screen.findByRole('dialog');
    expect(screen.getByLabelText('Current route')).not.toHaveTextContent('gallery=gallery-1');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Edit gallery' }));
    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    const edit = await screen.findByRole('button', { name: 'Edit gallery' });
    expect(edit).toHaveAttribute('aria-expanded', 'true');
    fireEvent.click(screen.getByRole('button', { name: 'Back to galleries' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Open Gallery One' }));
    expect(await screen.findByRole('button', { name: 'Edit gallery' })).toHaveAttribute(
      'aria-expanded',
      'false'
    );
  });

  describe('for a viewer with blocks', () => {
    const blocks = { excludePerformerId: ['blocked'] };
    const hidden = { ...image, id: 'hidden', title: 'Hidden shot' };
    beforeEach(() => {
      settings.excludedEntities = {
        scenes: [],
        studios: [],
        tags: [],
        performers: [{ id: 'blocked', name: 'Blocked' }],
      };
      // As the server does: only a read without blocks has every image.
      vi.mocked(getCatalogGallery).mockImplementation(async (_library, _gallery, _signal, sent) => {
        const items = [
          { image: hidden, position: 0, chapterIndex: null },
          { image, position: 1, chapterIndex: null },
        ].filter((item) => item.image !== hidden || !sent?.excludePerformerId);
        return { ...gallery, items, itemCount: items.length, chapterCount: 0, chapters: [] };
      });
    });

    it('keeps selections and drafts when a settings sync brings the same list', async () => {
      const sync = () =>
        act(() => {
          settings.excludedEntities = structuredClone(settings.excludedEntities);
          readSettingsAgain();
        });
      renderGalleries();
      fireEvent.click(await screen.findByRole('button', { name: 'Select galleries' }));
      fireEvent.click(await screen.findByRole('checkbox', { name: 'Select Gallery One' }));
      const panel = await screen.findByRole('region', { name: 'Bulk gallery edit' });
      fireEvent.change(within(panel).getByLabelText('Description'), { target: { value: 'Typed' } });
      sync();
      expect(within(panel).getByLabelText('Description')).toHaveValue('Typed');
      expect(screen.getByRole('checkbox', { name: 'Select Gallery One' })).toBeChecked();

      fireEvent.click(screen.getByRole('button', { name: 'Cancel selection' }));
      fireEvent.click(screen.getByRole('button', { name: 'Open Gallery One' }));
      fireEvent.click(await screen.findByRole('button', { name: 'Edit gallery' }));
      const name = await screen.findByRole('textbox', { name: 'Gallery name' });
      await waitFor(() => expect(name).toHaveValue('Gallery One'));
      fireEvent.change(name, { target: { value: 'Draft name' } });
      const reads = vi.mocked(getCatalogGallery).mock.calls.length;
      sync();
      expect(screen.getByRole('textbox', { name: 'Gallery name' })).toHaveValue('Draft name');
      expect(getCatalogGallery).toHaveBeenCalledTimes(reads);
    });

    it('leaves them out of the gallery, but edits and saves the whole one', async () => {
      renderGalleries(false, '/galleries?gallery=gallery-1');
      expect(await screen.findByRole('button', { name: 'Open Gallery shot' })).toBeVisible();
      expect(screen.queryByRole('button', { name: 'Open Hidden shot' })).toBeNull();
      expect(listCatalogGalleries).toHaveBeenLastCalledWith(
        'library-1',
        null,
        expect.any(AbortSignal),
        undefined,
        blocks
      );

      fireEvent.click(screen.getByRole('button', { name: 'Edit gallery' }));
      fireEvent.click(await screen.findByRole('button', { name: 'Save gallery' }));
      await waitFor(() => expect(updateCatalogGallery).toHaveBeenCalled());
      expect(vi.mocked(updateCatalogGallery).mock.lastCall?.[2].items).toEqual([
        { imageId: 'hidden', position: 0, chapterIndex: null },
        { imageId: 'image-1', position: 1, chapterIndex: null },
      ]);
      expect(screen.queryByRole('button', { name: 'Open Hidden shot' })).toBeNull();
    });

    it('shows a gallery without any image left, with none', async () => {
      vi.mocked(getCatalogGallery).mockResolvedValue({
        ...gallery,
        items: [],
        itemCount: 0,
        chapterCount: 0,
        coverImageId: '',
      });
      renderGalleries(false, '/galleries?gallery=gallery-1');
      expect(await screen.findByText('0 images')).toBeVisible();
      expect(screen.queryByRole('alert')).toBeNull();
    });

    it('says that a hidden gallery was not found, with a way back', async () => {
      vi.mocked(getCatalogGallery).mockRejectedValue(
        Object.assign(new Error('The catalog entity was not found.'), { status: 404 })
      );
      renderGalleries(false, '/galleries?gallery=gallery-1');
      const alert = await screen.findByRole('alert');
      expect(alert).toHaveTextContent('Gallery not found.');
      expect(within(alert).queryByRole('button', { name: 'Try again' })).toBeNull();
      fireEvent.click(within(alert).getByRole('button', { name: 'Back to galleries' }));
      expect(await screen.findByRole('button', { name: 'Open Gallery One' })).toBeVisible();
      expect(screen.getByLabelText('Current route')).not.toHaveTextContent('gallery=gallery-1');
    });
  });

  it('loads the classified gallery feed instead of restoring the old cached artwork folders', async () => {
    renderGalleries(true);
    expect(await screen.findByRole('button', { name: 'Open Gallery One' })).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Open Studio thumbnails' })).toBeNull();
    expect(listCatalogGalleries).toHaveBeenCalled();
  });

  it('keeps the full selected photo visible and falls through broken or duplicate covers in album order', async () => {
    const other = {
      ...image,
      id: 'other',
      artwork: { ...image.artwork, url: '/api/alternate' },
      assets: { ...image.assets, thumbnail: { ...image.assets.thumbnail, url: '/api/alternate' } },
    };
    vi.mocked(getCatalogGallery).mockResolvedValue({
      ...gallery,
      artwork: { id: 'gallery-artwork-1', status: 'ready', url: '/api/gallery-cover' },
      items: [
        { image: other, position: 0, chapterIndex: 0 },
        { ...gallery.items[0], position: 1 },
      ],
    });
    renderGalleries(false, '/galleries?gallery=gallery-1');
    const cover = () => screen.getByRole('img', { name: gallery.name });
    expect(await screen.findByRole('img', { name: gallery.name })).toHaveAttribute(
      'src',
      '/api/gallery-cover'
    );
    expect(cover()).toHaveClass('object-contain');
    fireEvent.error(cover());
    expect(cover()).toHaveAttribute('src', '/api/thumb-1');
    fireEvent.error(cover());
    expect(cover()).toHaveAttribute('src', '/api/alternate');
    fireEvent.error(cover());
    expect(screen.queryByRole('img', { name: gallery.name })).toBeNull();
    expect(await screen.findByRole('heading', { name: 'Chapter One' })).toBeVisible();
  });

  it('defaults the covers to Mosaic and keeps the chosen cover layout on return', async () => {
    renderGalleries();
    const cover = await screen.findByRole('button', { name: 'Open Gallery One' });
    const albums = screen.getByRole('list', { name: 'Galleries' });
    expect(screen.getByRole('button', { name: 'Mosaic', pressed: true })).toBeVisible();
    expect(albums).toHaveClass('gallery-mosaic');
    fireEvent.click(screen.getByRole('button', { name: 'Grid' }));
    expect(albums).not.toHaveClass('gallery-mosaic');
    fireEvent.click(cover);
    const photo = await screen.findByRole('button', { name: 'Open Gallery shot' });
    expect(photo.closest('ul')).toHaveClass('gallery-mosaic');
    fireEvent.click(screen.getByRole('button', { name: 'Back to galleries' }));
    expect(await screen.findByRole('button', { name: 'Grid', pressed: true })).toBeVisible();
    expect(albums).not.toHaveClass('gallery-mosaic');
  });

  it('starts a slideshow across chapters in gallery order and returns to its trigger', async () => {
    vi.mocked(getCatalogGallery).mockResolvedValue({
      ...gallery,
      chapters: [...gallery.chapters, { index: 1, title: 'Chapter Two' }],
      items: [
        { image: { ...image, id: 'second', title: 'Second' }, position: 0, chapterIndex: 1 },
        ...gallery.items,
      ],
    });
    renderGalleries();
    fireEvent.click(await screen.findByRole('button', { name: 'Open Gallery One' }));
    const start = await screen.findByRole('button', { name: 'Start slideshow' });
    fireEvent.click(start);
    const dialog = screen.getByRole('dialog');
    expect(dialog).toHaveAccessibleName('Gallery shot');
    expect(within(dialog).getByRole('button', { name: 'Pause slideshow' })).toBeVisible();
    fireEvent.keyDown(document, { key: 'ArrowRight' });
    expect(dialog).toHaveAccessibleName('Second');
    expect(within(dialog).getByRole('button', { name: 'Start slideshow' })).toBeVisible();
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(start).toHaveFocus();
  });

  it('opens an ordered Velvet gallery with chapters and canonical image delivery', async () => {
    vi.mocked(getCatalogGallery).mockResolvedValue({
      ...gallery,
      artwork: { id: 'gallery-artwork-1', status: 'ready', url: '/api/gallery-cover' },
      items: [
        {
          image: { ...image, id: 'portrait', title: 'Portrait', width: 800, height: 1200 },
          position: 1,
          chapterIndex: 0,
        },
        ...gallery.items,
      ],
    });
    renderGalleries();

    fireEvent.click(await screen.findByRole('button', { name: 'Open Gallery One' }));
    expect(await screen.findByRole('heading', { name: 'Chapter One' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Open Gallery One' })).toBeNull();
    expect(screen.getByRole('heading', { name: 'Gallery One' })).toHaveFocus();
    expect(screen.queryByRole('textbox', { name: 'Gallery name' })).toBeNull();
    const opener = screen.getByRole('button', { name: 'Open Gallery shot' });
    expect(screen.getByRole('button', { name: 'Mosaic', pressed: true })).toBeVisible();
    expect(opener.closest('ul')).toHaveClass('gallery-mosaic');
    expect(opener.querySelector('img')).toHaveAttribute('src', '/api/thumb-1');
    expect(opener.querySelector('img')).toHaveClass('object-cover');
    fireEvent.click(screen.getByRole('button', { name: 'Original sizes' }));
    expect(opener.closest('ul')).toHaveClass('catalog-photo-rows');
    expect(opener.querySelector('img')).toHaveClass('object-contain');
    fireEvent.click(screen.getByRole('button', { name: 'Grid' }));
    expect(opener.closest('ul')).not.toHaveClass('gallery-mosaic');
    expect(opener.querySelector('img')).toHaveClass('object-cover');
    fireEvent.click(screen.getByRole('button', { name: 'Mosaic' }));
    expect(opener.closest('ul')).toHaveClass('gallery-mosaic');
    fireEvent.click(opener);
    expect(
      within(screen.getByRole('dialog')).getByRole('heading', { name: 'Gallery shot' })
    ).toBeVisible();
    fireEvent.keyDown(document, { key: 'ArrowRight' });
    expect(
      within(screen.getByRole('dialog')).getByRole('heading', { name: 'Portrait' })
    ).toBeVisible();
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(document.activeElement).toBe(opener);
    fireEvent.click(screen.getByRole('button', { name: 'Back to galleries' }));
    expect(await screen.findByRole('button', { name: 'Open Gallery One' })).toHaveFocus();
    expect(getCatalogGallery).toHaveBeenCalledWith(
      'library-1',
      'gallery-1',
      expect.any(AbortSignal),
      {}
    );
  });

  it('keeps bulk selection behind an explicit mode and clears it when canceled', async () => {
    renderGalleries();
    await screen.findByRole('button', { name: 'Open Gallery One' });
    expect(screen.queryByRole('checkbox')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Select galleries' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select Gallery One' }));
    expect(await screen.findByRole('region', { name: 'Bulk gallery edit' })).toBeVisible();
    fireEvent.click(screen.getByRole('button', { name: 'Cancel selection' }));
    expect(screen.queryByRole('checkbox')).toBeNull();
    expect(screen.queryByRole('region', { name: 'Bulk gallery edit' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Select galleries' }));
    expect(screen.getByRole('checkbox', { name: 'Select Gallery One' })).not.toBeChecked();
  });

  it('returns an album opened from a performer to that profile’s gallery source', async () => {
    renderGalleries(
      false,
      '/galleries?library=library-1&gallery=gallery-1&performer=performer-1&source=babepedia%3Agallery'
    );
    await screen.findByRole('heading', { name: 'Gallery One' });
    const back = screen.getByRole('link', { name: 'Back to performer' });
    const destination = new URL(back.getAttribute('href')!, 'http://localhost');
    expect(destination.pathname).toBe('/performer/performer-1');
    expect(destination.searchParams.get('tab')).toBe('galleries');
    expect(destination.searchParams.get('source')).toBe('babepedia:gallery');
    expect(destination.hash).toBe('#performer-galleries-heading');
    fireEvent.click(back);
    await waitFor(() =>
      expect(screen.getByLabelText('Current route')).toHaveTextContent('/performer/performer-1')
    );
  });

  it('focuses the replacement view when album loading fails and returns to its opener', async () => {
    vi.mocked(getCatalogGallery).mockRejectedValue(new Error('Album unavailable'));
    renderGalleries();
    const opener = await screen.findByRole('button', { name: 'Open Gallery One' });
    opener.focus();
    fireEvent.click(opener);
    await screen.findByText('Album unavailable');
    expect(screen.getByRole('heading', { name: 'Gallery' })).toHaveFocus();
    fireEvent.click(screen.getByRole('button', { name: 'Back to galleries' }));
    expect(await screen.findByRole('button', { name: 'Open Gallery One' })).toHaveFocus();
  });

  it('navigates album relationships within the SPA and scopes tag results to the active library', async () => {
    vi.mocked(getCatalogGallery).mockResolvedValue({
      ...gallery,
      libraryId: 'library-2',
      relationships: [
        {
          id: 'tag-1',
          libraryId: 'library-2',
          kind: 'tag',
          name: 'Featured tag',
          description: '',
          sceneCount: 1,
          artworkState: 'missing',
          artworkUrl: '',
          parentId: null,
          createdAt: gallery.createdAt,
          updatedAt: gallery.updatedAt,
        },
      ],
      scenes: [{ id: 'scene-1', title: 'Linked scene' }],
    });
    renderGalleries(false, '/galleries?library=library-2&gallery=gallery-1');
    const tag = await screen.findByRole('link', { name: 'Featured tag' });
    expect
      .soft(new URL(tag.getAttribute('href') || '', 'http://localhost').searchParams.get('library'))
      .toBe('library-2');
    fireEvent.click(screen.getByRole('link', { name: 'Linked scene' }));
    await waitFor(() =>
      expect(screen.getByLabelText('Current route')).toHaveTextContent('/scene/scene-1')
    );
  });

  it.each([
    ['the original when its thumbnail failed', 'missing', '', '/api/album-photo'],
    ['selected image artwork before the original', 'ready', '/api/selected', '/api/selected'],
    ['no original while selected artwork rebuilds', 'running', '', null],
  ] as const)('shows %s on a gallery card', async (_name, status, url, expectedUrl) => {
    const logo = {
      ...image,
      id: 'logo-1',
      title: 'Album photo',
      assets: {
        ...image.assets,
        original: { id: 'logo-original', status: 'ready' as const, url: '/api/album-photo' },
        thumbnail: { id: 'thumb-failed', status: 'failed' as const, url: '' },
      },
      artwork: { id: 'selected', status, url },
    };
    vi.mocked(listCatalogGalleries).mockResolvedValue({
      items: [
        {
          ...gallery,
          name: 'Photo album',
          coverImageId: 'logo-1',
          artwork: { id: '', status: 'missing' as const, url: '' },
          items: [{ image: logo, position: 0, chapterIndex: null }],
        },
      ],
      nextCursor: null,
    });

    const { container } = renderGalleries();

    await screen.findByRole('button', { name: 'Open Photo album' });
    expect(container.querySelector('img')?.getAttribute('src') ?? null).toBe(expectedUrl);
  });

  it('loads the gallery tools when first opened and keeps a draft across closing them', async () => {
    renderGalleries();
    const manage = await screen.findByRole('button', { name: 'Manage galleries' });
    expect(screen.queryByRole('region', { name: 'Gallery administration' })).toBeNull();

    fireEvent.click(manage);
    const tools = await screen.findByRole('region', { name: 'Gallery administration' });
    fireEvent.change(within(tools).getByRole('textbox', { name: 'Name' }), {
      target: { value: 'Draft album' },
    });
    fireEvent.click(within(tools).getByRole('button', { name: 'Export snapshot' }));
    await waitFor(() => expect(exportImageGalleryCatalog).toHaveBeenCalledWith('library-1'));

    fireEvent.click(manage);
    expect(screen.queryByRole('region', { name: 'Gallery administration' })).toBeNull();
    fireEvent.click(manage);
    expect(
      within(screen.getByRole('region', { name: 'Gallery administration' })).getByRole('textbox', {
        name: 'Name',
      })
    ).toHaveValue('Draft album');
  });
});
