// This module is the only owner of viewing history: playback records views through it, and
// recommendations and history views read through it. History lives in Velvet Core for a
// signed-in account whose Core holds user data (see userDataHome), held here as a per-page
// snapshot so readers stay synchronous; otherwise it is Browser-Stored Data in the account's
// own bucket (signed-out use has one bucket).
import {
  clearViewingHistory as clearCoreViewingHistory,
  listViewingHistory,
  recordViewingHistory,
  type ViewingHistoryEntry,
  type ViewingHistoryInput,
} from '../../platform/velvet/accountCollectionsSdk';
import {
  ensureBucketCurrent,
  knownSubjectDigest,
  resolveAccountBucket,
  sendForAccount,
  type AccountBucket,
} from './accountBuckets';
import {
  AccountChangedError,
  accountCurrent,
  captureAccount,
  subscribeAccountEpoch,
  type AccountToken,
} from './accountSync';
import { accountCollections } from './localCollections';
import {
  LOCAL_USER_DATA_COLLECTION_KEYS,
  viewingHistoryCollection,
  type LocalViewingHistoryRecord,
  type ViewingHistoryEntityRef,
} from './localUserDataCollections';
import {
  accountBoundRequest,
  beginClearing,
  clearGenerationsLearned,
  isUserDataCleared,
  USER_DATA_CLEARED_EVENT,
  type ClearedCategoriesDetail,
} from './clearGenerations';
import { getSessionMode, SESSION_MODES } from './sessionMode';
import { inUserDataHome, lastUserDataHomeFor } from './userDataHome';

/** A viewed scene as the recommendation engine and history views consume it. */
export interface ViewingHistory {
  id: string;
  title: string;
  studio?: ViewingHistoryEntityRef;
  performers?: ViewingHistoryEntityRef[];
  tags?: ViewingHistoryEntityRef[];
  /** Core supplied a redacted entry for a missing catalog scene. */
  unavailable?: boolean;
  viewedAt: number; // epoch milliseconds
  activeWatchSeconds?: number; // Measured watching; absence means unknown.
  watchDuration?: number; // Furthest playback position (legacy).
  totalDuration?: number; // total scene duration in seconds
  rewatched?: boolean;
  /** Times this scene was played; absent on entries built outside this module. */
  playCount?: number;
  paths?: { screenshot: string; preview?: string | null; stream?: string | null };
  files?: Array<{ duration: number }>;
}

/** Scene facts known at the time of viewing. Omitted fields keep previously stored values. */
export interface ViewedSceneDetails {
  title?: string;
  studio?: ViewingHistoryEntityRef;
  performers?: ViewingHistoryEntityRef[];
  tags?: ViewingHistoryEntityRef[];
  thumbnailUrl?: string;
}

export interface ViewedSceneInput {
  sceneId: string;
  activeWatchSeconds?: number;
  watchSessionId?: string;
  positionSeconds: number;
  durationSeconds?: number;
  details?: ViewedSceneDetails;
}

export const VIEWING_HISTORY_LIMIT = 50;
export const VIEWING_HISTORY_UPDATED_EVENT = 'viewingHistoryUpdated';
/** Pre-collection storage key; entries found here are migrated once and the key is removed. */
export const LEGACY_VIEWING_HISTORY_STORAGE_KEY = 'viewingHistory';

const historyBuckets = accountCollections(viewingHistoryCollection, {
  id: 'user-owned-viewing-history',
  storageKey: LOCAL_USER_DATA_COLLECTION_KEYS.viewingHistory,
  getKey: (item) => item.id,
});

// History publishes its own account and resolved source together. Pending work and snapshots
// retire with that session, even if the last resolved browser bucket still names it.
type HistoryRecord = LocalViewingHistoryRecord & { unavailable?: boolean };
type HistorySnapshot = AccountBucket & { records: HistoryRecord[] | null };
type HistoryWork = { token: AccountToken; promise: Promise<void> };
let historySnapshot: HistorySnapshot | null = null;
let hydration: HistoryWork | null = null;
let writes: HistoryWork | null = null;
let clearVersion = 0;
let clearing: Promise<unknown> | undefined;
let changedAt = 0;

/** When a view, a clear or a later read last changed the history shown here; its first read does not. */
export const viewingHistoryChangedAt = (): number => changedAt;

