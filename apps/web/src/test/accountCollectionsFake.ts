// An in-memory Velvet Core holding one account's collections, standing in for
// platform/velvet/accountCollectionsSdk in tests:
//
//   vi.mock('<path>/platform/velvet/accountCollectionsSdk', () => import('<path>/test/accountCollectionsFake'));
//
// It mirrors the documented Core behavior (idempotent favorites keeping the earliest time,
// whole settings documents, playlists keeping creation and item times, history counting plays).
// Scenes in `hiddenScenes` are outside the caller's Account Scope: their playlist entries answer
// as Unavailable Entries, and an entry sent back by its id alone keeps its stored scene.
// `coreCollections.failWith(code)` makes every call answer like Core does without user data.
import { vi } from 'vitest';

import type { AccountBoundRequest } from '../platform/velvet/sdkTransport';
import type {
  EntityFavorite,
  EntityFavoriteInput,
  EntityFavoriteKind,
  Playlist,
  PlaylistInput,
  PlaylistSummary,
  UserSettings,
  UserSettingsDocument,
  ViewingHistoryEntry,
  ViewingHistoryInput,
} from '../platform/velvet/accountCollectionsSdk';

const state = {
  favorites: { performers: [], studios: [], tags: [] } as Record<
    EntityFavoriteKind,
    EntityFavorite[]
  >,
  settings: {} as Partial<Record<UserSettingsDocument, UserSettings>>,
  playlists: [] as Playlist[],
  history: [] as ViewingHistoryEntry[],
  hiddenScenes: new Set<string>(),
  failure: null as string | null,
  // Core stamps times from the real clock, so the fake starts from it and steps forward per write.
  clock: Date.now(),
};

const now = (): string => {
  state.clock += 1000;
  return new Date(state.clock).toISOString();
};

// A request bound to an account is sent only while that account is current, as the SDK sends it.
const answer = async <T>(operation: () => T, bound?: AccountBoundRequest): Promise<T> => {
  bound?.ensureCurrent();
  if (state.failure) {
    // Loaded per call so the error class matches the modules of the current test page.
    const { VelvetSdkError } = await import('../platform/velvet/sdkTransport');
    throw new VelvetSdkError('User data is unavailable.', state.failure, {
      status: state.failure === 'command_forbidden' ? 403 : 503,
      method: 'GET',
    });
  }
  return structuredClone(operation());
};

export const coreCollections = {
  state,
  reset(): void {
    state.favorites = { performers: [], studios: [], tags: [] };
    state.settings = {};
    state.playlists = [];
    state.history = [];
    state.hiddenScenes = new Set();
    state.failure = null;
    state.clock = Date.now();
  },
  failWith(code: 'user_data_unavailable' | 'user_data_upgrade_required' | null): void {
    state.failure = code;
  },
};

export const listEntityFavorites = vi.fn((kind: EntityFavoriteKind) =>
  answer(() => [...state.favorites[kind]].sort((a, b) => b.createdAt.localeCompare(a.createdAt)))
);

export const putEntityFavorite = vi.fn(
  (kind: EntityFavoriteKind, entityId: string, body: EntityFavoriteInput) =>
    answer(() => {
      const existing = state.favorites[kind].find((item) => item.id === entityId);
      if (existing) {
        existing.name = body.name;
        existing.imageUrl = body.imageUrl;
      } else {
        state.favorites[kind].push({ id: entityId, ...body, createdAt: now() });
      }
    })
);

export const deleteEntityFavorite = vi.fn((kind: EntityFavoriteKind, entityId: string) =>
  answer(() => {
    state.favorites[kind] = state.favorites[kind].filter((item) => item.id !== entityId);
  })
);

export const clearEntityFavorites = vi.fn((kind: EntityFavoriteKind, bound?: AccountBoundRequest) =>
  answer(() => {
    state.favorites[kind] = [];
  }, bound)
);

export const getUserSettings = vi.fn((document: UserSettingsDocument) =>
  answer(() => state.settings[document] ?? null)
);

export const putUserSettings = vi.fn(
  (document: UserSettingsDocument, value: Record<string, unknown>) =>
    answer(() => {
      state.settings[document] = { value, updatedAt: now() };
    })
);

export const deleteUserSettings = vi.fn((document: UserSettingsDocument) =>
  answer(() => {
    delete state.settings[document];
  })
);

const visibleScene = (sceneId: string | undefined): string | undefined =>
  sceneId && !state.hiddenScenes.has(sceneId) ? sceneId : undefined;

