import { accountSubject } from '../../platform/query/accountSubject';
import {
  getAuthenticatedSessionUser,
  type SessionUser,
} from '../../platform/query/sessionAuthQueryOptions';
import { useQuery, useQueryClient } from '@tanstack/react-query';
import { queryKeys } from '../../platform/query/keys';
import { requestSessionCheck } from '../../platform/auth/accountCheck';
import {
  readUserDataCapability,
  readUserDataStatus,
  userDataCapabilityQueryOptions,
  userDataActivationQueryOptions,
} from '../../platform/velvet/userDataCapability';
import {
  VelvetSdkError,
  answeredAccount,
  type VelvetSdkResponse,
} from '../../platform/velvet/sdkTransport';
import {
  lastAccountDigest,
  resolveAccountBucket,
  resolveAccountDigest,
  resolveAccountIdentity,
} from './accountBuckets';
import {
  AccountChangedError,
  accountCurrent,
  accountEpoch,
  currentPin,
  type AccountToken,
} from './accountState';
import { isUserDataUnavailableForPrincipal } from './userDataAvailability';

/**
 * Where this session's account collections (favorite performers, studios, and tags; settings;
 * preferences; playlists; history) live:
 *
 * - 'core': signed in, with explicit server storage authority from the optional user-data
 *   plugin. Every read and write goes through Core, which forwards it to the plugin; the
 *   browser keeps at most a per-tab cache.
 * - 'browser': signed out, an auth-disabled session, no user-data plugin, unknown server capability, or a plugin too old
 *   for the account collections. The data is Browser-Stored Data in this account's own bucket
 *   (see accountBuckets).
 */
export type UserDataHome = 'core' | 'browser';

type Collection =
  | 'favorites'
  | 'history'
  | 'playlists'
  | 'preferences'
  | 'recommendation_feedback'
  | 'release_following'
  | 'visual';

// Storage permission comes from system info. An older or unavailable resource can fall back
// independently, without changing another collection's last resolved home.
const upgrades = new Set<Collection>();
const collectionHomes = new Map<Collection, HomeAuthority>();
let lastAuthority: HomeAuthority | undefined;

const isUpgradeRequired = (error: unknown): boolean =>
  error instanceof VelvetSdkError && error.code === 'user_data_upgrade_required';

/** True when Core answered that it holds no account collections for this sign-in. */
export const isUserDataHomeUnavailable = (error: unknown): boolean =>
  isUpgradeRequired(error) || isUserDataUnavailableForPrincipal(error);

interface HomeOptions {
  /** Only for reads verifying expectedAccount or the response account pin. */
  pinnedRead?: boolean;
  /** A newer optional resource must not silently change account storage authority. */
  fallback?: 'error';
  /** Re-read activation and storage authority together before choosing a home. */
  fresh?: boolean;
  /** Aborts the home lookup, for example with the account the operation is for. */
  signal?: AbortSignal;
  /** For writes, the session observed when the change was made. */
  account?: AccountToken;
  collection?: Collection;
}

interface ActiveHomeOptions extends HomeOptions {
  /** Inactive or unreadable activation skips background work, without changing its data. */
  activeOnly: true;
}

interface HomeAuthority {
  account: string | null;
  home: UserDataHome;
  active: boolean;
}

/** A captured account/home for an operation, including authority for deferred completion. */
export interface UserDataScope {
  account: string | null;
  isCurrent: () => Promise<boolean>;
}

type HomeOperation<T> = (scope: UserDataScope) => T | Promise<T>;

const changedHome = () =>
  new VelvetSdkError('User data is unavailable.', 'user_data_context_changed', {
    status: 503,
    method: 'GET',
  });

const accountChanged = () => {
  requestSessionCheck('account-change');
  return new AccountChangedError();
};

// A slow discovery can still be verifying the cookie when Home mounts.
// Only pin-bound reads for that account can join its storage decision.
let discovery: { epoch: number; digest: string; done: Promise<UserDataHome> } | undefined;