/** Resolves once the views and clears made here so far have reached their store, or failed to. */
export const viewingHistorySettled = (): Promise<unknown> =>
  Promise.allSettled([writes?.promise, clearing]);

const currentHistorySnapshot = (): HistorySnapshot | null => {
  if (!historySnapshot || !accountCurrent(historySnapshot.token)) return null;
  const home = lastUserDataHomeFor(historySnapshot.digest, 'history');
  return home === (historySnapshot.records ? 'browser' : 'core') ? null : historySnapshot;
};

export const viewingHistoryStoredOnCore = (): boolean => currentHistorySnapshot()?.records != null;

const signedOut = (token: AccountToken): boolean => token.settled && token.subject === null;

const currentBrowserHistory = () => {
  const token = captureAccount();
  const digest = token.subject ? knownSubjectDigest(token.subject) : null;
  return digest || signedOut(token) ? historyBuckets.forAccount(digest) : null;
};

// Stored records keep epoch seconds; legacy entries used ms.
const toSeconds = (timestamp: number): number => (timestamp >= 1e12 ? timestamp / 1000 : timestamp);
const toMilliseconds = (timestamp: number): number =>
  timestamp < 1e12 ? timestamp * 1000 : timestamp;

const isGhostSession = (): boolean => getSessionMode() === SESSION_MODES.GHOST;

const notifyViewingHistoryChanged = (changed = true): void => {
  if (changed) changedAt = Date.now();
  try {
    window.dispatchEvent(new Event(VIEWING_HISTORY_UPDATED_EVENT));
  } catch (error) {
    console.warn('Failed to dispatch viewingHistoryUpdated event:', error);
  }
};

const isEntityRef = (value: unknown): value is ViewingHistoryEntityRef =>
  typeof value === 'object' &&
  value !== null &&
  typeof (value as ViewingHistoryEntityRef).id === 'string' &&
  typeof (value as ViewingHistoryEntityRef).name === 'string';

const entityRefs = (value: unknown): ViewingHistoryEntityRef[] | undefined =>
  Array.isArray(value) ? value.filter(isEntityRef) : undefined;

const finiteNumber = (value: unknown): number | undefined =>
  typeof value === 'number' && Number.isFinite(value) ? value : undefined;

const storedRecords = (): HistoryRecord[] => {
  const snapshot = currentHistorySnapshot();
  if (snapshot) return snapshot.records ?? historyBuckets.forAccount(snapshot.digest).toArray;
  const token = captureAccount();
  if (signedOut(token)) return historyBuckets.forAccount(null).toArray;
  if (token.subject) void hydrateViewingHistory();
  return [];
};

const trimToLimit = (collection: ReturnType<typeof historyBuckets.forAccount>): void => {
  const records = [...collection.toArray].sort((a, b) => a.viewedAt - b.viewedAt);
  const excess = records.length - VIEWING_HISTORY_LIMIT;
  if (excess > 0) {
    collection.delete(records.slice(0, excess).map((record) => record.id));
  }
};

// Only signed-out use migrates the pre-collection history key.
const migrateLegacyViewingHistory = (): void => {
  const collection = historyBuckets.forAccount(null);
  let stored: string | null;
  try {
    stored = localStorage.getItem(LEGACY_VIEWING_HISTORY_STORAGE_KEY);
  } catch {
    return;
  }
  if (!stored) return;

  let legacy: unknown = [];
  try {
    legacy = JSON.parse(stored);
  } catch {
    console.warn('Legacy viewing history could not be read and was discarded.');
  }

  try {
    for (const value of Array.isArray(legacy) ? legacy : []) {
      if (typeof value !== 'object' || value === null) continue;
      const item = value as Record<string, unknown>;
      const viewedAt = finiteNumber(item.viewedAt);
      if (typeof item.id !== 'string' || !item.id || viewedAt === undefined) continue;
      if (collection.toArray.some((record) => record.sceneId === item.id)) continue;

      const paths = item.paths as { screenshot?: unknown } | undefined;
      const files = Array.isArray(item.files) ? (item.files as Array<{ duration?: unknown }>) : [];
      collection.insert({
        id: item.id,
        sceneId: item.id,
        viewedAt: toSeconds(viewedAt),
        title: typeof item.title === 'string' ? item.title : undefined,
        studio: isEntityRef(item.studio) ? item.studio : undefined,
        performers: entityRefs(item.performers),
        tags: entityRefs(item.tags),
        watchDuration: finiteNumber(item.watchDuration),
        duration: finiteNumber(item.totalDuration) ?? finiteNumber(files[0]?.duration),
        thumbnailUrl: typeof paths?.screenshot === 'string' ? paths.screenshot : undefined,
        playCount: item.rewatched === true ? 2 : 1,
      });
    }
    trimToLimit(collection);
    localStorage.removeItem(LEGACY_VIEWING_HISTORY_STORAGE_KEY);
  } catch (error) {
    console.warn('Legacy viewing history could not be migrated:', error);
  }
};

