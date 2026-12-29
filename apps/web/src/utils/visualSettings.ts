import { linkAbortSignals } from './linkAbortSignals';
import {
  AccountChangedError,
  accountCurrent,
  accountSyncAvailable,
  captureAccount,
  patchAccountSetting,
  readAccountSettingDocument,
  readAccountSettingState,
  type AccountSettingState,
  type AccountToken,
  type QueuedSettingChange,
  type PatchedAccountSetting,
  type StoredAccountSetting,
} from '../modules/user-data/accountSync';
import {
  accountStorageKey,
  knownSubjectDigest,
  lastAccountDigest,
  resolveAccountDigest,
  subjectDigest,
} from '../modules/user-data/accountBuckets';
import { inUserDataHome, type UserDataScope } from '../modules/user-data/userDataHome';
import type { ContentFilter, VRFilter, WatchedSceneVisibility } from '../types/filters';
import {
  addExcludedEntity,
  DEFAULT_EXCLUDED_ENTITIES,
  EXCLUDED_ENTITY_TYPES,
  normalizeExcludedEntities,
  removeExcludedEntity,
  type ExcludedEntities,
  type ExcludedEntity,
  type ExcludedEntityType,
} from '../platform/settings/entityExclusions';
import type { MotionPreference } from '../platform/velvet/webMotionPolicy';
import type { AccountSyncSettingPatch } from '../platform/velvet/offline/outbox';

const debugLog = (...args: unknown[]) => {
  if (import.meta.env.DEV) {
    console.log(...args);
  }
};

export type ThumbnailSize = 'small' | 'medium' | 'large';
export type VideoPlayerType = 'native' | 'vidstack';

export interface VisualSettings {
  motionPreference: MotionPreference;
  thumbnailSize: ThumbnailSize;
  videoPreviewEnabled: boolean;
  easterEggsEnabled: boolean;
  blurImagesEnabled: boolean;
  contentCategory: ContentFilter;
  vrFilter: VRFilter;
  watchedSceneVisibility: WatchedSceneVisibility;
  videoPlayerType: VideoPlayerType;
  excludedEntities: ExcludedEntities;
  updatedAt: number;
}

export const DEFAULT_VISUAL_SETTINGS: VisualSettings = {
  motionPreference: 'device',
  thumbnailSize: 'medium',
  videoPreviewEnabled: true,
  easterEggsEnabled: false,
  blurImagesEnabled: false,
  contentCategory: 'all',
  vrFilter: 'all',
  watchedSceneVisibility: 'show',
  videoPlayerType: 'vidstack',
  excludedEntities: DEFAULT_EXCLUDED_ENTITIES,
  updatedAt: Date.now(),
};

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);

// An exclusion container is usable when it is an object holding at least one known list, and
// every known list it holds is a list.
const isExclusionContainer = (value: unknown): value is Record<string, unknown> =>
  isRecord(value) &&
  EXCLUDED_ENTITY_TYPES.some((type) => Array.isArray(value[type])) &&
  EXCLUDED_ENTITY_TYPES.every((type) => value[type] === undefined || Array.isArray(value[type]));

const isMotionPreference = (value: unknown): value is MotionPreference =>
  value === 'device' || value === 'reduce' || value === 'allow';

const isThumbnailSize = (value: unknown): value is ThumbnailSize =>
  value === 'small' || value === 'medium' || value === 'large';

const isContentFilter = (value: unknown): value is ContentFilter =>
  value === 'all' || value === 'straight' || value === 'gay' || value === 'trans';

const isVRFilter = (value: unknown): value is VRFilter =>
  value === 'all' || value === 'vr-only' || value === 'no-vr' || value === 'clips';

const isWatchedSceneVisibility = (value: unknown): value is WatchedSceneVisibility =>
  value === 'show' || value === 'hide';

const isVideoPlayerType = (value: unknown): value is VideoPlayerType =>
  value === 'native' || value === 'vidstack';

const parseStoredBoolean = (value: string | null, fallback: boolean): boolean => {
  if (value === null) {
    return fallback;
  }

  try {
    const parsed = JSON.parse(value);
    return typeof parsed === 'boolean' ? parsed : fallback;
  } catch {
    return fallback;
  }
};

