import { linkAbortSignals } from '../../utils/linkAbortSignals';
import { OfflineSyncSession } from '../../platform/velvet/offline/syncSession';
import { IndexedDBOfflineStorage } from '../../platform/velvet/offline/indexedDB';
import {
  AccountSyncClearedError,
  AccountSyncError,
  AccountSyncTransportError,
  AccountSyncWithheldError,
  patchSettingValue,
  type AccountSyncAdmission,
  type AccountSyncEntry,
  type AccountSyncSendGate,
  type AccountSyncSettingPatch,
  type AccountSyncSnapshot,
} from '../../platform/velvet/offline/outbox';
import {
  ACCOUNT_SYNC_CATEGORIES,
  accountSyncCategory,
  clearGenerationsOf,
  isAccountSyncCategory,
  type AccountSyncCategory,
  type ClearGenerationMap,
} from '../../platform/velvet/offline/clearGenerations';
import { offlineOperationID } from '../../platform/velvet/offline/scope';
import {
  readAccountSyncResource,
  applyAccountSyncMutation,
  type AccountSyncTarget,
  type AccountSyncMutation,
  type AccountSyncResult,
} from '../../platform/velvet/generated';
import {
  callVelvetSdk,
  compatibleVelvetSignal,
  gatedFetchOptions,
  VelvetSdkError,
} from '../../platform/velvet/sdkTransport';
import {
  getUserSettings,
  putUserSettings,
  type UserSettingsDocument,
} from '../../platform/velvet/accountCollectionsSdk';
import { getAuthenticatedSessionUser } from '../../platform/query/sessionAuthQueryOptions';
import { accountPin, accountSubject } from '../../platform/query/accountSubject';
import { requestSessionCheck } from '../../platform/auth/accountCheck';
import {
  clearGenerationFor,
  heldClearGeneration,
  isClearingCategory,
  isUserDataCleared,
  learnClearGenerations,
  learnJournalClearGenerations,
  noteDroppedWrites,
  readClearGenerations,
  UserDataClearedError,
  withClearGeneration,
} from './clearGenerations';
import { randomUUID } from '../../utils/randomUUID';
import { sha256Hex } from './accountBuckets';

// The account state lives in accountState.ts (no transport or storage code, so startup and
// sign-out need none); it is exported here too, for the callers that use both halves.
export {
  AccountChangedError,
  accountCurrent,
  accountEpoch,
  accountSettingsCacheKey,
  accountState,
  accountSwitchNotice,
  accountSyncAvailable,
  accountSyncNotice,
  accountSyncNoticeFor,
  accountUnconfirmed,
  accountUnconfirmedFor,
  beginOfflineLogout,
  captureAccount,
  dismissAccountSwitchNotice,
  finishOfflineAccountRetirement,
  observeOfflineAccount,
  observeOfflinePolicy,
  observeOfflineUserData,
  retireOfflineAccount,
  subscribeAccountEpoch,
  subscribeAccountState,
  type AccountSyncNotice,
  type AccountToken,
} from './accountState';
import {
  AccountChangedError,
  accountCurrent,
  accountEpoch,
  accountOpening,
  accountOwner,
  admitted,
  captureAccount,
  changed,
  currentPin,
  currentPolicy,
  currentPrincipal,
  ensureCurrent,
  markAccountSwitched,
  noticeKey,
  notices,
  refreshPin,
  retireOfflineAccount,
  setAccountOpening,
  setAccountOwner,
  setNotice,
  syncServed,
  unconfirmed,
  type AccountSyncNotice,
  type AccountToken,
} from './accountState';

const stoppedState = (entry: AccountSyncEntry) =>
  ['conflict', 'blocked', 'expired'].includes(entry.state);
// Brings each document's notice in line with the journal: nothing left of it ends the
// notice; a change it stopped is not saved; anything still queued keeps it.
async function reconcileNotices(session: OfflineSyncSession): Promise<boolean> {
  if (!notices.size) return false;
  const entries = await session.sync.pending(authority(), Date.now());
  let moved = false;
  for (const [key, { target, notice: current }] of [...notices]) {
    const left = entries.filter((entry) => noticeKey(entry.target) === key);
    const next: AccountSyncNotice | null = !left.length
      ? null
      : left.some(stoppedState)
        ? 'not_saved'
        : current;
    if (next !== current) {
      setNotice(target, next);
      moved = true;
    }
  }
  return moved;
}
const authority = () => {
  const policy = currentPolicy();
  if (!policy) throw new AccountSyncTransportError('permission');
  return { policy, serverStorage: admitted() };
};
// Clear generations and the account journal. The journal's sidecar and this page's map
// (clearGenerations.ts) learn from each other: the journal tells the page what it adopted (a
// 409, a refresh, another tab's adoption), and the page gives the journal what it learned from
// headers, so a category cleared elsewhere drops its queued changes in both.

/** The journal admits a change only while its category is not being cleared here and the
 * page holds the generation it carries (or holds none yet). */
const journalAdmission =
  (token: AccountToken): AccountSyncAdmission =>
  (request) =>
    accountCurrent(token) &&
    !isClearingCategory(token.subject, request.category) &&
    (heldClearGeneration(token.subject, request.category) ?? request.clearGeneration) ===
      request.clearGeneration;

const heldMap = (subject: string | null): ClearGenerationMap => {
  const held: ClearGenerationMap = {};
  for (const category of ACCOUNT_SYNC_CATEGORIES) {
    const value = heldClearGeneration(subject, category);
    if (value !== undefined) held[category] = value;
  }
  return held;
};