const prepare = (): void => {
  if (!signedOut(captureAccount())) return;
  void historyBuckets.forAccount(null).preload();
  migrateLegacyViewingHistory();
};

const toViewingHistory = (record: HistoryRecord): ViewingHistory => ({
  id: record.sceneId,
  title: record.title ?? '',
  unavailable: record.unavailable,
  studio: record.studio,
  performers: record.performers,
  tags: record.tags,
  viewedAt: toMilliseconds(record.viewedAt),
  watchDuration: record.watchDuration,
  activeWatchSeconds: record.activeWatchSeconds,
  totalDuration: record.duration,
  rewatched: (record.playCount ?? 1) > 1,
  playCount: record.playCount ?? 1,
  paths: record.thumbnailUrl ? { screenshot: record.thumbnailUrl } : undefined,
  files: record.duration ? [{ duration: record.duration }] : undefined,
});

/** All stored history, oldest first, one entry per scene, regardless of session mode. */
export const exportViewingHistory = (includeUnavailable = false): ViewingHistory[] => {
  prepare();
  // Older builds stored one row per play; fold them into one entry per scene.
  const byScene = new Map<string, { latest: HistoryRecord; playCount: number }>();
  for (const record of storedRecords()) {
    if (record.unavailable && !includeUnavailable) continue;
    const plays = record.playCount ?? 1;
    const group = byScene.get(record.sceneId);
    if (!group) {
      byScene.set(record.sceneId, { latest: record, playCount: plays });
      continue;
    }
    group.playCount += plays;
    if (record.viewedAt >= group.latest.viewedAt) group.latest = record;
  }
  const ordered = [...byScene.values()]
    .map(({ latest, playCount }) => ({ ...latest, playCount }))
    .sort((a, b) => a.viewedAt - b.viewedAt);
  // Core already enforces its own retention limit. The browser limit is for local storage.
  return (viewingHistoryStoredOnCore() ? ordered : ordered.slice(-VIEWING_HISTORY_LIMIT)).map(
    toViewingHistory
  );
};

/** History visible to recommendations and history views. Ghost sessions expose none. */
export const readViewingHistory = (includeUnavailable = false): ViewingHistory[] =>
  isGhostSession() ? [] : exportViewingHistory(includeUnavailable);

export const getViewingHistoryPlayCount = (sceneId: string): number => {
  prepare();
  return storedRecords().reduce(
    (count, record) => count + (record.sceneId === sceneId ? (record.playCount ?? 1) : 0),
    0
  );
};

const fromCoreEntry = (entry: ViewingHistoryEntry): HistoryRecord => ({
  id: entry.sceneId,
  sceneId: entry.sceneId,
  viewedAt: Date.parse(entry.viewedAt) / 1000,
  title: entry.title,
  unavailable: entry.unavailable,
  studio: entry.studio,
  performers: entry.performers,
  tags: entry.tags,
  thumbnailUrl: entry.thumbnailUrl,
  watchDuration: entry.watchedSeconds,
  activeWatchSeconds: entry.activeWatchSeconds,
  duration: entry.durationSeconds,
  playCount: entry.playCount,
});

