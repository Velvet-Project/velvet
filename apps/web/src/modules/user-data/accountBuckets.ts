import { accountSubject } from '../../platform/query/accountSubject';
import { getAuthenticatedSessionUser } from '../../platform/query/sessionAuthQueryOptions';
import { requestSessionCheck } from '../../platform/auth/accountCheck';
import { VelvetSdkError, type AccountBoundRequest } from '../../platform/velvet/sdkTransport';
import {
  AccountChangedError,
  accountCurrent,
  captureAccount,
  type AccountToken,
} from './accountState';

// The account a destructive request names comes from the account journal's half of account sync,
// loaded only when such a request is sent (startup reads buckets, never sends one).
const loadAccountSync = () => import('./accountSync');

// Browser-Stored Data is kept per account. Signed-out use has one bucket (the base storage
// key); each signed-in account gets its own, keyed by a digest of its account subject (the
// issuer-qualified OIDC subject, or the device user), so a shared browser never shows one
// person's data to another. The subject itself is never stored.

const ACCOUNT_SEPARATOR = '.account.';
const ACCOUNT_CHANNEL = 'velvet-account';
const digests = new Map<string, string>();
let lastDigest: string | null = null;

/**
 * The SHA-256 of a text, in hex. Browsers offer crypto.subtle only over HTTPS or on the same
 * machine; elsewhere the same digest comes from a library that loads only then.
 */
export const sha256Hex = async (text: string): Promise<string> => {
  const bytes = new TextEncoder().encode(text);
  const digest = crypto.subtle
    ? new Uint8Array(await crypto.subtle.digest('SHA-256', bytes))
    : (await import('@noble/hashes/sha2.js')).sha256(bytes);
  return Array.from(digest, (byte) => byte.toString(16).padStart(2, '0')).join('');
};

const digestSubject = async (subject: string): Promise<string> => {
  const known = digests.get(subject);
  if (known) return known;
  const hex = (await sha256Hex(subject)).slice(0, 32);
  digests.set(subject, hex);
  return hex;
};

/** The bucket digest of an account subject, without asking the server who is signed in. */
export const subjectDigest = (subject: string): Promise<string> => digestSubject(subject);

/** The bucket digest of an account subject this page already computed, for synchronous readers. */
export const knownSubjectDigest = (subject: string): string | null => digests.get(subject) ?? null;

/**
 * The digest naming the signed-in account's bucket, or null when signed out (or signed in
 * to an auth-disabled development session, which has no account).
 */
export const forgetAccountDigest = (): void => {
  lastDigest = null;
};

/** Tells other tabs on this browser that the signed-in account changed. */
export const publishAccountChange = (): void => {
  forgetAccountDigest();
  if (typeof BroadcastChannel === 'undefined') return;
  const channel = new BroadcastChannel(ACCOUNT_CHANNEL);
  channel.postMessage({ type: 'account-changed' });
  channel.close();
};

/**
 * Removes the positions the server may not have (modules/playback/unsentResume.ts), of every
 * account, when a person signs out. An expired session keeps them: a restart of the server can end
 * it, and that is when a save fails.
 */
export const forgetUnsentResume = (): void => {
  try {
    for (const key of Object.keys(localStorage))
      if (key.startsWith('unsentResume')) localStorage.removeItem(key);
  } catch {
    // Blocked storage holds none.
  }
};

export const subscribeAccountChanges = (onChange: () => void): (() => void) => {
  if (typeof BroadcastChannel === 'undefined') return () => {};
  const channel = new BroadcastChannel(ACCOUNT_CHANNEL);
  channel.onmessage = () => {
    forgetAccountDigest();
    onChange();
  };
  return () => channel.close();
};

/**
 * The digest of the account the session cookie names now. The lookup ends with `signal` (an
 * operation's account, for example). Synchronous readers (lastAccountDigest) learn it only when
 * this tab does not already know a different account: an answer for another tab's sign-in is
 * returned to its caller, whose account checks refuse it, but never becomes this tab's bucket.
 */
export const resolveAccountIdentity = async (signal?: AbortSignal, immediate = false) => {
  const user = await getAuthenticatedSessionUser({
    current: immediate ? 'immediate' : true,
    signal,
  });
  signal?.throwIfAborted();
  const subject = accountSubject(user);
  const digest = subject ? await digestSubject(subject) : null;
  signal?.throwIfAborted();
  const tab = captureAccount();
  if (!tab.settled || tab.subject === subject) {
    lastDigest = digest;
  }
  return { digest, user };
};

