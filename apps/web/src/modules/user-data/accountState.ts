import type { OfflineSyncSession } from '../../platform/velvet/offline/syncSession';
import type {
  AccountSyncTarget,
  EffectiveClientPolicy,
  UserDataCapabilities,
} from '../../platform/velvet/generated';

// The account this tab is signed in as, and what it may do: the synchronous half of account
// sync (accountSync.ts holds its reads, writes and journal). Startup observes the account here
// before the first render, and every sign-out path begins and finishes here, so it imports no
// transport, journal or storage code: retiring an account only calls the session the journal
// opened (accountOwner), which exists only once accountSync.ts has loaded.
// One browser account owner. Refreshing cookies/policy must not replace it.
// Platform lifecycle/scheduling stays here; persistence, revisions, conflicts,
// retries and retirement are exclusively the canonical SDK's responsibility.
const changed = () => window.dispatchEvent(new Event('velvet-account-sync'));
let principal: string | null = null;
// The account Core names the session by (the gateway's pin for its access token), sent as
// expectedAccount; it follows the session's token, so it can change while the account stays.
let pin: string | null = null;
// Whether this tab knows its account: false from a retirement until the session is observed
// again, and through an explicit sign-out. Signed-out use is only signed-out once it is known.
let settled = false;
// An explicit sign-out in progress, and the account it signs out.
let loggingOut = false;
let loggedOut: string | null = null;
let epoch = 0;
let policy: EffectiveClientPolicy | null = null;
let policyPrincipal: string | null = null;
let capability: UserDataCapabilities | null = null;
let capabilityPrincipal: string | null = null;
// Notices are kept per document (target): a change that could not be saved, or that the
// journal still holds after a failed send. One is cleared only when that same document is
// acknowledged, never by a save of another document.
export type AccountSyncNotice = 'not_saved' | 'pending';
const notices = new Map<string, { target: AccountSyncTarget; notice: AccountSyncNotice }>();
const noticeKey = (target: AccountSyncTarget) =>
  JSON.stringify([target.kind, target.id, target.libraryId ?? '', target.entityKind ?? '']);
const setNotice = (target: AccountSyncTarget, value: AccountSyncNotice | null) => {
  if (value) notices.set(noticeKey(target), { target: { ...target }, notice: value });
  else notices.delete(noticeKey(target));
};
/** The most serious notice of any document: not_saved, else pending, else null. */
export const accountSyncNotice = (): AccountSyncNotice | null => {
  const all = [...notices.values()].map((item) => item.notice);
  return all.includes('not_saved') ? 'not_saved' : all.length ? 'pending' : null;
};
/** The notice of one document. */
export const accountSyncNoticeFor = (target: AccountSyncTarget): AccountSyncNotice | null =>
  notices.get(noticeKey(target))?.notice ?? null;
// Aborted whenever the account changes, so requests made for one account stop with it.
let accountRequests = new AbortController();
const epochListeners = new Set<() => void>();
const nextEpoch = () => {
  epoch++;
  accountRequests.abort(new DOMException('The account changed.', 'AbortError'));
  accountRequests = new AbortController();
  for (const listener of [...epochListeners]) listener();
};
/** The account epoch: it moves on with every account change, sign-out and re-session. */
export const accountEpoch = (): number => epoch;
/** Calls `listener` whenever the account epoch moves on; returns the unsubscribe. */
export const subscribeAccountEpoch = (listener: () => void): (() => void) => {
  epochListeners.add(listener);
  return () => epochListeners.delete(listener);
};

/**
 * The account a change was made for, captured synchronously when the user made it.
 *
 * It follows this tab's view of the session: sign-out, an account change in this tab and
 * another tab's broadcast account change all move it on. A sign-in in another tab changes
 * the shared session cookie before this tab hears of it; for that window every settings read
 * and write names its account (expectedAccount) and Core refuses it for another account.
 */
export interface AccountToken {
  readonly subject: string | null;
  readonly epoch: number;
  /** Aborts when this account stops being the current one. */
  readonly signal: AbortSignal;
  /** False while the tab does not know its account (being verified, or signing out): a
   * change made then belongs to no account, not to signed-out use. */
  readonly settled: boolean;
}
export const captureAccount = (): AccountToken => ({
  subject: principal,
  epoch,
  signal: accountRequests.signal,
  settled: settled && !loggingOut,
});
export const accountCurrent = (token: AccountToken): boolean =>
  token.epoch === epoch && token.subject === principal;
/**
 * The account a change was made for stopped being the current one. No request is started
 * after that, and requests in flight are aborted; but a request Core had already committed
 * cannot be undone, so the change may or may not have been applied for that account.
 */
