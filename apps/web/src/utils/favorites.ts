import { summaryCardMedia } from '../platform/velvet/sceneCardMedia';
import { getUserPreferences } from './userPreferences';
import {
  addFavoriteToData,
  EMPTY_FAVORITES,
  hasFavoritesData,
  normalizeFavoritesData,
  removeFavoriteFromData,
  type FavoriteCollection,
  type FavoritePerformer,
  type FavoriteScene,
  type FavoriteStudio,
  type FavoriteTag,
  type FavoritesData,
} from '../platform/discovery/personalizationData';
import {
  deleteSceneFavorite,
  listAccountFavorites,
  putSceneFavorite,
} from '../platform/velvet/accountStateSdk';
import {
  deleteEntityFavorite,
  eraseUserData,
  listEntityFavorites,
  putEntityFavorite,
  type EntityFavorite,
  type EntityFavoriteKind,
} from '../platform/velvet/accountCollectionsSdk';
import type { FavoriteItem as CoreFavoriteItem } from '../platform/velvet/generated';
import type { AccountBoundRequest } from '../platform/velvet/sdkTransport';
import { isUserDataUnavailableForPrincipal } from '../modules/user-data/userDataAvailability';
import {
  accountStorageKey,
  ensureBucketCurrent,
  knownSubjectDigest,
  resolveAccountDigest,
  resolveCurrentAccountBucket,
  sendForAccount,
  type AccountBucket,
} from '../modules/user-data/accountBuckets';
import {
  AccountChangedError,
  AccountUnboundError,
  accountCurrent,
  captureAccount,
} from '../modules/user-data/accountSync';
import {
  accountBoundRequest,
  beginClearing,
  clearGenerationsLearned,
  USER_DATA_CLEARED_EVENT,
  type ClearedCategoriesDetail,
} from '../modules/user-data/clearGenerations';
import {
  inUserDataHome,
  isUserDataHomeUnavailable,
  waitForRecommendationReads,
} from '../modules/user-data/userDataHome';
import { requestSessionCheck } from '../platform/auth/accountCheck';

export type {
  FavoriteItem,
  FavoritePerformer,
  FavoriteScene,
  FavoriteStudio,
  FavoriteTag,
  FavoritesData,
} from '../platform/discovery/personalizationData';

// Favorites have two homes per kind:
// - Scene favorites are Velvet Core home rails for a signed-in user.
// - Performer, studio, and tag favorites are Core account collections for a signed-in user
//   whose Core holds user data (see userDataHome).
// Anything Core does not hold for the session is Browser-Stored Data in the account's own
// bucket (signed-out use has one bucket). A per-tab cache, also per account, serves the
// synchronous readers.

const FAVORITES_KEY = 'favorites';
const FAVORITES_CACHE_KEY = 'favoritesCache';
const ENTITY_KINDS: EntityFavoriteKind[] = ['performers', 'studios', 'tags'];

const sceneLibraryIds = new Map<string, string>();

const rememberSceneLibraryId = (sceneId: string, libraryId?: string) => {
  if (sceneId && libraryId) sceneLibraryIds.set(sceneId, libraryId);
};

const toFavoriteScene = (item: CoreFavoriteItem): FavoriteScene => {
  rememberSceneLibraryId(item.scene.id, item.scene.libraryId);
  const addedAt = Date.parse(item.createdAt);
  return {
    id: item.scene.id,
    title: item.scene.title,
    libraryId: item.scene.libraryId,
    studio: item.scene.studios[0],
    performers: item.scene.performers,
    releaseDate: item.scene.releaseDate,
    isVr: item.scene.isVr,
    projections: item.scene.projections,
    cardRendition: item.scene.cardRendition,
    width: item.scene.width,
    height: item.scene.height,
    tags: item.scene.tags,
    addedAt: Number.isFinite(addedAt) ? addedAt : 0,
    ...summaryCardMedia(item.scene),
    files: [
      {
        duration: item.scene.durationMs / 1000,
        width: item.scene.width,
        height: item.scene.height,
      },
    ],
  };
};

const toFavoriteEntity = (
  item: EntityFavorite
): FavoritePerformer & FavoriteStudio & FavoriteTag => {
  const addedAt = Date.parse(item.createdAt);
  return {
    id: item.id,
    name: item.name,
    addedAt: Number.isFinite(addedAt) ? addedAt : 0,
    ...(item.imageUrl ? { image_path: item.imageUrl } : {}),
  };
};

