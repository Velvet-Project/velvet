import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import {
  RouterProvider,
  createRootRoute,
  createRoute,
  createRouter,
  createMemoryHistory,
} from '@tanstack/react-router';
import { cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

import CanonicalSceneCard from '../CanonicalSceneCard';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

vi.mock('../../hooks/usePlaybackWarmIntent', () => ({ usePlaybackWarmIntent: () => ({}) }));
vi.mock('../SceneCardPreview', () => ({
  useSceneCardPreview: () => ({ interactions: {}, preview: null }),
}));
vi.mock('../PolicyImage', () => ({ default: () => null }));
vi.mock('../../app/context/SceneCardProgressProvider', () => ({
  useSceneCardProgress: () => undefined,
}));

afterEach(() => {
  cleanup();
  vi.restoreAllMocks();
});

it.each(['scene', 'film'] as const)(
  'opens a %s even if the compositor never runs the transition callback',
  async (contentType) => {
    const client = new QueryClient();
    const scene = {
      id: '00000000-0000-4000-8000-000000000001',
      title: 'Example',
      studios: [],
      performers: [],
      durationMs: 0,
      contentType,
    } as CanonicalSceneListItem;
    const root = createRootRoute();
    const home = createRoute({
      getParentRoute: () => root,
      path: '/',
      component: () => <CanonicalSceneCard scene={scene} imagesAllowed={false} />,
    });
    const player = createRoute({
      getParentRoute: () => root,
      path: '/' + contentType + '/$id',
      component: () => <h1>Player</h1>,
    });
    const router = createRouter({
      routeTree: root.addChildren([home, player]),
      history: createMemoryHistory({ initialEntries: ['/'] }),
      defaultViewTransition: true,
    });
    render(
      <QueryClientProvider client={client}>
        <RouterProvider router={router} />
      </QueryClientProvider>
    );
    const card = await screen.findByRole('link', { name: 'Open Example' });
    const stalled = vi.fn(() => ({ updateCallbackDone: new Promise(() => {}) }));
    const original = Object.getOwnPropertyDescriptor(document, 'startViewTransition');
    Object.defineProperty(document, 'startViewTransition', { configurable: true, value: stalled });
    try {
      fireEvent.click(card);
      expect(await screen.findByRole('heading', { name: 'Player' })).toBeTruthy();
      expect(stalled).not.toHaveBeenCalled();
    } finally {
      if (original) Object.defineProperty(document, 'startViewTransition', original);
      else Reflect.deleteProperty(document, 'startViewTransition');
    }
  }
);