function bindJournalClearGenerations(session: OfflineSyncSession, token: AccountToken): void {
  session.sync.onCleared((changes, dropped) => {
    if (!accountCurrent(token)) return;
    // Changes dropped for a clear made elsewhere (not one this tab is making) are said to be.
    noteDroppedWrites(
      dropped.filter(
        (entry) => !isClearingCategory(token.subject, accountSyncCategory(entry.target))
      ).length
    );
    void learnJournalClearGenerations(token, changes)
      .then(() => reconcileNotices(session))
      .catch(() => undefined)
      .finally(changed);
  });
  void (async () => {
    // The page learns what the journal holds, and the journal what the page holds.
    await learnClearGenerations(token, await session.sync.clearGenerations());
    if (accountCurrent(token)) await session.sync.adoptClearGenerations(heldMap(token.subject));
  })().catch(() => undefined);
}

/**
 * The journal of `token`'s account adopts generations this page learned (a changed category
 * drops its queued changes there). A category the page lowered (a refusal) is adopted as one.
 */
export async function adoptJournalClearGenerations(
  token: AccountToken,
  changes: ClearGenerationMap,
  lowering = true
): Promise<void> {
  const owner = accountOwner();
  const session = owner?.epoch === token.epoch && accountCurrent(token) ? owner.session : null;
  if (!session) return;
  const held = await session.sync.clearGenerations();
  await session.sync.adoptClearGenerations(changes);
  if (lowering)
    for (const category of ACCOUNT_SYNC_CATEGORIES) {
      const value = changes[category];
      if (value !== undefined && held[category] !== undefined && value < held[category]!)
        await session.sync.adoptClearGenerations({ [category]: value }, category);
    }
  if (accountCurrent(token)) await reconcileNotices(session);
  changed();
}

/** The generation a journal change of `target` is queued under: the page's, adopted by the
 * journal first so a generation learned from a header is the journal's too. */
async function journalGeneration(
  session: OfflineSyncSession,
  target: AccountSyncTarget,
  token: AccountToken
): Promise<number> {
  const category: AccountSyncCategory = accountSyncCategory(target);
  // The journal's sidecar is a source as well: an edit made offline uses what it holds.
  if (heldClearGeneration(token.subject, category) === undefined) {
    const journal = (await session.sync.clearGenerations())[category];
    if (journal !== undefined) await learnClearGenerations(token, { [category]: journal });
  }
  const generation = await clearGenerationFor(category, token);
  await session.sync.adoptClearGenerations({ [category]: generation });
  return generation;
}

/** Queues a journal change; a stale generation, or a category being cleared, drops it. */
async function journalAdmitted<T>(
  session: OfflineSyncSession,
  target: AccountSyncTarget,
  token: AccountToken,
  enqueue: () => Promise<T>
): Promise<T> {
  try {
    return await enqueue();
  } catch (error) {
    if (!(error instanceof AccountSyncError) || !['cleared', 'refused'].includes(error.code))
      throw error;
    // The journal knew a later clear: the page learns it, and the change is dropped.
    await learnClearGenerations(token, await session.sync.clearGenerations()).catch(
      () => undefined
    );
    throw new UserDataClearedError(accountSyncCategory(target));
  }
}

async function account(): Promise<OfflineSyncSession | null> {
  const policy = currentPolicy(),
    principal = currentPrincipal(),
    owner = accountOwner();
  if (!admitted() || !policy || !principal) return null;
  if (owner?.epoch === accountEpoch()) return owner.session;
  const pending = accountOpening();
  if (pending) return pending;
  const currentEpoch = accountEpoch(),
    subject = principal,
    environment = policy.environment;
  const opening = (async () => {
    const accountID = await sha256Hex(subject);
    if (currentEpoch !== accountEpoch() || !admitted()) return null;
    const generationKey = `velvet.offline.account.${environment}.${accountID}`;
    let generation = localStorage.getItem(generationKey);
    if (!generation || !/^[a-f0-9-]{36}$/.test(generation)) {
      localStorage.setItem(generationKey, randomUUID());
      generation = localStorage.getItem(generationKey);
    }
    if (!generation) throw new Error('Private storage is unavailable.');
    const session = new OfflineSyncSession(
      { server: window.location.origin, environment, account: `${accountID}:${generation}` },
      new IndexedDBOfflineStorage()
    );
    setAccountOwner({ session, generationKey, generation, epoch: currentEpoch });
    bindJournalClearGenerations(session, captureAccount());
    return session;
  })();
  setAccountOpening(opening);
  try {
    return await opening;
  } finally {
    if (currentEpoch === accountEpoch()) setAccountOpening(null);
  }
}
/**
 * Core refused a request made for another account than the session's (account_mismatch), and
 * the session, looked up again, names another account or none: another tab signed another
 * account in (or out). Nothing was read or written. It is an account switch: the account is
 * retired here as a sign-out would retire it (its unsent changes are cleared), a notice says
 * so when changes were dropped, and the tab verifies its session again.
 */
export class AccountMismatchError extends AccountSyncTransportError {
  constructor() {
    super('authentication');
    this.name = 'AccountMismatchError';
  }
}
/**
 * A session whose account cannot be named to Core: no account, or no account pin (the gateway
 * forwards no credential of its own for it, or its access token names no account Core admits).
 * No settings request is sent for it.
 */
export class AccountUnboundError extends AccountSyncTransportError {
  constructor() {
    super('authentication');
    this.name = 'AccountUnboundError';
  }
}
/**
 * Core kept refusing this account's pin while the session still names this account (or the
 * session could not be looked up). Nothing is cleared: the change stays queued and is tried
 * again later.
 */
export class AccountUnconfirmedError extends AccountSyncTransportError {
  constructor(code: 'network' | 'server') {
    super(code);
    this.name = 'AccountUnconfirmedError';
  }
}
const isAccountMismatch = (error: unknown) =>
  (error instanceof VelvetSdkError && error.code === 'account_mismatch') ||
  error instanceof AccountMismatchError;

