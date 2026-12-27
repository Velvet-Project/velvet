import { configService } from '../config/runtime';
import {
  readAccountSettingDocument,
  patchAccountSetting,
  accountSyncAvailable,
  accountSettingsCacheKey,
  accountCurrent,
  captureAccount,
  AccountChangedError,
  type AccountToken,
} from '../modules/user-data/accountSync';
import {
  accountStorageKey,
  knownSubjectDigest,
  subjectDigest,
} from '../modules/user-data/accountBuckets';
import {
  inUserDataHome,
  lastUserDataHomeFor,
  type UserDataScope,
} from '../modules/user-data/userDataHome';
import { serverHoldsNoUserData } from '../modules/user-data/accountState';
import { awaitSessionMode, knownFor } from '../modules/user-data/sessionMode';
import { readPersonalizationPinRequired } from '../platform/velvet/personalizationPinSdk';
import {
  observePersonalizationMode,
  personalizationPinRequiredFor,
  recordPersonalizationPinRequired,
  shownMode,
  unlockPersonalizationFor,
} from './personalizationLock';

const debugLog = (...args: unknown[]) => {
  if (import.meta.env.DEV) {
    console.log(...args);
  }
};

export type RecommendationMode = 'off' | 'local' | 'account';

export interface UserPreferences {
  recommendationMode: RecommendationMode;
  dataRetention: 'session' | 'persistent';
  analyticsOptIn: boolean;
  createdAt: number;
  updatedAt: number;
}

export const DEFAULT_USER_PREFERENCES: UserPreferences = {
  recommendationMode: 'off', // Opt-out by default
  dataRetention: 'session',
  analyticsOptIn: false,
  createdAt: Date.now(),
  updatedAt: Date.now(),
};

// Preferences belong to one account, like visual settings. A signed-in account whose Core holds
// user data keeps them in Core, written as field patches over the document Core holds for that
// account; every other account keeps them in this browser, in its own bucket, and signed-out
// use under the base key. An account without preferences of its own starts from this browser's
// signed-out ones. A per-tab cache, also per account, serves synchronous readers of Core
// preferences; signed-out use has none.
//
// Every read, merge and write names its account explicitly: the account a change or load was
// made for (captured before anything else) and that account's bucket digest. Nothing reads or
// writes "the current" bucket, and every step after an await checks that the account is still
// the current one.
const PREFERENCES_KEY = 'userPreferences';
const PREFERENCES_CACHE_KEY = 'userPreferencesCache';

/** One account's preferences storage: the account, and its bucket digest (null: signed out). */
interface PreferencesAccount {
  token: AccountToken;
  digest: string | null;
}

// The account's storage, known synchronously, or null: the tab does not know its account yet
// (being verified, or signing out), or the account's digest was not computed yet.
const knownAccount = (token: AccountToken): PreferencesAccount | null => {
  if (!token.subject) return token.settled ? { token, digest: null } : null;
  const digest = knownSubjectDigest(token.subject);
  return digest ? { token, digest } : null;
};
// The account's storage once its digest is computed; the account must still be current.
const resolveAccount = async (token: AccountToken): Promise<PreferencesAccount> => {
  if (!accountCurrent(token) || (!token.subject && !token.settled)) throw new AccountChangedError();
  const digest = token.subject ? await subjectDigest(token.subject) : null;
  if (!accountCurrent(token)) throw new AccountChangedError();
  return { token, digest };
};

// A storage read that never throws: undefined when the browser refuses its storage (a
// SecurityError, for example), which callers treat as preferences not known.
const readItem = (storage: () => Storage, key: string): string | null | undefined => {
  try {
    return storage().getItem(key);
  } catch {
    return undefined;
  }
};
// A stored document's fields, null when there is none, or 'malformed' when one is present but is
// not a preferences document (bad JSON, not an object, or a field of the wrong kind). A
// malformed document is not known preferences: it is never read as the defaults.
const MALFORMED = 'malformed' as const;
const validFields = (value: Record<string, unknown>): boolean =>
  (value.recommendationMode === undefined ||
    ['off', 'local', 'account'].includes(value.recommendationMode as string)) &&
  (value.dataRetention === undefined ||
    ['session', 'persistent'].includes(value.dataRetention as string)) &&
  (value.analyticsOptIn === undefined || typeof value.analyticsOptIn === 'boolean') &&
  (value.createdAt === undefined || typeof value.createdAt === 'number') &&
  (value.updatedAt === undefined || typeof value.updatedAt === 'number');