const parseUpdatedAt = (value: unknown): number | undefined =>
  typeof value === 'number' && Number.isFinite(value) ? value : undefined;

const parseStoredExcludedEntities = (value: string | null): ExcludedEntities => {
  if (!value) {
    return DEFAULT_EXCLUDED_ENTITIES;
  }

  try {
    return normalizeExcludedEntities(JSON.parse(value));
  } catch {
    return DEFAULT_EXCLUDED_ENTITIES;
  }
};

const parseVisualSettingsPatch = (
  value: unknown,
  options: { requireUpdatedAt: boolean }
): Partial<VisualSettings> | null => {
  if (!isRecord(value)) {
    return null;
  }

  const settings: Partial<VisualSettings> = {};

  if (isMotionPreference(value.motionPreference)) {
    settings.motionPreference = value.motionPreference;
  }

  if (isThumbnailSize(value.thumbnailSize)) {
    settings.thumbnailSize = value.thumbnailSize;
  }

  if (typeof value.videoPreviewEnabled === 'boolean') {
    settings.videoPreviewEnabled = value.videoPreviewEnabled;
  }

  if (typeof value.easterEggsEnabled === 'boolean') {
    settings.easterEggsEnabled = value.easterEggsEnabled;
  }

  if (typeof value.blurImagesEnabled === 'boolean') {
    settings.blurImagesEnabled = value.blurImagesEnabled;
  }

  if (isContentFilter(value.contentCategory)) {
    settings.contentCategory = value.contentCategory;
  }

  if (isVRFilter(value.vrFilter)) {
    settings.vrFilter = value.vrFilter;
  }

  if (isWatchedSceneVisibility(value.watchedSceneVisibility)) {
    settings.watchedSceneVisibility = value.watchedSceneVisibility;
  }

  if (isVideoPlayerType(value.videoPlayerType)) {
    settings.videoPlayerType = value.videoPlayerType;
  }

  if (isExclusionContainer(value.excludedEntities)) {
    settings.excludedEntities = normalizeExcludedEntities(value.excludedEntities);
  }

  const updatedAt = parseUpdatedAt(value.updatedAt);

  if (updatedAt !== undefined) {
    settings.updatedAt = updatedAt;
  }

  if (options.requireUpdatedAt && settings.updatedAt === undefined) {
    return null;
  }

  return settings;
};

const parseVisualSettingsCache = (value: string): Partial<VisualSettings> | null => {
  try {
    return parseVisualSettingsPatch(JSON.parse(value), { requireUpdatedAt: false });
  } catch {
    return null;
  }
};

const mergeVisualSettings = (settings: Partial<VisualSettings>): VisualSettings => ({
  ...DEFAULT_VISUAL_SETTINGS,
  ...settings,
});

// Visual settings live in Velvet Core for a signed-in account whose Core holds user data,
// and otherwise in this browser: signed-out use keeps them under the base keys, and each
// account under its own bucket of those keys. An account without settings of its own starts
// from this browser's signed-out settings, field by field; they are display configuration,
// not a record of what anyone watched.
//
// Core is only ever changed by a patch of the fields the user changed, applied over the
// document Core holds when it is written (see patchAccountSetting). The per-tab cache below
// serves synchronous readers for display only: nothing is ever saved from it. It is keyed
// by the exact account digest an operation resolved, and only that operation's account,
// while still current, can fill it.
const VISUAL_SETTINGS_CACHE_KEY = 'visualSettingsCache';

// A browser may refuse writes in a private window. Keep the accessibility choice usable
// for this tab, scoped to the same account bucket as a persisted choice.
const tabMotionPreferences = new Map<string | null, MotionPreference>();

const readStoredSetting = (name: string, digest: string | null): string | null => {
  try {
    const own = localStorage.getItem(accountStorageKey(name, digest));
    return own !== null || !digest ? own : localStorage.getItem(name);
  } catch {
    return null;
  }
};

const writeStoredSetting = (name: string, value: string, digest: string | null): void => {
  localStorage.setItem(accountStorageKey(name, digest), value);
};