// The account switch a confirmed refusal means, for the account a request was made for, only
// while that account is still the current one here. The notice says changes were dropped only
// when some were: the refused request's own change (`carried`), or ones the journal still held.
const switchAccount = async (token: AccountToken, carried: boolean): Promise<void> => {
  if (!accountCurrent(token)) return;
  let held = 0;
  const owner = accountOwner();
  const session = owner?.epoch === token.epoch ? owner.session : null;
  if (session && currentPolicy()) {
    try {
      held = (await session.sync.pending(authority(), Date.now())).length;
    } catch {
      held = 0;
    }
  }
  if (!accountCurrent(token)) return;
  retireOfflineAccount();
  if (carried || held > 0) markAccountSwitched();
  requestSessionCheck('account-change');
  changed();
};

// The account a request is made for, as Core names it: the gateway's pin for the session's
// access token (from /auth/user), never derived here. Without one, nothing is sent.
const expectedAccountFor = (token: AccountToken): string => {
  ensureCurrent(token);
  const pin = currentPin();
  if (!token.subject || !pin) throw new AccountUnboundError();
  return pin;
};
/**
 * The account a destructive request is made for, as Core names it (its expectedAccount): the
 * gateway's pin for the session's access token, read while `token`'s account is still the current
 * one. Throws AccountChangedError when it is not, and AccountUnboundError when the session names no
 * account Core admits; then nothing is sent.
 */
export const expectedAccountOf = (token: AccountToken): string => expectedAccountFor(token);

// What the session says after Core refused a pin: another account (or none) signed in; the
// same account under a refreshed pin; the same account and pin; or no answer.
export const confirmAccountPinRefusal = async (
  token: AccountToken,
  sent: string
): Promise<'switched' | 'repinned' | 'same' | 'unknown'> => {
  let user;
  try {
    // Aborted with the account: a check for a retired account never holds back the next one.
    user = await getAuthenticatedSessionUser({ current: true, signal: token.signal });
  } catch {
    ensureCurrent(token);
    return 'unknown';
  }
  ensureCurrent(token);
  if (accountSubject(user) !== token.subject) return 'switched';
  const fresh = accountPin(user);
  if (!fresh || fresh === sent) return 'same';
  refreshPin(sent, fresh);
  return 'repinned';
};

/**
 * Runs one settings request for the account a change was made for, naming it as Core does.
 * Core's account_mismatch is checked against the session before anything is cleared: another
 * account means an account switch (AccountMismatchError); the same account under a refreshed
 * pin is asked again once with it; otherwise the request fails as unavailable and whatever the
 * journal holds stays queued. `carried` says the request carried a change of its own.
 */
const pinned = async <T>(
  token: AccountToken,
  request: (expectedAccount: string) => Promise<T>,
  carried = false
): Promise<T> => {
  for (let attempt = 0; ; attempt++) {
    const sent = expectedAccountFor(token);
    try {
      return await request(sent);
    } catch (error) {
      if (!isAccountMismatch(error)) throw error;
      const verdict = await confirmAccountPinRefusal(token, sent);
      if (verdict === 'repinned' && attempt === 0) continue;
      if (verdict === 'switched') {
        await switchAccount(token, carried);
        throw new AccountMismatchError();
      }
      throw new AccountUnconfirmedError(verdict === 'unknown' ? 'network' : 'server');
    }
  }
};

function transportError(error: unknown): AccountSyncTransportError {
  if (isAccountMismatch(error)) return new AccountMismatchError();
  if (error instanceof VelvetSdkError)
    return new AccountSyncTransportError(
      error.status === 401
        ? 'authentication'
        : error.status === 403
          ? 'permission'
          : error.status === 426 || error.code === 'user_data_upgrade_required'
            ? 'upgrade'
            : error.status && error.status < 500 && error.status !== 429
              ? 'invalid'
              : 'server',
      error.retryAfterMs ?? 0
    );
  return new AccountSyncTransportError('network');
}
const abortReason = (signal: AbortSignal): unknown =>
  signal.reason ?? new DOMException('The operation was aborted.', 'AbortError');
// A caller's abort reaches the request alongside the SDK's own, and rejects with its reason.
const read = async (
  target: AccountSyncTarget,
  signal: AbortSignal | undefined,
  caller: AbortSignal,
  expectedAccount?: string
) => {
  const link = linkAbortSignals(signal ?? caller, caller);
  try {
    return await callVelvetSdk(() =>
      readAccountSyncResource({
        body: { target, expectedAccount },
        signal: compatibleVelvetSignal(link.signal),
        throwOnError: true,
      })
    );
  } catch (error) {
    if (caller?.aborted) throw abortReason(caller);
    throw transportError(error);
  } finally {
    link.dispose();
  }
};
// A 409 user_data_erased as the journal takes it: the refused category and the account's map.
// A refusal without a usable map carries none: the journal keeps the change and does not send its
// category until the generations are read again (flushAccountSync reads them).
const clearedFrom = (error: unknown, target: AccountSyncTarget): AccountSyncClearedError | null => {
  if (!(error instanceof VelvetSdkError) || !isUserDataCleared(error)) return null;
  const named = error.details?.category;
  return new AccountSyncClearedError(
    isAccountSyncCategory(named) ? named : accountSyncCategory(target),
    clearGenerationsOf(error.details?.clearGenerations) ?? {}
  );
};
const apply = async (
  body: Parameters<Parameters<OfflineSyncSession['sync']['flush']>[0]>[0],
  signal: AbortSignal,
  caller: AbortSignal,
  gate?: AccountSyncSendGate
) => {
  const link = linkAbortSignals(signal ?? caller, caller);
  try {
    return await callVelvetSdk(() =>
      applyAccountSyncMutation({
        body,
        // The journal's send gate runs in the step that hands the request to fetch.
        ...(gate ? gatedFetchOptions(gate, () => new AccountSyncWithheldError()) : {}),
        signal: compatibleVelvetSignal(link.signal),
        throwOnError: true,
      })
    );
  } catch (error) {
    throw clearedFrom(error, body.target) ?? transportError(error);
  } finally {
    link.dispose();
  }
};