const parsePreferences = (
  stored: string | null
): Partial<UserPreferences> | null | typeof MALFORMED => {
  // Only a missing item is absent; a stored empty string is a malformed document.
  if (stored === null) return null;
  try {
    const parsed: unknown = JSON.parse(stored);
    return parsed &&
      typeof parsed === 'object' &&
      !Array.isArray(parsed) &&
      validFields(parsed as Record<string, unknown>)
      ? (parsed as Partial<UserPreferences>)
      : MALFORMED;
  } catch (e) {
    console.warn('Failed to parse user preferences:', e);
    return MALFORMED;
  }
};

// Whether Core is this account's home: its journal is admitted, or the latest home resolution
// for this very account found Core. Only then does the per-tab Core cache speak for it.
const coreHome = (account: PreferencesAccount): boolean =>
  account.digest !== null &&
  ((accountCurrent(account.token) && accountSyncAvailable()) ||
    lastUserDataHomeFor(account.digest, 'preferences') === 'core');

// The per-tab cache of an account's Core preferences. A journal-admitted account's cache is
// named by its journal generation (retired with it); only while that account is current.
const cacheKeyOf = (account: PreferencesAccount): string | null => {
  if (account.digest === null) return null;
  const journal = accountCurrent(account.token)
    ? accountSettingsCacheKey(PREFERENCES_CACHE_KEY)
    : null;
  return journal ?? accountStorageKey(PREFERENCES_CACHE_KEY, account.digest);
};
const readCache = (account: PreferencesAccount): Partial<UserPreferences> | null => {
  if (!coreHome(account)) return null;
  const key = cacheKeyOf(account);
  const cached = key ? parsePreferences(readItem(() => sessionStorage, key) ?? null) : null;
  return cached === MALFORMED ? null : cached;
};
// Cache writes are ordered by the ticket of the operation that made them: a load or save that
// began earlier never replaces what a later one published.
let tickets = 0;
const takeTicket = (): number => ++tickets;
const publishedTickets = new Map<string, number>();
const writeCache = (
  account: PreferencesAccount,
  preferences: UserPreferences,
  ticket: number
): void => {
  const key = cacheKeyOf(account);
  if (!key || (publishedTickets.get(key) ?? 0) > ticket) return;
  publishedTickets.set(key, ticket);
  try {
    sessionStorage.setItem(key, JSON.stringify(preferences));
  } catch {
    // The cache is an optimization; Core or this browser still holds the preferences.
  }
};
// The browser became this account's home: a Core cache from before no longer speaks for it.
const dropCache = (digest: string): void => {
  try {
    sessionStorage.removeItem(accountStorageKey(PREFERENCES_CACHE_KEY, digest));
  } catch {
    // Nothing cached is reachable then either.
  }
};

// What this browser holds for an account: its own bucket, or else signed-out use's. Null when
// the browser's storage cannot be read.
const browserPreferencesOf = (digest: string | null): UserPreferences | null => {
  const ownRaw =
    digest === null
      ? null
      : readItem(() => localStorage, accountStorageKey(PREFERENCES_KEY, digest));
  if (ownRaw === undefined) return null;
  const own = parsePreferences(ownRaw);
  if (own === MALFORMED) return null;
  if (own) return { ...DEFAULT_USER_PREFERENCES, ...own };
  const signedOutRaw = readItem(() => localStorage, PREFERENCES_KEY);
  if (signedOutRaw === undefined) return null;
  const signedOut = parsePreferences(signedOutRaw);
  if (signedOut === MALFORMED) return null;
  return { ...DEFAULT_USER_PREFERENCES, ...(signedOut ?? {}) };
};
// A change the user made replaces a malformed document (over the defaults); storage that cannot
// be written fails here.
const storeInBucket = (digest: string | null, change: Partial<UserPreferences>): void => {
  // Switching off here relocks this device.
  if (change.recommendationMode === 'off') observePersonalizationMode(digest, 'off');
  const current = browserPreferencesOf(digest) ?? DEFAULT_USER_PREFERENCES;
  localStorage.setItem(
    accountStorageKey(PREFERENCES_KEY, digest),
    JSON.stringify({ ...current, ...change })
  );
  if (digest !== null) dropCache(digest);
};

