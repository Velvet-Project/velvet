import type { CanonicalSceneListItem } from '../velvet/canonicalScenesSdk';
import type { SceneVrPreview } from '../../utils/recommendationScoring';
import { queryOptions, type QueryClient } from '@tanstack/react-query';

import { accountStorageKey, resolveAccountBucket } from '../../modules/user-data/accountBuckets';
import {
  accountSyncAvailable,
  readAccountResource,
  queueAccountResource,
  cachedAccountRead,
  accountSyncEntries,
  captureAccount,
  accountCurrent,
  AccountChangedError,
  type AccountToken,
} from '../../modules/user-data/accountSync';
import type { AccountSyncSnapshot } from '../velvet/offline/outbox';
import { accountBoundRequest } from '../../modules/user-data/clearGenerations';
import { inUserDataHome } from '../../modules/user-data/userDataHome';
import {
  deletePlaylist as deleteCorePlaylist,
  getPlaylist as getCorePlaylist,
  listPlaylists as listCorePlaylists,
  putPlaylist as putCorePlaylist,
  type Playlist as CorePlaylist,
} from '../velvet/accountCollectionsSdk';
import { queryKeys } from './keys';
import { currentAccountKey, readAccountQuery } from './accountQueries';
import { randomUUID } from '../../utils/randomUUID';

export interface PlaylistScene {
  contentType?: CanonicalSceneListItem['contentType'];
  vrPreview?: SceneVrPreview;
  artworkWaiting?: CanonicalSceneListItem['artworkWaiting'];
  id: string;
  title: string;
  /** The scene could not be loaded; the page names it in its language. */
  unavailable?: boolean;
  date?: string;
  libraryId?: string;
  releaseDate?: string;
  isVr?: boolean;
  hasVerticalClip?: boolean;
  projections?: string[];
  paths: {
    screenshot?: string;
    preview?: string;
    scrubber?: string;
    stream?: string;
  };
  files?: Array<{ duration: number; width?: number; height?: number }>;
  studio?: { id?: string; name: string };
  performers?: Array<{ id?: string; name: string }>;
  tags?: Array<{ id: string; name: string }>;
}

// An Unavailable Entry (an entry outside the account's Account Scope) has no sceneId: Core
// answers only its id and added time. It keeps its place and is sent back by its id alone.
export interface PlaylistItem {
  id: string;
  sceneId?: string;
  unavailable?: boolean;
  position: number;
  addedAt: number;
  scene: PlaylistScene;
}

export interface PlaylistSummary {
  id: string;
  name: string;
  description: string | null;
  itemCount: number;
  createdAt: number;
  updatedAt: number;
  firstScene?: PlaylistScene;
}

export interface PlaylistDetail extends PlaylistSummary {
  items: PlaylistItem[];
}

interface StoredPlaylistItem {
  id: string;
  /** Absent only for an Unavailable Entry Core answered. */
  sceneId?: string;
  addedAt: number;
}

interface StoredPlaylist {
  id: string;
  name: string;
  description: string | null;
  createdAt: number;
  updatedAt: number;
  items: StoredPlaylistItem[];
}

const STORAGE_KEY = 'velvet.userData.playlists.v1';
const MAX_PLAYLISTS = 100;
const MAX_ITEMS = 1000;

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

const parseStoredPlaylists = (value: unknown): StoredPlaylist[] => {
  if (!Array.isArray(value)) return [];
  const playlists: StoredPlaylist[] = [];
  for (const candidate of value.slice(0, MAX_PLAYLISTS)) {
    if (
      !isRecord(candidate) ||
      typeof candidate.id !== 'string' ||
      typeof candidate.name !== 'string' ||
      (candidate.description !== null && typeof candidate.description !== 'string') ||
      typeof candidate.createdAt !== 'number' ||
      typeof candidate.updatedAt !== 'number' ||
      !Array.isArray(candidate.items)
    ) {
      continue;
    }
    const items = candidate.items.slice(0, MAX_ITEMS).flatMap((item) => {
      if (
        !isRecord(item) ||
        typeof item.id !== 'string' ||
        typeof item.sceneId !== 'string' ||
        typeof item.addedAt !== 'number'
      ) {
        return [];
      }
      return [{ id: item.id, sceneId: item.sceneId, addedAt: item.addedAt }];
    });
    playlists.push({
      id: candidate.id,
      name: candidate.name.slice(0, 200),
      description: candidate.description?.slice(0, 2000) ?? null,
      createdAt: candidate.createdAt,
      updatedAt: candidate.updatedAt,
      items,
    });
  }
  return playlists;
};