const resolveSceneLibraryId = (sceneId: string, libraryId?: string): string | undefined => {
  if (libraryId) {
    rememberSceneLibraryId(sceneId, libraryId);
    return libraryId;
  }
  return sceneLibraryIds.get(sceneId);
};

// The browser bucket of one account, named by its digest (null: signed-out use). Omitted, it is
// the bucket of the account the latest resolution found, for synchronous readers only.
const readBrowserFavorites = (digest?: string | null): FavoritesData => {
  const stored = localStorage.getItem(accountStorageKey(FAVORITES_KEY, digest));
  return normalizeFavoritesData(stored ? JSON.parse(stored) : null);
};

const writeBrowserFavorites = (favorites: FavoritesData, digest: string | null): void => {
  if (hasFavoritesData(favorites)) {
    localStorage.setItem(accountStorageKey(FAVORITES_KEY, digest), JSON.stringify(favorites));
  } else {
    localStorage.removeItem(accountStorageKey(FAVORITES_KEY, digest));
  }
};

// Applies one edit to what one account's bucket holds now, never replacing it with a list read
// from anywhere else.
const updateBrowserFavorites = (
  bucket: AccountBucket,
  update: (favorites: FavoritesData) => FavoritesData
): void => {
  ensureBucketCurrent(bucket);
  let current = EMPTY_FAVORITES;
  try {
    current = readBrowserFavorites(bucket.digest);
  } catch (e) {
    console.warn('Stored favorites could not be read and were replaced:', e);
  }
  writeBrowserFavorites(update(current), bucket.digest);
};

export const getCachedFavoritesData = (): FavoritesData | null => {
  const { subject, settled } = captureAccount();
  if (!settled) return null;
  const digest = subject ? knownSubjectDigest(subject) : null;
  if (subject && !digest) return null;
  try {
    const cached = sessionStorage.getItem(accountStorageKey(FAVORITES_CACHE_KEY, digest));
    if (cached) {
      return normalizeFavoritesData(JSON.parse(cached));
    }

    const stored = localStorage.getItem(accountStorageKey(FAVORITES_KEY, digest));
    if (stored) {
      return normalizeFavoritesData(JSON.parse(stored));
    }
  } catch (e) {
    console.error('Error loading cached favorites:', e);
  }

  return null;
};

const setFavoritesCache = (favorites: FavoritesData, digest?: string | null) => {
  try {
    sessionStorage.setItem(
      accountStorageKey(FAVORITES_CACHE_KEY, digest),
      JSON.stringify(favorites)
    );
  } catch (e) {
    console.warn('Failed to cache favorites:', e);
  }
};

// Every Core scene favorite of the account a binding is for, following nextCursor page by page.
const listAllAccountFavorites = async (bound: AccountBoundRequest): Promise<CoreFavoriteItem[]> => {
  const items: CoreFavoriteItem[] = [];
  const seen = new Set<string>();
  let cursor: string | undefined;
  do {
    const page = await listAccountFavorites(undefined, bound, cursor);
    items.push(...page.items);
    cursor = page.nextCursor ?? undefined;
    if (cursor && seen.has(cursor)) throw new Error('Velvet Core repeated a favorites page.');
    if (cursor) seen.add(cursor);
  } while (cursor);
  return items;
};

// Scene favorites of a signed-in user come from Core rails; the account's browser bucket
// keeps them only when Core holds no user data for this sign-in.
const loadSignedInSceneFavorites = async (
  digest: string,
  bound?: AccountBoundRequest
): Promise<FavoriteScene[]> => {
  try {
    return (await listAccountFavorites(undefined, bound)).items.map(toFavoriteScene);
  } catch (error) {
    if (error instanceof AccountChangedError) throw error;
    if (isUserDataUnavailableForPrincipal(error)) {
      if (bound && (await resolveAccountDigest(bound.signal)) !== digest)
        throw new AccountChangedError();
      return readBrowserFavorites(digest).scenes;
    }
    console.error('Error loading Core favorites:', error);
    return [];
  }
};

