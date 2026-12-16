import React from 'react';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import CanonicalSceneDetail from '../CanonicalSceneDetail';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';
import { FavoritesProvider } from '../../context/FavoritesProvider';
import { queryClient as appQueryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import { LIBRARY_ID, SCENE_ID, createFixtureNetwork } from '../../../perf/fixtureNetwork';
import { resetVRLayoutRechecks } from '../vrLayoutRecheck';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', authDisabled: true },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

// The player shows the poster it is given and its poster content.
vi.mock('../../../components/CanonicalPlaybackPlayer', () => ({
  default: (props: { poster?: string; posterContent?: React.ReactNode }) => (
    <div data-testid="scene-player" data-poster={props.poster ?? ''}>
      {props.posterContent}
    </div>
  ),
}));

vi.mock('../CanonicalSceneEditor', () => ({ default: () => null }));

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

const backupUrl = `/api/v1/libraries/${LIBRARY_ID}/generated-assets/sprite-1/backup-still?v=abc123`;

const renderDetail = () => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  return render(
    <QueryClientProvider client={client}>
      <SettingsProvider>
        <SurfaceProvider>
          <FavoritesProvider>
            <TanStackRouterTestProvider initialEntries={[`/scene/${SCENE_ID}`]}>
              <CanonicalSceneDetail requestedSceneId={SCENE_ID} />
            </TanStackRouterTestProvider>
          </FavoritesProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );
};