interface StoredPlaylistSummary {
  id: string;
  name: string;
  description: string | null;
  itemCount: number;
  firstSceneId?: string;
  createdAt: number;
  updatedAt: number;
}

// Lists live in Velvet Core for a signed-in account whose Core holds user data, and otherwise
// in this browser: signed-out use under the base key, each account under its own bucket.
interface PlaylistStore {
  list(): Promise<StoredPlaylistSummary[]>;
  get(id: string): Promise<StoredPlaylist | null>;
  put(playlist: StoredPlaylist): Promise<void>;
  remove(id: string): Promise<void>;
}

const readLocalPlaylists = (digest: string | null): StoredPlaylist[] => {
  try {
    const raw = localStorage.getItem(accountStorageKey(STORAGE_KEY, digest));
    return raw ? parseStoredPlaylists(JSON.parse(raw)) : [];
  } catch {
    console.warn('Could not read local lists.');
    return [];
  }
};

const writeLocalPlaylists = (digest: string | null, playlists: StoredPlaylist[]): void => {
  try {
    if (playlists.length === 0) {
      localStorage.removeItem(accountStorageKey(STORAGE_KEY, digest));
      return;
    }
    localStorage.setItem(accountStorageKey(STORAGE_KEY, digest), JSON.stringify(playlists));
  } catch {
    throw new Error('Couldn’t save this list on this device');
  }
};

const summarize = (playlist: StoredPlaylist): StoredPlaylistSummary => ({
  id: playlist.id,
  name: playlist.name,
  description: playlist.description,
  itemCount: playlist.items.length,
  ...(playlist.items[0]?.sceneId ? { firstSceneId: playlist.items[0].sceneId } : {}),
  createdAt: playlist.createdAt,
  updatedAt: playlist.updatedAt,
});

const browserPlaylists = (digest: string | null): PlaylistStore => ({
  list: async () => readLocalPlaylists(digest).map(summarize),
  get: async (id) => readLocalPlaylists(digest).find((playlist) => playlist.id === id) ?? null,
  put: async (playlist) => {
    const playlists = readLocalPlaylists(digest);
    const index = playlists.findIndex((candidate) => candidate.id === playlist.id);
    if (index >= 0) playlists[index] = playlist;
    else playlists.push(playlist);
    writeLocalPlaylists(digest, playlists);
  },
  remove: async (id) =>
    writeLocalPlaylists(
      digest,
      readLocalPlaylists(digest).filter((p) => p.id !== id)
    ),
});

const epochSeconds = (timestamp: string): number => {
  const parsed = Date.parse(timestamp);
  return Number.isFinite(parsed) ? Math.floor(parsed / 1000) : 0;
};

const fromCorePlaylist = (playlist: CorePlaylist): StoredPlaylist => ({
  id: playlist.id,
  name: playlist.name,
  description: playlist.description,
  createdAt: epochSeconds(playlist.createdAt),
  updatedAt: epochSeconds(playlist.updatedAt),
  items: playlist.items.map((item) => ({
    id: item.id,
    ...(item.sceneId && !item.unavailable ? { sceneId: item.sceneId } : {}),
    addedAt: epochSeconds(item.addedAt),
  })),
});

// Unavailable Entries go back by their id alone, so Core keeps them where they are.
const itemInputs = (items: StoredPlaylistItem[]): Array<{ id: string; sceneId?: string }> =>
  items.map(({ id, sceneId }) => (sceneId ? { id, sceneId } : { id }));

// Core keeps creation and added times; it takes names, descriptions, and item order from here.
const corePlaylists = (account: AccountToken): PlaylistStore => ({
  list: async () =>
    (await listCorePlaylists(accountBoundRequest(account))).map((summary) => ({
      id: summary.id,
      name: summary.name,
      description: summary.description,
      itemCount: summary.itemCount,
      ...(summary.firstSceneId ? { firstSceneId: summary.firstSceneId } : {}),
      createdAt: epochSeconds(summary.createdAt),
      updatedAt: epochSeconds(summary.updatedAt),
    })),
  get: async (id) => {
    const playlist = await getCorePlaylist(id, accountBoundRequest(account));
    return playlist ? fromCorePlaylist(playlist) : null;
  },
  put: async (playlist) => {
    await putCorePlaylist(
      playlist.id,
      {
        name: playlist.name,
        description: playlist.description,
        items: itemInputs(playlist.items),
      },
      account
    );
  },
  remove: (id) => deleteCorePlaylist(id, account),
});