// The preferences one account shows, or null while they are not known: signed-out use's are
// this browser's; a signed-in account's are its Core preferences read in this tab when Core is
// its home, or this browser's when the browser is. A signed-in account whose home is not
// resolved yet, or whose Core preferences were not read yet, has none known; nor does
// storage this browser cannot read.
const storedPreferencesOf = (account: PreferencesAccount): UserPreferences | null => {
  if (account.digest === null) return browserPreferencesOf(null);
  if (coreHome(account)) {
    const cached = readCache(account);
    return cached ? { ...DEFAULT_USER_PREFERENCES, ...cached } : null;
  }
  return lastUserDataHomeFor(account.digest, 'preferences') === 'browser'
    ? browserPreferencesOf(account.digest)
    : null;
};
// What this device shows: the stored preferences, with the device-local personalization lock rule
// applied to the mode (personalizationLock.ts). A pure read: it never sets or clears the lock.
// Writes only ever send changed fields, so a mode shown "off" by the lock never overwrites the
// account's stored mode.
const preferencesOf = (account: PreferencesAccount): UserPreferences | null => {
  const stored = storedPreferencesOf(account);
  if (!stored) return null;
  const mode = shownMode(account.digest, stored.recommendationMode);
  return mode === stored.recommendationMode ? stored : { ...stored, recommendationMode: mode };
};

/** The account a personalization PIN check is made for, captured when the check starts. */
export type PersonalizationAccount = AccountToken;
export const capturePersonalizationAccount = (): PersonalizationAccount => captureAccount();
/** Whether the account a check was made for is still the one signed in. */
export const personalizationAccountCurrent = (account: PersonalizationAccount): boolean =>
  accountCurrent(account);

// The PIN status reads of each account in this tab that are still waiting. Every caller waits for
// the latest read started, not its own: only that read's outcome (an answer, or a failure) is
// recorded and given to all of them, and an older read's outcome is dropped whenever it arrives.
// Otherwise an earlier "not required" answered after a later "required" would unlock without the
// PIN, and an older request that stalls or fails would hold or fail its caller after the latest
// one had answered.
interface PinStatusReads {
  latest: number;
  outcome: Promise<boolean>;
  settle: (outcome: { required: boolean } | { error: unknown }) => void;
}
let pinStatusSequence = 0;
const waitingPinStatusReads = new Map<string, PinStatusReads>();

/**
 * Reads Core's PIN status for an account (captured by the caller when its check starts; the
 * account signed in now by default), records it for that account, and when what this device shows
 * may change has the preferences shown again. A read started later for the account supersedes
 * this one: this call then answers what the latest read answers, or throws what it throws, and
 * this read's own outcome is never recorded. Throws AccountChangedError, recording nothing, when
 * the account changed while the latest read was pending; otherwise throws what that read throws.
 */
export const learnPersonalizationPinRequired = (
  token: PersonalizationAccount = captureAccount()
): Promise<boolean> => {
  const key = token.subject ?? '';
  const sequence = ++pinStatusSequence;
  let reads = waitingPinStatusReads.get(key);
  if (reads) reads.latest = sequence;
  else {
    let settle!: PinStatusReads['settle'];
    const outcome = new Promise<boolean>((resolve, reject) => {
      settle = (result) => ('error' in result ? reject(result.error) : resolve(result.required));
    });
    reads = { latest: sequence, outcome, settle };
    waitingPinStatusReads.set(key, reads);
  }
  const waiting = reads;
  // Settles every waiting caller, once, if this is still the latest read started.
  const finish = (result: { required: boolean } | { error: unknown }): boolean => {
    if (waitingPinStatusReads.get(key) !== waiting || waiting.latest !== sequence) return false;
    waitingPinStatusReads.delete(key);
    waiting.settle(result);
    return true;
  };
  readPersonalizationPinRequired().then(
    (required) => {
      if (waitingPinStatusReads.get(key) !== waiting || waiting.latest !== sequence) return;
      if (!accountCurrent(token)) {
        finish({ error: new AccountChangedError() });
        return;
      }
      const account = knownAccount(token);
      const changed = account ? recordPersonalizationPinRequired(account.digest, required) : false;
      finish({ required });
      if (changed) window.dispatchEvent(new Event('userPreferencesChanged'));
    },
    (error: unknown) => {
      finish({ error });
    }
  );
  return waiting.outcome;
};