export class AccountChangedError extends Error {
  constructor() {
    super('The account changed while its change was being saved.');
    this.name = 'AccountChangedError';
  }
}
const ensureCurrent = (token: AccountToken): void => {
  if (!accountCurrent(token)) throw new AccountChangedError();
};

let owner: {
  session: OfflineSyncSession;
  generationKey: string;
  generation: string;
  epoch: number;
} | null = null;
let opening: Promise<OfflineSyncSession | null> | null = null;
const retiring = new Map<OfflineSyncSession, Promise<void>>();

const validPin = (value: unknown): string | null =>
  typeof value === 'string' && /^[a-f0-9]{64}$/.test(value) ? value : null;

/**
 * The account this tab's session now names (from a session answer), with the pin the gateway
 * computed for its access token. During an explicit sign-out the account it signs out is not
 * observed again; a verified signed-out answer or another account ends that.
 */
export function observeOfflineAccount(
  subject: string | null,
  sessionPin: string | null = null
): void {
  if (loggingOut) {
    if (subject !== null && subject === loggedOut) return;
    loggingOut = false;
    loggedOut = null;
  }
  const another = subject !== principal;
  if (another) {
    if (principal !== null || owner) retireOfflineAccount();
    else nextEpoch();
    principal = subject;
  }
  pin = subject ? validPin(sessionPin) : null;
  const known = !settled;
  settled = true;
  // Announced when the tab comes to know its account, and whenever it is another account than
  // before, a sign-in after known signed-out use included.
  if (known || another) announceAccountState();
}

// The account state: it moves whenever this tab comes to know its account (signed in as one, or
// signed out) and whenever it stops knowing it. Readers of per-account data that waited for the
// account read it again then; signed-out use moves it without moving the epoch.
let accountStateCount = 0;
const accountStateListeners = new Set<() => void>();
const announceAccountState = () => {
  accountStateCount++;
  for (const listener of [...accountStateListeners]) listener();
};
/** A counter that moves with every change of whether, and as whom, this tab knows its account. */
export const accountState = (): number => accountStateCount;
export const subscribeAccountState = (listener: () => void): (() => void) => {
  accountStateListeners.add(listener);
  return () => accountStateListeners.delete(listener);
};

/**
 * An explicit sign-out of the session's account (`sessionSubject`, the account the session
 * names, which this tab may already have retired while it verifies the session): the account
 * is retired now, and stays retired until the sign-out completes (the page leaves, or a
 * session answer says signed out) or another account's session is verified. A session still
 * cached for it is never observed again meanwhile.
 *
 * Every sign-out path (the button, an expired session) begins here. Beginning it again while it
 * holds retires nothing more; it only names the account being signed out when the first
 * beginning could not. Submitting the sign-out is a separate, once-per-page fact: this returns
 * true only for the first beginning of the page, whose caller finishes the retirement and
 * submits, even when a signed-out answer ended the hold in between.
 */
export function beginOfflineLogout(sessionSubject: string | null): boolean {
  const first = !logoutSubmitted;
  // Set before the retirement below announces the new epoch, so its listeners read it.
  logoutSubmitted = true;
  if (loggingOut) loggedOut ??= sessionSubject;
  else {
    loggingOut = true;
    loggedOut = sessionSubject ?? principal;
    retireOfflineAccount();
  }
  return first;
}
let logoutSubmitted = false;
/**
 * Whether this page has begun its sign-out and is leaving. Until it is gone nothing may navigate:
 * another navigation or a reload can cancel the sign-out. It announces with the account epoch.
 */
export const signingOut = (): boolean => logoutSubmitted;

// Changes made as an account that another account then replaced in this browser's session
// (Core refused them as account_mismatch) were not saved; this stays until dismissed.
let switchedAccount = false;
/** Whether changes were dropped because another account is now signed in in this browser. */
export const accountSwitchNotice = (): boolean => switchedAccount;
export const dismissAccountSwitchNotice = (): void => {
  switchedAccount = false;
  changed();
};