const syncPlaylistProjection = (snapshot: AccountSyncSnapshot): StoredPlaylist | null => {
  const value = snapshot.hasLocalIntent ? snapshot.localValue : snapshot.value;
  if (value === null) return null;
  if (!isRecord(value) || typeof value.name !== 'string' || !Array.isArray(value.items))
    throw new Error('The list response is invalid');
  if (!snapshot.hasLocalIntent && value.id !== snapshot.target.id)
    throw new Error('The list identity changed');
  const previous = isRecord(snapshot.value) ? snapshot.value : null;
  const timestamp = Math.floor(snapshot.observedAt / 1000);
  const createdAt =
    typeof previous?.createdAt === 'string' ? epochSeconds(previous.createdAt) : timestamp;
  const updatedAt =
    !snapshot.hasLocalIntent && typeof value.updatedAt === 'string'
      ? epochSeconds(value.updatedAt)
      : timestamp;
  const oldItems = Array.isArray(previous?.items) ? previous.items : [];
  const items = value.items.map((item) => {
    // An Unavailable Entry has no sceneId, in a sync read as in a playlist read.
    if (
      !isRecord(item) ||
      typeof item.id !== 'string' ||
      (item.sceneId !== undefined && typeof item.sceneId !== 'string')
    )
      throw new Error('The list item is invalid');
    const old = oldItems.find((candidate) => isRecord(candidate) && candidate.id === item.id);
    const added = snapshot.hasLocalIntent && isRecord(old) ? old.addedAt : item.addedAt;
    return {
      id: item.id,
      ...(item.sceneId && item.unavailable !== true ? { sceneId: item.sceneId } : {}),
      addedAt: typeof added === 'string' ? epochSeconds(added) : timestamp,
    };
  });
  return {
    id: snapshot.target.id,
    name: value.name,
    description: typeof value.description === 'string' ? value.description : null,
    createdAt,
    updatedAt,
    items,
  };
};

const synchronizedPlaylists = (account: AccountToken): PlaylistStore => ({
  list: async () => {
    const values = await cachedAccountRead('playlists', corePlaylists(account).list, 'playlists');
    const pending = await accountSyncEntries();
    const ids = [
      ...new Set(
        pending.filter((entry) => entry.target.kind === 'playlist').map((entry) => entry.target.id)
      ),
    ];
    const result = values.filter((value) => !ids.includes(value.id));
    for (const id of ids) {
      const value = syncPlaylistProjection(
        await readAccountResource({ kind: 'playlist', id }, account.signal)
      );
      if (value) result.push(summarize(value));
    }
    return result.sort((a, b) => b.updatedAt - a.updatedAt);
  },
  get: async (id) =>
    syncPlaylistProjection(await readAccountResource({ kind: 'playlist', id }, account.signal)),
  put: async (value) => {
    await queueAccountResource(
      { kind: 'playlist', id: value.id },
      {
        name: value.name,
        description: value.description,
        items: itemInputs(value.items),
      },
      { account }
    );
  },
  remove: async (id) => {
    await queueAccountResource({ kind: 'playlist', id }, null, { account });
  },
});

const withPlaylists = async <T>(
  operation: (store: PlaylistStore) => Promise<T>,
  account = captureAccount()
): Promise<T> => {
  // Both read-modify-write paths can defer the write while loading the list.
  const run = async (store: PlaylistStore): Promise<T> => {
    const current = () => {
      if (!accountCurrent(account)) throw new AccountChangedError();
    };
    current();
    const result = await operation({
      ...store,
      put: (playlist) => {
        current();
        return store.put(playlist);
      },
      remove: (id) => {
        current();
        return store.remove(id);
      },
    });
    current();
    return result;
  };
  try {
    return await (accountSyncAvailable()
      ? run(synchronizedPlaylists(account))
      : inUserDataHome(
          () => run(corePlaylists(account)),
          ({ account: digest }) => run(browserPlaylists(digest)),
          { account, collection: 'playlists' }
        ));
  } catch (error) {
    if (!accountCurrent(account) || error instanceof AccountChangedError) {
      console.debug('Playlist operation dropped because the account changed.');
      throw new AccountChangedError();
    }
    throw error;
  }
};