// The scene page and the player show the backup still
// while the cover is held, and when it fails to load (its sprite gone) both give way to the
// placeholder instead of a broken image.
describe('CanonicalSceneDetail backup still', () => {
  beforeEach(() => {
    resetVRLayoutRechecks();
    window.localStorage.clear();
    window.sessionStorage.clear();
    vi.stubGlobal('IntersectionObserver', InertIntersectionObserver);
    appQueryClient.clear();
    appQueryClient.setQueryData(queryKeys.session(), null);
    const network = createFixtureNetwork();
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
      if (url.pathname === `/api/v1/scenes/${SCENE_ID}`) {
        const scene = await (await network.fetch(input, init)).json();
        return Response.json({
          ...scene,
          artworkState: 'missing',
          artworkUrl: '',
          artworkWaiting: { backupUrl },
        });
      }
      if (url.pathname.endsWith('/timed-action-candidates') || url.pathname.endsWith('/files')) {
        return Response.json({ items: [] });
      }
      return network.fetch(input, init);
    });
  });

  afterEach(() => {
    cleanup();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('uses one responsive size on landscape titles', async () => {
    renderDetail();
    await screen.findByTestId('scene-player');
    expect(screen.queryByRole('button', { name: 'Theater mode' })).toBeNull();
  });

  it('keeps linked studio names text-only with either a logo or a square mark', async () => {
    const network = createFixtureNetwork();
    vi.mocked(globalThis.fetch).mockImplementation(async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
      if (url.pathname.endsWith('/relationships/studio')) {
        const directory = await network.fetch(
          `/api/v1/libraries/${LIBRARY_ID}/entity-directory?kind=studio`
        );
        const { items } = await directory.json();
        return Response.json({
          items: [
            { ...items[0], artworkState: 'ready', artworkUrl: '/logo.png' },
            { ...items[1], markUrl: '/mark.png' },
          ],
        });
      }
      return network.fetch(input, init);
    });
    renderDetail();
    for (const name of ['Studio 1', 'Studio 2']) {
      const link = await screen.findByRole('link', { name });
      expect(link.getAttribute('href')).toMatch(/^\/studio\//);
      expect(link.querySelector('[data-studio-artwork],img')).toBeNull();
      expect(link.closest('dd')?.previousElementSibling?.textContent).toBe('Studios');
      expect(link.closest('dl')).toBeTruthy();
    }
  });

  it('fits a full length portrait scene without opening the Clips viewer', async () => {
    const network = createFixtureNetwork();
    vi.mocked(globalThis.fetch).mockImplementation(async (input, init) => {
      const response = await network.fetch(input, init);
      if (!String(input instanceof Request ? input.url : input).endsWith('/scenes/' + SCENE_ID))
        return response;
      const scene = await response.json();
      scene.contentType = 'scene';
      Object.assign(scene.editions[0].presentations[0].renditions[0], {
        width: 1080,
        height: 1920,
        durationMs: 1500000,
      });
      return Response.json(scene);
    });
    renderDetail();
    await screen.findByTestId('scene-player');
    expect(screen.getByRole('article', { name: 'Scene details' })).toBeVisible();
    expect(screen.queryByRole('button', { name: 'Theater mode' })).toBeNull();
    expect(
      screen.getByTestId('scene-detail-player-frame').style.getPropertyValue('--portrait')
    ).toBe('0.5625');
  });

  it.each([LIBRARY_ID, 'other-library'])(
    'uses only a matching film backdrop from %s and falls back on error',
    async (library) => {
      const base = createFixtureNetwork();
      const posterUrl = `/api/v1/libraries/${LIBRARY_ID}/generated-assets/poster/content`;
      const backdropUrl = `/api/v1/libraries/${library}/generated-assets/wide/content`;
      const poster = {
        assetId: 'poster',
        source: 'plugin-tmdb',
        selected: true,
        status: 'ready',
        width: 600,
        height: 900,
        url: posterUrl,
      };
      vi.mocked(globalThis.fetch).mockImplementation(async (input, init) => {
        const path = new URL(
          input instanceof Request ? input.url : String(input),
          'http://localhost'
        ).pathname;
        if (path.endsWith(`/artwork/scene/${SCENE_ID}/cover`)) {
          return Response.json({
            libraryId: LIBRARY_ID,
            targetKind: 'scene',
            targetId: SCENE_ID,
            role: 'cover',
            assetId: 'poster',
            recipeVersion: 'provider-scene-cover-v1',
            status: 'ready',
            url: posterUrl,
            candidates: [
              poster,
              { ...poster, assetId: 'wide', width: 1600, selected: false, url: backdropUrl },
            ],
          });
        }
        if (path === `/api/v1/scenes/${SCENE_ID}`) {
          const scene = await (await base.fetch(input, init)).json();
          return Response.json({
            ...scene,
            contentType: 'film',
            artworkState: 'ready',
            artworkUrl: posterUrl,
          });
        }
        if (path.endsWith('/timed-action-candidates') || path.endsWith('/files'))
          return Response.json({ items: [] });
        return base.fetch(input, init);
      });
      const { container } = renderDetail();
      const player = await screen.findByTestId('scene-player');
      expect(screen.getByRole('article', { name: 'Film details' })).toBeVisible();
      const decorative = () => container.querySelector(`img[alt=""][src="${backdropUrl}"]`);
      if (library === LIBRARY_ID) {
        await waitFor(() => expect(player).toHaveAttribute('data-poster', backdropUrl));
        expect(decorative()).toBeTruthy();
        fireEvent.error(decorative()!);
      }
      await waitFor(() => expect(player).toHaveAttribute('data-poster', posterUrl));
      expect(decorative()).toBeNull();
    }
  );

  it('shows the backup still, then the placeholder once it fails to load', async () => {
    renderDetail();
    const player = await screen.findByTestId('scene-player');
    await waitFor(() => expect(player).toHaveAttribute('data-poster', backupUrl));
    const still = screen.getByRole('img', { name: /still$/ });
    expect(still).toHaveAttribute('src', backupUrl);
    fireEvent.error(still);
    await waitFor(() => expect(player).toHaveAttribute('data-poster', ''));
    expect(screen.queryByRole('img', { name: /still$/ })).toBeNull();
    expect(screen.getByRole('img', { name: /artwork unavailable$/ })).toBeInTheDocument();
  });
});