// Start all four reads behind the same account check. Scene favorites still
// use Core rails even when entity collections live in the browser.
export const getAllFavorites = async (): Promise<FavoritesData> => {
  const token = captureAccount();
  const signal = token.signal;
  let scenesRequest: Promise<FavoriteScene[]> | undefined;
  try {
    const { digest, favorites } = await inUserDataHome<{
      digest: string | null;
      favorites: FavoritesData;
    }>(
      async ({ account }) => {
        if (!account) throw new AccountChangedError();
        const bound = token.subject && token.settled ? accountBoundRequest(token) : undefined;
        scenesRequest = loadSignedInSceneFavorites(account, bound);
        const entities = Promise.all(
          ENTITY_KINDS.map(async (kind) =>
            (await listEntityFavorites(kind, bound)).map(toFavoriteEntity)
          )
        ).catch((error) => {
          if (error instanceof AccountChangedError || isUserDataHomeUnavailable(error)) throw error;
          console.warn('Failed to load favorites through Velvet Core.');
          return [[], [], []];
        });
        const [scenes, [performers, studios, tags]] = await Promise.all([scenesRequest, entities]);
        return {
          digest: account,
          favorites: { scenes, performers, studios, tags },
        };
      },
      async ({ account }) => {
        const favorites = readBrowserFavorites(account);
        if (!account) return { digest: null, favorites };
        const scenes = await (scenesRequest ?? loadSignedInSceneFavorites(account));
        return { digest: account, favorites: { ...favorites, scenes } };
      },
      { collection: 'favorites', account: token.settled ? token : undefined, pinnedRead: true }
    );
    if (!digest) return favorites;
    if (token.settled && token.subject && scenesRequest)
      await waitForRecommendationReads(token.epoch);
    if ((await resolveAccountDigest(signal)) !== digest) {
      requestSessionCheck('account-change');
      return EMPTY_FAVORITES;
    }
    if (!accountCurrent(token)) return EMPTY_FAVORITES;
    setFavoritesCache(favorites, digest);
    return favorites;
  } catch (error) {
    if (accountCurrent(token) && !(error instanceof AccountChangedError))
      console.error('Favorites could not be loaded.');
    return EMPTY_FAVORITES;
  }
};

/**
 * Get user's favorite scenes (backward compatibility)
 */
export const getFavorites = async (): Promise<FavoriteScene[]> => {
  const allFavorites = await getAllFavorites();
  return allFavorites.scenes;
};

/**
 * Synchronous version for immediate UI updates
 */
export const getFavoritesSync = (): FavoriteScene[] => {
  try {
    return getCachedFavoritesData()?.scenes || [];
  } catch (e) {
    console.error('Error loading favorites:', e);
    return [];
  }
};

// Loads one account's favorites for a change made for it: its bucket when signed out, else its
// Core scene favorites (every page) and its entity favorites at its home. Each read goes out only
// while the session names that account and it is current here (sendForAccount). A failed read
// counts as none, as before; an account change stops the change (AccountChangedError).
const loadFavoritesOf = async (bucket: AccountBucket): Promise<FavoritesData> => {
  ensureBucketCurrent(bucket);
  if (bucket.digest === null) return readBrowserFavorites(null);
  let scenes: FavoriteScene[] = [];
  try {
    scenes = await sendForAccount(bucket, async (bound) => {
      try {
        return (await listAllAccountFavorites(bound)).map(toFavoriteScene);
      } catch (error) {
        if (!isUserDataUnavailableForPrincipal(error)) throw error;
        ensureBucketCurrent(bucket);
        return readBrowserFavorites(bucket.digest).scenes;
      }
    });
  } catch (error) {
    if (error instanceof AccountChangedError) throw error;
    console.error('Error loading Core favorites:', error);
  }
  let entities: Omit<FavoritesData, 'scenes'> = { performers: [], studios: [], tags: [] };
  try {
    entities = await sendForAccount(bucket, (bound) =>
      inUserDataHome(
        async (scope) => {
          if (scope.account !== bucket.digest) throw new AccountChangedError();
          const [performers, studios, tags] = await Promise.all(
            ENTITY_KINDS.map(async (kind) =>
              (await listEntityFavorites(kind, bound)).map(toFavoriteEntity)
            )
          );
          return { performers, studios, tags };
        },
        (scope) => {
          if (scope.account !== bucket.digest) throw new AccountChangedError();
          const { performers, studios, tags } = readBrowserFavorites(bucket.digest);
          return { performers, studios, tags };
        },
        { signal: bound.signal, collection: 'favorites' }
      )
    );
  } catch (error) {
    if (error instanceof AccountChangedError) throw error;
    console.warn('Failed to load favorites through Velvet Core:', error);
  }
  ensureBucketCurrent(bucket);
  return { scenes, ...entities };
};