export class PlaylistMissingError extends Error {}

const requirePlaylist = async (store: PlaylistStore, id: string): Promise<StoredPlaylist> => {
  const playlist = await store.get(id);
  if (!playlist) throw new PlaylistMissingError('This list doesn’t exist or was removed');
  return playlist;
};

/**
 * Move the lists this browser kept for the signed-in account (while Velvet Core held no user
 * data for it) into Core once Core holds them. A list leaves this browser only once Core holds
 * it (written now, or already there under the same id); lists Core has no room for, or that a
 * failed write never reached, stay here for a later attempt. Returns true when any list moved.
 */
export const moveBrowserPlaylistsToCore = async (): Promise<boolean> => {
  const account = captureAccount();
  const { digest } = await resolveAccountBucket(account);
  if (digest === null || readLocalPlaylists(digest).length === 0) return false;
  let moved = false;
  const browser = browserPlaylists(digest);
  const core = corePlaylists(account);
  return inUserDataHome(
    async () => {
      const inCore = new Set((await core.list()).map((playlist) => playlist.id));
      for (const playlist of readLocalPlaylists(digest)) {
        if (!accountCurrent(account)) throw new AccountChangedError();
        if (!inCore.has(playlist.id)) {
          if (inCore.size >= MAX_PLAYLISTS) continue;
          await core.put(playlist);
          inCore.add(playlist.id);
          moved = true;
        }
        await browser.remove(playlist.id);
      }
      return moved;
    },
    () => moved,
    { account, collection: 'playlists' }
  );
};

const unavailableScene = (id: string): PlaylistScene => ({
  id,
  title: 'Unavailable scene',
  unavailable: true,
  paths: {},
});

const hydrateScene = async (sceneId: string): Promise<PlaylistScene> => {
  try {
    const { loadPlaylistScene } = await import('./playlistScene');
    return await loadPlaylistScene(sceneId);
  } catch {
    return unavailableScene(sceneId);
  }
};

const hydrateItems = async (items: StoredPlaylistItem[]): Promise<PlaylistItem[]> => {
  const result: PlaylistItem[] = [];
  for (let offset = 0; offset < items.length; offset += 8) {
    const batch = items.slice(offset, offset + 8);
    const scenes = await Promise.all(
      batch.map((item) =>
        item.sceneId ? hydrateScene(item.sceneId) : Promise.resolve(unavailableScene(item.id))
      )
    );
    result.push(
      ...batch.map((item, index) => ({
        ...item,
        ...(item.sceneId ? {} : { unavailable: true }),
        position: offset + index,
        scene: scenes[index],
      }))
    );
  }
  return result;
};

const toSummary = async (playlist: StoredPlaylistSummary): Promise<PlaylistSummary> => ({
  id: playlist.id,
  name: playlist.name,
  description: playlist.description,
  itemCount: playlist.itemCount,
  createdAt: playlist.createdAt,
  updatedAt: playlist.updatedAt,
  ...(playlist.firstSceneId ? { firstScene: await hydrateScene(playlist.firstSceneId) } : {}),
});

const fetchPlaylists = async (account: AccountToken): Promise<PlaylistSummary[]> => {
  const stored = await withPlaylists((store) => store.list(), account);
  return Promise.all(stored.map(toSummary));
};

const fetchPlaylist = async (id: string, account: AccountToken): Promise<PlaylistDetail> => {
  const stored = await withPlaylists((store) => requirePlaylist(store, id), account);
  const items = await hydrateItems(stored.items);
  return { ...(await toSummary(summarize(stored))), items };
};

const nowSeconds = (): number => Math.floor(Date.now() / 1000);
const newID = (): string => randomUUID();

interface NewPlaylist {
  name: string;
  description?: string | null;
}

const createStoredPlaylist = async (
  input: NewPlaylist,
  sceneId?: string
): Promise<StoredPlaylist> => {
  const timestamp = nowSeconds();
  const playlist: StoredPlaylist = {
    id: newID(),
    name: input.name.trim().slice(0, 200),
    description: input.description?.trim().slice(0, 2000) || null,
    createdAt: timestamp,
    updatedAt: timestamp,
    items: sceneId ? [{ id: newID(), sceneId, addedAt: timestamp }] : [],
  };
  if (!playlist.name) throw new Error('A list name is required');
  await withPlaylists(async (store) => {
    if ((await store.list()).length >= MAX_PLAYLISTS) {
      throw new Error('You have reached the list limit');
    }
    await store.put(playlist);
  });
  return playlist;
};

