import { queryClient } from '../query/client';
import { queryKeys } from '../query/keys';
import {
  clearEntityFavorites as sdkClearEntityFavorites,
  clearViewingHistory as sdkClearViewingHistory,
  deleteEntityFavorite as sdkDeleteEntityFavorite,
  deletePlaylist as sdkDeletePlaylist,
  deleteUserSettings as sdkDeleteUserSettings,
  eraseUserData as sdkEraseUserData,
  getPlaylist as sdkGetPlaylist,
  getSceneWatched as sdkGetSceneWatched,
  getUserSettings as sdkGetUserSettings,
  listEntityFavorites as sdkListEntityFavorites,
  listPlaylists as sdkListPlaylists,
  listViewingHistory as sdkListViewingHistory,
  putEntityFavorite as sdkPutEntityFavorite,
  putPlaylist as sdkPutPlaylist,
  putUserSettings as sdkPutUserSettings,
  recordViewingHistory as sdkRecordViewingHistory,
  removeViewingHistoryEntry as sdkRemoveViewingHistoryEntry,
  type EntityFavorite,
  type EntityFavoriteInput,
  type Playlist,
  type PlaylistInput,
  type PlaylistSummary,
  type UserSettings,
  type ViewingHistoryEntry,
  type ViewingHistoryInput,
  type UserDataCapabilities,
} from './generated';
import {
  accountBoundOptions,
  callVelvetSdk as callSdk,
  callVelvetSdkWithResponse,
  compatibleVelvetSignal,
  removalQuery,
  type AccountBoundRequest,
  VelvetSdkError,
  type VelvetSdkResponse,
} from './sdkTransport';
import type { AccountSyncCategory } from './offline/clearGenerations';
import type {
  ClearGenerationQuery,
  ClearRequestBinding,
} from '../../modules/user-data/clearGenerations';
import * as generations from '../../modules/user-data/clearGenerations';
import * as capability from './userDataCapability';
import {
  AccountChangedError,
  captureAccount,
  type AccountToken,
} from '../../modules/user-data/accountState';

// Velvet Core's account collections for the signed-in user: favorite performers, studios, and
// tags; settings documents; playlists; and viewing history. Core forwards each call to the
// user-data plugin and holds none of it. Failures reject with VelvetSdkError, including 503
// user_data_unavailable and user_data_upgrade_required.
export type {
  EntityFavorite,
  EntityFavoriteInput,
  Playlist,
  PlaylistInput,
  PlaylistSummary,
  UserSettings,
  ViewingHistoryEntry,
  ViewingHistoryInput,
};

export type EntityFavoriteKind = 'performers' | 'studios' | 'tags';
export type UserSettingsDocument = 'visual' | 'preferences';

// Neither module is loaded on use: a page that is leaving never gets past a dynamic import, so its
// last history save was lost.
const withUserData = <T>(request: () => Promise<T>, keepalive = false): Promise<T> =>
  capability.withUserData(request, undefined, keepalive);

// Every write sends its category's clear generation (see modules/user-data/clearGenerations): a
// clear made since (on any device) refuses it with 409 user_data_erased, which drops it
// (UserDataClearedError). `account` (or `bound.account`) names the account it is made for.
// Every write also names its account (expectedAccount): Core refuses it for another one.
const withClearGeneration = async <T>(
  category: AccountSyncCategory,
  send: (query: ClearGenerationQuery) => Promise<T>,
  bound?: AccountBoundRequest,
  account?: AccountToken,
  expectedAccount?: false
): Promise<T> =>
  generations.withClearGeneration(category, send, {
    bound,
    account,
    expectedAccount,
  });
const writeForAccount = async <T>(
  category: AccountSyncCategory,
  account: AccountToken,
  send: (query: ClearGenerationQuery, options: ClearRequestBinding['options']) => Promise<T>,
  keepalive = false
): Promise<T> => generations.withAccountBoundClearGeneration(category, send, account, keepalive);
const entityCategory = (kind: EntityFavoriteKind): AccountSyncCategory =>
  `entity_favorites.${kind}`;

const call = <T>(request: () => Promise<VelvetSdkResponse<T>>): Promise<T> =>
  withUserData(() => callSdk(request));