// The journal's transports and authority for one account: each checks that account is still
// current before it acts, and its account change aborts their requests, so nothing claimed
// for one account is ever sent or read with the next account's session.

// A supplied signal already includes the account signal for the operation.
const boundTo = (token: AccountToken, signal = token.signal) => {
  // Records whether a document's request ended with its account unconfirmed.
  const tracked = async <T>(target: AccountSyncTarget, request: () => Promise<T>): Promise<T> => {
    const key = noticeKey(target);
    try {
      const result = await request();
      if (unconfirmed.delete(key)) changed();
      return result;
    } catch (error) {
      if (error instanceof AccountUnconfirmedError && accountCurrent(token)) {
        unconfirmed.add(key);
        changed();
      }
      throw error;
    }
  };
  // Every read and write names the account it is for; Core refuses it for another account.
  return {
    read: async (target: AccountSyncTarget, own: AbortSignal) =>
      tracked(target, () =>
        pinned(token, (expectedAccount) => read(target, own, signal, expectedAccount))
      ),
    // A journal change is counted among the changes the journal holds, not as carried.
    apply: async (
      body: Parameters<typeof apply>[0],
      own: AbortSignal,
      gate?: AccountSyncSendGate
    ) =>
      tracked(body.target, () =>
        pinned(token, (expectedAccount) => apply({ ...body, expectedAccount }, own, signal, gate))
      ),
    authority: () => {
      ensureCurrent(token);
      return authority();
    },
  };
};

/** Canonical observations and pending intent stay distinct across all collections. */
export async function readAccountResource(
  target: AccountSyncTarget,
  signal?: AbortSignal
): Promise<AccountSyncSnapshot> {
  signal?.throwIfAborted();
  const originatingEpoch = accountEpoch();
  const token = captureAccount();
  const session = await account();
  if (!session || accountEpoch() !== originatingEpoch)
    throw new AccountSyncTransportError('permission');
  const link = linkAbortSignals(token.signal, signal);
  const bound = boundTo(token, link.signal);
  let snapshot;
  try {
    // A read whose ticket a later read or edit took shows the journal's own projection. When
    // the journal has observed nothing of the document yet (another tab's first read took the
    // ticket and is still on its way), it reads again, at most twice.
    for (let attempt = 0; ; attempt++) {
      snapshot =
        (await session.sync.refresh(target, bound.read, bound.authority)) ??
        (await session.sync.snapshot(target, authority(), Date.now()));
      if (snapshot || attempt >= 2) break;
    }
  } catch (error) {
    // An aborted read ends here; it never falls back to the stored snapshot.
    if (signal?.aborted) throw abortReason(signal);
    if (
      !(error instanceof AccountSyncTransportError) ||
      !['network', 'server'].includes(error.code)
    )
      throw error;
    snapshot = await session.sync.snapshot(target, authority(), Date.now());
    if (!snapshot || (!snapshot.valueKnown && !snapshot.hasLocalIntent)) throw error;
  } finally {
    link.dispose();
  }
  if (!snapshot || (!snapshot.valueKnown && !snapshot.hasLocalIntent))
    throw new AccountSyncTransportError('invalid');
  return snapshot;
}

/**
 * Queues a whole value of one resource in the journal of the account it was made for
 * (`account`, captured when the change was made; the current account otherwise). That account
 * must still be the current one: a change deferred past an account change is never queued in
 * the next account's journal (AccountChangedError). Its abort signal, and `signal`, stop it.
 */
export async function queueAccountResource(
  target: AccountSyncTarget,
  value: Record<string, unknown> | null,
  options: { account?: AccountToken; signal?: AbortSignal } = {}
): Promise<AccountSyncSnapshot> {
  if (target.kind === 'setting' && !wholeDocumentAllowed(target.id))
    throw new Error('Visual settings are saved as field patches, not whole documents.');
  const token = options.account ?? captureAccount();
  const { signal, dispose } = linkAbortSignals(token.signal, options.signal);
  let queued = false;
  try {
    ensureCurrent(token);
    const session = await account();
    ensureCurrent(token);
    if (!session || accountOwner()?.epoch !== token.epoch)
      throw new AccountSyncTransportError('permission');
    signal.throwIfAborted();
    if (!(await session.sync.snapshot(target, authority(), Date.now()))) {
      const bound = boundTo(token, signal);
      await session.sync.refresh(target, bound.read, bound.authority);
    }
    ensureCurrent(token);
    signal.throwIfAborted();
    const generation = await journalGeneration(session, target, token);
    ensureCurrent(token);
    signal.throwIfAborted();
    await journalAdmitted(session, target, token, () =>
      session.sync.enqueue(
        target,
        value,
        null,
        authority(),
        Date.now(),
        generation,
        journalAdmission(token)
      )
    );
    queued = true;
    changed();
    const snapshot = await session.sync.snapshot(target, authority(), Date.now());
    if (!snapshot) throw new AccountSyncTransportError('invalid');
    await flushAccountSync();
    const after = await session.sync.snapshot(target, authority(), Date.now());
    if (after && !after.hasLocalIntent) setNotice(target, null);
    return snapshot; // Pending display projection, never a fabricated canonical receipt.
  } catch (error) {
    if (accountCurrent(token) && !(error instanceof UserDataClearedError)) {
      setNotice(target, queued ? 'pending' : 'not_saved');
      changed();
    }
    throw error;
  } finally {
    dispose();
  }
}