const coreInput = (
  record: LocalViewingHistoryRecord,
  plays: number,
  viewedAt?: string,
  // A play that was not measured says nothing about the time; this page's copy of it may be out of date.
  measured = true
): ViewingHistoryInput => ({
  plays,
  watchedSeconds: Math.max(0, record.watchDuration ?? 0),
  ...(measured && record.activeWatchSeconds !== undefined
    ? { activeWatchSeconds: record.activeWatchSeconds }
    : {}),
  ...(viewedAt ? { viewedAt } : {}),
  ...(record.duration !== undefined ? { durationSeconds: Math.max(0, record.duration) } : {}),
  ...(record.title ? { title: record.title.slice(0, 300) } : {}),
  ...(record.thumbnailUrl && record.thumbnailUrl.length <= 1024
    ? { thumbnailUrl: record.thumbnailUrl }
    : {}),
  ...(record.studio ? { studio: record.studio } : {}),
  ...(record.performers ? { performers: record.performers.slice(0, 20) } : {}),
  ...(record.tags ? { tags: record.tags.slice(0, 30) } : {}),
});

const writeBrowserRecord = (
  collection: ReturnType<typeof historyBuckets.forAccount>,
  next: LocalViewingHistoryRecord,
  duplicates: LocalViewingHistoryRecord[]
): void => {
  if (duplicates.length > 0) collection.delete(duplicates.map((record) => record.id));
  if (collection.has(next.id)) {
    collection.update(next.id, (draft) => Object.assign(draft, next));
  } else {
    collection.insert(next);
  }
  trimToLimit(collection);
};

// A player reports all it has played so far. Only what is new since its last report is added to the entry: whatever
// empties or replaces the history meanwhile, or keeps a report out of it (a private session, another account), takes
// the time before it along. A time counted twice could mark a scene as watched for good.
//
// This page's copy of the history does not notice a scene that is unmarked in another tab or on another device. A play
// that starts on an older copy, or goes on after a pause, sends only its own new time until its next save has read the
// history again. Core keeps the higher value, so nothing is lost meanwhile.
interface Player {
  /** All it has reported. Infinity: the history was cleared since. */
  played: number;
  /** Its own new time, while the entry on this page may be out of date. */
  own?: number;
  sentAt: number;
  failed?: boolean;
}
const SURE_MS = 60_000;
let readAt = -Infinity;
const players = new Map<string, Player>();

/** What a player has played since its last report; undefined if it does not measure. null: nothing, and the last save is
 * long ago. Leaving, seeking or changing the speed then sends nothing: it could only bring back an entry that
 * was taken out meanwhile. A save that failed is still to be sent. */
const takeNewTime = ({ watchSessionId, activeWatchSeconds }: ViewedSceneInput) => {
  if (!watchSessionId || !Number.isFinite(activeWatchSeconds) || activeWatchSeconds! < 0)
    return undefined;
  const known = players.get(watchSessionId);
  const player = known ?? { played: 0, sentAt: -Infinity };
  const old =
    currentHistorySnapshot()?.records && Date.now() - Math.max(readAt, player.sentAt) > SURE_MS;
  if (old) player.own = 0;
  const newTime = Math.max(0, activeWatchSeconds! - player.played);
  player.played =
    player.played === Infinity ? activeWatchSeconds! : Math.max(player.played, activeWatchSeconds!);
  // The player used longest ago makes room.
  players.delete(watchSessionId);
  if (players.size >= 100) players.delete(players.keys().next().value!);
  players.set(watchSessionId, player);
  return old && known && !newTime && !player.failed ? null : newTime;
};

/** The history is cleared: what waits is dropped. A player that is open counts from its next report on, because it has not
 * said yet how much it played before the clear. */
const startOver = (): void => {
  clearVersion++;
  hydration = null;
  for (const player of players.values()) player.played = Infinity;
};

const buildView = (
  input: ViewedSceneInput,
  newTime: number | undefined,
  countsAsPlay: boolean,
  records: HistoryRecord[],
  viewedAt: number
) => {
  const existing = records
    .filter((record) => record.sceneId === input.sceneId)
    .sort((a, b) => b.viewedAt - a.viewedAt);
  const [primary, ...duplicates] = existing;
  const plays = countsAsPlay || existing.length === 0 ? 1 : 0;
  const playCount = existing.reduce((count, record) => count + (record.playCount ?? 1), 0) + plays;
  const details = input.details ?? {};
  const player = players.get(input.watchSessionId!);
  const own = player?.own;
  if (player) player.sentAt = Date.now();
  const activeWatchSeconds =
    newTime === undefined
      ? primary?.activeWatchSeconds
      : Math.min(1_000_000, (own ?? primary?.activeWatchSeconds ?? 0) + newTime);
  if (own !== undefined && newTime !== undefined) player!.own = own + newTime;
  const next: LocalViewingHistoryRecord = {
    id: primary?.id ?? input.sceneId,
    sceneId: input.sceneId,
    viewedAt,
    title: details.title ?? primary?.title,
    studio: details.studio ?? primary?.studio,
    performers: details.performers ?? primary?.performers,
    tags: details.tags ?? primary?.tags,
    thumbnailUrl: details.thumbnailUrl ?? primary?.thumbnailUrl,
    watchDuration: Math.max(input.positionSeconds, primary?.watchDuration ?? 0),
    activeWatchSeconds,
    duration: input.durationSeconds ?? primary?.duration,
    playCount,
  };

  return { next, duplicates, plays };
};