// Stores one favorite change for one account where its kind lives: Core (each request bound to
// that account; a removal names it to Core, which refuses it for another account) or that
// account's own bucket, where `edit` is applied to what the bucket holds. Resolves false when
// the change could not be stored.
const storeFavoriteChange = async (
  bucket: AccountBucket,
  type: FavoriteCollection,
  edit: (favorites: FavoritesData) => FavoritesData,
  core: {
    scene: (libraryId: string, bound: AccountBoundRequest) => Promise<void>;
    entity: (bound: AccountBoundRequest) => Promise<void>;
  },
  libraryId: string | undefined
): Promise<boolean> => {
  const browser = () => updateBrowserFavorites(bucket, edit);
  if (bucket.digest === null) {
    browser();
    return true;
  }
  if (type !== 'scenes') {
    await sendForAccount(bucket, (bound) =>
      inUserDataHome(
        async (scope) => {
          if (scope.account !== bucket.digest) throw new AccountChangedError();
          await core.entity(bound);
        },
        (scope) => {
          if (scope.account !== bucket.digest) throw new AccountChangedError();
          browser();
        },
        { signal: bound.signal, collection: 'favorites' }
      )
    );
    return true;
  }
  if (!libraryId) {
    console.warn('Scene favorite change skipped: libraryId is unknown.');
    return false;
  }
  try {
    await sendForAccount(bucket, (bound) => core.scene(libraryId, bound));
  } catch (error) {
    if (!isUserDataUnavailableForPrincipal(error)) throw error;
    browser();
  }
  return true;
};

/**
 * Generic add to favorites function. The change is made for the account signed in when it is
 * asked for: every read, write, cache update and request names that account.
 */
export const addToFavoritesGeneric = async (
  item: any,
  type: FavoriteCollection,
  snapshot?: FavoritesData
) => {
  try {
    const bucket = await resolveCurrentAccountBucket();
    const allFavorites = snapshot ?? (await loadFavoritesOf(bucket));
    const now = Date.now();
    const edit = (current: FavoritesData) => addFavoriteToData(current, item, type, now).favorites;
    const { favorites: updated, changed } = addFavoriteToData(allFavorites, item, type, now);
    if (!changed) {
      return;
    }
    const stored = await storeFavoriteChange(
      bucket,
      type,
      edit,
      {
        scene: (libraryId, bound) => putSceneFavorite(libraryId, item.id, bound),
        entity: (bound) =>
          putEntityFavorite(
            type as EntityFavoriteKind,
            item.id,
            {
              name: String(item.name || item.id),
              ...(typeof item.image_path === 'string' && item.image_path
                ? { imageUrl: item.image_path }
                : {}),
            },
            bound
          ),
      },
      type === 'scenes' ? resolveSceneLibraryId(item.id, item.libraryId) : undefined
    );
    if (!stored && snapshot) throw new Error('Missing library for bookmark');
    if (stored) {
      ensureBucketCurrent(bucket);
      setFavoritesCache(
        snapshot ? edit(getCachedFavoritesData() ?? snapshot) : updated,
        bucket.digest
      );
    }
  } catch (e) {
    if (snapshot) throw e;
    console.warn('Failed to save the favorite through Velvet Core:', e);
  }

  window.dispatchEvent(new Event('favoritesUpdated'));
};

/**
 * Add a scene to favorites (backward compatibility)
 */
export const addToFavorites = async (scene: Partial<FavoriteScene>) => {
  await addToFavoritesGeneric(scene, 'scenes');
};

export const addPerformerToFavorites = async (performer: any) => {
  await addToFavoritesGeneric(performer, 'performers');
};

export const addStudioToFavorites = async (studio: any) => {
  await addToFavoritesGeneric(studio, 'studios');
};

export const addTagToFavorites = async (tag: any) => {
  await addToFavoritesGeneric(tag, 'tags');
};

/**
 * Generic remove from favorites function. The removal is made for the account signed in when it
 * is asked for: every read, write, cache update and request names that account, and Core refuses
 * the removal for another account.
 */