/** A bounded server-account list snapshot, with SDK authority around every publication. With
 * `category`, the snapshot is kept under that category's clear generation: a clear of it (here
 * or on another device) leaves no copy that is read again, and without a known generation none
 * is kept or read. */
export async function cachedAccountRead<T>(
  resource: string,
  readValue: () => Promise<T>,
  category?: AccountSyncCategory
): Promise<T> {
  const originatingEpoch = accountEpoch();
  const session = await account();
  const admittedPolicy = currentPolicy();
  if (!session || !admittedPolicy || accountEpoch() !== originatingEpoch)
    throw new AccountSyncTransportError('permission');
  const isCurrent = () =>
    accountEpoch() === originatingEpoch && admitted() && currentPolicy() === admittedPolicy;
  const generationKey = async (): Promise<string | null> => {
    if (!category) return resource;
    // The page's generation, else the journal's (an offline page may hold only the journal's).
    const generation =
      heldClearGeneration(currentPrincipal(), category) ??
      (await session.sync.clearGenerations().catch(() => ({}) as ClearGenerationMap))[category];
    return generation === undefined ? null : `${resource}@${generation}`;
  };
  const before = await generationKey();
  if (before === null) return readValue();
  const key = { library: '_account', resource: before };
  let value: T;
  try {
    value = await readValue();
  } catch (error) {
    const cause = error instanceof AccountSyncTransportError ? error : transportError(error);
    if (!['network', 'server'].includes(cause.code)) throw error;
    const stored = await session.cache.get(key, 'metadata', admittedPolicy, {
      now: Date.now(),
      isCurrent,
    });
    if (!stored) throw error;
    return JSON.parse(new TextDecoder().decode(stored.bytes)) as T;
  }
  // A clear adopted while the read was out: what it read may predate the clear, so it is not kept.
  if ((await generationKey()) !== before) return value;
  await session.cache.put(
    key,
    'metadata',
    new Uint8Array(new TextEncoder().encode(JSON.stringify(value))),
    admittedPolicy,
    {
      now: Date.now(),
      freshForMs: admittedPolicy.cacheTtlSeconds * 1000,
      retainForMs: admittedPolicy.cacheTtlSeconds * 1000,
      isCurrent,
    }
  );
  return value;
}

/** A settings document as Core (or this browser's pending intent) holds it. `stored` is
 * false when there is none; `fields` is null when there is one but it is not an object. */
export interface StoredAccountSetting {
  stored: boolean;
  fields: Record<string, unknown> | null;
}

const storedSetting = (value: AccountSyncMutation['value'] | undefined): StoredAccountSetting =>
  value ? { stored: true, fields: settingFields(value) } : { stored: false, fields: null };

// A settings read for the account current now, refused by Core for another account.
async function pinnedRead(document: UserSettingsDocument, caller?: AbortSignal) {
  const token = captureAccount();
  const { signal, dispose } = linkAbortSignals(token.signal, caller);
  try {
    return await pinned(token, (expectedAccount) =>
      getUserSettings(document, signal, expectedAccount)
    );
  } catch (error) {
    if (
      !accountCurrent(token) ||
      error instanceof AccountMismatchError ||
      error instanceof AccountUnboundError
    )
      throw new AccountChangedError();
    throw error;
  } finally {
    dispose();
  }
}

export async function readAccountSettingDocument(
  document: UserSettingsDocument,
  options: { signal?: AbortSignal } = {}
): Promise<StoredAccountSetting> {
  if (!admitted()) {
    const stored = await pinnedRead(document, options.signal);
    return stored ? storedSetting({ value: stored.value }) : { stored: false, fields: null };
  }
  const target: AccountSyncTarget = { kind: 'setting', id: document };
  const snapshot = await readAccountResource(target, options.signal);
  if (!snapshot.hasLocalIntent) return storedSetting(snapshot.value);
  // Changes the journal gave up on (a conflict awaiting a decision, or blocked or expired
  // ones) are not shown as the account's settings; the changes still to be sent are, replayed
  // over the server's document.
  const session = await account();
  const queued = session
    ? (await session.sync.pending(authority(), Date.now())).filter(
        (entry) => noticeKey(entry.target) === noticeKey(target)
      )
    : [];
  const stopped = (entry: AccountSyncEntry) =>
    ['conflict', 'blocked', 'expired'].includes(entry.state);
  if (!queued.some(stopped)) return storedSetting(snapshot.localValue);
  const value = queued
    .filter((entry) => !stopped(entry))
    .reduce<AccountSyncMutation['value']>(
      (current, entry) => (entry.patch ? patchSettingValue(current, entry.patch) : entry.value),
      snapshot.valueKnown ? snapshot.value : null
    );
  return storedSetting(value);
}

/** One queued journal change of a settings document, as a display needs it. */
export interface QueuedSettingChange {
  sequence: number;
  /** The journal stopped it (conflict, blocked, expired): it will not be sent as it is. */
  stopped: boolean;
  patch?: AccountSyncSettingPatch;
  /** A whole value, for an entry that is not a field patch. */
  value: AccountSyncMutation['value'];
}

/**
 * A settings document as a display needs it: the server's acknowledged document, kept apart
 * from the changes this browser's journal still holds for it. `known` is false when the
 * server's document is not known (offline before any read); `stored` and `fields` then say
 * nothing.
 */
export interface AccountSettingState extends StoredAccountSetting {
  known: boolean;
  queued: QueuedSettingChange[];
}

