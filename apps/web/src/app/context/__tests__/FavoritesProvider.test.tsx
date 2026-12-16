import React from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import { FavoritesProvider } from '../FavoritesProvider';
import { observeOfflineAccount } from '../../../modules/user-data/accountState';
import { useFavorites } from '../../../hooks/useFavorites';

const mockGetAllFavorites = vi.fn();
const mockAddToFavorites = vi.fn();

vi.mock('../../../utils/favorites', async () => {
  const actual = await vi.importActual<typeof import('../../../utils/favorites')>(
    '../../../utils/favorites'
  );

  return {
    ...actual,
    getAllFavorites: () => mockGetAllFavorites(),
    addToFavoritesGeneric: (...args: unknown[]) => mockAddToFavorites(...args),
  };
});

function FavoritesConsumer() {
  const { favoritePerformers, isSceneFavorited, isLoading, addSceneFavorite } = useFavorites();

  return (
    <div>
      <span data-testid="loading-state">{isLoading ? 'loading' : 'ready'}</span>
      <span data-testid="scene-favorited">{isSceneFavorited('scene-2') ? 'yes' : 'no'}</span>
      <span data-testid="favorite-performer-name">{favoritePerformers[0]?.name ?? 'none'}</span>
      <button onClick={() => void addSceneFavorite({ id: 'scene-2', title: 'Scene Two' })}>
        Add
      </button>
    </div>
  );
}

describe('FavoritesProvider', () => {
  beforeEach(() => {
    observeOfflineAccount(null);
    mockGetAllFavorites.mockReset();
    mockAddToFavorites.mockReset();
  });

  it('ignores a favorites read that finishes after unmount', async () => {
    const pending = Promise.withResolvers<never>();
    mockGetAllFavorites.mockReturnValueOnce(pending.promise);
    const { unmount } = render(
      <FavoritesProvider>
        <FavoritesConsumer />
      </FavoritesProvider>
    );
    expect(mockGetAllFavorites).toHaveBeenCalledOnce();
    unmount();
    const error = vi.spyOn(console, 'error').mockImplementation(() => {});
    try {
      pending.reject(new Error('late read'));
      await pending.promise.catch(() => {});
      expect(error).not.toHaveBeenCalledWith('Favorites could not be loaded.');
    } finally {
      error.mockRestore();
    }
  });

  it('refreshes shared favorites state when user preferences change', async () => {
    mockGetAllFavorites
      .mockResolvedValueOnce({
        scenes: [],
        performers: [{ id: 'performer-1', name: 'Performer One', addedAt: 1 }],
        studios: [],
        tags: [],
      })
      .mockResolvedValueOnce({
        scenes: [{ id: 'scene-2', title: 'Scene Two', addedAt: 2 }],
        performers: [{ id: 'performer-2', name: 'Performer Two', addedAt: 2 }],
        studios: [],
        tags: [],
      });

    render(
      <FavoritesProvider>
        <FavoritesConsumer />
      </FavoritesProvider>
    );

    await waitFor(() => {
      expect(screen.getByTestId('loading-state').textContent).toBe('ready');
    });

    expect(screen.getByTestId('scene-favorited').textContent).toBe('no');
    expect(screen.getByTestId('favorite-performer-name').textContent).toBe('Performer One');

    await act(async () => {
      window.dispatchEvent(new CustomEvent('userPreferencesChanged', { detail: 'loaded' }));
    });
    expect(mockGetAllFavorites).toHaveBeenCalledTimes(1);

    await act(async () => {
      window.dispatchEvent(new Event('userPreferencesChanged'));
    });

    await waitFor(() => {
      expect(screen.getByTestId('scene-favorited').textContent).toBe('yes');
    });

    expect(screen.getByTestId('favorite-performer-name').textContent).toBe('Performer Two');
  });

  it('hides the previous account’s favorites while the new account loads', async () => {
    observeOfflineAccount('first');
    const second =
      Promise.withResolvers<
        Awaited<ReturnType<typeof import('../../../utils/favorites').getAllFavorites>>
      >();
    mockGetAllFavorites
      .mockResolvedValueOnce({
        scenes: [{ id: 'scene-2', title: 'Scene Two', addedAt: 1 }],
        performers: [],
        studios: [],
        tags: [],
      })
      .mockReturnValue(second.promise);

    render(
      <FavoritesProvider>
        <FavoritesConsumer />
      </FavoritesProvider>
    );
    await waitFor(() => expect(screen.getByTestId('scene-favorited')).toHaveTextContent('yes'));

    act(() => observeOfflineAccount('second'));
    expect(screen.getByTestId('scene-favorited')).toHaveTextContent('no');
    expect(screen.getByTestId('loading-state')).toHaveTextContent('loading');
    second.resolve({ scenes: [], performers: [], studios: [], tags: [] });
    await waitFor(() => expect(screen.getByTestId('loading-state')).toHaveTextContent('ready'));
  });

  it('refreshes shared favorites state after a context-owned add mutation', async () => {
    mockGetAllFavorites
      .mockResolvedValueOnce({ scenes: [], performers: [], studios: [], tags: [] })
      .mockResolvedValueOnce({
        scenes: [{ id: 'scene-2', title: 'Scene Two', addedAt: 2 }],
        performers: [],
        studios: [],
        tags: [],
      });

    render(
      <FavoritesProvider>
        <FavoritesConsumer />
      </FavoritesProvider>
    );

    await waitFor(() => {
      expect(screen.getByTestId('loading-state').textContent).toBe('ready');
    });

    await act(async () => {
      screen.getByRole('button', { name: 'Add' }).click();
    });

    await waitFor(() => {
      expect(screen.getByTestId('scene-favorited').textContent).toBe('yes');
    });

    expect(mockAddToFavorites).toHaveBeenCalledWith(
      { id: 'scene-2', title: 'Scene Two' },
      'scenes',
      expect.any(Object)
    );
    expect(mockGetAllFavorites).toHaveBeenCalledTimes(1);
  });
});

vi.mock('../CollectionsProvider', () => ({
  useCollectionsAvailability: () => ({ available: true, isLoading: false }),
}));
