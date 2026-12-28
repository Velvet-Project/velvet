import React from 'react';
import { mockViewportWidth } from '../../../test/mockViewportWidth';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import CanonicalScenes from '../CanonicalScenes';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';

let sessionUser = { id: 'viewer', roles: ['user'] };
vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: sessionUser, isLoading: false, isAuthenticated: true }),
}));

const libraryId = '00000000-0000-4000-8000-000000000001';
const PAGE = 50;
const TOTAL = 400;

const listItem = (index: number) => ({
  id: `00000000-0000-4000-8000-${String(1000 + index).padStart(12, '0')}`,
  libraryId,
  title: `Scene ${index}`,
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

// No layout in jsdom: the window is 768px tall and every card row is 280px plus the 20px gap.
const scrollWindowTo = (top: number) =>
  act(async () => {
    Object.defineProperty(window, 'scrollY', { configurable: true, value: top });
    window.dispatchEvent(new Event('scroll'));
  });

const sceneRequests: string[] = [];

beforeEach(() => {
  sceneRequests.length = 0;
  sessionStorage.clear();
  Object.defineProperty(window, 'scrollY', { configurable: true, value: 0 });
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const url = new URL(
      input instanceof Request ? input.url : String(input),
      window.location.origin
    );
    if (url.pathname === '/api/v1/libraries') {
      return Response.json({ items: [{ id: libraryId, name: 'Main library' }], nextCursor: null });
    }
    if (url.pathname === `/api/v1/libraries/${libraryId}/scenes`) {
      sceneRequests.push(url.search);
      const cursor = url.searchParams.get('cursor') ?? '0';
      // Reads before a page stay pending here, so a page dropped from the window stays out of it.
      if (cursor.startsWith('p')) return new Promise<Response>(() => {});
      const start = Number(cursor);
      const end = Math.min(TOTAL, start + PAGE);
      return Response.json({
        items: Array.from({ length: end - start }, (_, index) => ({
          ...listItem(start + index),
          contentType: url.searchParams.get('contentType'),
        })),
        targets: [],
        total: TOTAL,
        nextCursor: end < TOTAL ? String(end) : null,
        prevCursor: start > 0 ? `p${start}` : null,
      });
    }
    return new Response(null, { status: 404 });
  });
});

afterEach(() => {
  vi.restoreAllMocks();
  Object.defineProperty(window, 'scrollY', { configurable: true, value: 0 });
  sessionUser = { id: 'viewer', roles: ['user'] };
});

const renderScenes = (entry = '/scenes') =>
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <SettingsProvider>
        <SurfaceProvider>
          <TanStackRouterTestProvider initialEntries={[entry]}>
            <CanonicalScenes />
          </TanStackRouterTestProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );

describe('canonical scenes scroll-to-load', () => {
  it.each(['scenes', 'films'])(
    'shows %s bulk controls only in selection mode and clears them on Escape or Cancel',
    async (kind) => {
      sessionUser = { id: 'admin', roles: ['admin'] };
      renderScenes('/' + kind);
      const select = await screen.findByRole('button', { name: 'Select' });
      expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
      expect(screen.queryByRole('button', { name: 'Refresh metadata' })).not.toBeInTheDocument();
      fireEvent.click(select);
      expect(screen.getByRole('checkbox', { name: 'Select loaded ' + kind })).toBeEnabled();
      const first = screen.getByRole('checkbox', { name: 'Select Scene 0' });
      first.focus();
      fireEvent.click(first);
      expect(screen.getByText('1 selected')).toBeInTheDocument();
      expect(
        screen.getByRole('checkbox', { name: 'Select loaded ' + kind })
      ).toBePartiallyChecked();
      fireEvent.keyDown(first, { key: 'Escape' });
      expect(select).toHaveFocus();
      expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
      fireEvent.click(select);
      expect(screen.getByRole('checkbox', { name: 'Select Scene 0' })).not.toBeChecked();
      fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
      expect(screen.queryByRole('checkbox')).not.toBeInTheDocument();
    }
  );

  it('loads the next page as the end of the grid comes near, with no click', async () => {
    mockViewportWidth(390);
    renderScenes();
    expect(await screen.findByRole('link', { name: 'Open Scene 0' })).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Select' })).not.toBeInTheDocument();
    expect(sceneRequests).toHaveLength(1);

    // 50 scenes in two columns are 25 rows (7,480px); a screen before their end, the next page loads.
    await scrollWindowTo(4_000);
    expect(sceneRequests).toHaveLength(1);
    await scrollWindowTo(6_000);
    await waitFor(() => expect(sceneRequests).toHaveLength(2));
    expect(new URLSearchParams(sceneRequests[1]).get('cursor')).toBe(String(PAGE));
    // The button stays for keyboards until the last page is in.
    expect(await screen.findByRole('button', { name: 'Load more' })).toBeInTheDocument();
  });

  it('queues and selects every loaded scene, not only the rendered rows', async () => {
    sessionUser = { id: 'admin', roles: ['admin'] };
    renderScenes();
    await screen.findByRole('link', { name: 'Open Scene 0' });
    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    await waitFor(() => expect(sceneRequests).toHaveLength(2));
    await waitFor(() =>
      expect(screen.getAllByRole('listitem')[0]).toHaveAttribute('aria-setsize', String(TOTAL))
    );
    await waitFor(() => expect(screen.getByRole('button', { name: 'Load more' })).toBeEnabled());

    // Only some rows are in the DOM, but the selection and the queue cover all 100 loaded scenes.
    expect(screen.getAllByRole('link', { name: /^Open Scene/ }).length).toBeLessThan(2 * PAGE);
    fireEvent.click(await screen.findByRole('button', { name: 'Select' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select loaded scenes' }));
    expect(screen.getByText('100 selected')).toBeInTheDocument();

    fireEvent.click(screen.getByRole('link', { name: 'Open Scene 0' }));
    const queue = JSON.parse(sessionStorage.getItem('velvet.playback.continuation.v1') ?? '{}');
    expect(queue.items).toHaveLength(2 * PAGE);
  });

  it('keeps selected scenes selected after their page leaves the bounded window', async () => {
    sessionUser = { id: 'admin', roles: ['admin'] };
    renderScenes();
    await screen.findByRole('link', { name: 'Open Scene 0' });
    fireEvent.click(await screen.findByRole('button', { name: 'Select' }));
    fireEvent.click(screen.getByRole('checkbox', { name: 'Select loaded scenes' }));
    expect(screen.getByText('50 selected')).toBeInTheDocument();

    // Seven pages read; the list keeps six, so the first page (the selected scenes) is dropped.
    for (let page = 2; page <= 7; page += 1) {
      await waitFor(() => expect(screen.getByRole('button', { name: 'Load more' })).toBeEnabled());
      fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
      await waitFor(() => expect(sceneRequests).toHaveLength(page));
    }
    await waitFor(() => expect(screen.getByRole('button', { name: 'Load more' })).toBeEnabled());
    expect(new URLSearchParams(sceneRequests[6]).get('cursor')).toBe(String(6 * PAGE));
    // At the top, the placeholders of the dropped page are in view and its read has started.
    await waitFor(() =>
      expect(sceneRequests.map((search) => new URLSearchParams(search).get('cursor'))).toContain(
        `p${PAGE}`
      )
    );
    expect(screen.getByRole('button', { name: 'Loading…' })).toBeDisabled();
    expect(screen.queryByRole('link', { name: 'Open Scene 0' })).not.toBeInTheDocument();
    expect(screen.getByText('50 selected')).toBeInTheDocument();
  });
});