const loadCoreRecords = async (token: AccountToken): Promise<HistoryRecord[]> => {
  const asked = Date.now();
  const records = (await listViewingHistory(accountBoundRequest(token))).map(fromCoreEntry);
  readAt = asked;
  return records;
};

/** Reads the history again for a play that has sent only its own time so far, and adds the time from before it. */
const readForPlay = async (player: Player, sceneId: string, token: AccountToken) => {
  const records = await loadCoreRecords(token);
  const own = player.own ?? 0;
  player.own = undefined;
  return records.map((record) => {
    if (record.sceneId !== sceneId) return record;
    // No more than this play has sent: then it may be this play's own time, and is not added to it.
    const earlier = record.activeWatchSeconds ?? 0;
    return { ...record, activeWatchSeconds: (earlier > own ? earlier : 0) + own };
  });
};

const writeViewedScene = (
  input: ViewedSceneInput,
  countsAsPlay: boolean,
  token: AccountToken,
  newTime: number | undefined
): boolean => {
  if (isGhostSession()) return false;
  if (!accountCurrent(token) || (!token.subject && !signedOut(token))) {
    console.debug('Viewing history write dropped because the account changed.');
    return false;
  }
  const viewedAt = Date.now() / 1000;
  if (signedOut(token)) {
    const collection = historyBuckets.forAccount(null);
    void collection.preload();
    migrateLegacyViewingHistory();
    const { next, duplicates } = buildView(
      input,
      newTime,
      countsAsPlay,
      collection.toArray,
      viewedAt
    );
    writeBrowserRecord(collection, next, duplicates);
    notifyViewingHistoryChanged();
    return true;
  }

  const previousWrite = writes && accountCurrent(writes.token) ? writes.promise : null;
  const pendingRead = hydration && accountCurrent(hydration.token) ? hydration.promise : null;
  const version = clearVersion;
  let applied: { previous: HistorySnapshot | null; next: HistorySnapshot } | undefined;
  const applyCoreView = (digest: string, records: HistoryRecord[]) => {
    const view = buildView(input, newTime, countsAsPlay, records, viewedAt);
    applied = {
      previous: historySnapshot,
      next: {
        token,
        digest,
        records: [view.next, ...records.filter((row) => row.sceneId !== input.sceneId)],
      },
    };
    historySnapshot = applied.next;
    notifyViewingHistoryChanged();
    return view;
  };
  const snapshot = currentHistorySnapshot();
  // The first write on an idle Core snapshot is visible immediately. A write that starts
  // during hydration waits for its base so the read cannot hide it or inflate its play count.
  // So does one that reads the history again: never a play's first, which must not add a request.
  const player = players.get(input.watchSessionId!);
  const readsAgain = !countsAsPlay && player?.own !== undefined && newTime;
  const optimistic =
    !previousWrite && !pendingRead && !readsAgain && snapshot?.digest && snapshot.records
      ? applyCoreView(snapshot.digest, snapshot.records)
      : null;

  const promise = (async () => {
    await previousWrite;
    await pendingRead;
    if (version !== clearVersion) return;
    await inUserDataHome(
      async ({ account }) => {
        if (account === null) throw new AccountChangedError();
        const current = currentHistorySnapshot();
        let records = current?.records;
        if (!records) {
          // A resolved home change retires the browser view while Core is rehydrated.
          historySnapshot = null;
          notifyViewingHistoryChanged();
          records = await loadCoreRecords(token);
        }
        if (readsAgain && player.own !== undefined)
          // Without an answer the play goes on with its own time, and its next save asks again.
          records = await readForPlay(player, input.sceneId, token).catch(() => records!);
        if (!accountCurrent(token)) throw new AccountChangedError();
        if (version !== clearVersion) return;
        const { next, plays } = optimistic ?? applyCoreView(account, records);
        await recordViewingHistory(
          input.sceneId,
          coreInput(next, plays, undefined, newTime !== undefined),
          token
        );
        if (player) player.failed = false;
      },
      async ({ account }) => {
        const collection = historyBuckets.forAccount(account);
        await collection.preload();
        if (!accountCurrent(token)) throw new AccountChangedError();
        if (version !== clearVersion) return;
        const { next, duplicates } = buildView(
          input,
          newTime,
          countsAsPlay,
          collection.toArray,
          viewedAt
        );
        writeBrowserRecord(collection, next, duplicates);
        historySnapshot = { token, digest: account, records: null };
        notifyViewingHistoryChanged();
      },
      { account: token, collection: 'history' }
    );
  })()
    .catch((error: unknown) => {
      if (!accountCurrent(token) || error instanceof AccountChangedError) {
        if (applied && historySnapshot === applied.next) {
          historySnapshot = applied.previous;
          notifyViewingHistoryChanged();
        }
        console.debug('Viewing history write dropped because the account changed.');
      } else {
        // Refused because the history was cleared: there is nothing left to send.
        if (player) player.failed = !isUserDataCleared(error);
        console.warn('Viewing history could not be saved through Velvet Core.');
      }
    })
    .finally(() => {
      if (writes?.promise === promise) writes = null;
    });
  writes = { token, promise };
  return true;
};