// Preference writes and the migration of one account run one at a time, in the order they
// were made, like visual settings: an earlier change never lands after a later one.
const queues = new Map<string, Promise<unknown>>();
const inOrder = <T>(token: AccountToken, operation: () => Promise<T>): Promise<T> => {
  const key = token.subject ?? '';
  const run = (queues.get(key) ?? Promise.resolve()).then(operation, operation);
  const settled = run.catch(() => undefined);
  queues.set(key, settled);
  void settled.then(() => {
    if (queues.get(key) === settled) queues.delete(key);
  });
  return run;
};

// Runs at the home of one account: its Core (through the journal when admitted for it), or
// this browser. Both check that the home was resolved for that very account and that it is
// still the current one; the home lookup ends with the account.
const atAccountHome = async <T>(
  account: PreferencesAccount,
  core: () => Promise<T>,
  browser: () => T,
  pinnedRead = false
): Promise<T> => {
  if (!accountCurrent(account.token)) throw new AccountChangedError();
  // The journal admitted now belongs to the current account, which is this one.
  if (account.digest !== null && accountSyncAvailable()) return core();
  const sameAccount = (scope: UserDataScope) => {
    if (scope.account !== account.digest || !accountCurrent(account.token))
      throw new AccountChangedError();
  };
  return (await inUserDataHome(
    async (scope) => {
      sameAccount(scope);
      return core();
    },
    (scope) => {
      sameAccount(scope);
      return browser();
    },
    { pinnedRead, account: account.token, collection: 'preferences' }
  )) as T;
};

// Publishes Core preferences for the account they were read or written for, while it is current.
// A completed read publishes even an empty document (`read`): the account holds the defaults.
// Every published document is an observation of the account for the device lock: an "off" this
// device had not observed before its unlock relocks it (personalizationLock.ts).
const publishCore = (
  account: PreferencesAccount,
  fields: Record<string, unknown>,
  ticket: number,
  read = false
): void => {
  if (!read && !Object.keys(fields).length) return;
  const preferences = { ...DEFAULT_USER_PREFERENCES, ...(fields as Partial<UserPreferences>) };
  // Any observed "off" of the account relocks this device, whichever account is current now.
  observePersonalizationMode(account.digest, preferences.recommendationMode);
  if (!accountCurrent(account.token)) return;
  writeCache(account, preferences, ticket);
};

// Unlocks this device for an account once its "on" write was stored, while it is still current.
// It runs inside the account's ordered queue right after the write, so every read of that account
// this tab issued before the write has already been answered (and any "off" it saw already
// relocked) before the unlock exists; reads issued after it see the stored "on".
const unlockWhenStored = (account: PreferencesAccount): void => {
  if (!accountCurrent(account.token)) return;
  unlockPersonalizationFor(account.digest);
  window.dispatchEvent(new Event('userPreferencesChanged'));
};

// Stores a change at the home of the account it was made for: the changed fields only, as a
// patch over the document Core holds for it, or merged into its own bucket. `unlock`: the change
// is the personalization switch's "on" write after the PIN.
const storeChange = (
  token: AccountToken,
  change: Partial<UserPreferences>,
  ticket: number,
  unlock = false
): Promise<void> =>
  inOrder(token, async () => {
    const account = await resolveAccount(token);
    if (account.digest === null) {
      storeInBucket(null, change);
      if (unlock) unlockWhenStored(account);
      return;
    }
    await atAccountHome(
      account,
      async () => {
        const stored = await patchAccountSetting(
          'preferences',
          { set: { ...change } },
          { account: token }
        );
        publishCore(account, stored.fields, ticket);
      },
      () => storeInBucket(account.digest, change)
    );
    if (unlock) unlockWhenStored(account);
  });

/**
 * The preferences of the account this tab is signed in as now, or null while they are not
 * known: the tab does not know its account yet (its session is being verified, or signing out),
 * the account's bucket was not resolved yet, or the browser's storage cannot be read. A caller
 * that acts on a preference (clearing history, a session mode) must wait for a known value.
 */