export async function readAccountSettingState(
  document: UserSettingsDocument,
  options: { signal?: AbortSignal } = {}
): Promise<AccountSettingState> {
  if (!admitted()) {
    const stored = await pinnedRead(document, options.signal);
    return {
      ...(stored ? storedSetting({ value: stored.value }) : { stored: false, fields: null }),
      known: true,
      queued: [],
    };
  }
  const target: AccountSyncTarget = { kind: 'setting', id: document };
  const snapshot = await readAccountResource(target, options.signal);
  const session = await account();
  const queued = session
    ? (await session.sync.pending(authority(), Date.now()))
        .filter((entry) => noticeKey(entry.target) === noticeKey(target))
        .sort((a, b) => a.sequence - b.sequence)
        .map((entry) => ({
          sequence: entry.sequence,
          stopped: stoppedState(entry),
          patch: entry.patch,
          value: entry.value,
        }))
    : [];
  return {
    ...(snapshot.valueKnown ? storedSetting(snapshot.value) : { stored: false, fields: null }),
    known: snapshot.valueKnown,
    queued,
  };
}

export async function readAccountSetting(
  document: UserSettingsDocument,
  options: { signal?: AbortSignal } = {}
): Promise<Record<string, unknown> | null> {
  return (await readAccountSettingDocument(document, options)).fields;
}

// Visual settings are only ever written as field patches (patchAccountSetting).
const wholeDocumentAllowed = (document: string) => document !== 'visual';

export async function saveAccountSetting(
  document: UserSettingsDocument,
  value: Record<string, unknown>,
  options: { account?: AccountToken; signal?: AbortSignal } = {}
): Promise<void> {
  if (!wholeDocumentAllowed(document))
    throw new Error('Visual settings are saved as field patches, not whole documents.');
  // The account the change was made for decides where it goes, and must still be the current
  // one before either path is chosen: a save deferred past an account change is neither queued
  // in the next account's journal nor sent with its pin.
  const token = options.account ?? captureAccount();
  const { signal, dispose } = linkAbortSignals(token.signal, options.signal);
  try {
    ensureCurrent(token);
    if (admitted())
      await queueAccountResource(
        { kind: 'setting', id: document },
        { value },
        {
          account: token,
          signal,
        }
      );
    else
      await pinned(
        token,
        (expectedAccount) => putUserSettings(document, value, signal, expectedAccount, token),
        true
      );
  } catch (error) {
    if (
      !accountCurrent(token) ||
      error instanceof AccountMismatchError ||
      error instanceof AccountUnboundError
    )
      throw new AccountChangedError();
    throw error;
  } finally {
    dispose();
  }
}

/**
 * The settings document a patch left: its fields; whether the patch changed any; and whether
 * Core acknowledged it (rather than this browser holding it as pending intent).
 */
export interface PatchedAccountSetting {
  fields: Record<string, unknown>;
  changed: boolean;
  acknowledged: boolean;
  /** The journal gave up sending it: it stays as a visible conflict, not applied. */
  conflicted?: boolean;
  /** The journal entry's sequence, which it keeps across conflicts, when it was queued. */
  sequence?: number;
}

function settingFields(
  value: AccountSyncMutation['value'] | undefined
): Record<string, unknown> | null {
  const fields = value?.value;
  return fields && typeof fields === 'object' && !Array.isArray(fields)
    ? (fields as Record<string, unknown>)
    : null;
}
const sameFields = (left: Record<string, unknown>, right: Record<string, unknown>): boolean =>
  Object.keys(left).length === Object.keys(right).length &&
  Object.keys(left).every(
    (key) => key in right && JSON.stringify(left[key]) === JSON.stringify(right[key])
  );
// Whether a read-back shows what the patch asked for.
const showsPatch = (fields: Record<string, unknown> | null, patch: AccountSyncSettingPatch) =>
  !!fields &&
  // A patch that sets nothing but the client's stamp shows nothing by itself.
  (Object.keys(patch.set).some((key) => key !== 'updatedAt') || !!patch.members?.length) &&
  Object.keys(patch.set)
    // updatedAt is the client's stamp; a later change of another field moves it.
    .filter((key) => key !== 'updatedAt')
    .every((key) =>
      patch.onlyMissing
        ? key in fields
        : JSON.stringify(fields[key]) === JSON.stringify(patch.set[key])
    ) &&
  (patch.members ?? []).every((edit) => {
    const container = fields[edit.field];
    const list =
      container && typeof container === 'object' && !Array.isArray(container)
        ? (container as Record<string, unknown>)[edit.list]
        : undefined;
    const held =
      Array.isArray(list) &&
      list.some(
        (item) =>
          !!item &&
          typeof item === 'object' &&
          (item as { id?: unknown }).id === ('add' in edit ? edit.add.id : edit.remove)
      );
    return 'add' in edit ? held : !held;
  });
const MAXIMUM_PATCH_ATTEMPTS = 8;

/**
 * Sets fields of one settings document of the account the change was made for, leaving
 * every other field as Core holds it. The patch is applied over the document Core holds when
 * it is written, never over a copy this tab kept:
 *
 * - with this browser's account journal, it is queued as a patch and applied again over
 *   Core's document if Core changed first;
 * - otherwise, where the provider serves revisions, it is a compare-and-swap of a freshly
 *   read document, applied again over Core's document when another write got there first;
 * - against a provider without revisions, it replaces a freshly read document.
 *
 * List edits travel as membership edits (`members`), applied wherever the patch is applied:
 * over the document read, and again over Core's document after a conflict; in the journal
 * inside the write that orders them, waiting for a read when no document is known.
 *
 * The account is checked before every request and retry and after every response, and its
 * change aborts the requests in flight (AccountChangedError). A request Core already
 * committed cannot be undone. With `readBack`, an acknowledged write is read again and
 * counts as acknowledged only when the read shows it. Callers order their own patches;
 * patches from other tabs and devices are kept.
 */