const resolveAuthority = async (options: HomeOptions = {}): Promise<HomeAuthority> => {
  const { fresh, collection, account: token } = options;
  const signal = token?.signal ?? options.signal;
  const bucket = token ? await resolveAccountBucket(token) : null;
  // A captured operation already names its bucket. Capability discovery is public;
  // verify the live cookie against that bucket immediately after discovery.
  const account = bucket ? bucket.digest : await resolveAccountDigest(signal);
  if (
    !fresh &&
    options.pinnedRead &&
    token?.settled &&
    account &&
    currentPin() &&
    discovery?.epoch === token.epoch &&
    discovery.digest === account
  ) {
    await discovery.done;
    if (!accountCurrent(token)) throw new AccountChangedError();
  }
  const status = fresh ? await readUserDataStatus(0) : null;
  const needsUpgrade = collection !== undefined && upgrades.has(collection);
  const available = fresh
    ? status?.available === true && status.enabled !== false
    : account && !needsUpgrade && (await readUserDataCapability());
  // Settings GETs carry expectedAccount and history and favorites check the response pin.
  // Browser storage still requires a live session lookup.
  if (
    options.pinnedRead &&
    !fresh &&
    token?.settled &&
    account &&
    available &&
    (collection === 'visual' ||
      collection === 'preferences' ||
      collection === 'history' ||
      collection === 'favorites') &&
    currentPin() &&
    lastUserDataHomeFor(account, collection) === 'core' &&
    accountCurrent(token)
  )
    return { account, home: 'core', active: false };
  // Identity can change while the capability is pending. Verify the session again before
  // handing an operation its storage home.
  const verified = await resolveAccountIdentity(signal);
  if (verified.digest !== account) {
    if (token) throw accountChanged();
    throw changedHome();
  }
  const home = account && !needsUpgrade && available ? 'core' : 'browser';
  return { account, home, active: status?.enabled === true };
};

// Initial discovery needs no private bucket before verification. Compare the
// issuer-qualified subjects directly so hashing cannot delay the second request.
export const resolveUserDataHome = async (
  onVerified?: (user: SessionUser) => void,
  allowPendingCapability = false
): Promise<UserDataHome> => {
  let pending = true;
  const capability = readUserDataCapability().finally(() => {
    pending = false;
  });
  const [first] = await Promise.all([
    getAuthenticatedSessionUser({ current: 'immediate' }),
    allowPendingCapability ? undefined : capability,
  ]);
  // Let a near-complete system info read join the second verification.
  // A short wait avoids another round trip for every pinned reader. Never
  // hold up Home indefinitely when discovery needs a separate check.
  if (pending && first?.accountPin)
    await Promise.race([capability, new Promise<void>((resolve) => setTimeout(resolve, 50))]);
  const verifyAfterDiscovery = pending;
  const verified = await resolveAccountIdentity(undefined, true);
  if (accountSubject(first) !== accountSubject(verified.user)) throw changedHome();
  const finish = async () => {
    const available = await capability;
    // A slow capability response can span a sign-out. Never assign storage
    // authority to a different cookie, even when Home has already mounted.
    if (verifyAfterDiscovery) {
      const current = await getAuthenticatedSessionUser({ current: true });
      if (accountSubject(current) !== accountSubject(verified.user)) throw accountChanged();
    }
    const authority: HomeAuthority = {
      account: verified.digest,
      home: verified.digest && available ? 'core' : 'browser',
      active: false,
    };
    if (authority.account === lastAccountDigest()) {
      if (lastAuthority?.account !== authority.account || lastAuthority.home !== authority.home)
        collectionHomes.clear();
      lastAuthority = authority;
    }
    return authority.home;
  };
  if (verified.user) onVerified?.(verified.user);
  const done = finish();
  const pendingHome =
    verifyAfterDiscovery && verified.digest && onVerified
      ? { epoch: accountEpoch(), digest: verified.digest, done }
      : undefined;
  if (pendingHome) discovery = pendingHome;
  try {
    return await done;
  } finally {
    if (discovery === pendingHome) discovery = undefined;
  }
};