export const removeFromFavoritesGeneric = async (
  itemId: string,
  type: FavoriteCollection,
  snapshot?: FavoritesData
) => {
  try {
    const bucket = await resolveCurrentAccountBucket();
    const allFavorites = snapshot ?? (await loadFavoritesOf(bucket));
    const edit = (current: FavoritesData) => removeFavoriteFromData(current, itemId, type);
    const updated = edit(allFavorites);
    const stored = await storeFavoriteChange(
      bucket,
      type,
      edit,
      {
        scene: async (libraryId, bound) => {
          await deleteSceneFavorite(libraryId, itemId, bound);
          sceneLibraryIds.delete(itemId);
        },
        entity: (bound) => deleteEntityFavorite(type as EntityFavoriteKind, itemId, bound),
      },
      type === 'scenes'
        ? resolveSceneLibraryId(
            itemId,
            allFavorites.scenes.find((scene) => scene.id === itemId)?.libraryId
          )
        : undefined
    );
    if (!stored && snapshot) throw new Error('Missing library for bookmark');
    if (stored) {
      ensureBucketCurrent(bucket);
      setFavoritesCache(
        snapshot ? edit(getCachedFavoritesData() ?? snapshot) : updated,
        bucket.digest
      );
    }
  } catch (e) {
    if (snapshot) throw e;
    console.warn('Failed to remove the favorite through Velvet Core:', e);
  }

  window.dispatchEvent(new Event('favoritesUpdated'));
};

/**
 * Remove a scene from favorites (backward compatibility)
 */
export const removeFromFavorites = async (sceneId: string) => {
  await removeFromFavoritesGeneric(sceneId, 'scenes');
};

export const removePerformerFromFavorites = async (performerId: string) => {
  await removeFromFavoritesGeneric(performerId, 'performers');
};

export const removeStudioFromFavorites = async (studioId: string) => {
  await removeFromFavoritesGeneric(studioId, 'studios');
};

export const removeTagFromFavorites = async (tagId: string) => {
  await removeFromFavoritesGeneric(tagId, 'tags');
};

/**
 * Check if a scene is favorited
 */
export const isFavorited = (sceneId: string): boolean => {
  const favorites = getFavoritesSync();
  return favorites.some((fav) => fav.id === sceneId);
};

export const isPerformerFavorited = (performerId: string): boolean => {
  try {
    return getCachedFavoritesData()?.performers.some((fav: any) => fav.id === performerId) || false;
  } catch {
    return false;
  }
};

export const isStudioFavorited = (studioId: string): boolean => {
  try {
    return getCachedFavoritesData()?.studios.some((fav: any) => fav.id === studioId) || false;
  } catch {
    return false;
  }
};

export const isTagFavorited = (tagId: string): boolean => {
  try {
    return getCachedFavoritesData()?.tags.some((fav: any) => fav.id === tagId) || false;
  } catch {
    return false;
  }
};

/**
 * Get favorite performers
 */
export const getFavoritePerformers = (): FavoritePerformer[] => {
  try {
    return getCachedFavoritesData()?.performers || [];
  } catch {
    return [];
  }
};

/**
 * Get favorite studios
 */
export const getFavoriteStudios = (): FavoriteStudio[] => {
  try {
    return getCachedFavoritesData()?.studios || [];
  } catch {
    return [];
  }
};

/**
 * Clear favorites cache (used when turning off personalization)
 */
export const clearFavoritesCache = () => {
  sessionStorage.removeItem(accountStorageKey(FAVORITES_CACHE_KEY));
  // Dispatch event for UI updates
  window.dispatchEvent(new Event('favoritesUpdated'));
};

/** The clear-generation categories of every favorite (scene, performer, studio and tag). */
export const FAVORITE_CATEGORIES = [
  'scene_favorites',
  'entity_favorites.performers',
  'entity_favorites.studios',
  'entity_favorites.tags',
] as const;

/**
 * Clears every favorite of one account (signed-out use is an account of its own). For a
 * signed-in account whose Core holds user data, Core clears its scene and entity favorites in one
 * request (DELETE /api/v1/user-data?categories=..., naming the account), while those categories'
 * writes are held back here; the generations its answer reports are adopted before they are let
 * go. Then its browser bucket and session cache are cleared. With `core: false` (a clear of all
 * user data, which already erased Core) only the browser copies are cleared.
 *
 * Nothing here asks who is signed in now: the Core step first checks the session still names this
 * account and sends only while it is current here (sendForAccount). An account change stops the
 * clear with AccountChangedError; other Core failures are logged and the clear goes on.
 */
