import { createContext } from 'react';
import type {
  FavoritePerformer,
  FavoriteScene,
  FavoriteStudio,
  FavoritesData,
} from '../../utils/favorites';

export interface FavoritesContextValue {
  favorites: FavoritesData;
  favoritePerformers: FavoritePerformer[];
  favoriteStudios: FavoriteStudio[];
  isLoading: boolean;
  initialLoadPending?: boolean;
  isSceneFavorited: (sceneId: string) => boolean;
  isPerformerFavorited: (performerId: string) => boolean;
  isStudioFavorited: (studioId: string) => boolean;
  refreshFavorites: () => Promise<void>;
  addSceneFavorite: (scene: Partial<FavoriteScene>) => Promise<void>;
  removeSceneFavorite: (sceneId: string) => Promise<void>;
  addPerformerFavorite: (performer: any) => Promise<void>;
  removePerformerFavorite: (performerId: string) => Promise<void>;
  addStudioFavorite: (studio: any) => Promise<void>;
  removeStudioFavorite: (studioId: string) => Promise<void>;
  addTagFavorite: (tag: any) => Promise<void>;
  removeTagFavorite: (tagId: string) => Promise<void>;
}

const defaultFavoritesContextValue: FavoritesContextValue = {
  favorites: { scenes: [], performers: [], studios: [], tags: [] },
  favoritePerformers: [],
  favoriteStudios: [],
  isLoading: false,
  isSceneFavorited: () => false,
  isPerformerFavorited: () => false,
  isStudioFavorited: () => false,
  refreshFavorites: async () => {},
  addSceneFavorite: async () => {},
  removeSceneFavorite: async () => {},
  addPerformerFavorite: async () => {},
  removePerformerFavorite: async () => {},
  addStudioFavorite: async () => {},
  removeStudioFavorite: async () => {},
  addTagFavorite: async () => {},
  removeTagFavorite: async () => {},
};

export const FavoritesContext = createContext<FavoritesContextValue>(defaultFavoritesContextValue);
