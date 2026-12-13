import React from 'react';
import { act, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { createMemoryHistory } from '@tanstack/react-router';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { AppRouterProvider, createAppRouter } from '../appRouter';
import { ReducedMotionContext } from '../../velvet/webMotionPolicy';

// Route changes cross-fade through a same-document view transition where the browser has one,
// matching the `@supports (view-transition-name: none)` rules in index.css. Without
// document.startViewTransition the route still changes, just without the fade.

// Two standalone routes (outside the signed-in shell) keep the test free of auth and app chrome.
vi.mock('../../../app/pages/Stats', () => ({ default: () => <h1>Stats page</h1> }));
vi.mock('../../../modules/jellyfin/pages/JellyfinLogin', () => ({
  default: () => <h1>Jellyfin sign-in page</h1>,
}));

type ViewTransitionDocument = Document & {
  startViewTransition?: (update: () => Promise<void> | void) => {
    updateCallbackDone: Promise<void>;
  };
};
const doc = document as ViewTransitionDocument;

const renderAt = (path: string, reduced = false) => {
  const queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const router = createAppRouter({
    history: createMemoryHistory({ initialEntries: [path] }),
    context: { queryClient },
  });
  render(
    <QueryClientProvider client={queryClient}>
      <ReducedMotionContext.Provider value={reduced}>
        <AppRouterProvider router={router} />
      </ReducedMotionContext.Provider>
    </QueryClientProvider>
  );
  return router;
};

describe('route change view transitions', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ items: [], nextCursor: null })))
    );
  });

  afterEach(() => {
    delete doc.startViewTransition;
    vi.unstubAllGlobals();
  });

  it('wraps the route change in document.startViewTransition when the browser has it', async () => {
    const startViewTransition = vi.fn((update: () => Promise<void> | void) => ({
      updateCallbackDone: Promise.resolve(update()),
    }));
    doc.startViewTransition = startViewTransition;
    const router = renderAt('/_stats');
    await screen.findByRole('heading', { name: 'Stats page' });
    expect(startViewTransition).not.toHaveBeenCalled();

    await act(() => router.navigate({ to: '/jellyfin-login' }));

    expect(await screen.findByRole('heading', { name: 'Jellyfin sign-in page' })).toBeTruthy();
    expect(startViewTransition).toHaveBeenCalled();
  });

  it('navigates without a view transition under the app’s reduced motion policy', async () => {
    const startViewTransition = vi.fn((update: () => Promise<void> | void) => ({
      updateCallbackDone: Promise.resolve(update()),
    }));
    doc.startViewTransition = startViewTransition;
    const router = renderAt('/_stats', true);
    await screen.findByRole('heading', { name: 'Stats page' });

    await act(() => router.navigate({ to: '/jellyfin-login' }));

    expect(await screen.findByRole('heading', { name: 'Jellyfin sign-in page' })).toBeTruthy();
    expect(startViewTransition).not.toHaveBeenCalled();
  });

  it('still changes route when the browser has no view transitions', async () => {
    expect(doc.startViewTransition).toBeUndefined();
    const router = renderAt('/_stats');
    await screen.findByRole('heading', { name: 'Stats page' });

    await act(() => router.navigate({ to: '/jellyfin-login' }));

    expect(await screen.findByRole('heading', { name: 'Jellyfin sign-in page' })).toBeTruthy();
    expect(router.state.location.pathname).toBe('/jellyfin-login');
  });
});
