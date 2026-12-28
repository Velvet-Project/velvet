import React from 'react';
import { mockViewportWidth } from '../../../test/mockViewportWidth';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import CanonicalScenes from '../CanonicalScenes';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

const libraryId = '00000000-0000-4000-8000-000000000001';

const requestPath = (input: RequestInfo | URL): string => {
  const url = new URL(input instanceof Request ? input.url : String(input), window.location.origin);
  return `${url.pathname}${url.search}`;
};

const listItem = (index: number, prefix = 'Scene') => ({
  id: `00000000-0000-4000-8000-${String(1000 + index).padStart(12, '0')}`,
  libraryId,
  title: `${prefix} ${index}`,
  description: '',
  performers: [],
  studios: [],
  tags: [],
  durationMs: 60000,
  width: 1920,
  height: 1080,
  isVr: false,
  interactive: false,
  organized: true,
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
  artworkState: 'ready',
  artworkUrl: `/api/v1/libraries/${libraryId}/generated-assets/artwork-${index}/content`,
});

const librariesResponse = () =>
  Response.json({ items: [{ id: libraryId, name: 'Main library' }], nextCursor: null });

const renderScenes = (entry = '/scenes') => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <SettingsProvider>
        <SurfaceProvider>
          <TanStackRouterTestProvider initialEntries={[entry]}>
            <CanonicalScenes />
          </TanStackRouterTestProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );
};

