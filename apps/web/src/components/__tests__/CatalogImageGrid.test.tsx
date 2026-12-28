import React from 'react';
import { act, fireEvent, render, screen } from '@testing-library/react';
import { vi } from 'vitest';

const policy = vi.hoisted(() => ({ imagesAllowed: true, libraryId: '' }));

vi.mock('../../app/context/ClientPolicyProvider', () => ({
  useClientPolicy: () => ({
    policy: null,
    isReady: true,
    downloadsAllowed: true,
    imagesAllowed: policy.imagesAllowed,
    libraryId: policy.libraryId,
  }),
}));

import CatalogImageGrid from '../CatalogImageGrid';
import type { CatalogImage } from '../../platform/velvet/imageGallerySdk';

const image = (
  id: string,
  original: CatalogImage['assets']['original']['status'],
  thumbnail: CatalogImage['assets']['thumbnail']['status']
): CatalogImage => ({
  id,
  libraryId: 'library-1',
  blobId: `blob-${id}`,
  blobSha256: id.padEnd(64, 'a'),
  identityNamespace: 'velvet-sha256',
  identityKey: id,
  title: `Image ${id}`,
  description: '',
  capturedAt: null,
  width: 1920,
  height: 1080,
  assets: {
    original: { id: `original-${id}`, status: original, url: `/original/${id}` },
    thumbnail: { id: `thumbnail-${id}`, status: thumbnail, url: `/thumbnail/${id}` },
    clip: { id: `clip-${id}`, status: 'missing', url: '' },
  },
  artwork: { id: '', status: 'missing', url: '' },
  relationships: [],
  relationshipEvidence: [],
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
});

