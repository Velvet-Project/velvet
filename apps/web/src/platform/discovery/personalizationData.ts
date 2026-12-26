import type { SceneVrPreview } from '../../utils/recommendationScoring';

export interface FavoriteScene {
  contentType?: CanonicalSceneListItem['contentType'];
  artworkWaiting?: CanonicalSceneListItem['artworkWaiting'];
  vrPreview?: SceneVrPreview;
  id: string;
  title: string;
  libraryId?: string;
  studio?: { id: string; name: string };
  performers?: Array<{ id: string; name: string }>;
  tags?: Array<{ id: string; name: string }>;
  releaseDate?: string;
  isVr?: boolean;
  projections?: string[];
  cardRendition?: CanonicalSceneListItem['cardRendition'];
  width?: number;
  height?: number;
  addedAt: number;
  paths?: { screenshot: string; preview?: string; scrubber?: string };
  files?: Array<{ duration: number; width?: number; height?: number }>;
}

export interface FavoritePerformer {
  id: string;
  name: string;
  addedAt: number;
  image_path?: string;
  sceneCount?: number;
}

export interface FavoriteStudio {
  id: string;
  name: string;
  addedAt: number;
  image_path?: string;
  sceneCount?: number;
}

export interface FavoriteTag {
  id: string;
  name: string;
  addedAt: number;
  sceneCount?: number;
}

export interface FavoritesData {
  scenes: FavoriteScene[];
  performers: FavoritePerformer[];
  studios: FavoriteStudio[];
  tags: FavoriteTag[];
}

export type FavoriteItem = FavoriteScene | FavoritePerformer | FavoriteStudio | FavoriteTag;
export type FavoriteCollection = keyof FavoritesData;

export const EMPTY_FAVORITES: FavoritesData = {
  scenes: [],
  performers: [],
  studios: [],
  tags: [],
};

const cloneFavorites = (favorites: FavoritesData): FavoritesData => ({
  scenes: [...favorites.scenes],
  performers: [...favorites.performers],
  studios: [...favorites.studios],
  tags: [...favorites.tags],
});

export const normalizeFavoritesData = (value: unknown): FavoritesData => {
  if (!value) {
    return cloneFavorites(EMPTY_FAVORITES);
  }

  if (Array.isArray(value)) {
    return { scenes: value as FavoriteScene[], performers: [], studios: [], tags: [] };
  }

  const data = value as Partial<FavoritesData>;
  return {
    scenes: Array.isArray(data.scenes) ? data.scenes : [],
    performers: Array.isArray(data.performers) ? data.performers : [],
    studios: Array.isArray(data.studios) ? data.studios : [],
    tags: Array.isArray(data.tags) ? data.tags : [],
  };
};

export const hasFavoritesData = (value: unknown): boolean => {
  const favorites = normalizeFavoritesData(value);
  return (
    favorites.scenes.length > 0 ||
    favorites.performers.length > 0 ||
    favorites.studios.length > 0 ||
    favorites.tags.length > 0
  );
};

export const getFavoriteSceneIds = (value: unknown): Set<string> => {
  return new Set(
    normalizeFavoritesData(value)
      .scenes.map((scene) => scene.id)
      .filter(Boolean)
  );
};

export const createFavoriteItem = (
  item: any,
  type: FavoriteCollection,
  now = Date.now()
): FavoriteItem => {
  switch (type) {
    case 'scenes':
      return {
        id: item.id || '',
        title: item.title || 'Untitled Scene',
        libraryId: item.libraryId,
        studio: item.studio,
        performers: item.performers,
        tags: item.tags,
        addedAt: now,
        paths: item.paths,
        contentType: item.contentType,
        artworkWaiting: item.artworkWaiting,
        vrPreview: item.vrPreview,
        releaseDate: item.releaseDate,
        isVr: item.isVr,
        projections: item.projections,
        cardRendition: item.cardRendition,
        width: item.width,
        height: item.height,
        files: item.files,
      };
    case 'performers':
      return {
        id: item.id || '',
        name: item.name || 'Unknown Performer',
        addedAt: now,
        image_path: item.image_path,
        sceneCount: item.sceneCount,
      };
    case 'studios':
      return {
        id: item.id || '',
        name: item.name || 'Unknown Studio',
        addedAt: now,
        image_path: item.image_path,
        sceneCount: item.sceneCount,
      };
    case 'tags':
      return {
        id: item.id || '',
        name: item.name || 'Unknown Tag',
        addedAt: now,
        sceneCount: item.sceneCount,
      };
    default: {
      const _exhaustive: never = type;
      return _exhaustive;
    }
  }
};

export const addFavoriteToData = (
  currentFavorites: unknown,
  item: any,
  type: FavoriteCollection,
  now = Date.now()
): { favorites: FavoritesData; changed: boolean } => {
  const favorites = normalizeFavoritesData(currentFavorites);
  if (favorites[type].some((favorite: FavoriteItem) => favorite.id === item.id)) {
    return { favorites, changed: false };
  }

  return {
    favorites: {
      ...favorites,
      [type]: [...favorites[type], createFavoriteItem(item, type, now)] as any,
    },
    changed: true,
  };
};

export const removeFavoriteFromData = (
  currentFavorites: unknown,
  itemId: string,
  type: FavoriteCollection
): FavoritesData => {
  const favorites = normalizeFavoritesData(currentFavorites);
  return {
    ...favorites,
    [type]: favorites[type].filter((favorite: FavoriteItem) => favorite.id !== itemId) as any,
  };
};
import type { CanonicalSceneListItem } from '../velvet/canonicalScenesSdk';