describe('canonical scenes loading states', () => {
  afterEach(() => vi.restoreAllMocks());

  it.each([
    ['/films?q=Archive&contentType=scene', 'film', 'Archive 1'],
    ['/scenes?q=Archive&contentType=film', 'scene', 'Archive 2'],
    ['/scenes?q=Archive', 'scene', 'Archive 2'],
  ])('keeps %s isolated by route, even with a stale content type', async (url, expected, title) => {
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const path = requestPath(input);
      if (path.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (path.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        const params = new URL(path, window.location.origin).searchParams;
        expect(params.get('contentType')).toBe(expected);
        const film = params.get('contentType') === 'film';
        const scene = {
          ...listItem(film ? 1 : 2, params.get('q') ?? 'Missing'),
          contentType: film ? 'film' : 'scene',
        };
        return Response.json({ items: [scene], total: 1, nextCursor: null });
      }
      return new Response(null, { status: 404 });
    });
    renderScenes(url);
    expect(await screen.findByText(title)).toBeTruthy();
    expect(screen.queryByRole('group', { name: 'Content type' })).toBeNull();
    if (expected === 'film') {
      const row = screen.getByText(title).closest('[data-index]');
      expect(row).toHaveClass('md:grid-cols-3', 'lg:grid-cols-4');
      expect(row).not.toHaveClass('xl:grid-cols-7');
      expect(screen.getByText(title).closest('a')).toHaveAttribute(
        'href',
        expect.stringMatching(/^\/film\//)
      );
    }
  });

  it('offers a retry when the libraries fail to load, then recovers', async () => {
    let librariesFail = true;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) {
        if (librariesFail) return Response.json({ message: 'unavailable' }, { status: 503 });
        return librariesResponse();
      }
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        return Response.json({ items: [listItem(1)], nextCursor: null, total: 1 });
      }
      return new Response(null, { status: 404 });
    });
    renderScenes();

    const alert = await screen.findByRole('alert');
    expect(alert).toHaveTextContent('The library could not be loaded.');
    expect(alert).not.toHaveTextContent('unavailable');
    librariesFail = false;
    fireEvent.click(within(alert).getByRole('button', { name: 'Try Again' }));

    expect(await screen.findByRole('link', { name: 'Open Scene 1' })).toBeInTheDocument();
    expect(screen.queryByRole('alert')).not.toBeInTheDocument();
  });

  it('keeps the header usable with a fixed-geometry skeleton while the first page loads', async () => {
    let release: () => void = () => {};
    const gate = new Promise<void>((resolve) => {
      release = resolve;
    });
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        await gate;
        return Response.json({ items: [listItem(1)], nextCursor: null, total: 1 });
      }
      return new Response(null, { status: 404 });
    });
    renderScenes();

    const skeleton = await screen.findByTestId('scene-grid-skeleton');
    expect(skeleton).toHaveAttribute('aria-busy', 'true');
    expect(within(skeleton).getByText('Loading scenes…')).toBeInTheDocument();
    expect(skeleton.querySelectorAll('[data-skeleton-card]').length).toBeGreaterThan(0);
    expect(screen.getByRole('heading', { name: 'Scenes' })).toBeInTheDocument();
    expect(screen.queryByText('0 scenes')).not.toBeInTheDocument();
    expect(screen.queryByText('No canonical scenes match this view.')).not.toBeInTheDocument();
    fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
    expect(await screen.findByRole('button', { name: 'Apply filters' })).toBeEnabled();

    release();
    expect(await screen.findByRole('link', { name: 'Open Scene 1' })).toBeInTheDocument();
    expect(screen.queryByTestId('scene-grid-skeleton')).not.toBeInTheDocument();
  });

  it('never shows the previous filter rows or next-page action as the new result', async () => {
    mockViewportWidth(390);
    let releaseFiltered: () => void = () => {};
    const filteredGate = new Promise<void>((resolve) => {
      releaseFiltered = resolve;
    });
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        if (url.includes('durationMinMs')) {
          await filteredGate;
          return Response.json({ items: [listItem(9, 'Short')], nextCursor: null, total: 1 });
        }
        // A full first page: the grid only reads ahead once its end is a screen away.
        return Response.json({
          items: Array.from({ length: 20 }, (_, index) => listItem(index + 1)),
          nextCursor: 'next',
          total: 30,
        });
      }
      return new Response(null, { status: 404 });
    });
    renderScenes();

    expect(await screen.findByRole('link', { name: 'Open Scene 1' })).toBeInTheDocument();
    expect(screen.getByRole('button', { name: 'Load more' })).toBeEnabled();

    fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
    fireEvent.change(screen.getByRole('combobox', { name: 'Length' }), {
      target: { value: 'short' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Apply filters' }));

    expect(await screen.findByTestId('scene-grid-skeleton')).toBeInTheDocument();
    expect(screen.queryByRole('link', { name: 'Open Scene 1' })).not.toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Load more' })).not.toBeInTheDocument();
    expect(screen.queryByText('30 scenes')).not.toBeInTheDocument();
    expect(screen.getByRole('heading', { name: 'Scenes' })).toBeInTheDocument();

    releaseFiltered();
    expect(await screen.findByRole('link', { name: 'Open Short 9' })).toBeInTheDocument();
    expect(screen.getByText('1 scene')).toBeInTheDocument();
  });

  it('prioritizes only the leading row of artwork without bypassing image policy', async () => {
    mockViewportWidth(390);
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = requestPath(input);
      if (url.startsWith('/api/v1/libraries?')) return librariesResponse();
      if (url.startsWith(`/api/v1/libraries/${libraryId}/scenes?`)) {
        return Response.json({
          items: Array.from({ length: 8 }, (_, index) => listItem(index + 1)),
          nextCursor: null,
          total: 8,
        });
      }
      return new Response(null, { status: 404 });
    });
    renderScenes();

    const first = await screen.findByRole('img', { name: 'Scene 1 cover' });
    // The leading row holds two images at this width.
    expect(first).toHaveAttribute('loading', 'eager');
    expect(first).toHaveAttribute('fetchpriority', 'high');
    expect(screen.getByRole('img', { name: 'Scene 2 cover' })).toHaveAttribute('loading', 'eager');
    const later = screen.getByRole('img', { name: 'Scene 3 cover' });
    expect(later).toHaveAttribute('loading', 'lazy');
    expect(later).toHaveAttribute('fetchpriority', 'low');
    for (const image of screen.getAllByRole('img', { name: /cover$/ })) {
      expect(image).toHaveAttribute('decoding', 'async');
    }
  });
});
