import { render, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { clearPlaybackSessions } from '../../../platform/velvet/playbackSessions';

vi.mock('../../../platform/velvet/playbackSessions', () => ({ clearPlaybackSessions: vi.fn() }));

const generations = vi.fn(async (): Promise<void> => {});
vi.mock('../../../modules/user-data/clearGenerations', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../modules/user-data/clearGenerations')>()),
  learnClearGenerationsAtSignIn: generations,
}));

const moveBrowserFavoritesToCore = vi.fn(async () => false);
const hydrateFavoritesCache = vi.fn(async () => ({}));
const loadPreferencesFromCore = vi.fn(async () => ({ recommendationMode: 'account' }));
const migratePreferencesToCore = vi.fn(async () => undefined);
const moveBrowserHistoryToCore = vi.fn(async () => false);
const hydrateViewingHistory = vi.fn(async () => undefined);
const moveBrowserPlaylistsToCore = vi.fn(async () => false);

vi.mock('../../../utils/favorites', () => ({
  hydrateFavoritesCache,
  moveBrowserFavoritesToCore,
}));

vi.mock('../../../utils/userPreferences', () => ({
  loadPreferencesFromCore,
  migratePreferencesToCore,
}));

vi.mock('../../../modules/user-data/viewingHistory', () => ({
  hydrateViewingHistory,
  moveBrowserHistoryToCore,
}));

vi.mock('../../../platform/query/playlistQueryOptions', () => ({
  moveBrowserPlaylistsToCore,
}));

vi.mock('../../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({ VITE_DISABLE_AUTH: 'false' }),
  },
}));

describe('SessionAuthProvider user-data boundary', () => {
  beforeEach(() => {
    vi.clearAllMocks();
    window.sessionStorage.clear();
    global.fetch = vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            authenticated: true,
            user: { id: 'user-1', email: 'u@example.com', name: 'User' },
          }),
          { status: 200, headers: { 'Content-Type': 'application/json' } }
        )
    );
  });

  it('starts preference and history reads while generation discovery is pending', async () => {
    const pending = Promise.withResolvers<void>();
    generations.mockReturnValueOnce(pending.promise);
    const { SessionAuthProvider } = await import('../SessionAuthProvider');
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        <SessionAuthProvider>
          <div>ready</div>
        </SessionAuthProvider>
      </QueryClientProvider>
    );
    try {
      await waitFor(() => expect(generations).toHaveBeenCalled());
      expect(loadPreferencesFromCore).toHaveBeenCalled();
      expect(hydrateViewingHistory).toHaveBeenCalled();
    } finally {
      pending.resolve();
      view.unmount();
      client.clear();
    }
  });

  it('loads the signed-in account without uploading browser-only collections', async () => {
    window.sessionStorage.setItem(
      'velvet.auth.login-attempt',
      JSON.stringify({ returnTo: '/', attemptedAt: Date.now() })
    );
    const { SessionAuthProvider } = await import('../SessionAuthProvider');
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false } },
    });

    render(
      <QueryClientProvider client={queryClient}>
        <SessionAuthProvider>
          <div>ready</div>
        </SessionAuthProvider>
      </QueryClientProvider>
    );

    await waitFor(() => expect(hydrateViewingHistory).toHaveBeenCalled());
    expect(loadPreferencesFromCore).toHaveBeenCalled();
    expect(migratePreferencesToCore).not.toHaveBeenCalled();
    expect(moveBrowserFavoritesToCore).not.toHaveBeenCalled();
    expect(moveBrowserHistoryToCore).not.toHaveBeenCalled();
    expect(moveBrowserPlaylistsToCore).not.toHaveBeenCalled();
    expect(hydrateFavoritesCache).not.toHaveBeenCalled();
    expect(window.sessionStorage.getItem('velvet.auth.login-attempt')).toBeNull();
  });

  it('does not revoke a mounted player when the browser preserves the document in BFCache', async () => {
    const { SessionAuthProvider } = await import('../SessionAuthProvider');
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const view = render(
      <QueryClientProvider client={client}>
        <SessionAuthProvider>
          <div>ready</div>
        </SessionAuthProvider>
      </QueryClientProvider>
    );
    await waitFor(() => expect(loadPreferencesFromCore).toHaveBeenCalled());
    vi.mocked(clearPlaybackSessions).mockClear();
    window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: true }));
    expect(clearPlaybackSessions).not.toHaveBeenCalled();
    window.dispatchEvent(new PageTransitionEvent('pagehide', { persisted: false }));
    expect(clearPlaybackSessions).toHaveBeenCalledTimes(1);
    view.unmount();
    client.clear();
  });
});