export const readUserPreferences = (): UserPreferences | null =>
  readKnownPreferences()?.preferences ?? null;

/** Known preferences, with the account they belong to. */
export interface KnownPreferences {
  preferences: UserPreferences;
  account: AccountToken;
  /** The mode may be "off" only for now: the account's own is on and the PIN status is not known
   * yet, or the server refused to answer and the browser's own preferences stand in. */
  provisional: boolean;
}
const knownOf = (account: PreferencesAccount | null): KnownPreferences | null => {
  const preferences = account ? preferencesOf(account) : null;
  return account && preferences
    ? {
        preferences,
        account: account.token,
        provisional:
          account.digest !== null &&
          ((personalizationPinRequiredFor(account.digest) === null &&
            preferences.recommendationMode !== storedPreferencesOf(account)?.recommendationMode) ||
            !(coreHome(account) || serverHoldsNoUserData())),
      }
    : null;
};
/** The current account's known preferences and that account, or null (see readUserPreferences). */
export const readKnownPreferences = (): KnownPreferences | null =>
  knownOf(knownAccount(captureAccount()));

/** The current account's known preferences once its bucket is resolved, or null when its
 * account is not known (or changed meanwhile) or its preferences are not known. */
export const resolveUserPreferences = async (): Promise<KnownPreferences | null> => {
  const token = captureAccount();
  try {
    return knownOf(await resolveAccount(token));
  } catch {
    return null;
  }
};

/** The current account's preferences for display; the defaults while they are not known
 * (see readUserPreferences). Never throws. */
export const getUserPreferences = (): UserPreferences =>
  readUserPreferences() ?? DEFAULT_USER_PREFERENCES;

/**
 * Changes some preferences for the account signed in when the change is made, or for `forAccount`
 * (a change completing a check made for that account): then it throws AccountChangedError,
 * changing nothing, unless that account is still the one signed in. Only the changed fields are
 * written, at that account's home; the result is what that account now shows.
 */
export const setUserPreferences = (
  preferences: Partial<UserPreferences>,
  forAccount?: PersonalizationAccount,
  options: { unlockPersonalization?: boolean } = {}
) => {
  // The personalization switch after the PIN: this device is unlocked for the account once
  // the "on" write is stored, never before.
  const unlock =
    !!options.unlockPersonalization &&
    (preferences.recommendationMode === 'local' || preferences.recommendationMode === 'account');
  if (forAccount && !accountCurrent(forAccount)) throw new AccountChangedError();
  const token = forAccount ?? captureAccount();
  const ticket = takeTicket();
  const change: Partial<UserPreferences> = { ...preferences, updatedAt: Date.now() };
  const account = knownAccount(token);
  // Switching personalization off on this device relocks it at once, whatever its home.
  if (account && change.recommendationMode === 'off')
    observePersonalizationMode(account.digest, 'off');
  const shown = account ? preferencesOf(account) : null;
  const updated = { ...(shown ?? DEFAULT_USER_PREFERENCES), ...change };
  // The Core cache holds what Core stores, never a mode only the device lock shows.
  const stored = account ? storedPreferencesOf(account) : null;
  const storedUpdated = { ...(stored ?? DEFAULT_USER_PREFERENCES), ...change };
  if (account) {
    // This browser's bucket is written at once where this account's home is known to be the
    // browser (always for signed-out use), its storage is readable and nothing earlier is still
    // being written for it. A Core home shows the change at once through the account's own
    // cache while the patch is sent.
    const inBrowser =
      account.digest === null ||
      (lastUserDataHomeFor(account.digest, 'preferences') === 'browser' && !accountSyncAvailable());
    if (inBrowser && shown && !queues.has(token.subject ?? '')) {
      try {
        storeInBucket(account.digest, change);
        if (unlock) unlockWhenStored(account);
      } catch (e) {
        console.warn('Failed to save preferences:', e);
      }
      return updated;
    }
    if (coreHome(account)) writeCache(account, storedUpdated, ticket);
  }
  storeChange(token, change, ticket, unlock).catch((e) =>
    console.warn('Failed to save preferences:', e)
  );
  return updated;
};