const cacheKey = (digest: string): string => accountStorageKey(VISUAL_SETTINGS_CACHE_KEY, digest);

// Each read or write takes a ticket when it starts. The cache only moves forward: an answer
// is dropped once a later-started operation has filled the cache, and an operation that
// produced nothing usable never blocks an earlier one.
let tickets = 0;
const publishedTickets = new Map<string, number>();
const takeTicket = (): number => ++tickets;

const publishVisualSettings = (
  digest: string,
  settings: VisualSettings,
  ticket: number,
  account: AccountToken
): void => {
  // Only the account the operation was made for, and only while it is still the current one:
  // the same subject in the same account epoch, not merely an account that came back.
  if (!accountCurrent(account) || lastAccountDigest() !== digest) return;
  const key = cacheKey(digest);
  if ((publishedTickets.get(key) ?? 0) > ticket) return;
  publishedTickets.set(key, ticket);
  try {
    sessionStorage.setItem(key, JSON.stringify(settings));
  } catch {
    // The cache is an optimization; Core or this browser still holds the settings.
  }
};

export const getVisualSettingsFromLocalStorage = (
  digest: string | null = lastAccountDigest()
): VisualSettings => {
  const storedMotionPreference =
    tabMotionPreferences.get(digest) ?? readStoredSetting('motionPreference', digest);
  const storedThumbnailSize = readStoredSetting('thumbnailSize', digest);
  const storedContentCategory = readStoredSetting('contentCategory', digest);
  const storedLegacyContentFilter = readStoredSetting('contentFilter', digest);
  const storedVrFilter = readStoredSetting('vrFilter', digest);
  const storedWatchedSceneVisibility = readStoredSetting('watchedSceneVisibility', digest);
  const storedVideoPlayerType = readStoredSetting('videoPlayerType', digest);
  const storedExcludedEntities = readStoredSetting('excludedEntities', digest);

  return {
    motionPreference: isMotionPreference(storedMotionPreference)
      ? storedMotionPreference
      : DEFAULT_VISUAL_SETTINGS.motionPreference,
    thumbnailSize: isThumbnailSize(storedThumbnailSize)
      ? storedThumbnailSize
      : DEFAULT_VISUAL_SETTINGS.thumbnailSize,
    videoPreviewEnabled: parseStoredBoolean(
      readStoredSetting('videoPreviewEnabled', digest),
      DEFAULT_VISUAL_SETTINGS.videoPreviewEnabled
    ),
    easterEggsEnabled: parseStoredBoolean(
      readStoredSetting('easterEggsEnabled', digest),
      DEFAULT_VISUAL_SETTINGS.easterEggsEnabled
    ),
    blurImagesEnabled: parseStoredBoolean(
      readStoredSetting('blurImagesEnabled', digest),
      DEFAULT_VISUAL_SETTINGS.blurImagesEnabled
    ),
    contentCategory: isContentFilter(storedContentCategory)
      ? storedContentCategory
      : isContentFilter(storedLegacyContentFilter)
        ? storedLegacyContentFilter
        : DEFAULT_VISUAL_SETTINGS.contentCategory,
    vrFilter: isVRFilter(storedVrFilter) ? storedVrFilter : DEFAULT_VISUAL_SETTINGS.vrFilter,
    watchedSceneVisibility: isWatchedSceneVisibility(storedWatchedSceneVisibility)
      ? storedWatchedSceneVisibility
      : DEFAULT_VISUAL_SETTINGS.watchedSceneVisibility,
    videoPlayerType: isVideoPlayerType(storedVideoPlayerType)
      ? storedVideoPlayerType
      : DEFAULT_VISUAL_SETTINGS.videoPlayerType,
    excludedEntities: parseStoredExcludedEntities(storedExcludedEntities),
    updatedAt: Date.now(),
  };
};