export async function patchAccountSetting(
  document: UserSettingsDocument,
  patch: AccountSyncSettingPatch,
  options: { account: AccountToken; signal?: AbortSignal; readBack?: boolean }
): Promise<PatchedAccountSetting> {
  const token = options.account;
  const target: AccountSyncTarget = { kind: 'setting', id: document };
  const { signal, dispose } = linkAbortSignals(token.signal, options.signal);
  try {
    ensureCurrent(token);
    options.signal?.throwIfAborted();
    if (admitted()) return await queueAccountPatch(target, patch, token, signal, options.readBack);
    try {
      let result: PatchedAccountSetting | null = null;
      if (syncServed()) {
        try {
          result = await swapAccountSetting(target, patch, token, signal, options.readBack);
        } catch (error) {
          if (!(error instanceof AccountSyncTransportError) || error.code !== 'upgrade')
            throw error;
        }
      }
      result ??= await replaceAccountSetting(document, patch, token, signal, options.readBack);
      if (result.acknowledged) setNotice(target, null);
      return result;
    } catch (error) {
      // The same notice the journal shows when a change could not be saved (an account
      // mismatch is an account change instead).
      if (
        accountCurrent(token) &&
        !options.signal?.aborted &&
        !(error instanceof AccountMismatchError) &&
        !(error instanceof AccountUnboundError) &&
        !(error instanceof UserDataClearedError) &&
        !isAccountMismatch(error)
      ) {
        setNotice(target, 'not_saved');
        changed();
      }
      throw error;
    }
  } catch (error) {
    // A confirmed switch already retired the account (pinned).
    if (!accountCurrent(token) || isAccountMismatch(error) || error instanceof AccountUnboundError)
      throw new AccountChangedError();
    throw error;
  } finally {
    dispose();
  }
}

async function swapAccountSetting(
  target: AccountSyncTarget,
  patch: AccountSyncSettingPatch,
  token: AccountToken,
  signal: AbortSignal,
  readBack?: boolean
): Promise<PatchedAccountSetting> {
  ensureCurrent(token);
  // Each request carries this change: a confirmed switch drops it.
  const readNow = () =>
    pinned(token, (expectedAccount) => read(target, undefined, signal, expectedAccount), true);
  let observed: AccountSyncResult = await readNow();
  for (let attempt = 0; ; attempt++) {
    ensureCurrent(token);
    if (typeof observed?.revision !== 'string' || !('value' in observed))
      throw new AccountSyncTransportError('invalid');
    const current = settingFields(observed.value);
    const next = patchSettingValue(observed.value ?? null, patch).value;
    if (current && sameFields(current, next))
      return { fields: current, changed: false, acknowledged: true };
    if (attempt >= MAXIMUM_PATCH_ATTEMPTS) throw new AccountSyncTransportError('server');
    const expectedRevision = observed.revision;
    // Sent with the settings' clear generation: a clear made since drops it (409).
    // The account is named in the body (pinned), not again in the query.
    const result: AccountSyncResult = await withClearGeneration(
      'settings',
      ({ clearGeneration }) =>
        pinned(
          token,
          async (expectedAccount) => {
            try {
              return await callVelvetSdk(() =>
                applyAccountSyncMutation({
                  body: {
                    target,
                    clearGeneration,
                    operationId: offlineOperationID(),
                    expectedRevision,
                    value: { value: next },
                    expectedAccount,
                  },
                  signal: compatibleVelvetSignal(signal),
                  throwOnError: true,
                })
              );
            } catch (error) {
              if (signal.aborted) throw abortReason(signal);
              if (isUserDataCleared(error)) throw error;
              throw transportError(error);
            }
          },
          true
        ),
      { account: token, expectedAccount: false }
    );
    ensureCurrent(token);
    if (result?.status === 'applied') {
      if (!readBack) return { fields: next, changed: true, acknowledged: true };
      const shown = settingFields((await readNow()).value);
      ensureCurrent(token);
      return { fields: shown ?? next, changed: true, acknowledged: showsPatch(shown, patch) };
    }
    if (result?.status !== 'conflict') throw new AccountSyncTransportError('invalid');
    // A conflict carries Core's current document; the patch is applied over it instead.
    observed = result;
  }
}

async function replaceAccountSetting(
  document: UserSettingsDocument,
  patch: AccountSyncSettingPatch,
  token: AccountToken,
  signal: AbortSignal,
  readBack?: boolean
): Promise<PatchedAccountSetting> {
  ensureCurrent(token);
  // Each request carries this change: a confirmed switch drops it.
  const readNow = async () =>
    (
      await pinned(
        token,
        (expectedAccount) => getUserSettings(document, signal, expectedAccount),
        true
      )
    )?.value ?? null;
  const current = await readNow();
  ensureCurrent(token);
  const next = patchSettingValue(current ? { value: current } : null, patch).value;
  if (current && sameFields(current, next))
    return { fields: current, changed: false, acknowledged: true };
  await pinned(
    token,
    (expectedAccount) => putUserSettings(document, next, signal, expectedAccount, token),
    true
  );
  ensureCurrent(token);
  if (!readBack) return { fields: next, changed: true, acknowledged: true };
  const shown = await readNow();
  ensureCurrent(token);
  return { fields: shown ?? next, changed: true, acknowledged: showsPatch(shown, patch) };
}