// A scene that is unmarked while it is open in a player is held: that player's saves would only mark it
// again, and so would the mini player that carries it on after the page is left. A play that starts
// later marks it on purpose, and so does any play of a scene that was not being saved just before.
export const CARRIED_ON_MS = 30_000;
export const savedAt = new Map<string, number>();
export const heldAt = new Map<string, number>();
subscribeAccountEpoch(() => {
  savedAt.clear();
  heldAt.clear();
});
const isHeld = (sceneId: string, within = Infinity): boolean => {
  const last = heldAt.get(sceneId);
  const held = last !== undefined && Date.now() - last <= within;
  if (held) heldAt.set(sceneId, Date.now());
  else heldAt.delete(sceneId);
  return held;
};
const saved = (sceneId: string, accepted: boolean): boolean => {
  if (accepted) savedAt.set(sceneId, Date.now());
  return accepted;
};

/** Counts a play for the account that started the view. Ghost sessions keep no history. */
export const recordSceneView = (input: ViewedSceneInput, account = captureAccount()): boolean => {
  const newTime = takeNewTime(input) ?? undefined;
  if (isHeld(input.sceneId, CARRIED_ON_MS)) return false;
  return saved(input.sceneId, writeViewedScene(input, true, account, newTime));
};

/** Record watch progress, creating its history entry if playback start was missed. */
export const recordSceneWatchProgress = (
  input: ViewedSceneInput,
  account = captureAccount()
): boolean => {
  const newTime = takeNewTime(input);
  return (
    newTime !== null &&
    !isHeld(input.sceneId) &&
    saved(input.sceneId, writeViewedScene(input, false, account, newTime))
  );
};

/** Final progress for an already-recorded view can leave with the document. */
export function flushSceneWatchProgress(input: ViewedSceneInput, token: AccountToken): boolean {
  if (isGhostSession() || !accountCurrent(token)) return false;
  if (signedOut(token)) return recordSceneWatchProgress(input, token);

  const snapshot = currentHistorySnapshot();
  const last = snapshot?.records?.find((record) => record.sceneId === input.sceneId);
  if (!snapshot?.records || !last) return false;

  const newTime = takeNewTime(input);
  if (newTime === null) return false;
  const player = players.get(input.watchSessionId!);
  if (player) player.failed = false;
  const { next } = buildView(input, newTime, false, snapshot.records, Date.now() / 1000);
  // Paused since the last save: the scene was last watched then, not now.
  const paused = newTime !== undefined && newTime < 1;
  if (paused) next.viewedAt = last.viewedAt;
  const viewedAt = paused ? new Date(last.viewedAt * 1000).toISOString() : undefined;
  historySnapshot = {
    ...snapshot,
    records: [next, ...snapshot.records.filter((record) => record.sceneId !== input.sceneId)],
  };
  savedAt.set(input.sceneId, Date.now());
  notifyViewingHistoryChanged();
  void recordViewingHistory(
    input.sceneId,
    coreInput(next, 0, viewedAt, newTime !== undefined),
    token,
    true
  ).catch(() => {
    // The document may already be gone. An unconfirmed save must not replace the known snapshot.
    if (historySnapshot?.records?.[0] === next) {
      historySnapshot = snapshot;
      // Its time is still to be saved.
      if (player) {
        player.failed = true;
        player.played -= newTime ?? 0;
        if (player.own) player.own -= newTime ?? 0;
      }
      notifyViewingHistoryChanged();
    }
  });
  return true;
}