export const saveVisualSettingsToLocalStorage = (
  settings: Partial<VisualSettings>,
  digest: string | null = lastAccountDigest()
): void => {
  if (settings.motionPreference !== undefined) {
    try {
      writeStoredSetting('motionPreference', settings.motionPreference, digest);
      tabMotionPreferences.delete(digest);
    } catch {
      tabMotionPreferences.set(digest, settings.motionPreference);
    }
  }
  if (settings.thumbnailSize !== undefined) {
    writeStoredSetting('thumbnailSize', settings.thumbnailSize, digest);
  }
  if (settings.videoPreviewEnabled !== undefined) {
    writeStoredSetting('videoPreviewEnabled', JSON.stringify(settings.videoPreviewEnabled), digest);
  }
  if (settings.easterEggsEnabled !== undefined) {
    writeStoredSetting('easterEggsEnabled', JSON.stringify(settings.easterEggsEnabled), digest);
  }
  if (settings.blurImagesEnabled !== undefined) {
    writeStoredSetting('blurImagesEnabled', JSON.stringify(settings.blurImagesEnabled), digest);
  }
  if (settings.contentCategory !== undefined) {
    writeStoredSetting('contentCategory', settings.contentCategory, digest);
    localStorage.removeItem(accountStorageKey('contentFilter', digest));
  }
  if (settings.vrFilter !== undefined) {
    writeStoredSetting('vrFilter', settings.vrFilter, digest);
  }
  if (settings.watchedSceneVisibility !== undefined) {
    writeStoredSetting('watchedSceneVisibility', settings.watchedSceneVisibility, digest);
  }
  if (settings.videoPlayerType !== undefined) {
    writeStoredSetting('videoPlayerType', settings.videoPlayerType, digest);
  }
  if (settings.excludedEntities !== undefined) {
    writeStoredSetting(
      'excludedEntities',
      JSON.stringify(normalizeExcludedEntities(settings.excludedEntities)),
      digest
    );
  }
};

// Core's fields win; a field Core does not hold shows this browser's value for the account.
// A document without updatedAt, or without any visual field this version can use, is not
// usable: it never replaces what is shown.
const parseCoreVisualSettings = (value: unknown, digest: string): VisualSettings | null => {
  const settings = parseVisualSettingsPatch(value, { requireUpdatedAt: true });
  if (!settings || !Object.keys(settings).some((key) => key !== 'updatedAt')) return null;
  return { ...getVisualSettingsFromLocalStorage(digest), ...settings };
};

// Runs a Core operation at the home of the account the caller captured, and only while that
// account is current and is the one `digest` names.
const atAccountHome = async <T>(
  account: AccountToken,
  digest: string,
  core: () => Promise<T>,
  browser: (scope: UserDataScope) => T,
  pinnedRead = false
): Promise<T> => {
  if (!accountCurrent(account)) throw new AccountChangedError();
  if (accountSyncAvailable()) {
    // This browser's journal belongs to the current account; it must be the caller's.
    const own = account.subject ? await subjectDigest(account.subject) : null;
    if (own !== digest || !accountCurrent(account)) throw new AccountChangedError();
    return core();
  }
  const sameAccount = (scope: UserDataScope) => {
    if (scope.account !== digest || !accountCurrent(account)) throw new AccountChangedError();
  };
  return inUserDataHome(
    async (scope) => {
      sameAccount(scope);
      return core();
    },
    (scope) => {
      sameAccount(scope);
      return browser(scope);
    },
    // The home lookup ends with the account, so a retired account never holds back the writes
    // queued after it.
    {
      pinnedRead,
      collection: 'visual',
      account: account.settled ? account : undefined,
      signal: account.signal,
    }
  );
};

// Loads name their account before they start. A failed lookup falls back to the last
// resolved account only where this browser's account journal can still serve it.
const resolveOperationAccount = async (account: AccountToken): Promise<string | null> => {
  // atAccountHome checks the live owner before reading settings.
  const knownOwner =
    account.settled && account.subject ? knownSubjectDigest(account.subject) : null;
  if (knownOwner) return knownOwner;
  try {
    return await resolveAccountDigest();
  } catch (error) {
    const known = lastAccountDigest();
    if (known && accountSyncAvailable()) return known;
    throw error;
  }
};

type StoredVisualSettings = { home: 'core'; document: StoredAccountSetting } | { home: 'browser' };