// Answers a stored playlist as Core does: entries outside scope become Unavailable Entries.
const scoped = (playlist: Playlist | null): Playlist | null =>
  playlist && {
    ...playlist,
    items: playlist.items.map((item) =>
      visibleScene(item.sceneId)
        ? item
        : { id: item.id, addedAt: item.addedAt, unavailable: true as const }
    ),
  };

export const listPlaylists = vi.fn(() =>
  answer((): PlaylistSummary[] =>
    state.playlists.map((playlist) => ({
      id: playlist.id,
      name: playlist.name,
      description: playlist.description,
      itemCount: playlist.items.length,
      firstSceneId: visibleScene(playlist.items[0]?.sceneId) ?? null,
      createdAt: playlist.createdAt,
      updatedAt: playlist.updatedAt,
    }))
  )
);

export const getPlaylist = vi.fn((playlistId: string) =>
  answer(() => scoped(state.playlists.find((playlist) => playlist.id === playlistId) ?? null))
);

export const putPlaylist = vi.fn((playlistId: string, body: PlaylistInput) =>
  answer(() => {
    const at = now();
    const existing = state.playlists.find((playlist) => playlist.id === playlistId);
    const addedAt = new Map(existing?.items.map((item) => [item.id, item.addedAt]));
    const storedScene = new Map(existing?.items.map((item) => [item.id, item.sceneId]));
    const items = body.items.map((item) => {
      const sceneId = item.sceneId ?? storedScene.get(item.id);
      if (!sceneId) throw new Error('invalid_request: an id-only entry the playlist does not hold');
      return { id: item.id, sceneId, addedAt: addedAt.get(item.id) ?? at };
    });
    const stored: Playlist = {
      id: playlistId,
      name: body.name,
      description: body.description,
      createdAt: existing?.createdAt ?? at,
      updatedAt: at,
      items,
    };
    state.playlists = existing
      ? state.playlists.map((playlist) => (playlist.id === playlistId ? stored : playlist))
      : [...state.playlists, stored];
    return scoped(stored)!;
  })
);

export const deletePlaylist = vi.fn((playlistId: string) =>
  answer(() => {
    state.playlists = state.playlists.filter((playlist) => playlist.id !== playlistId);
  })
);

export const listViewingHistory = vi.fn(() =>
  answer(() => [...state.history].sort((a, b) => b.viewedAt.localeCompare(a.viewedAt)))
);

export const recordViewingHistory = vi.fn((sceneId: string, body: ViewingHistoryInput) =>
  answer(() => {
    const at = now();
    const existing = state.history.find((entry) => entry.sceneId === sceneId);
    const viewedAt = body.viewedAt && body.viewedAt < at ? body.viewedAt : at;
    const entry: ViewingHistoryEntry = {
      ...existing,
      sceneId,
      viewedAt: existing && existing.viewedAt > viewedAt ? existing.viewedAt : viewedAt,
      watchedSeconds: Math.max(existing?.watchedSeconds ?? 0, body.watchedSeconds),
      playCount: Math.max(1, (existing?.playCount ?? 0) + body.plays),
      ...(body.durationSeconds !== undefined ? { durationSeconds: body.durationSeconds } : {}),
      ...(body.title !== undefined ? { title: body.title } : {}),
      ...(body.thumbnailUrl !== undefined ? { thumbnailUrl: body.thumbnailUrl } : {}),
      ...(body.studio ? { studio: body.studio } : {}),
      ...(body.performers ? { performers: body.performers } : {}),
      ...(body.tags ? { tags: body.tags } : {}),
    };
    state.history = [entry, ...state.history.filter((item) => item.sceneId !== sceneId)];
  })
);

export const isSceneWatched = vi.fn((sceneId: string) =>
  answer(() => state.history.some((entry) => entry.sceneId === sceneId))
);

export const removeViewingHistoryEntry = vi.fn((sceneId: string) =>
  answer(() => {
    state.history = state.history.filter((entry) => entry.sceneId !== sceneId);
  })
);

export const clearViewingHistory = vi.fn((bound?: AccountBoundRequest) =>
  answer(() => {
    state.history = [];
  }, bound)
);

// Without categories everything is erased; with them, only those categories' records.
export const eraseUserData = vi.fn((bound?: AccountBoundRequest, categories?: readonly string[]) =>
  answer(() => {
    if (!categories) return coreCollections.reset();
    for (const kind of ['performers', 'studios', 'tags'] as const)
      if (categories.includes(`entity_favorites.${kind}`)) state.favorites[kind] = [];
    if (categories.includes('settings')) state.settings = {};
    if (categories.includes('playlists')) state.playlists = [];
    if (categories.includes('history')) state.history = [];
  }, bound)
);
