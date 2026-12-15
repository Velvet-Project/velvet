// Clear generations: Core refuses a user-data write made against a category's
// generation from before a clear of that category, so a write made before a clear can never
// bring cleared data back. This module holds each account's generations, learns them (at
// sign-in from GET /api/v1/user-data, then from every answer's Velvet-Clear-Generations header,
// from 409 user_data_erased refusals and from the account journal), shares them with this
// browser's other tabs, and applies a changed category's effects: the account journal drops that
// category's queued changes, and this page drops its cached server copies of it and refreshes
// the views that show it. Device-only data (Browser-Stored Data) is kept.
import { t } from '@lingui/core/macro';
import { getUserDataStatus } from '../../platform/velvet/generated';
import {
  accountSyncCategory,
  adoptedClearGenerations,
  clearGenerationsOf,
  isAccountSyncCategory,
  parseClearGenerationsHeader,
  ACCOUNT_SYNC_CATEGORIES,
  type AccountSyncCategory,
  type ClearGenerationMap,
} from '../../platform/velvet/offline/clearGenerations';
import {
  accountBoundOptions,
  answeredAccount,
  callVelvetSdkWithResponse,
  observeClearGenerationHeaders,
  VelvetSdkError,
  type AccountBoundRequest,
} from '../../platform/velvet/sdkTransport';
import { queryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';
import { requestSessionCheck } from '../../platform/auth/accountCheck';
import { accountStorageKey, clearGenerationsStorageKey, subjectDigest } from './accountBuckets';
import {
  AccountChangedError,
  accountCurrent,
  accountSettingsCacheKey,
  AccountUnconfirmedError,
  AccountUnboundError,
  adoptJournalClearGenerations,
  captureAccount,
  confirmAccountPinRefusal,
  expectedAccountOf,
  type AccountToken,
} from './accountSync';

export type { AccountSyncCategory, ClearGenerationMap };
export { accountSyncCategory, ACCOUNT_SYNC_CATEGORIES };

/** The window event a changed category raises (detail: ClearedCategoriesDetail). */
export const USER_DATA_CLEARED_EVENT = 'velvet-user-data-cleared';
export interface ClearedCategoriesDetail {
  /** The account's bucket digest (null: no account). */
  account: string | null;
  categories: AccountSyncCategory[];
}

/**
 * A write dropped for a clear: Core refused it (409 user_data_erased) because its category was
 * cleared since this page learned the category's generation, or the category is being cleared
 * here now. Nothing was written. Callers drop the change; they never keep it elsewhere.
 */
export class UserDataClearedError extends VelvetSdkError {
  readonly category: AccountSyncCategory;
  constructor(category: AccountSyncCategory) {
    super(t`This change was not saved, because this data was cleared.`, 'user_data_erased', {
      status: 409,
      method: '',
    });
    this.name = 'UserDataClearedError';
    this.category = category;
  }
}

export const isUserDataCleared = (error: unknown): error is VelvetSdkError =>
  error instanceof VelvetSdkError && error.code === 'user_data_erased';

// Changes dropped because their data was cleared on another device (a 409 user_data_erased, or
// queued changes an adoption dropped): the app says so until dismissed.
let droppedWrites = 0;
const announceNotice = () => {
  try {
    window.dispatchEvent(new Event('velvet-account-sync'));
  } catch {
    // Views read the notice on their next render.
  }
};
/** Whether changes were dropped because their data was cleared on another device. */
export const droppedWriteNotice = (): boolean => droppedWrites > 0;
export const dismissDroppedWriteNotice = (): void => {
  droppedWrites = 0;
  announceNotice();
};
/** Records changes dropped because their data was cleared elsewhere (the notice says so). */
export const noteDroppedWrites = (count = 1): void => {
  if (count <= 0) return;
  droppedWrites += count;
  announceNotice();
};

// Each account's generations with, per category, how many times a tab changed it: tabs merge
// their copies by that count (the later change wins, also when a refusal lowered a category),
// and equal counts by the greater generation.
interface Register {
  generations: ClearGenerationMap;
  changes: Partial<Record<AccountSyncCategory, number>>;
}
interface AccountState {
  subject: string | null;
  digest: string | null;
  key: string;
  register: Register;
}
const states = new Map<string, AccountState>();
const loading = new Map<string, Promise<AccountState>>();
const statusReads = new Map<string, Promise<boolean>>();
const clearing = new Map<string, Map<AccountSyncCategory, number>>();
const subjectKey = (subject: string | null) => subject ?? '';

const parseRegister = (raw: string | null): Register | null => {
  if (!raw) return null;
  try {
    const value = JSON.parse(raw) as { generations?: unknown; changes?: unknown };
    const generations = clearGenerationsOf(value?.generations);
    if (!generations) return null;
    const changes: Register['changes'] = {};
    if (value.changes && typeof value.changes === 'object' && !Array.isArray(value.changes))
      for (const [key, count] of Object.entries(value.changes))
        if (isAccountSyncCategory(key) && Number.isSafeInteger(count) && (count as number) >= 0)
          changes[key] = count as number;
    return { generations, changes };
  } catch {
    return null;
  }
};

/** Merges another tab's register into ours; returns the held categories whose value changed. */
const mergeRegister = (state: AccountState, other: Register | null): AccountSyncCategory[] => {
  if (!other) return [];
  const changed: AccountSyncCategory[] = [];
  for (const category of ACCOUNT_SYNC_CATEGORIES) {
    const theirs = other.generations[category];
    if (theirs === undefined) continue;
    const ours = state.register.generations[category];
    const ourCount = state.register.changes[category] ?? 0;
    const theirCount = other.changes[category] ?? 0;
    const adopt =
      ours === undefined || theirCount > ourCount || (theirCount === ourCount && theirs > ours);
    if (!adopt || theirs === ours) {
      if (theirCount > ourCount) state.register.changes[category] = theirCount;
      continue;
    }
    state.register.generations[category] = theirs;
    state.register.changes[category] = Math.max(ourCount, theirCount);
    if (ours !== undefined) changed.push(category);
  }
  return changed;
};

const readStored = (key: string): Register | null => {
  try {
    return parseRegister(localStorage.getItem(key));
  } catch {
    return null;
  }
};
// Writes the register to the account's bucket, after merging what another tab wrote there since:
// returns the held categories that merge changed, whose effects the caller applies.
const persist = (state: AccountState): AccountSyncCategory[] => {
  try {
    const merged = mergeRegister(state, readStored(state.key));
    localStorage.setItem(state.key, JSON.stringify(state.register));
    return merged;
  } catch {
    // Without browser storage the generations stay in this page; Core still checks every write.
    return [];
  }
};

const loadState = (subject: string | null): Promise<AccountState> => {
  const id = subjectKey(subject);
  const known = states.get(id);
  if (known) return Promise.resolve(known);
  let pending = loading.get(id);
  if (!pending) {
    pending = (async () => {
      const digest = subject ? await subjectDigest(subject) : null;
      const existing = states.get(id);
      if (existing) return existing;
      const key = clearGenerationsStorageKey(digest);
      const state: AccountState = {
        subject,
        digest,
        key,
        register: readStored(key) ?? { generations: {}, changes: {} },
      };
      states.set(id, state);
      return state;
    })().finally(() => loading.delete(id));
    loading.set(id, pending);
  }
  return pending;
};

/** The generation this page holds for an account's category, when it was already loaded. */
export const heldClearGeneration = (
  subject: string | null,
  category: AccountSyncCategory
): number | undefined => states.get(subjectKey(subject))?.register.generations[category];

const changesOf = (state: AccountState, categories: AccountSyncCategory[]): ClearGenerationMap => {
  const changes: ClearGenerationMap = {};
  for (const category of categories) changes[category] = state.register.generations[category];
  return changes;
};

// The per-tab caches of server copies, by category (Browser-Stored Data is never listed here).
const sessionCaches: Record<AccountSyncCategory, (digest: string | null) => string[]> = {
  resume: () => [],
  scene_favorites: (digest) => [accountStorageKey('favoritesCache', digest)],
  'entity_favorites.performers': (digest) => [accountStorageKey('favoritesCache', digest)],
  'entity_favorites.studios': (digest) => [accountStorageKey('favoritesCache', digest)],
  'entity_favorites.tags': (digest) => [accountStorageKey('favoritesCache', digest)],
  playlists: () => [],
  history: () => ['userHistoryCache', 'foreverHistoryCache'],
  settings: (digest) => [
    accountStorageKey('visualSettingsCache', digest),
    accountStorageKey('userPreferencesCache', digest),
    // The journal's copy of the signed-in account's preferences (when it has one open).
    ...[accountSettingsCacheKey('userPreferencesCache')].filter((key): key is string => !!key),
  ],
  recommendation_feedback: () => [],
  release_following: () => [],
  // Saved searches have no browser copy, and neither have clips or ratings.
  saved_searches: () => [],
  clips: () => [],
  ratings: () => [],
};
const queryPrefixes: Record<AccountSyncCategory, ReadonlyArray<readonly unknown[]>> = {
  resume: [
    queryKeys.sceneResumeRoot(),
    queryKeys.continueWatchingForSource('core'),
    queryKeys.playbackProgressForSource('core'),
    queryKeys.playlistContinuationRoot(),
  ],
  scene_favorites: [],
  'entity_favorites.performers': [],
  'entity_favorites.studios': [],
  'entity_favorites.tags': [],
  playlists: [
    queryKeys.playlists(),
    queryKeys.playlistRoot(),
    queryKeys.playlistContinuationRoot(),
  ],
  history: [queryKeys.recommendationCandidatesRoot()],
  settings: [],
  recommendation_feedback: [
    queryKeys.recommendationFeedbackRoot(),
    queryKeys.recommendationCandidatesRoot(),
  ],
  release_following: [queryKeys.releaseFollowingRoot()],
  saved_searches: [queryKeys.savedSearchesRoot()],
  clips: [queryKeys.clipsRoot()],
  // Nothing in the browser lists ratings yet.
  ratings: [],
};

/** Drops this page's cached server copies of the categories and refreshes the views showing them. */
const dropServerCopies = (digest: string | null, categories: AccountSyncCategory[]): void => {
  if (!categories.length) return;
  try {
    for (const key of new Set(categories.flatMap((category) => sessionCaches[category](digest))))
      sessionStorage.removeItem(key);
  } catch {
    // Unavailable storage holds no copies.
  }
  for (const category of categories)
    for (const queryKey of queryPrefixes[category])
      void queryClient.invalidateQueries({ queryKey });
  try {
    window.dispatchEvent(
      new CustomEvent<ClearedCategoriesDetail>(USER_DATA_CLEARED_EVENT, {
        detail: { account: digest, categories: [...categories] },
      })
    );
    // The settings views read the account's settings again.
    if (categories.includes('settings')) {
      window.dispatchEvent(new Event('velvet-account-sync'));
      window.dispatchEvent(new Event('userPreferencesChanged'));
    }
  } catch {
    // Views refresh on their next read.
  }
};

const applyEffects = async (
  state: AccountState,
  token: AccountToken | null,
  changed: AccountSyncCategory[],
  journal: boolean
): Promise<void> => {
  if (!changed.length) return;
  dropServerCopies(state.digest, changed);
  if (journal && token && accountCurrent(token)) {
    try {
      await adoptJournalClearGenerations(token, changesOf(state, changed));
    } catch {
      // The journal adopts again from its own answers; Core refuses its stale writes anyway.
    }
  }
};

/**
 * Merges what the browser's other tabs learned for the account. Every category that changes is
 * adopted with its effects (the journal drops its changes, this page its server copies) before
 * the merged generation can be used.
 */
const syncFromTabs = async (state: AccountState, token: AccountToken): Promise<void> => {
  const changed = mergeRegister(state, readStored(state.key));
  await applyEffects(state, token, changed, true);
};

/**
 * Learns generations for the account a request was made for (`token`, captured when it was
 * sent). From an answer each category is adopted when greater (or not held yet); with `refused`
 * (a 409 user_data_erased) that category whatever its value. A changed category drops its
 * queued changes and this page's server copies. An answer for an account that is no longer the
 * current one teaches nothing.
 */
export async function learnClearGenerations(
  token: AccountToken,
  learned: ClearGenerationMap,
  refused?: AccountSyncCategory
): Promise<AccountSyncCategory[]> {
  const state = await loadState(token.subject);
  if (!accountCurrent(token)) return [];
  const fromTabs = mergeRegister(state, readStored(state.key));
  const { generations, changed } = adoptedClearGenerations(
    state.register.generations,
    learned,
    refused
  );
  const newlyHeld = ACCOUNT_SYNC_CATEGORIES.filter(
    (category) =>
      state.register.generations[category] === undefined && generations[category] !== undefined
  );
  for (const category of changed)
    state.register.changes[category] = (state.register.changes[category] ?? 0) + 1;
  state.register.generations = generations;
  const merged = persist(state);
  const all = [...new Set([...fromTabs, ...changed, ...merged])];
  await applyEffects(state, token, all, true);
  // A category learned for the first time is not a change here, but the journal may hold an
  // earlier generation of it: it adopts the greater one (dropping that category's changes).
  if (!all.length && newlyHeld.length && accountCurrent(token))
    await adoptJournalClearGenerations(token, changesOf(state, newlyHeld), false).catch(
      () => undefined
    );
  return all;
}

/**
 * The account journal adopted these generations itself (a 409, a refresh, or another tab's
 * adoption it finished): they are held as they are, and this page's server copies dropped.
 */
export async function learnJournalClearGenerations(
  token: AccountToken,
  changes: ClearGenerationMap
): Promise<void> {
  const state = await loadState(token.subject);
  if (!accountCurrent(token)) return;
  await syncFromTabs(state, token);
  const changed: AccountSyncCategory[] = [];
  for (const category of ACCOUNT_SYNC_CATEGORIES) {
    const value = changes[category];
    if (value === undefined || state.register.generations[category] === value) continue;
    if (state.register.generations[category] !== undefined) changed.push(category);
    state.register.generations[category] = value;
    state.register.changes[category] = (state.register.changes[category] ?? 0) + 1;
  }
  const merged = persist(state);
  await applyEffects(state, token, changed, false);
  await applyEffects(state, token, merged, true);
}

/**
 * Reads GET /api/v1/user-data for an account (once at a time), learning its generations.
 * Resolves false when Core answered for another account (nothing is learned; the tab checks
 * its session).
 */
export const readClearGenerations = (
  token: AccountToken = captureAccount(),
  bound?: AccountBoundRequest
): Promise<boolean> => {
  const id = `${subjectKey(token.subject)}:${token.epoch}`;
  let pending = statusReads.get(id);
  if (!pending) {
    pending = (async () => {
      const { data: status, response } = await callVelvetSdkWithResponse(() =>
        getUserDataStatus({ ...accountBoundOptions(bound), throwOnError: true })
      );
      // Learned only when Core answered for the account the read was made for.
      if (!answeredFor(token, answeredAccount(response))) return false;
      const learned = clearGenerationsOf(status?.clearGenerations);
      if (learned) await learnClearGenerations(token, learned);
      return true;
    })().finally(() => statusReads.delete(id));
    statusReads.set(id, pending);
  }
  return pending;
};

/**
 * At sign-in: reads the signed-in account's generations when its Core holds user data. Best
 * effort; a write that finds its category unknown reads them again.
 */
const learnSignInGenerations = async (): Promise<void> => {
  const token = captureAccount();
  if (!token.subject) return;
  try {
    const { readUserDataCapability } = await import('../../platform/velvet/userDataCapability');
    if ((await readUserDataCapability()) !== true || !accountCurrent(token)) return;
    await readClearGenerations(token);
  } catch {
    // Learned later, from the first answer or before the first write.
  }
};

// Home can start this read before React mounts. Only the first sign-in effect
// for this exact account epoch may take it, including an already settled read.
let startupRead: { epoch: number; ready?: Promise<void> } | undefined;

export function warmSignInGenerations(token: AccountToken): void {
  if (!token.subject || !accountCurrent(token) || startupRead?.epoch === token.epoch) return;
  startupRead = { epoch: token.epoch, ready: learnSignInGenerations() };
}

export function learnClearGenerationsAtSignIn(): Promise<void> {
  const { epoch } = captureAccount();
  const pending = startupRead?.epoch === epoch ? startupRead.ready : undefined;
  // A slow import may finish after the provider has already started the read.
  startupRead = { epoch };
  return pending ?? learnSignInGenerations();
}

/** Whether a category of an account is being cleared here now (its writes are refused). */
export const isClearingCategory = (
  subject: string | null,
  category: AccountSyncCategory
): boolean => (clearing.get(subjectKey(subject))?.get(category) ?? 0) > 0;

/**
 * Marks categories of an account as being cleared: until the returned end runs, its writes of
 * them are refused here (direct writes throw UserDataClearedError; the journal admits none).
 */
export const beginClearing = (
  token: AccountToken,
  categories: readonly AccountSyncCategory[]
): (() => void) => {
  const id = subjectKey(token.subject);
  const held = clearing.get(id) ?? new Map<AccountSyncCategory, number>();
  clearing.set(id, held);
  for (const category of categories) held.set(category, (held.get(category) ?? 0) + 1);
  let ended = false;
  return () => {
    if (ended) return;
    ended = true;
    for (const category of categories) {
      const count = (held.get(category) ?? 1) - 1;
      if (count > 0) held.set(category, count);
      else held.delete(category);
    }
    if (!held.size) clearing.delete(id);
  };
};

/**
 * A request for `token`'s account: it names that account (expectedAccount) and is handed to fetch
 * only while it is still the current one here; it stops with the account.
 */
const boundTo = (token: AccountToken): AccountBoundRequest => ({
  signal: token.signal,
  ensureCurrent: () => {
    if (!accountCurrent(token)) throw new AccountChangedError();
  },
  expectedAccount: () => expectedAccountOf(token),
  account: token,
});

/** A request bound to `token`'s account (see AccountBoundRequest), for reads made for it. */
export const accountBoundRequest = (token: AccountToken): AccountBoundRequest => boundTo(token);

/**
 * Whether Core answered `response` for `token`'s account (its Velvet-Account is that account's
 * pin, or neither names one). An answer for another account teaches nothing: the tab checks its
 * session.
 */
export const answeredForAccount = (token: AccountToken, response: Response | undefined): boolean =>
  answeredFor(token, answeredAccount(response));

/**
 * Runs a clear of `categories` for the current account: their writes are held back while it runs
 * and until the generations its answer reports are adopted.
 */
export async function whileClearing<T>(
  categories: readonly AccountSyncCategory[],
  clear: (binding: ClearRequestBinding) => Promise<T>,
  token: AccountToken = captureAccount()
): Promise<T> {
  if (!accountCurrent(token)) throw new AccountChangedError();
  // The clear names its account (expectedAccount: Core refuses it for another one), and is sent
  // only while that account is still the current one here, checked in the step that hands it to
  // fetch; it stops with the account.
  const bound = boundTo(token);
  const expectedAccount = pinOf(token, bound);
  const end = beginClearing(token, categories);
  try {
    const result = await clear({
      query: expectedAccount ? { expectedAccount } : {},
      options: accountBoundOptions(bound),
    });
    await clearGenerationsLearned();
    return result;
  } catch (error) {
    if (error instanceof VelvetSdkError && error.code === 'account_mismatch') {
      requestSessionCheck('account-change');
      throw new AccountChangedError();
    }
    if (!accountCurrent(token)) throw new AccountChangedError();
    throw error;
  } finally {
    end();
  }
}

/** What a clear request sends to name its account and keep to it (see whileClearing). */
export interface ClearRequestBinding {
  query: { expectedAccount?: string };
  options: { signal?: AbortSignal; fetch?: typeof fetch };
}

/**
 * The generation a write of `category` sends for the account it is made for. Unknown, it is
 * read first (GET /api/v1/user-data). Throws UserDataClearedError while the category is being
 * cleared here, and AccountChangedError once the account is no longer the current one.
 */
export async function clearGenerationFor(
  category: AccountSyncCategory,
  token: AccountToken = captureAccount(),
  bound?: AccountBoundRequest
): Promise<number> {
  if (!accountCurrent(token)) throw new AccountChangedError();
  if (isClearingCategory(token.subject, category)) throw new UserDataClearedError(category);
  const state = await loadState(token.subject);
  // Another tab's newer generation is adopted, with its effects, before it is used.
  await syncFromTabs(state, token);
  let held = state.register.generations[category];
  if (held === undefined) {
    // Core answered for another account: its session changed under this write, as a refused
    // pin would show.
    if (!(await readClearGenerations(token, bound))) throw new AccountChangedError();
    held = state.register.generations[category];
  }
  if (!accountCurrent(token)) throw new AccountChangedError();
  if (isClearingCategory(token.subject, category)) throw new UserDataClearedError(category);
  if (held === undefined)
    // Not user_data_unavailable: an answer without the category says nothing about where the
    // account's data lives, so it never moves the account to browser storage.
    throw new VelvetSdkError(
      'Velvet Server did not report this data’s clear generation.',
      'clear_generation_unknown',
      { status: 502, method: 'GET' }
    );
  return held;
}

/** Adopts a 409 user_data_erased for the account a write was made for. */
export async function learnRefusal(
  token: AccountToken,
  error: VelvetSdkError,
  category: AccountSyncCategory
): Promise<void> {
  const named = error.details?.category;
  const refused = isAccountSyncCategory(named) ? named : category;
  const learned = clearGenerationsOf(error.details?.clearGenerations);
  if (learned && learned[refused] !== undefined) {
    const changed = await learnClearGenerations(token, learned, refused);
    // The write is dropped even when nothing changed: its views show what Core holds.
    if (!changed.includes(refused)) {
      const state = await loadState(token.subject);
      dropServerCopies(state.digest, [refused]);
    }
  } else {
    // A refusal without its map: read the generations again.
    await readClearGenerations(token).catch(() => undefined);
    const state = await loadState(token.subject);
    dropServerCopies(state.digest, [refused]);
  }
}

/** The query every user-data write sends: its category's generation and, for a session Core
 * names by an account pin, that account (Core refuses the write for another one). */
export interface ClearGenerationQuery {
  clearGeneration: number;
  expectedAccount?: string;
}

// The account pin a write names, or none for a session without one (no OIDC account).
const pinOf = (token: AccountToken, bound?: AccountBoundRequest): string | undefined => {
  try {
    return bound ? bound.expectedAccount() : expectedAccountOf(token);
  } catch (error) {
    if (error instanceof AccountUnboundError) return undefined;
    throw error;
  }
};

/**
 * Sends one write of `category` for the account it is made for (`account`, else `bound.account`,
 * else the current one) with its clear generation and that account's pin (`expectedAccount`;
 * pass `expectedAccount: false` for a request that names its account itself). After an
 * account_mismatch, a pinned write retries once if the session still names the same account.
 * An account change or another mismatch drops the write (AccountChangedError).
 * A 409 user_data_erased adopts the refusal, drops the write, refreshes the views showing the
 * category and says so (UserDataClearedError).
 */
export async function withClearGeneration<T>(
  category: AccountSyncCategory,
  send: (query: ClearGenerationQuery) => Promise<T>,
  options: {
    account?: AccountToken;
    bound?: AccountBoundRequest;
    expectedAccount?: boolean;
    keepalive?: boolean;
  } = {}
): Promise<T> {
  const { bound } = options;
  const token = options.account ?? bound?.account ?? captureAccount();
  try {
    if (options.keepalive) {
      // The page may go away as soon as this runs. Send only with a known pin and generation.
      const clearGeneration = states.get(subjectKey(token.subject))?.register.generations[category];
      if (!token.settled || !token.subject || !accountCurrent(token))
        throw new AccountChangedError();
      if (isClearingCategory(token.subject, category)) throw new UserDataClearedError(category);
      const expectedAccount = pinOf(token, bound);
      if (clearGeneration === undefined || !expectedAccount)
        throw new AccountUnconfirmedError('network');
      return await send({ clearGeneration, expectedAccount });
    }
    const clearGeneration = await clearGenerationFor(category, token, bound);
    const expectedAccount = options.expectedAccount === false ? undefined : pinOf(token, bound);
    try {
      return await send({ clearGeneration, ...(expectedAccount ? { expectedAccount } : {}) });
    } catch (error) {
      if (
        !expectedAccount ||
        !(error instanceof VelvetSdkError && error.code === 'account_mismatch') ||
        !accountCurrent(token)
      ) {
        throw error;
      }
      const verdict = await confirmAccountPinRefusal(token, expectedAccount);
      if (verdict === 'switched') throw error;
      if (verdict === 'unknown') {
        requestSessionCheck('check');
        throw new AccountUnconfirmedError('network');
      }
      if (isClearingCategory(token.subject, category)) throw new UserDataClearedError(category);
      // Keep the generation this write was made against so a clear can still refuse it.
      return await send({
        clearGeneration,
        expectedAccount: pinOf(token, bound) ?? expectedAccount,
      });
    }
  } catch (error) {
    const refused = error instanceof VelvetSdkError && error.code === 'account_mismatch';
    const current = accountCurrent(token);
    if (error instanceof AccountChangedError || refused || !current) {
      requestSessionCheck(refused && current ? 'account-change' : 'check');
      throw new AccountChangedError();
    }
    if (!isUserDataCleared(error) || error instanceof UserDataClearedError) throw error;
    await learnRefusal(token, error, category);
    noteDroppedWrites();
    throw new UserDataClearedError(category);
  }
}

/**
 * withClearGeneration for a write that is also handed to fetch only while its account is still
 * the current one here (pass `options` to the SDK call), like a clear.
 */
export async function withAccountBoundClearGeneration<T>(
  category: AccountSyncCategory,
  send: (query: ClearGenerationQuery, options: ClearRequestBinding['options']) => Promise<T>,
  token: AccountToken = captureAccount(),
  keepalive = false
): Promise<T> {
  const bound = boundTo(token);
  return withClearGeneration(category, (query) => send(query, accountBoundOptions(bound)), {
    bound,
    keepalive,
  });
}

/**
 * Whether an answer was made for the account its request was sent for: Core's Velvet-Account
 * (the account pin it answered for) equals that account's pin, or neither names one (a session
 * without an OIDC account). An answer for another account teaches nothing, and the tab checks
 * its session (another tab may have signed another account in).
 */
const answeredFor = (token: AccountToken, account: string | null): boolean => {
  let pin: string | null;
  try {
    pin = expectedAccountOf(token);
  } catch (error) {
    if (!(error instanceof AccountUnboundError)) return false;
    pin = null;
  }
  if (account === pin) return true;
  try {
    requestSessionCheck('account-change');
  } catch {
    // The next request checks again.
  }
  return false;
};

// Every answer's header, for the account its request was made for.
const learning = new Set<Promise<unknown>>();
observeClearGenerationHeaders(
  () => captureAccount(),
  (header, account, sentFor) => {
    const token = sentFor as AccountToken | undefined;
    if (!token || !accountCurrent(token) || !answeredFor(token, account)) return;
    const learned = parseClearGenerationsHeader(header);
    if (!learned || !Object.keys(learned).length) return;
    const pending = learnClearGenerations(token, learned).catch(() => undefined);
    learning.add(pending);
    void pending.finally(() => learning.delete(pending));
  }
);

/** Resolves once every header answered so far has been learned (a clear adopts its answer's
 * generations before it ends). */
export const clearGenerationsLearned = async (): Promise<void> => {
  while (learning.size) await Promise.allSettled([...learning]);
};

// Another tab of this browser learned or changed an account's generations.
if (typeof window !== 'undefined') {
  window.addEventListener('storage', (event) => {
    if (!event.key) return;
    for (const state of states.values()) {
      if (state.key !== event.key) continue;
      const changed = mergeRegister(state, parseRegister(event.newValue));
      const token = captureAccount();
      if (!changed.length || token.subject !== state.subject) continue;
      void applyEffects(state, token, changed, true);
    }
  });
}

/** Test seam: forget every account's generations this page holds. */
export const resetClearGenerations = (): void => {
  states.clear();
  loading.clear();
  statusReads.clear();
  clearing.clear();
};