const readBound = async <T>(
  bound: AccountBoundRequest,
  request: (options: ReturnType<typeof accountBoundOptions>) => Promise<VelvetSdkResponse<T>>
): Promise<T> => {
  const { data, response } = await withUserData(() =>
    callVelvetSdkWithResponse(() => request(accountBoundOptions(bound)))
  );
  bound.ensureCurrent();
  if (bound.account && !generations.answeredForAccount(bound.account, response))
    throw new AccountChangedError();
  return data;
};

const nullWhenNotFound = <T>(read: Promise<T>): Promise<T | null> =>
  read.catch((error) => {
    if (error instanceof VelvetSdkError && error.status === 404) return null;
    throw error;
  });

// `bound` binds a request to the account it is made for (see AccountBoundRequest); a removal also
// names that account to Core (expectedAccount), which refuses it for another account.
export const listEntityFavorites = async (
  kind: EntityFavoriteKind,
  bound?: AccountBoundRequest
): Promise<EntityFavorite[]> => {
  const request = (options: ReturnType<typeof accountBoundOptions>) =>
    sdkListEntityFavorites({ path: { kind }, ...options, throwOnError: true });
  return (await (bound ? readBound(bound, request) : call(() => request({})))).items;
};

export const putEntityFavorite = (
  kind: EntityFavoriteKind,
  entityId: string,
  body: EntityFavoriteInput,
  bound?: AccountBoundRequest,
  account = bound?.account ?? captureAccount()
): Promise<void> =>
  call(() =>
    withClearGeneration(
      entityCategory(kind),
      (query) =>
        sdkPutEntityFavorite({
          path: { kind, entityId },
          query,
          body,
          ...accountBoundOptions(bound),
          throwOnError: true,
        }),
      bound,
      account
    )
  ).then(() => undefined);

export const deleteEntityFavorite = (
  kind: EntityFavoriteKind,
  entityId: string,
  bound?: AccountBoundRequest,
  account = bound?.account ?? captureAccount()
): Promise<void> =>
  call(() =>
    withClearGeneration(
      entityCategory(kind),
      (query) =>
        sdkDeleteEntityFavorite({
          path: { kind, entityId },
          query,
          ...accountBoundOptions(bound),
          throwOnError: true,
        }),
      bound,
      account
    )
  ).then(() => undefined);

export const clearEntityFavorites = (
  kind: EntityFavoriteKind,
  bound?: AccountBoundRequest
): Promise<void> =>
  call(() =>
    sdkClearEntityFavorites({
      path: { kind },
      query: removalQuery(bound),
      ...accountBoundOptions(bound),
      throwOnError: true,
    })
  ).then(() => undefined);

/** Resolves null when the caller has no document stored. */
export const getUserSettings = (
  document: UserSettingsDocument,
  signal: AbortSignal | undefined,
  expectedAccount: string
): Promise<UserSettings | null> =>
  nullWhenNotFound(
    call(() => {
      // The account's signal is checked after every await, immediately before the request.
      signal?.throwIfAborted();
      return sdkGetUserSettings({
        path: { document },
        query: { expectedAccount },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      });
    })
  );

export const putUserSettings = (
  document: UserSettingsDocument,
  value: Record<string, unknown>,
  signal: AbortSignal | undefined,
  expectedAccount: string,
  account = captureAccount()
): Promise<void> =>
  call(() =>
    withClearGeneration(
      'settings',
      ({ clearGeneration }) => {
        signal?.throwIfAborted();
        return sdkPutUserSettings({
          path: { document },
          query: { clearGeneration },
          body: { value, expectedAccount },
          signal: compatibleVelvetSignal(signal),
          throwOnError: true,
        });
      },
      undefined,
      account,
      false
    )
  ).then(() => undefined);

export const deleteUserSettings = (
  document: UserSettingsDocument,
  expectedAccount: string,
  account = captureAccount()
): Promise<void> =>
  call(() =>
    withClearGeneration(
      'settings',
      ({ clearGeneration }) =>
        sdkDeleteUserSettings({
          path: { document },
          query: { expectedAccount, clearGeneration },
          throwOnError: true,
        }),
      undefined,
      account,
      false
    )
  ).then(() => undefined);