// The first item and list belong to one account and one write, even on a session change.
export const createPlaylistWithItem = async (name: string, sceneId: string): Promise<string> => {
  if (!sceneId) throw new Error('A title is required');
  return (await createStoredPlaylist({ name }, sceneId)).id;
};

export const createPlaylist = async (input: NewPlaylist): Promise<PlaylistDetail> => {
  const playlist = await createStoredPlaylist(input);
  return { ...(await toSummary(summarize(playlist))), items: [] };
};

// Applies one change to a stored list and saves it where the account's lists live.
const updateStoredPlaylist = (
  id: string,
  change: (playlist: StoredPlaylist) => StoredPlaylist | null
): Promise<void> =>
  withPlaylists(async (store) => {
    const next = change(await requirePlaylist(store, id));
    if (next) await store.put({ ...next, updatedAt: nowSeconds() });
  });

export const updatePlaylist = async (
  id: string,
  input: { name: string; description: string | null }
): Promise<void> => {
  const name = input.name.trim().slice(0, 200);
  if (!name) throw new Error('A list name is required');
  await updateStoredPlaylist(id, (playlist) => ({
    ...playlist,
    name,
    description: input.description?.trim().slice(0, 2000) || null,
  }));
};

export const deletePlaylist = async (id: string): Promise<void> =>
  withPlaylists(async (store) => {
    await requirePlaylist(store, id);
    await store.remove(id);
  });

export const addPlaylistItem = async (playlistId: string, sceneId: string): Promise<void> =>
  updateStoredPlaylist(playlistId, (playlist) => {
    if (playlist.items.some((item) => item.sceneId === sceneId)) return null;
    if (playlist.items.length >= MAX_ITEMS) throw new Error('This list has reached its item limit');
    return {
      ...playlist,
      items: [...playlist.items, { id: newID(), sceneId, addedAt: nowSeconds() }],
    };
  });

export const removePlaylistItem = async (playlistId: string, itemId: string): Promise<void> =>
  updateStoredPlaylist(playlistId, (playlist) => {
    const items = playlist.items.filter((item) => item.id !== itemId);
    if (items.length === playlist.items.length) throw new Error('This scene is not in the list');
    return { ...playlist, items };
  });

export const reorderPlaylistItems = async (playlistId: string, itemIds: string[]): Promise<void> =>
  updateStoredPlaylist(playlistId, (playlist) => {
    if (itemIds.length !== playlist.items.length || new Set(itemIds).size !== itemIds.length) {
      throw new Error('The list order is invalid');
    }
    const byID = new Map(playlist.items.map((item) => [item.id, item]));
    const reordered = itemIds.map((id) => byID.get(id));
    if (reordered.some((item) => !item)) throw new Error('The list order is invalid');
    return { ...playlist, items: reordered as StoredPlaylistItem[] };
  });

export const playlistsQueryOptions = (account = currentAccountKey()) =>
  queryOptions({
    queryKey: queryKeys.playlistList(account),
    queryFn: () => readAccountQuery(account, fetchPlaylists),
    staleTime: 30_000,
  });

export const listPlaylistFolders = async (account: AccountToken) => {
  const stored = await withPlaylists((store) => store.list(), account);
  return stored.map(({ id, name, description, itemCount }) => ({
    id,
    name,
    description,
    itemCount,
  }));
};

export const playlistQueryOptions = (id: string, account = currentAccountKey()) =>
  queryOptions({
    queryKey: queryKeys.playlist(id, account),
    queryFn: () => readAccountQuery(account, (token) => fetchPlaylist(id, token)),
    staleTime: 30_000,
  });

export const invalidatePlaylistCaches = async (queryClient: QueryClient, playlistId?: string) => {
  await Promise.all([
    queryClient.invalidateQueries({ queryKey: queryKeys.playlists() }),
    ...(playlistId
      ? [queryClient.invalidateQueries({ queryKey: queryKeys.playlist(playlistId) })]
      : []),
  ]);
};
