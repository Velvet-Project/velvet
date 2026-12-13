import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  addPerformerToFavorites,
  addStudioToFavorites,
  addTagToFavorites,
  addToFavorites,
  getAllFavorites,
  removeFromFavorites,
  removePerformerFromFavorites,
  removeStudioFromFavorites,
  removeTagFromFavorites,
  type FavoriteScene,
  type FavoritesData,
} from '../../utils/favorites';
import {
  currentAccountKey,
  useAccountKey,
  type AccountKey,
} from '../../platform/query/accountQueries';
import { EMPTY_FAVORITES } from '../../platform/discovery/personalizationData';
import { useCollectionsAvailability } from './CollectionsProvider';
import { FavoritesContext, type FavoritesContextValue } from './FavoritesContext';

export function FavoritesProvider({ children }: { children: React.ReactNode }) {
  const { available, initializing } = useCollectionsAvailability();
  const account = useAccountKey();
  const refreshVersion = useRef(0);
  const [snapshot, setSnapshot] = useState<{ account: AccountKey; favorites: FavoritesData }>();
  const [isRefreshing, setIsRefreshing] = useState(true);
  const current = snapshot?.account === account;
  const favorites = current ? snapshot.favorites : EMPTY_FAVORITES;
  const isLoading = !!initializing || !current || isRefreshing;
  const favoriteSceneIds = useMemo(
    () => new Set(favorites.scenes.map(({ id }) => id)),
    [favorites]
  );
  const favoritePerformerIds = useMemo(
    () => new Set(favorites.performers.map(({ id }) => id)),
    [favorites]
  );
  const favoriteStudioIds = useMemo(
    () => new Set(favorites.studios.map(({ id }) => id)),
    [favorites]
  );

  const refreshFavorites = useCallback(async () => {
    if ((!account.settled && account.epoch !== 0) || currentAccountKey() !== account) return;
    const version = ++refreshVersion.current;
    const stillCurrent = () =>
      version === refreshVersion.current && currentAccountKey() === account;
    setIsRefreshing(true);
    try {
      const allFavorites = available ? await getAllFavorites() : EMPTY_FAVORITES;
      if (!stillCurrent()) return;
      const favorites = {
        scenes: [...allFavorites.scenes].sort((a, b) => b.addedAt - a.addedAt),
        performers: [...allFavorites.performers].sort((a, b) => b.addedAt - a.addedAt),
        studios: [...allFavorites.studios].sort((a, b) => b.addedAt - a.addedAt),
        tags: [...allFavorites.tags].sort((a, b) => b.addedAt - a.addedAt),
      };
      setSnapshot({ account, favorites });
    } catch {
      if (!stillCurrent()) return;
      console.error('Favorites could not be loaded.');
      setSnapshot({ account, favorites: EMPTY_FAVORITES });
    } finally {
      if (stillCurrent()) setIsRefreshing(false);
    }
  }, [account, available]);

  const addSceneFavorite = useCallback(
    async (scene: Partial<FavoriteScene>) => {
      await addToFavorites(scene);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  const removeSceneFavorite = useCallback(
    async (sceneId: string) => {
      await removeFromFavorites(sceneId);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  const addPerformerFavorite = useCallback(
    async (performer: any) => {
      await addPerformerToFavorites(performer);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  const removePerformerFavorite = useCallback(
    async (performerId: string) => {
      await removePerformerFromFavorites(performerId);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  const addStudioFavorite = useCallback(
    async (studio: any) => {
      await addStudioToFavorites(studio);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  const removeStudioFavorite = useCallback(
    async (studioId: string) => {
      await removeStudioFromFavorites(studioId);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  const addTagFavorite = useCallback(
    async (tag: any) => {
      await addTagToFavorites(tag);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  const removeTagFavorite = useCallback(
    async (tagId: string) => {
      await removeTagFromFavorites(tagId);
      await refreshFavorites();
    },
    [refreshFavorites]
  );

  useEffect(() => {
    if (initializing) return;
    void refreshFavorites();

    const handleUserPreferencesChanged = () => {
      void refreshFavorites();
    };

    const handleStorageChange = (event: StorageEvent) => {
      if (event.key === 'userPreferences' || event.key === 'favorites') {
        void refreshFavorites();
      }
    };

    window.addEventListener('userPreferencesChanged', handleUserPreferencesChanged);
    window.addEventListener('storage', handleStorageChange);

    return () => {
      window.removeEventListener('userPreferencesChanged', handleUserPreferencesChanged);
      window.removeEventListener('storage', handleStorageChange);
    };
  }, [refreshFavorites, initializing]);

  const value = useMemo<FavoritesContextValue>(
    () => ({
      favorites,
      favoritePerformers: favorites.performers,
      favoriteStudios: favorites.studios,
      isLoading,
      initialLoadPending: !current || !!initializing,
      isSceneFavorited: (sceneId: string) => favoriteSceneIds.has(sceneId),
      isPerformerFavorited: (performerId: string) => favoritePerformerIds.has(performerId),
      isStudioFavorited: (studioId: string) => favoriteStudioIds.has(studioId),
      refreshFavorites,
      addSceneFavorite,
      removeSceneFavorite,
      addPerformerFavorite,
      removePerformerFavorite,
      addStudioFavorite,
      removeStudioFavorite,
      addTagFavorite,
      removeTagFavorite,
    }),
    [
      favorites,
      isLoading,
      current,
      initializing,
      favoriteSceneIds,
      favoritePerformerIds,
      favoriteStudioIds,
      refreshFavorites,
      addSceneFavorite,
      removeSceneFavorite,
      addPerformerFavorite,
      removePerformerFavorite,
      addStudioFavorite,
      removeStudioFavorite,
      addTagFavorite,
      removeTagFavorite,
    ]
  );

  return <FavoritesContext.Provider value={value}>{children}</FavoritesContext.Provider>;
}