/** Drops a scene from this page's copy of the history, once Core has taken it out. */
export const dropFromHistory = (sceneId: string): void => {
  const snapshot = currentHistorySnapshot();
  if (snapshot?.records)
    historySnapshot = {
      ...snapshot,
      records: snapshot.records.filter((record) => record.sceneId !== sceneId),
    };
  notifyViewingHistoryChanged();
};

/** Clears only this browser's copy of the current account's history. */
export const clearBrowserViewingHistory = (): void => {
  const collection = currentBrowserHistory();
  if (!collection) return;
  void collection.preload();
  const ids = collection.toArray.map((record) => record.id);
  if (ids.length > 0) collection.delete(ids);
  notifyViewingHistoryChanged();
};

/** Clears only this browser's copy of one account's history: the bucket named by `digest`
 * (null: signed-out use), never the bucket of whichever account the latest resolution found. */
export const clearBrowserViewingHistoryOf = async (digest: string | null): Promise<void> => {
  const collection = historyBuckets.forAccount(digest);
  await collection.preload();
  const ids = collection.toArray.map((record) => record.id);
  if (ids.length > 0) collection.delete(ids);
  notifyViewingHistoryChanged();
};

/**
 * Clears one account's history (signed-out use is an account of its own): this browser's bucket
 * of that account and this page's copy of its Core history, then for a signed-in account its Core
 * history, sent only while the session names that account and it is current here
 * (sendForAccount). Its history writes are held back meanwhile, and the generation Core's answer
 * reports is adopted before they are let go. With `core: false` (a clear of all user data, which
 * already erased Core) no Core request is sent. Nothing here asks who is signed in now; an
 * account change stops it with AccountChangedError.
 */
export const clearViewingHistoryOf = async (
  bucket: AccountBucket,
  options: { core?: boolean } = {}
): Promise<void> => {
  ensureBucketCurrent(bucket);
  const end =
    bucket.digest !== null && options.core !== false
      ? beginClearing(bucket.token, ['history'])
      : null;
  try {
    await (clearing = clearViewingHistoryHeld(bucket, end !== null));
  } finally {
    end?.();
  }
};

const clearViewingHistoryHeld = async (bucket: AccountBucket, core: boolean): Promise<void> => {
  startOver();
  if (bucket.digest !== null && viewingHistoryStoredOnCore())
    historySnapshot = { ...bucket, records: [] };
  if (bucket.digest === null) {
    // Only signed-out use migrates the pre-collection key, so it is that account's.
    try {
      localStorage.removeItem(LEGACY_VIEWING_HISTORY_STORAGE_KEY);
      sessionStorage.removeItem(LEGACY_VIEWING_HISTORY_STORAGE_KEY);
    } catch {
      // Storage may be unavailable; the collection is cleared below.
    }
  }
  await clearBrowserViewingHistoryOf(bucket.digest);
  if (bucket.digest === null || !core) return;
  await sendForAccount(bucket, (bound) =>
    inUserDataHome(
      async (scope) => {
        if (scope.account !== bucket.digest) throw new AccountChangedError();
        await clearCoreViewingHistory(bound);
      },
      () => undefined,
      { signal: bound.signal, collection: 'history' }
    )
  );
  await clearGenerationsLearned();
};

// A clear of history learned from another device (or a refused history write): this page's copy
// of the account's Core history is dropped, and the history is read again. The browser bucket, which
// holds device-only history, is kept.
if (typeof window !== 'undefined')
  window.addEventListener(USER_DATA_CLEARED_EVENT, (event) => {
    const detail = (event as CustomEvent<ClearedCategoriesDetail>).detail;
    if (!detail?.categories.includes('history')) return;
    const snapshot = currentHistorySnapshot();
    if (snapshot?.digest === detail.account && snapshot.records) {
      startOver();
      historySnapshot = { ...snapshot, records: [] };
      void hydrateViewingHistory();
    }
    notifyViewingHistoryChanged();
  });