/** Must run synchronously before cookie retirement or publishing another account. */
export function retireOfflineAccount(): void {
  nextEpoch();
  principal = null;
  pin = null;
  const wasKnown = settled;
  settled = false;
  notices.clear();
  unconfirmed.clear();
  if (wasKnown) announceAccountState();
  policy = null;
  capability = null;
  opening = null;
  const previous = owner;
  owner = null;
  if (!previous) return;
  previous.session.retire();
  try {
    sessionStorage.removeItem(`albumFavorites.${previous.generationKey}.${previous.generation}`);
    sessionStorage.removeItem(
      `userPreferencesCache.${previous.generationKey}.${previous.generation}`
    );
  } catch {
    /* Terminal SDK retirement remains authoritative. */
  }
  // A later sign-in must not reopen this generation, even if private storage is
  // temporarily unavailable. Keep the cleanup promise for the logout barrier.
  try {
    localStorage.removeItem(previous.generationKey);
  } catch {
    /* SDK retirement still runs when browser storage is unavailable. */
  }
  const cleanup = previous.session.close();
  retiring.set(previous.session, cleanup);
  void cleanup.then(
    () => retiring.delete(previous.session),
    () => changed()
  );
  changed();
}
// Private copies other modules keep. A sign-out can end on another site, so they are deleted
// before it is submitted rather than when the app next loads.
const signOutCleanups: (() => Promise<unknown>)[] = [];
export const beforeSignOut = (cleanup: () => Promise<unknown>): void => {
  signOutCleanups.push(cleanup);
};
/** Runs before every submission of a sign-out: other tabs may have saved something since. */
export const clearBeforeSignOut = (): Promise<unknown> =>
  Promise.allSettled(signOutCleanups.map((cleanup) => cleanup()));
export async function finishOfflineAccountRetirement(): Promise<void> {
  await clearBeforeSignOut();
  const results = await Promise.allSettled(
    [...retiring].map(async ([session, pending]) => {
      try {
        await pending;
      } catch {
        await session.close();
      }
      retiring.delete(session);
    })
  );
  if (results.some((result) => result.status === 'rejected'))
    throw new Error('Local account cleanup could not finish.');
}
export function observeOfflinePolicy(
  next: EffectiveClientPolicy | null,
  subject: string | null
): void {
  const wasAdmitted = admitted();
  policy = next;
  policyPrincipal = subject;
  if (wasAdmitted !== admitted()) changed();
}
export function observeOfflineUserData(
  next: UserDataCapabilities | null,
  subject: string | null
): void {
  const wasAdmitted = admitted();
  capabilityPrincipal = subject;
  capability = next;
  if (wasAdmitted !== admitted()) changed();
}

export const accountSyncAvailable = () => admitted();
/** Whether the server itself said that it holds no user data; false when it refused to say. */
export const serverHoldsNoUserData = () => capability?.available === false;
export function accountSettingsCacheKey(base: string): string | null {
  return admitted() && owner?.epoch === epoch
    ? `${base}.${owner.generationKey}.${owner.generation}`
    : null;
}
const admitted = () =>
  principal !== null &&
  policyPrincipal === principal &&
  policy !== null &&
  Date.parse(policy.expiresAt) > Date.now() &&
  policy.rules.offlineStorageAllowed &&
  capabilityPrincipal === principal &&
  capability?.enabled !== false &&
  capability?.available === true &&
  capability.syncAvailable === true;
// The documents whose last journal request ended unconfirmed, until one of their requests
// succeeds or the account retires.
const unconfirmed = new Set<string>();
/** Whether this document's changes wait because the account could not be confirmed. */
export const accountUnconfirmedFor = (target: AccountSyncTarget): boolean =>
  unconfirmed.has(noticeKey(target));
/** Whether any document's changes wait because the account could not be confirmed. */
export const accountUnconfirmed = (): boolean => unconfirmed.size > 0;
// The provider serves revisioned reads and writes even where this browser keeps no
// account journal, for example when policy forbids offline storage.
const syncServed = () =>
  principal !== null &&
  capabilityPrincipal === principal &&
  capability?.available === true &&
  capability.syncAvailable === true;

// For accountSync.ts: the state its reads, writes and journal act on.
export { changed, ensureCurrent, noticeKey, notices, setNotice, unconfirmed, admitted, syncServed };
export const currentPrincipal = (): string | null => principal;
export const currentPin = (): string | null => pin;
/** Core refused `sent` and the session names the same account under `fresh`: send that now. */
export const refreshPin = (sent: string, fresh: string): void => {
  if (pin === sent) pin = fresh;
};
export const currentPolicy = (): EffectiveClientPolicy | null => policy;
export interface AccountOwner {
  session: OfflineSyncSession;
  generationKey: string;
  generation: string;
  epoch: number;
}
/** The journal session of the current account, once accountSync.ts has opened one. */
export const accountOwner = (): AccountOwner | null => owner;
export const setAccountOwner = (next: AccountOwner): void => {
  owner = next;
};
export const accountOpening = (): Promise<OfflineSyncSession | null> | null => opening;
export const setAccountOpening = (next: Promise<OfflineSyncSession | null> | null): void => {
  opening = next;
};
/** Changes made as an account another account replaced were dropped (the switch notice). */
export const markAccountSwitched = (): void => {
  switchedAccount = true;
};