export const listPlaylists = async (bound: AccountBoundRequest): Promise<PlaylistSummary[]> =>
  (await readBound(bound, (options) => sdkListPlaylists({ ...options, throwOnError: true }))).items;

/** Resolves null when the caller has no playlist with this ID. */
export const getPlaylist = (
  playlistId: string,
  bound: AccountBoundRequest
): Promise<Playlist | null> =>
  nullWhenNotFound(
    readBound(bound, (options) =>
      sdkGetPlaylist({ path: { playlistId }, ...options, throwOnError: true })
    )
  );

export const putPlaylist = (
  playlistId: string,
  body: PlaylistInput,
  account = captureAccount()
): Promise<Playlist> =>
  call(() =>
    writeForAccount('playlists', account, (query, options) =>
      sdkPutPlaylist({ path: { playlistId }, query, body, ...options, throwOnError: true })
    )
  );

export const deletePlaylist = (playlistId: string, account = captureAccount()): Promise<void> =>
  call(() =>
    writeForAccount('playlists', account, (query, options) =>
      sdkDeletePlaylist({ path: { playlistId }, query, ...options, throwOnError: true })
    )
  ).then(() => undefined);

export const listViewingHistory = async (
  bound: AccountBoundRequest
): Promise<ViewingHistoryEntry[]> =>
  (
    await readBound(bound, (options) =>
      sdkListViewingHistory({ query: { includeUnavailable: true }, ...options, throwOnError: true })
    )
  ).items;

export const recordViewingHistory = async (
  sceneId: string,
  body: ViewingHistoryInput,
  account = captureAccount(),
  keepalive = false
): Promise<void> => {
  const status = keepalive
    ? queryClient.getQueryData<UserDataCapabilities | null>(queryKeys.userDataStatus())
    : body.activeWatchSeconds !== undefined
      ? await capability.readUserDataStatus()
      : null;
  // Optional measured watching must never downgrade the account's established data home.
  const legacy = { ...body };
  delete legacy.activeWatchSeconds;
  const compatible = status?.measuredHistoryAvailable === true ? body : legacy;
  await withUserData(
    () =>
      writeForAccount(
        'history',
        account,
        (query, options) =>
          callSdk(() =>
            sdkRecordViewingHistory({
              path: { sceneId },
              query,
              body: compatible,
              ...options,
              keepalive,
              throwOnError: true,
            })
          ),
        keepalive
      ),
    keepalive
  );
};

/** Whether the account has the scene marked as watched, also long after its history entry is gone. */
export const isSceneWatched = async (
  sceneId: string,
  bound: AccountBoundRequest
): Promise<boolean> =>
  (
    await readBound(bound, (options) =>
      sdkGetSceneWatched({ path: { sceneId }, ...options, throwOnError: true })
    )
  ).watched;

/** Takes a scene out of the history and marks it as unwatched (home-rails.v13). */
export const removeViewingHistoryEntry = (sceneId: string, account: AccountToken): Promise<void> =>
  call(() =>
    writeForAccount('history', account, (query, options) =>
      sdkRemoveViewingHistoryEntry({ path: { sceneId }, query, ...options, throwOnError: true })
    )
  ).then(() => undefined);

// `bound` binds a destructive request to the account it is made for (see AccountBoundRequest).
export const clearViewingHistory = (bound?: AccountBoundRequest): Promise<void> =>
  call(() =>
    sdkClearViewingHistory({
      query: removalQuery(bound),
      ...accountBoundOptions(bound),
      throwOnError: true,
    })
  ).then(() => undefined);

/** Erases every record the user-data plugin holds for the caller, rails and resume included, or,
 * with `categories`, only those categories' records. Either bumps the clear generations of what
 * it clears, which the answer's header reports (learned by sdkTransport's observer). A clear sends
 * no generation. */
export const eraseUserData = (
  bound?: AccountBoundRequest,
  categories?: readonly AccountSyncCategory[]
): Promise<void> =>
  call(() =>
    sdkEraseUserData({
      query: { ...removalQuery(bound), ...(categories ? { categories: [...categories] } : {}) },
      ...accountBoundOptions(bound),
      throwOnError: true,
    })
  ).then(() => undefined);