describe('CatalogImageGrid', () => {
  beforeEach(() => {
    policy.imagesAllowed = true;
    policy.libraryId = '';
  });

  it('keeps missing and regenerating assets visible and navigable in the lightbox', async () => {
    render(
      <CatalogImageGrid
        images={[
          image('ready', 'ready', 'ready'),
          image('missing', 'missing', 'missing'),
          image('pending', 'ready', 'running'),
          image('fallback', 'missing', 'ready'),
        ]}
      />
    );

    expect(screen.getByText('Original unavailable')).toBeTruthy();
    expect(screen.getByText('Thumbnail regenerating')).toBeTruthy();
    const opener = screen.getByRole('button', { name: 'Open Image ready' });
    fireEvent.click(opener);
    await screen.findByRole('button', { name: 'Zoom' });
    expect(screen.getByRole('dialog', { name: 'Image ready' })).toBeTruthy();
    expect(screen.getByRole('img', { name: 'Image ready' }).getAttribute('src')).toBe(
      '/original/ready'
    );
    fireEvent.keyDown(document, { key: 'ArrowRight' });
    expect(screen.getByRole('dialog', { name: 'Image missing' })).toBeTruthy();
    expect(screen.getByRole('status').textContent).toContain('Original unavailable');
    fireEvent.keyDown(document, { key: 'Escape' });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(document.activeElement).toBe(opener);
    fireEvent.click(screen.getByRole('button', { name: 'Open Image fallback' }));
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Close image viewer' }));
    screen.getByRole('button', { name: 'Start slideshow' }).focus();
    fireEvent.keyDown(document, { key: 'Tab', shiftKey: true });
    expect(document.activeElement).toBe(screen.getByRole('button', { name: 'Next image' }));
    expect(screen.getByText('Original unavailable · showing the cached thumbnail')).toBeTruthy();
    expect(screen.getByRole('img', { name: 'Image fallback' }).getAttribute('src')).toBe(
      '/thumbnail/fallback'
    );
  });

  it('uses ready nonempty artwork before cached thumbnails and gates original browse fallbacks', () => {
    const selected = image('selected', 'ready', 'ready');
    selected.artwork = { id: 'artwork', status: 'ready', url: '/selected-artwork' };
    const empty = image('empty', 'ready', 'ready');
    empty.artwork = { id: 'empty-artwork', status: 'ready', url: '' };
    const rebuilding = image('rebuilding', 'ready', 'failed');
    rebuilding.artwork = { id: 'rebuilding-artwork', status: 'running', url: '' };
    const failed = image('failed', 'ready', 'failed');
    const clip = image('clip', 'missing', 'ready');
    clip.assets.clip = { id: 'clip', status: 'ready', url: '/clip' };
    render(<CatalogImageGrid images={[selected, empty, rebuilding, failed, clip]} />);
    const preview = (name: string) =>
      screen.getByRole('button', { name: `Open Image ${name}` }).querySelector('img');
    expect(preview('selected')).toHaveAttribute('src', '/selected-artwork');
    expect(preview('empty')).toHaveAttribute('src', '/thumbnail/empty');
    expect(preview('rebuilding')).toBeNull();
    expect(screen.getByText('Thumbnail regenerating')).toBeVisible();
    expect(preview('failed')).toHaveAttribute('src', '/original/failed');
    fireEvent.click(screen.getByRole('button', { name: 'Open Image rebuilding' }));
    expect(screen.getByRole('img', { name: 'Image rebuilding' })).toHaveAttribute(
      'src',
      '/original/rebuilding'
    );
    fireEvent.keyDown(document, { key: 'ArrowRight' });
    fireEvent.keyDown(document, { key: 'ArrowRight' });
    expect(screen.getByLabelText('Image clip preview clip')).toHaveAttribute('src', '/clip');
  });

  it('uses loaded photo proportions when catalog dimensions are missing', () => {
    const unknown = { ...image('unknown', 'ready', 'ready'), width: 0, height: 0 };
    render(<CatalogImageGrid images={[unknown]} layout="original" showCaptions={false} />);
    const photo = screen.getByRole('button', { name: 'Open Image unknown' }).querySelector('img')!;
    Object.defineProperty(photo, 'naturalWidth', { value: 1200, configurable: true });
    Object.defineProperty(photo, 'naturalHeight', { value: 800, configurable: true });
    fireEvent.load(photo);
    // jsdom serializes the ratio as '1.5 / 1'; browsers keep '1.5'.
    expect(photo.closest('li')?.style.getPropertyValue('--photo-ratio')).toBe('1.5');
    expect(photo.parentElement?.style.aspectRatio).toBe('var(--photo-ratio)');
  });

  it('does not request image or clip resources when the scoped server policy denies images', () => {
    policy.imagesAllowed = false;
    policy.libraryId = 'library-1';

    const denied = image('denied', 'ready', 'ready');
    denied.assets.clip = { id: 'clip-denied', status: 'ready', url: '/clip/denied' };
    render(<CatalogImageGrid images={[denied]} libraryId="library-1" />);

    expect(document.querySelector('img')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Open Image denied' }));
    expect(document.querySelector('img')).toBeNull();
    expect(document.querySelector('video')).toBeNull();
  });

  const openAlbum = async () => {
    render(
      <CatalogImageGrid
        images={['first', 'second', 'last'].map((id) => image(id, 'ready', 'ready'))}
      />
    );
    const opener = screen.getByRole('button', { name: 'Open Image first' });
    fireEvent.click(opener);
    await screen.findByRole('button', { name: 'Zoom' });
    return opener;
  };

  it('loops viewable stills by request and pauses on interaction or visibility change', async () => {
    const clip = image('clip', 'missing', 'missing');
    clip.assets.clip = { id: 'clip', status: 'ready', url: '/clip' };
    const images = [
      image('first', 'ready', 'ready'),
      clip,
      image('gone', 'missing', 'missing'),
      image('last', 'ready', 'ready'),
    ];
    const { rerender } = render(<CatalogImageGrid images={images} />);
    const opener = screen.getByRole('button', { name: 'Open Image first' });
    fireEvent.click(opener);
    await screen.findByRole('button', { name: 'Zoom' });
    vi.useFakeTimers();
    try {
      const start = () => fireEvent.click(screen.getByRole('button', { name: 'Start slideshow' }));
      const advance = () =>
        act(() => {
          vi.advanceTimersByTime(5000);
        });
      advance();
      expect(screen.getByRole('dialog')).toHaveAccessibleName('Image first');
      start();
      advance();
      expect(screen.getByRole('dialog')).toHaveAccessibleName('Image last');
      advance();
      expect(screen.getByRole('dialog')).toHaveAccessibleName('Image first');
      fireEvent.click(screen.getByRole('button', { name: 'Zoom' }));
      advance();
      expect(screen.getByRole('dialog')).toHaveAccessibleName('Image first');
      start();
      fireEvent(document, new Event('visibilitychange'));
      advance();
      expect(screen.getByRole('dialog')).toHaveAccessibleName('Image first');
      start();
      fireEvent.keyDown(document, { key: 'Escape' });
      fireEvent.click(opener);
      advance();
      expect(screen.getByRole('dialog')).toHaveAccessibleName('Image first');
      start();
      rerender(<CatalogImageGrid images={images} imagesAllowed={false} />);
      expect(screen.queryByRole('button', { name: /slideshow/ })).toBeNull();
      advance();
      expect(screen.getByRole('dialog')).toHaveAccessibleName('Image first');
    } finally {
      vi.useRealTimers();
    }
  });

  const point = (x: number, y: number, pointerId = 1) => ({
    clientX: x,
    clientY: y,
    pointerId,
    button: 0,
    pointerType: 'touch',
  });

  it('pages in both reading directions, ignores cancellations and dismisses downward at fit', async () => {
    const opener = await openAlbum();
    const first = screen.getByRole('img', { name: 'Image first' });
    fireEvent.pointerDown(first, point(200, 100));
    fireEvent.pointerMove(first, point(75, 100));
    expect(first.style.transform).toContain('-125px');
    fireEvent.pointerCancel(first, point(75, 100));
    expect(first.style.transform).toContain('translate3d(0px, 0px');
    fireEvent.pointerDown(first, point(200, 100));
    fireEvent.pointerUp(first, point(75, 100));
    const second = screen.getByRole('img', { name: 'Image second' });
    second.parentElement!.style.direction = 'rtl';
    fireEvent.pointerDown(second, point(200, 100));
    fireEvent.pointerUp(second, point(75, 100));
    const current = screen.getByRole('img', { name: 'Image first' });
    fireEvent.pointerDown(current, point(200, 100));
    fireEvent.pointerUp(current, point(200, 260));
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(opener).toHaveFocus();
  });

  it('double-taps to zoom, bounds panning, and resets zoom when paging with controls', async () => {
    await openAlbum();
    const first = screen.getByRole('img', { name: 'Image first' });
    Object.defineProperties(first, { offsetWidth: { value: 300 }, offsetHeight: { value: 200 } });
    vi.spyOn(first.parentElement!, 'getBoundingClientRect').mockReturnValue(
      new DOMRect(0, 0, 300, 400)
    );
    for (let i = 0; i < 2; i++) {
      fireEvent.pointerDown(first, point(150, 200));
      fireEvent.pointerUp(first, point(150, 200));
    }
    expect(first.style.transform).toContain('scale(2.5)');
    fireEvent.pointerDown(first, point(150, 200));
    fireEvent.pointerMove(first, point(520, 320));
    fireEvent.pointerUp(first, point(520, 320));
    expect(first.style.transform).toContain('translate3d(225px, 50px');
    expect(screen.getByRole('button', { name: 'Zoom' })).toHaveAttribute('aria-pressed', 'true');
    fireEvent.click(screen.getByRole('button', { name: 'Next image' }));
    expect(screen.getByRole('img', { name: 'Image second' }).style.transform).toContain('scale(1)');
  });

  it('pinches around the midpoint without paging after a finger lifts even when zoom returns to fit', async () => {
    await openAlbum();
    const first = screen.getByRole('img', { name: 'Image first' });
    // Synthetic events cannot register a second active device in jsdom.
    first.parentElement!.setPointerCapture = vi.fn();
    fireEvent.pointerDown(first, point(100, 150));
    fireEvent.pointerDown(first, point(150, 150, 2));
    expect(first.parentElement!.setPointerCapture).toHaveBeenCalledWith(2);
    fireEvent.pointerMove(first, point(200, 150, 2));
    expect(first.style.transform).toContain('scale(2)');
    fireEvent.pointerMove(first, point(140, 150, 2));
    expect(first.style.transform).toContain('scale(1)');
    fireEvent.pointerUp(first, point(140, 150, 2));
    fireEvent.pointerMove(first, point(265, 150));
    fireEvent.pointerUp(first, point(265, 150));
    expect(first).toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Zoom' }));
    expect(first.style.transform).toContain('scale(2.5)');
    fireEvent.click(screen.getByRole('button', { name: 'Zoom' }));
    expect(first.style.transform).toContain('scale(1)');
  });
});