/** The last server storage authority, for synchronous readers. */
export const lastUserDataHome = (): UserDataHome => lastAuthority?.home ?? 'browser';

/** The collection's last resolved home, or the account's server storage authority at startup. */
export const lastUserDataHomeFor = (
  account: string | null,
  collection: Collection
): UserDataHome | undefined => {
  const resolved = collectionHomes.get(collection);
  if (resolved?.account === account) return resolved.home;
  return lastAuthority?.account === account ? lastAuthority.home : undefined;
};

/**
 * Runs at the account's home. Fresh operations capture one activation/storage decision;
 * deferred work can verify it again before writing. Existing collection callers retain
 * their cached capability behavior and unavailable-principal browser fallback.
 */
export function inUserDataHome<T>(
  core: HomeOperation<T>,
  browser: HomeOperation<T>,
  options?: HomeOptions
): Promise<T>;
export function inUserDataHome(
  core: HomeOperation<void>,
  browser: HomeOperation<void>,
  options: ActiveHomeOptions
): Promise<void>;
export async function inUserDataHome<T>(
  core: HomeOperation<T>,
  browser: HomeOperation<T>,
  options: HomeOptions | ActiveHomeOptions = {}
): Promise<T | undefined> {
  const activeOnly = 'activeOnly' in options && options.activeOnly;
  // Active operations always need current activation, even if their caller omitted fresh.
  const fresh = options.fresh || activeOnly;
  const { collection, account: token } = options;
  const resolution = { ...options, fresh };
  let authority: HomeAuthority;
  try {
    authority = await resolveAuthority(resolution);
  } catch (error) {
    if (activeOnly) return;
    if (token && !accountCurrent(token)) throw new AccountChangedError();
    throw error;
  }
  if (activeOnly && !authority.active) return;
  const scope: UserDataScope = {
    account: authority.account,
    isCurrent: async () => {
      try {
        const current = await resolveAuthority(resolution);
        return (
          current.account === authority.account &&
          current.home === authority.home &&
          (!activeOnly || current.active)
        );
      } catch {
        return false;
      }
    },
  };
  const remember = () => {
    if (collection && authority.account === lastAccountDigest())
      collectionHomes.set(collection, authority);
  };
  if (token && !accountCurrent(token)) throw new AccountChangedError();
  if (authority.home === 'browser') {
    remember();
    return browser(scope);
  }
  try {
    remember();
    const result = await core(scope);
    if (fresh && !(await scope.isCurrent())) throw changedHome();
    return result;
  } catch (error) {
    if (options.fallback === 'error' || !isUserDataHomeUnavailable(error)) throw error;
    // Recheck identity before fallback: an old response must stay in its own account.
    const account = await resolveAccountDigest(token?.signal ?? options.signal);
    if (token && !accountCurrent(token)) throw new AccountChangedError();
    if (account !== authority.account) {
      if (token) throw accountChanged();
      throw changedHome();
    }
    if (collection && isUpgradeRequired(error)) upgrades.add(collection);
    authority = { ...authority, home: 'browser' };
    remember();
    return browser(scope);
  }
}

// Feedback and candidates are consumed together. Wait only for concurrent
// transports in this epoch, never for their verification (which would deadlock).
// A slow peer must not hold up a standalone reader indefinitely.
const recommendationReads = new Map<number, Set<Promise<unknown>>>();
// Favorites may join the final cookie check, but cannot delay ranking.
// Wait for transports only. Each reader still verifies its own account.
export async function waitForRecommendationReads(epoch: number): Promise<void> {
  const reads = recommendationReads.get(epoch);
  if (reads?.size) {
    let timer: ReturnType<typeof setTimeout> | undefined;
    try {
      await Promise.race([
        Promise.allSettled([...reads]),
        new Promise<void>((resolve) => {
          timer = setTimeout(resolve, 600);
        }),
      ]);
    } finally {
      clearTimeout(timer);
    }
  }
}
async function readTogether<T>(epoch: number, request: () => Promise<T>): Promise<T> {
  const reads = recommendationReads.get(epoch) ?? new Set<Promise<unknown>>();
  recommendationReads.set(epoch, reads);
  const pending = request();
  reads.add(pending);
  try {
    const result = await pending;
    if (reads.size > 1) await waitForRecommendationReads(epoch);
    return result;
  } finally {
    reads.delete(pending);
    if (!reads.size) recommendationReads.delete(epoch);
  }
}