/**
 * Clears the current account's history, in Core or in this browser.
 * Its Core request is bound to the account signed in when it was called: it is sent only when
 * the session still names that account's bucket and the account is still current here, and it
 * names that account to Core, which refuses it for another one.
 */
export const clearViewingHistory = (): void => {
  startOver();
  const snapshot = currentHistorySnapshot();
  if (snapshot?.records) {
    const { digest: account, token } = snapshot;
    historySnapshot = { ...snapshot, records: [] };
    clearing = inUserDataHome(
      (scope) => {
        if (scope.account !== account || !accountCurrent(token)) throw new AccountChangedError();
        return clearCoreViewingHistory(accountBoundRequest(token));
      },
      () => undefined,
      { account: token, collection: 'history' }
    ).catch(() => console.warn('Viewing history could not be cleared through Velvet Core.'));
  }
  if (signedOut(captureAccount())) {
    try {
      localStorage.removeItem(LEGACY_VIEWING_HISTORY_STORAGE_KEY);
      sessionStorage.removeItem(LEGACY_VIEWING_HISTORY_STORAGE_KEY);
    } catch {
      // Storage may be unavailable.
    }
  }
  clearBrowserViewingHistory();
};

/**
 * Reads the account's history from Velvet Core when Core holds it, so synchronous readers see
 * it, and notifies them. Without Core it only resolves the account's bucket.
 */
export function hydrateViewingHistory(): Promise<void> {
  if (hydration && accountCurrent(hydration.token)) return hydration.promise;
  const token = captureAccount();
  if (!token.subject) return Promise.resolve();
  const pendingWrite = writes && accountCurrent(writes.token) ? writes.promise : null;
  const promise = Promise.resolve(pendingWrite)
    .then(() =>
      inUserDataHome<HistorySnapshot>(
        async ({ account: digest }) => ({
          token,
          digest,
          records: await loadCoreRecords(token),
        }),
        async ({ account: digest }) => {
          await historyBuckets.forAccount(digest).preload();
          return { token, digest, records: null };
        },
        { account: token, collection: 'history', pinnedRead: true }
      )
    )
    .then((snapshot) => {
      if (hydration?.promise !== promise) return;
      ensureBucketCurrent(snapshot);
      const known = currentHistorySnapshot() !== null;
      historySnapshot = snapshot;
      notifyViewingHistoryChanged(known);
    })
    .catch((error: unknown) => {
      if (accountCurrent(token) && !(error instanceof AccountChangedError))
        console.warn('Viewing history could not be read.');
    })
    .finally(() => {
      if (hydration?.promise === promise) hydration = null;
    });
  hydration = { token, promise };
  return promise;
}

/**
 * Moves the history this browser kept for the signed-in account (while Velvet Core held no
 * user data for it) into Core once Core holds it, keeping each entry's time and plays.
 * Core adds the plays it is sent, so each entry leaves the browser as soon as Core has counted
 * it: a move interrupted part-way leaves only the entries Core never received, and a retry
 * sends just those. Returns true when anything moved.
 */
export const moveBrowserHistoryToCore = async (): Promise<boolean> => {
  const token = captureAccount();
  const bucket = await resolveAccountBucket(token);
  if (bucket.digest === null) return false;
  const collection = historyBuckets.forAccount(bucket.digest);
  await collection.preload();
  const records = [...collection.toArray];
  if (records.length === 0) return false;
  let moved = false;
  await inUserDataHome(
    async () => {
      for (const record of records) {
        ensureBucketCurrent(bucket);
        await recordViewingHistory(
          record.sceneId,
          coreInput(
            record,
            Math.max(1, record.playCount ?? 1),
            new Date(toMilliseconds(record.viewedAt)).toISOString()
          ),
          token
        );
        // This entry was acknowledged for this bucket even if the session has since changed.
        collection.delete(record.id);
        moved = true;
      }
    },
    () => undefined,
    { account: token, collection: 'history' }
  );
  if (moved && accountCurrent(token)) await hydrateViewingHistory();
  return moved;
};
