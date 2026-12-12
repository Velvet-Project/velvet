import React from 'react';
import { i18n } from '@lingui/core';
import { generateMessageId } from '@lingui/message-utils/generateMessageId';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import CanonicalSceneDetail from '../CanonicalSceneDetail';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';
import { FavoritesProvider } from '../../context/FavoritesProvider';
import { queryClient as appQueryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import { SCENE_ID, createFixtureNetwork } from '../../../perf/fixtureNetwork';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

vi.mock('../../../components/CanonicalPlaybackPlayer', () => ({
  default: () => <div data-testid="scene-player" />,
}));

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

const INTERNAL_ERROR = 'pq: relation "scene_renditions" does not exist (db-7.internal:5432)';

const renderDetail = (type = 'scene') => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={client}>
      <SettingsProvider>
        <SurfaceProvider>
          <FavoritesProvider>
            <TanStackRouterTestProvider initialEntries={[`/${type}/${SCENE_ID}`]}>
              <CanonicalSceneDetail requestedSceneId={SCENE_ID} />
            </TanStackRouterTestProvider>
          </FavoritesProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );
};

describe('CanonicalSceneDetail load failures', () => {
  let sceneStatus: number | null;
  let sceneRequests: number;
  // SettingsProvider's account settings load keeps running after the page unmounts; it only
  // drops its result. Each test waits for those requests, so none outlives the test's fetch
  // stub or, after the last test, the DOM environment that holds localStorage.
  const inFlight = new Set<Promise<Response>>();

  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    sceneStatus = 500;
    sceneRequests = 0;
    vi.stubGlobal('IntersectionObserver', InertIntersectionObserver);
    appQueryClient.clear();
    appQueryClient.setQueryData(queryKeys.session(), null);
    const network = createFixtureNetwork();
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
      if (url.pathname === `/api/v1/scenes/${SCENE_ID}`) {
        sceneRequests += 1;
        if (sceneStatus !== null) {
          return Response.json({ message: INTERNAL_ERROR }, { status: sceneStatus });
        }
      }
      const response = network.fetch(input, init);
      inFlight.add(response);
      void response.finally(() => inFlight.delete(response)).catch(() => undefined);
      return response;
    });
  });

  afterEach(async () => {
    try {
      cleanup();
      for (let turns = 0; ; turns += 1) {
        if (turns === 20) throw new Error('Requests kept starting after the page unmounted.');
        await Promise.allSettled([...inFlight]);
        // Let the settled requests' callers run; they may start further requests.
        await new Promise((resolve) => setTimeout(resolve, 0));
        if (inFlight.size === 0) break;
      }
    } finally {
      i18n.activate('en');
      vi.restoreAllMocks();
      vi.unstubAllGlobals();
    }
  });

  it('shows a safe retry and back action instead of the raw error, then recovers', async () => {
    renderDetail();

    expect(await screen.findByText('This scene could not be loaded.')).toBeInTheDocument();
    expect(screen.queryByText(new RegExp('scene_renditions|db-7'))).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Back to scenes' })).toHaveAttribute('href', '/scenes');
    // No automatic retry loop: one request until the viewer asks again.
    await new Promise((resolve) => setTimeout(resolve, 50));
    expect(sceneRequests).toBe(1);

    sceneStatus = null;
    fireEvent.click(screen.getByRole('button', { name: 'Try Again' }));

    expect(await screen.findByRole('heading', { name: 'Fixture scene 1' })).toBeInTheDocument();
    expect(screen.queryByText('This scene could not be loaded.')).not.toBeInTheDocument();
  });

  it.each([
    [404, 'This film is unavailable.'],
    [500, 'This film could not be loaded.'],
  ] as const)(
    'uses film copy and back link before the title loads (%s)',
    async (status, message) => {
      sceneStatus = status;
      renderDetail('film');
      expect(await screen.findByText(message)).toBeInTheDocument();
      expect(screen.getByRole('link', { name: 'Back to films' })).toHaveAttribute('href', '/films');
    }
  );

  it('explains an unavailable scene without offering a pointless retry', async () => {
    sceneStatus = 404;
    renderDetail();

    expect(await screen.findByText('This scene is unavailable.')).toBeInTheDocument();
    expect(screen.queryByRole('button', { name: 'Try Again' })).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: 'Back to scenes' })).toBeInTheDocument();
    expect(screen.queryByText(new RegExp('scene_renditions|db-7'))).not.toBeInTheDocument();
  });

  it('localizes the loading status', async () => {
    i18n.load('xx', { [generateMessageId('Loading scene…')]: 'Szene wird geladen…' });
    i18n.activate('xx');
    sceneStatus = null;
    renderDetail();

    expect(await screen.findByRole('status')).toHaveTextContent('Szene wird geladen…');
  });
});
