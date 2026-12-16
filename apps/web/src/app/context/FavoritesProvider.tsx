import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import {
  addToFavoritesGeneric,
  removeFromFavoritesGeneric,
  getAllFavorites,
  type FavoritesData,
} from '../../utils/favorites';
import {
  currentAccountKey,
  useAccountKey,
  type AccountKey,
} from '../../platform/query/accountQueries';
import {
  EMPTY_FAVORITES,
  addFavoriteToData,
  removeFavoriteFromData,
  type FavoriteCollection,
} from '../../platform/discovery/personalizationData';
import { currentPin } from '../../modules/user-data/accountState';
import { lastUserDataHome } from '../../modules/user-data/userDataHome';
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
    [favorites.scenes]
  );
  const favoritePerformerIds = useMemo(
    () => new Set(favorites.performers.map(({ id }) => id)),
    [favorites.performers]
  );
  const favoriteStudioIds = useMemo(
    () => new Set(favorites.studios.map(({ id }) => id)),
    [favorites.studios]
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

  // Apply only confirmed changes to the latest snapshot. A second bookmark
  // can finish first, and a pending read may predate either write.
  const change = useCallback(
    async (type: FavoriteCollection, item: { id?: string } | string) => {
      if (!current || currentAccountKey() !== account || !available)
        throw new Error('Collection unavailable');
      if (typeof item === 'string') await removeFromFavoritesGeneric(item, type, favorites);
      else {
        if (!item.id) throw new Error('Missing favorite ID');
        await addToFavoritesGeneric(item, type, favorites);
      }
      if (currentAccountKey() !== account) return;
      ++refreshVersion.current;
      setIsRefreshing(false);
      const now = Date.now();
      setSnapshot((previous) => {
        if (previous?.account !== account) return previous;
        const next =
          typeof item === 'string'
            ? removeFavoriteFromData(previous.favorites, item, type)
            : addFavoriteToData(previous.favorites, item, type, now).favorites;
        return {
          account,
          favorites: { ...next, [type]: [...next[type]].sort((a, b) => b.addedAt - a.addedAt) },
        };
      });
    },
    [account, current, available, favorites]
  );

  // A verified Core account can read pin-bound favorites alongside preferences
  // and history. Keep initialLoadPending until startup finishes.
  const waitForAccount =
    initializing &&
    !(
      available &&
      account.settled &&
      account.subject &&
      currentPin() &&
      lastUserDataHome() === 'core'
    );
  useEffect(() => {
    if (waitForAccount) return;
    const version = refreshVersion;
    void refreshFavorites();

    const handleUserPreferencesChanged = (event: Event) => {
      // Reading preferences doesn't change bookmarks. Availability changes rerun this effect.
      if (event instanceof CustomEvent && event.detail === 'loaded') return;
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
      // Ignore reads that finish after unmount or an account change.
      ++version.current;
      window.removeEventListener('userPreferencesChanged', handleUserPreferencesChanged);
      window.removeEventListener('storage', handleStorageChange);
    };
  }, [refreshFavorites, waitForAccount]);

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
      addSceneFavorite: (item) => change('scenes', item),
      removeSceneFavorite: (item) => change('scenes', item),
      addPerformerFavorite: (item) => change('performers', item),
      removePerformerFavorite: (item) => change('performers', item),
      addStudioFavorite: (item) => change('studios', item),
      removeStudioFavorite: (item) => change('studios', item),
      addTagFavorite: (item) => change('tags', item),
      removeTagFavorite: (item) => change('tags', item),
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
      change,
    ]
  );

  return <FavoritesContext.Provider value={value}>{children}</FavoritesContext.Provider>;
}