// Core checks storage availability and identifies the authenticated account on each
// recommendation response. Start the read without a separate session round trip.
// Keep the final cookie check for a switch in another tab while Core was working.
export async function readRecommendationHome<T>(
  token: AccountToken | undefined,
  core: () => Promise<VelvetSdkResponse<T>>,
  browser: HomeOperation<T>,
  collection?: 'recommendation_feedback'
): Promise<T> {
  const pin = currentPin();
  if (pin && token?.settled && token.subject && !(collection && upgrades.has(collection))) {
    if (!accountCurrent(token)) throw new AccountChangedError();
    const status = await readUserDataStatus();
    if (!accountCurrent(token)) throw new AccountChangedError();
    if (status?.available && status.enabled === true) {
      const { data, response } = await readTogether(token.epoch, core);
      if (!accountCurrent(token)) throw new AccountChangedError();
      if (currentPin() !== pin || answeredAccount(response) !== pin) throw accountChanged();
      const [{ user }, latest] = await Promise.all([
        resolveAccountIdentity(token.signal),
        readUserDataStatus(0),
      ]);
      if (!latest?.available || latest.enabled !== true) throw changedHome();
      if (
        !accountCurrent(token) ||
        accountSubject(user) !== token.subject ||
        user?.accountPin !== pin
      )
        throw accountChanged();
      return data;
    }
  }
  return inUserDataHome(async () => (await core()).data, browser, {
    fresh: true,
    fallback: 'error',
    account: token,
    collection,
  });
}

/** The application shares availability; cards do not own query observers. */
export const useUserDataCollections = (recommendationsEnabled: boolean) => {
  // Keep the shared capability and activation observers authoritative. Their
  // boolean projections intentionally omit the original transport error.
  const client = useQueryClient();
  const status = () => client.getQueryState(queryKeys.userDataStatus());
  const refetchInterval = () => {
    const error = status()?.error;
    return Math.max(30_000, error instanceof VelvetSdkError ? (error.retryAfterMs ?? 0) : 0);
  };
  const capability = useQuery({ ...userDataCapabilityQueryOptions(), refetchInterval });
  const activation = useQuery({ ...userDataActivationQueryOptions(), refetchInterval });
  const failure = status();
  const error = failure?.error;
  const paused = capability.isPaused || activation.isPaused;
  const retryAt =
    error instanceof VelvetSdkError && error.retryAfterMs && failure
      ? failure.errorUpdatedAt + error.retryAfterMs
      : undefined;
  return {
    available: activation.data === true || capability.data === true || recommendationsEnabled,
    isLoading: !paused && (capability.isPending || activation.isPending),
    throttled: error instanceof VelvetSdkError && error.status === 429,
    retryAt,
    offline: paused || (typeof navigator !== 'undefined' && navigator.onLine === false),
    retry:
      paused || capability.data === null || capability.isError || activation.isError
        ? () => {
            if (retryAt && Date.now() < retryAt) return;
            void capability.refetch();
            void activation.refetch();
          }
        : undefined,
  };
};

/** The bucket digest of the account the latest resolution found (null when signed out). */
export const userDataAccount = (): string | null => lastAccountDigest();

/** Test seam: forget what this page learned about the user-data plugin. */
export const resetUserDataHome = (): void => {
  discovery = undefined;
  upgrades.clear();
  collectionHomes.clear();
  lastAuthority = undefined;
};