export const resolveAccountDigest = async (signal?: AbortSignal) =>
  (await resolveAccountIdentity(signal)).digest;

/** The account digest the latest resolveAccountDigest found, for synchronous readers. */
export const lastAccountDigest = (): string | null => lastDigest;

/** The storage key of baseKey's bucket for an account (the base key when signed out). */
export const accountStorageKey = (baseKey: string, digest = lastAccountDigest()): string =>
  digest ? `${baseKey}${ACCOUNT_SEPARATOR}${digest}` : baseKey;

/**
 * The storage key of an account's clear generations (see clearGenerations.ts): kept in the
 * account's own bucket in localStorage, so every tab of this browser shares it (storage events).
 */
export const clearGenerationsStorageKey = (digest: string | null): string =>
  accountStorageKey('velvetClearGenerations', digest);

/**
 * One account as an operation captured it: its token and its bucket digest (null: signed-out
 * use, which is an account of its own). Destructive helpers take one and delete only what it
 * names; they never look up "the current" account again.
 */
export interface AccountBucket {
  readonly token: AccountToken;
  readonly digest: string | null;
}

/** Throws AccountChangedError unless the bucket's account is still the one current here. */
export const ensureBucketCurrent = (bucket: AccountBucket): void => {
  if (!accountCurrent(bucket.token)) throw new AccountChangedError();
};

/**
 * The bucket of a captured account. Its digest is computed from the account's own subject, never
 * from whoever the session names now. Throws AccountChangedError when the account is no longer the
 * current one, or when the tab did not know its account as it was captured (being verified, or
 * signing out): a change made then belongs to no account.
 */
export const resolveAccountBucket = async (token: AccountToken): Promise<AccountBucket> => {
  if (!accountCurrent(token) || (!token.subject && !token.settled)) throw new AccountChangedError();
  const digest = token.subject ? await digestSubject(token.subject) : null;
  if (!accountCurrent(token)) throw new AccountChangedError();
  return { token, digest };
};

/** The bucket of the account this tab is signed in as now, for callers acting for it. */
export const resolveCurrentAccountBucket = (): Promise<AccountBucket> =>
  resolveAccountBucket(captureAccount());

/**
 * Sends server requests for a bucket's account. A request carries the shared session cookie, so
 * Core acts for whichever account that cookie names when it reads the request, and another tab can
 * sign another account in before this tab hears of it. So:
 *
 * - the session is looked up first and must name this account;
 * - `send` gets a binding whose check runs in the very step that hands each request to fetch (no
 *   await between them), and whose signal aborts the requests once this tab sees the account
 *   change;
 * - every destructive request names this account to Core (expectedAccount: the gateway's pin for
 *   it), and Core refuses it with 409 account_mismatch, before the user-data plugin is invoked,
 *   when the cookie names another account by then. That refusal is an account change here too:
 *   this tab verifies its session again.
 *
 * Any failure once the account is no longer current, and any account_mismatch, is
 * AccountChangedError. A signed-in account whose session has no pin sends no destructive request
 * (AccountUnboundError).
 */
export const sendForAccount = async <T>(
  bucket: AccountBucket,
  send: (bound: AccountBoundRequest) => Promise<T>
): Promise<T> => {
  let expectedAccountOf: ((token: AccountToken) => string) | undefined;
  const bound: AccountBoundRequest = {
    signal: bucket.token.signal,
    ensureCurrent: () => ensureBucketCurrent(bucket),
    // Loaded below, before `send` runs.
    expectedAccount: () => expectedAccountOf!(bucket.token),
    account: bucket.token,
  };
  try {
    bound.ensureCurrent();
    const [digest, accountSync] = await Promise.all([
      resolveAccountDigest(bucket.token.signal),
      loadAccountSync(),
    ]);
    expectedAccountOf = accountSync.expectedAccountOf;
    if (digest !== bucket.digest) throw new AccountChangedError();
    bound.ensureCurrent();
    return await send(bound);
  } catch (error) {
    if (error instanceof VelvetSdkError && error.code === 'account_mismatch') {
      requestSessionCheck(accountCurrent(bucket.token) ? 'account-change' : 'check');
      throw new AccountChangedError();
    }
    if (!accountCurrent(bucket.token)) throw new AccountChangedError();
    throw error;
  }
};