async function queueAccountPatch(
  target: AccountSyncTarget,
  patch: AccountSyncSettingPatch,
  token: AccountToken,
  signal: AbortSignal,
  readBack?: boolean
): Promise<PatchedAccountSetting> {
  let queued = false;
  try {
    const session = await account();
    if (!session || accountEpoch() !== token.epoch) throw new AccountChangedError();
    const bound = boundTo(token, signal);
    const refresh = () => session.sync.refresh(target, bound.read, bound.authority);
    const before = await session.sync.snapshot(target, authority(), Date.now());
    // Give the patch a known document when one can be read; without one it is still kept,
    // and applied over Core's document when it is sent.
    if (!before || (!before.hasLocalIntent && !before.valueKnown))
      await refresh().catch(() => {
        if (signal.aborted) throw abortReason(signal);
      });
    ensureCurrent(token);
    const generation = await journalGeneration(session, target, token);
    ensureCurrent(token);
    const entered = await journalAdmitted(session, target, token, () =>
      session.sync.enqueuePatch(
        target,
        patch,
        authority(),
        Date.now(),
        generation,
        journalAdmission(token)
      )
    );
    queued = entered !== null;
    if (queued) changed();
    // The entry keeps its sequence when a conflict rebases it under a new identity.
    const sequence = entered?.sequence;
    const pendingFields = async () => {
      const held = await session.sync.snapshot(target, authority(), Date.now());
      return settingFields(held?.hasLocalIntent ? held.localValue : held?.value) ?? {};
    };
    try {
      ensureCurrent(token);
      await flushAccountSync();
      ensureCurrent(token);
    } catch (error) {
      // Once queued, the journal holds the change: a failed send leaves it queued.
      if (!queued || error instanceof AccountChangedError || signal.aborted) throw error;
      setNotice(target, 'pending');
      changed();
      return { fields: await pendingFields(), changed: true, acknowledged: false, sequence };
    }
    if (sequence !== undefined) {
      const entry = (await session.sync.pending(authority(), Date.now())).find(
        (item) => item.sequence === sequence
      );
      if (!entry) {
        // Gone from the journal: saved only if the acknowledged document shows it; otherwise
        // it was dropped (discarded here or in another tab, or replaced by the server's).
        const after = await session.sync.snapshot(target, authority(), Date.now());
        if (!after?.valueKnown || !showsPatch(settingFields(after.value), patch)) {
          setNotice(target, 'not_saved');
          changed();
          return {
            fields: settingFields(after?.value) ?? {},
            changed: false,
            acknowledged: false,
            conflicted: true,
            sequence,
          };
        }
      }
      if (entry && stoppedState(entry)) {
        setNotice(target, 'not_saved');
        changed();
        return {
          fields: await pendingFields(),
          changed: false,
          acknowledged: false,
          conflicted: true,
          sequence,
        };
      }
    }
    let settled = await session.sync.snapshot(target, authority(), Date.now());
    const acknowledged = !!settled && !settled.hasLocalIntent;
    if (acknowledged && readBack) {
      settled = await refresh().catch(() => null);
      ensureCurrent(token);
    }
    const fields =
      settingFields(settled?.hasLocalIntent ? settled.localValue : settled?.value) ?? {};
    const shown = acknowledged && (!readBack || (!!settled && showsPatch(fields, patch)));
    if (shown) setNotice(target, null);
    // Core changed when this patch, or the earlier unacknowledged intent it found, landed.
    return { fields, changed: queued || !!before?.hasLocalIntent, acknowledged: shown, sequence };
  } catch (error) {
    if (accountCurrent(token) && !signal.aborted && !(error instanceof UserDataClearedError)) {
      setNotice(target, queued ? 'pending' : 'not_saved');
      changed();
    }
    throw error;
  }
}

export async function flushAccountSync(): Promise<void> {
  const token = captureAccount();
  const session = await account();
  if (!session || !accountCurrent(token)) return;
  const bound = boundTo(token);
  try {
    // A patch queued without a known document waits for a read of it. A failed read leaves
    // it queued for the next flush.
    for (const target of await session.sync.awaitingRead(authority(), Date.now()))
      await session.sync.refresh(target, bound.read, bound.authority).catch(() => null);
    await session.sync.flush(bound.apply, bound.authority, Date.now, 100, journalAdmission(token));
    // An answer did not report a category's generation: read them again (GET /api/v1/user-data),
    // give the journal what was read, and send what waited for it.
    if (session.sync.staleClearGenerations().length && accountCurrent(token)) {
      await readClearGenerations(token);
      if (!accountCurrent(token)) return;
      const read = heldMap(token.subject);
      if (session.sync.staleClearGenerations().every((category) => read[category] !== undefined)) {
        await session.sync.adoptClearGenerations(read);
        await session.sync.flush(
          bound.apply,
          bound.authority,
          Date.now,
          100,
          journalAdmission(token)
        );
      }
    }
    if (accountCurrent(token)) await reconcileNotices(session);
  } catch (error) {
    // An account that changed during the flush (retired, or switched by Core's refusal) ends
    // it; there is nothing more to send for it.
    if (accountCurrent(token)) throw error;
  } finally {
    changed();
  }
}
export async function accountSyncEntries(): Promise<AccountSyncEntry[]> {
  const session = await account();
  return session ? session.sync.pending(authority(), Date.now()) : [];
}
export async function recoverAccountSync(
  id: string,
  action: 'retry' | 'discard' | 'keepLocal' | 'useServer'
): Promise<void> {
  const session = await account();
  if (!session) throw new Error('Server synchronization is unavailable.');
  if (action === 'discard') await session.sync.discard(id, authority(), Date.now());
  else if (action === 'retry') await session.sync.retry(id, authority(), Date.now());
  else await session.sync.resolve(id, action, authority(), Date.now());
  changed();
  if (action !== 'discard') await flushAccountSync();
  // A document's notice ends only once the journal holds nothing more of it.
  else if (await reconcileNotices(session)) changed();
}