/**
 * Reads the visual settings to display for the current account. Resolves null when nothing
 * usable came back (a failed read, an unusable document, an aborted load, or an account that
 * changed meanwhile): the caller keeps what it shows rather than replacing it with defaults.
 * Only an account without a settings document starts from this browser's settings.
 */
export const loadVisualSettings = async (
  options: { signal?: AbortSignal } = {}
): Promise<VisualSettings | null> => {
  const { signal } = options;
  const account = captureAccount();
  let digest: string | null;
  try {
    digest = await resolveOperationAccount(account);
  } catch (e) {
    console.warn('Failed to resolve the account for its visual settings:', e);
    return null;
  }
  signal?.throwIfAborted();
  if (!digest) return getVisualSettingsFromLocalStorage(null);
  const owner = digest;
  const ticket = takeTicket();
  const { signal: readSignal, dispose } = linkAbortSignals(account.signal, signal);
  let stored: StoredVisualSettings;
  try {
    stored = await atAccountHome<StoredVisualSettings>(
      account,
      owner,
      async () => ({
        home: 'core' as const,
        document: await readAccountSettingDocument('visual', { signal: readSignal }),
      }),
      () => ({ home: 'browser' as const }),
      true
    );
  } catch (e) {
    signal?.throwIfAborted();
    if (!(e instanceof AccountChangedError))
      console.warn('Failed to load visual settings from Velvet Core:', e);
    return null;
  } finally {
    dispose();
  }
  signal?.throwIfAborted();
  if (!accountCurrent(account) || lastAccountDigest() !== owner) return null;
  if (stored.home === 'browser' || !stored.document.stored)
    return getVisualSettingsFromLocalStorage(owner);
  const settings = parseCoreVisualSettings(stored.document.fields, owner);
  if (!settings) {
    console.warn('Velvet Core holds visual settings this version cannot read; keeping them.');
    return null;
  }
  debugLog('Loaded visual settings from Velvet Core:', settings);
  publishVisualSettings(owner, settings, ticket, account);
  return settings;
};

/**
 * The settings to show for an account before its load answers: its own tab cache, else this
 * browser's settings for it. Until its digest is known it shows this browser's signed-out
 * settings, never another account's.
 */
export const getVisualSettingsForAccount = (subject: string | null): VisualSettings => {
  const digest = subject ? knownSubjectDigest(subject) : null;
  return subject && !digest ? getVisualSettingsFromLocalStorage(null) : shownSettings(digest);
};

/** The settings to show before a load answers: the account's tab cache, else this browser. */
export const getVisualSettingsSync = (): VisualSettings => shownSettings(lastAccountDigest());

const shownSettings = (digest: string | null): VisualSettings => {
  try {
    const cached = digest ? sessionStorage.getItem(cacheKey(digest)) : null;
    if (cached) {
      const parsedCache = parseVisualSettingsCache(cached);
      if (parsedCache) {
        return mergeVisualSettings(parsedCache);
      }
    }
  } catch {
    /* Core and this browser remain available asynchronously. */
  }
  return getVisualSettingsFromLocalStorage(digest);
};

// Saves and the migration run one at a time, in the order the user made them, so an older
// change can never finish after a newer one. Each belongs to the account captured when it
// was made; once that account is no longer current, a queued one is dropped unwritten.
let writes: Promise<unknown> = Promise.resolve();
const inOrder = <T>(operation: () => Promise<T>): Promise<T> => {
  const run = writes.then(operation, operation);
  writes = run.catch(() => undefined);
  return run;
};

const changedFields = (settings: Partial<VisualSettings>): Partial<VisualSettings> => {
  const fields: Partial<VisualSettings> = { ...settings };
  delete fields.updatedAt;
  for (const key of Object.keys(fields) as (keyof VisualSettings)[])
    if (fields[key] === undefined) delete fields[key];
  if (fields.excludedEntities)
    fields.excludedEntities = normalizeExcludedEntities(fields.excludedEntities);
  return fields;
};