export const clearFavorites = async (
  bucket: AccountBucket,
  options: { core?: boolean } = {}
): Promise<void> => {
  ensureBucketCurrent(bucket);
  const end =
    bucket.digest !== null && options.core !== false
      ? beginClearing(bucket.token, FAVORITE_CATEGORIES)
      : null;
  try {
    if (end) {
      try {
        await sendForAccount(bucket, (bound) =>
          inUserDataHome(
            async (scope) => {
              if (scope.account !== bucket.digest) throw new AccountChangedError();
              await eraseUserData(bound, FAVORITE_CATEGORIES);
            },
            () => undefined,
            { signal: bound.signal, collection: 'favorites' }
          )
        );
        await clearGenerationsLearned();
      } catch (e) {
        if (e instanceof AccountChangedError || e instanceof AccountUnboundError) throw e;
        console.warn('Failed to clear favorites through Velvet Core:', e);
      }
    }
    ensureBucketCurrent(bucket);
    localStorage.removeItem(accountStorageKey(FAVORITES_KEY, bucket.digest));
    sessionStorage.removeItem(accountStorageKey(FAVORITES_CACHE_KEY, bucket.digest));
  } finally {
    end?.();
  }

  window.dispatchEvent(new Event('favoritesUpdated'));
};

// A clear of favorites learned from another device dropped this page's cached server copy
// (clearGenerations): the views showing favorites read them again. The browser bucket, which
// holds device-only favorites, is kept.
if (typeof window !== 'undefined')
  window.addEventListener(USER_DATA_CLEARED_EVENT, (event) => {
    const detail = (event as CustomEvent<ClearedCategoriesDetail>).detail;
    if (
      detail?.categories.some((category) =>
        (FAVORITE_CATEGORIES as readonly string[]).includes(category)
      )
    )
      window.dispatchEvent(new Event('favoritesUpdated'));
  });

/** Clears every favorite of the account this tab is signed in as now (see clearFavorites). */
export const clearCurrentAccountFavorites = async (): Promise<void> =>
  clearFavorites(await resolveCurrentAccountBucket());

/**
 * Move the performer, studio, and tag favorites this browser kept for the signed-in account
 * (while Velvet Core held no user data for it) into Core once Core holds them. Scene favorites
 * stay in the bucket until Core rails are available for them. Other accounts' and signed-out
 * favorites are never moved. Returns true when anything moved.
 */
export const moveBrowserFavoritesToCore = async (): Promise<boolean> => {
  if (getUserPreferences().recommendationMode === 'off') return false;
  let bucket: AccountBucket;
  let browserFavorites: FavoritesData;
  try {
    // The account signed in now; only its own bucket is read, moved and emptied.
    bucket = await resolveCurrentAccountBucket();
    if (bucket.digest === null) return false;
    browserFavorites = readBrowserFavorites(bucket.digest);
  } catch {
    return false;
  }
  if (!ENTITY_KINDS.some((kind) => browserFavorites[kind].length > 0)) return false;
  try {
    return await sendForAccount(bucket, (bound) =>
      inUserDataHome(
        async (scope) => {
          if (scope.account !== bucket.digest) throw new AccountChangedError();
          for (const kind of ENTITY_KINDS) {
            for (const item of browserFavorites[kind] as Array<FavoritePerformer | FavoriteTag>) {
              const image = 'image_path' in item ? item.image_path : undefined;
              await putEntityFavorite(
                kind,
                item.id,
                { name: item.name || item.id, ...(image ? { imageUrl: image } : {}) },
                bound
              );
            }
          }
          ensureBucketCurrent(bucket);
          writeBrowserFavorites(
            { ...EMPTY_FAVORITES, scenes: browserFavorites.scenes },
            bucket.digest
          );
          window.dispatchEvent(new Event('favoritesUpdated'));
          return true;
        },
        () => false,
        { signal: bound.signal, collection: 'favorites' }
      )
    );
  } catch (e) {
    console.error('Failed to move browser favorites into Velvet Core:', e);
    return false;
  }
};