/** Forgets the preferences this browser holds for the account signed in now. */
export const resetUserPreferences = () => {
  const account = knownAccount(captureAccount());
  if (account) {
    try {
      localStorage.removeItem(accountStorageKey(PREFERENCES_KEY, account.digest));
      const key = cacheKeyOf(account);
      if (key) sessionStorage.removeItem(key);
    } catch {
      // Unreadable storage holds nothing this tab can reach.
    }
  }
  return DEFAULT_USER_PREFERENCES;
};

/** Why and when the setting could last not be read, for whoever asks again. */
export let settingFailure: { error: unknown; at: number } | undefined;

/**
 * Loads the signed-in account's preferences from its home: Velvet Core when Core holds them,
 * else this browser. On completion, for the account it was made for, it says so
 * (`userPreferencesChanged`), so a provider shows what that account holds, whichever home.
 * `saveWaits`: saves wait for this read (awaitSessionMode); not when it only asks again.
 */
export const loadPreferencesFromCore = async (saveWaits = true): Promise<UserPreferences> => {
  const token = captureAccount();
  const ticket = takeTicket();
  if (saveWaits) awaitSessionMode(10_000);
  try {
    // In order with this account's writes: a change made before the load is written before the
    // load reads, so the load never publishes a document older than it.
    const shown = await inOrder(token, async () => {
      const account = await resolveAccount(token);
      if (account.digest !== null) {
        const document = await atAccountHome(
          account,
          async () => readAccountSettingDocument('preferences'),
          () => undefined,
          true
        );
        if (!accountCurrent(token)) throw new AccountChangedError();
        // Only asked again, and certain meanwhile, by the person's switch for example: that holds,
        // and nothing at all follows from this answer.
        if (!saveWaits && knownFor === token.epoch) return undefined;
        // Core answered for this account: a missing document, or an object with no preferences,
        // holds the defaults. A stored value that is not an object is not known preferences.
        if (document === undefined) dropCache(account.digest);
        else if (!document.stored) publishCore(account, {}, ticket, true);
        else if (document.fields) publishCore(account, document.fields, ticket, true);
      }
      return preferencesOf(account);
    });
    if (shown !== undefined)
      window.dispatchEvent(new CustomEvent('userPreferencesChanged', { detail: 'loaded' }));
    if (shown) return shown;
  } catch (error) {
    settingFailure = { error, at: Date.now() };
    console.warn('Failed to load preferences from Velvet Core:', error);
  } finally {
    // Known by now, or it cannot be read: then the stored mode decides.
    if (saveWaits && accountCurrent(token)) awaitSessionMode(0);
  }
  return getUserPreferences();
};

/**
 * Check if the download feature is enabled (default: false)
 * Set VITE_ENABLE_DOWNLOADS=true to enable
 */
export const isDownloadsEnabled = (): boolean => {
  return configService.getConfigSync().VITE_ENABLE_DOWNLOADS;
};

/**
 * Gives a signed-in account's Core document the preferences this browser holds for that
 * account, for each field Core does not hold yet, unless personalization is off here; it never
 * replaces a field Core holds. Runs at that account's home with the save path's checks, in
 * order with that account's preference writes. Returns true when Core gained fields and a read
 * shows them.
 */
export const migratePreferencesToCore = (): Promise<boolean> => {
  const token = captureAccount();
  const ticket = takeTicket();
  return inOrder(token, async () => {
    try {
      const account = await resolveAccount(token);
      if (account.digest === null) return false;
      const seed = browserPreferencesOf(account.digest);
      if (!seed || seed.recommendationMode === 'off') return false;
      return await atAccountHome(
        account,
        async () => {
          const stored = await patchAccountSetting(
            'preferences',
            { set: { ...seed }, onlyMissing: true },
            { account: token, readBack: true }
          );
          if (!accountCurrent(token)) throw new AccountChangedError();
          publishCore(account, stored.fields, ticket);
          window.dispatchEvent(new Event('userPreferencesChanged'));
          if (stored.changed && stored.acknowledged) debugLog('Preferences seeded in Velvet Core');
          return stored.changed && stored.acknowledged;
        },
        () => false
      );
    } catch (e) {
      console.warn('Failed to migrate preferences into Velvet Core:', e);
    }
    return false;
  });
};