// The tab cache only shows what Core acknowledged, for the account still current.
const publishPatched = (
  digest: string,
  stored: PatchedAccountSetting | null,
  ticket: number,
  account: AccountToken
): VisualSettings | null => {
  if (!stored?.acknowledged || !accountCurrent(account)) return null;
  const settings = parseCoreVisualSettings(stored.fields, digest);
  if (settings) publishVisualSettings(digest, settings, ticket, account);
  return settings;
};

const reportDropped = (action: string, error: unknown): void => {
  if (error instanceof AccountChangedError)
    console.warn(`Visual settings ${action} stopped: the account changed meanwhile.`);
  else console.warn(`Failed to ${action} visual settings through Velvet Core:`, error);
};

/** One edit of an exclusion list: add an entity, or remove one by id. */
export type ExcludedEntitiesEdit =
  { type: ExcludedEntityType; add: ExcludedEntity } | { type: ExcludedEntityType; remove: string };

/** One change a display replays: a field set, an exclusion edit, or fields set whole. */
export type VisualSettingsShownChange =
  | { field: Exclude<keyof VisualSettings, 'excludedEntities' | 'updatedAt'>; value: unknown }
  | { field: 'excludedEntities'; exclusion: ExcludedEntitiesEdit }
  | { whole: Partial<VisualSettings> };

/** Applies one change over shown settings. */
export const applyVisualSettingsChange = (
  settings: VisualSettings,
  change: VisualSettingsShownChange
): VisualSettings => {
  if ('whole' in change) return { ...settings, ...change.whole };
  if (change.field !== 'excludedEntities') return { ...settings, [change.field]: change.value };
  const { exclusion } = change;
  return {
    ...settings,
    excludedEntities:
      'add' in exclusion
        ? addExcludedEntity(settings.excludedEntities, exclusion.type, exclusion.add)
        : removeExcludedEntity(settings.excludedEntities, exclusion.type, exclusion.remove),
  };
};

/** A change the account journal holds for the visual settings, by its sequence. */
export interface QueuedVisualSettingsChange {
  sequence: number;
  changes: VisualSettingsShownChange[];
}

/**
 * The visual settings of an account as a display needs them: `confirmed` is what the account
 * holds where it is stored (the server's acknowledged document, kept apart from this browser's
 * journal; or this browser's settings at a browser home), or null when that is not known.
 * `queued` are the changes the journal will still send, in order; `stopped` the sequences of
 * changes it gave up on.
 */
export interface VisualSettingsState {
  confirmed: VisualSettings | null;
  /** The fields the acknowledged document itself holds (no defaults, nothing from this
   * browser): what decides whether it shows a change. Null when not known. */
  acknowledged: Record<string, unknown> | null;
  queued: QueuedVisualSettingsChange[];
  stopped: number[];
}

const queuedChanges = (entry: QueuedSettingChange): VisualSettingsShownChange[] => {
  if (!entry.patch) {
    const stored = entry.value?.value;
    const whole = parseVisualSettingsPatch(stored, { requireUpdatedAt: false });
    return whole ? [{ whole }] : [];
  }
  const set = parseVisualSettingsPatch(entry.patch.set, { requireUpdatedAt: false }) ?? {};
  const changes: VisualSettingsShownChange[] = [];
  for (const [field, value] of Object.entries(set) as [keyof VisualSettings, unknown][]) {
    if (field === 'updatedAt') continue;
    if (field === 'excludedEntities')
      changes.push({ whole: { excludedEntities: value as ExcludedEntities } });
    else changes.push({ field, value });
  }
  for (const edit of entry.patch.members ?? []) {
    const type = EXCLUDED_ENTITY_TYPES.find((item) => item === edit.list);
    if (edit.field !== 'excludedEntities' || !type) continue;
    if ('remove' in edit)
      changes.push({ field: 'excludedEntities', exclusion: { type, remove: edit.remove } });
    else if (typeof edit.add.name === 'string')
      changes.push({
        field: 'excludedEntities',
        exclusion: { type, add: { id: edit.add.id, name: edit.add.name } },
      });
  }
  return changes;
};

/**
 * Reads the visual settings state to display for the current account. Resolves null when
 * nothing usable came back (see loadVisualSettings).
 */
export const loadVisualSettingsState = async (
  options: { signal?: AbortSignal } = {}
): Promise<VisualSettingsState | null> => {
  const { signal } = options;
  const account = captureAccount();
  let digest: string | null;
  try {
    digest = await resolveOperationAccount(account);
  } catch (e) {
    console.warn('Failed to resolve the account for its visual settings:', e);
    return null;
  }
  signal?.throwIfAborted();
  if (!digest)
    return {
      confirmed: getVisualSettingsFromLocalStorage(null),
      acknowledged: null,
      queued: [],
      stopped: [],
    };
  const owner = digest;
  const ticket = takeTicket();
  const { signal: readSignal, dispose } = linkAbortSignals(account.signal, signal);
  let stored: { home: 'core'; state: AccountSettingState } | { home: 'browser' };
  try {
    stored = await atAccountHome<typeof stored>(
      account,
      owner,
      async () => ({
        home: 'core' as const,
        state: await readAccountSettingState('visual', { signal: readSignal }),
      }),
      () => ({ home: 'browser' as const }),
      true
    );
  } catch (e) {
    signal?.throwIfAborted();
    if (!(e instanceof AccountChangedError))
      console.warn('Failed to load visual settings from Velvet Core:', e);
    return null;
  } finally {
    dispose();
  }
  signal?.throwIfAborted();
  if (!accountCurrent(account) || lastAccountDigest() !== owner) return null;
  if (stored.home === 'browser')
    return {
      confirmed: getVisualSettingsFromLocalStorage(owner),
      acknowledged: null,
      queued: [],
      stopped: [],
    };
  const { state } = stored;
  let confirmed: VisualSettings | null = null;
  if (state.known && !state.stored) confirmed = getVisualSettingsFromLocalStorage(owner);
  else if (state.known) {
    // An unreadable document keeps the confirmed settings shown (null), but what the journal
    // holds and has stopped is still reported.
    confirmed = parseCoreVisualSettings(state.fields, owner);
    if (!confirmed)
      console.warn('Velvet Core holds visual settings this version cannot read; keeping them.');
  }
  const queued = state.queued
    .filter((entry) => !entry.stopped)
    .map((entry) => ({ sequence: entry.sequence, changes: queuedChanges(entry) }));
  const stopped = state.queued.filter((entry) => entry.stopped).map((entry) => entry.sequence);
  // The tab cache holds only the acknowledged document; queued changes are not confirmed.
  if (confirmed) publishVisualSettings(owner, confirmed, ticket, account);
  const acknowledged = !state.known ? null : state.stored ? (state.fields ?? {}) : {};
  return { confirmed, acknowledged, queued, stopped };
};

/**
 * How a settings write ended: `saved` once its home acknowledged it (Core, or this
 * browser's storage); `queued` when the account journal holds it to send later; `failed`
 * when it was not saved (an error, or the account changed meanwhile). `settings` is what the
 * account then holds, when known.
 */
export interface VisualSettingsWrite {
  outcome: 'saved' | 'queued' | 'failed';
  settings: VisualSettings | null;
  /** The account journal's sequence for the change, when the journal took it. */
  sequence?: number;
}

type VisualSettingsChange = { set: Partial<VisualSettings> } | { exclusion: ExcludedEntitiesEdit };

const browserChange = (current: VisualSettings, change: VisualSettingsChange) =>
  'set' in change
    ? change.set
    : {
        excludedEntities:
          'add' in change.exclusion
            ? addExcludedEntity(
                current.excludedEntities,
                change.exclusion.type,
                change.exclusion.add
              )
            : removeExcludedEntity(
                current.excludedEntities,
                change.exclusion.type,
                change.exclusion.remove
              ),
      };

// One write for the account captured now. Scalar fields are set; an exclusion edit is a list
// membership edit, applied over the list the account holds where it is written, so other
// edits of the list (another tab, another device) are kept.
const writeVisualSettings = (change: VisualSettingsChange): Promise<VisualSettingsWrite> => {
  const account = captureAccount();
  const updatedAt = Date.now();
  const failed: VisualSettingsWrite = { outcome: 'failed', settings: null };
  return inOrder(async (): Promise<VisualSettingsWrite> => {
    try {
      if (!accountCurrent(account)) throw new AccountChangedError();
      const saveInBrowser = (digest: string | null) => {
        const fields = changedFields(
          browserChange(getVisualSettingsFromLocalStorage(digest), change)
        );
        saveVisualSettingsToLocalStorage(fields, digest);
        return getVisualSettingsFromLocalStorage(digest);
      };
      if (!account.subject) {
        // Signed-out use only once the tab knows it is signed out: while its session is being
        // verified, or signing out, a change belongs to no account and is not saved anywhere.
        if (!account.settled) throw new AccountChangedError();
        return { outcome: 'saved', settings: saveInBrowser(null) };
      }
      const digest = await subjectDigest(account.subject);
      const ticket = takeTicket();
      const patch: AccountSyncSettingPatch =
        'set' in change
          ? { set: { ...changedFields(change.set), updatedAt } }
          : {
              set: { updatedAt },
              members: [
                'add' in change.exclusion
                  ? {
                      field: 'excludedEntities',
                      list: change.exclusion.type,
                      add: { id: change.exclusion.add.id, name: change.exclusion.add.name },
                    }
                  : {
                      field: 'excludedEntities',
                      list: change.exclusion.type,
                      remove: change.exclusion.remove,
                    },
              ],
            };
      const home: { browser: VisualSettings | null } = { browser: null };
      const stored = await atAccountHome(
        account,
        digest,
        () => patchAccountSetting('visual', patch, { account }),
        () => {
          home.browser = saveInBrowser(digest);
          return null;
        }
      );
      // A response can complete after the account changed; it is never published then.
      if (!accountCurrent(account)) throw new AccountChangedError();
      if (home.browser) return { outcome: 'saved', settings: home.browser };
      // A patch the journal gave up on (a conflict it shows for a decision) is not saved.
      if (stored?.conflicted) return { ...failed, sequence: stored.sequence };
      if (!stored?.acknowledged)
        return { outcome: 'queued', settings: null, sequence: stored?.sequence };
      const settings = publishPatched(digest, stored, ticket, account);
      debugLog('Visual settings saved through Velvet Core');
      return { outcome: 'saved', settings, sequence: stored.sequence };
    } catch (e) {
      reportDropped('save', e);
      return failed;
    }
  });
};

/**
 * Saves the fields the user changed, for the account signed in when they changed them. A
 * signed-in account's Core document gets exactly these fields; every other field stays as
 * Core holds it.
 */
export const saveVisualSettings = (
  settings: Partial<VisualSettings>
): Promise<VisualSettingsWrite> => writeVisualSettings({ set: settings });

/** Adds or removes one excluded entity, over the list the account holds when it is written. */
export const editExcludedEntities = (edit: ExcludedEntitiesEdit): Promise<VisualSettingsWrite> =>
  writeVisualSettings({ exclusion: edit });

/**
 * Gives a signed-in account's Core document the settings this browser shows for each field
 * Core does not hold yet. It never replaces a field Core holds. Returns true only once Core
 * acknowledged the fields it gained and a read shows them; otherwise it can run again.
 */
export const migrateVisualSettingsToCore = (): Promise<boolean> => {
  const account = captureAccount();
  return inOrder(async () => {
    try {
      if (!accountCurrent(account)) throw new AccountChangedError();
      if (!account.subject) return false;
      const digest = await subjectDigest(account.subject);
      const ticket = takeTicket();
      const stored = await atAccountHome(
        account,
        digest,
        () =>
          patchAccountSetting(
            'visual',
            { set: { ...getVisualSettingsFromLocalStorage(digest) }, onlyMissing: true },
            { account, readBack: true }
          ),
        () => null
      );
      if (!accountCurrent(account)) throw new AccountChangedError();
      publishPatched(digest, stored, ticket, account);
      return !!stored && stored.changed && stored.acknowledged;
    } catch (e) {
      reportDropped('migration', e);
      return false;
    }
  });
};
