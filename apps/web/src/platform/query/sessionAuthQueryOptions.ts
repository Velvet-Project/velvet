import { queryOptions } from '@tanstack/react-query';

import { queryClient } from './client';
import { queryKeys } from './keys';
import { accountSubject } from './accountSubject';
import { signingOut } from '../../modules/user-data/accountState';

export interface SessionUser {
  id: string;
  email: string;
  name: string;
  sub?: string;
  profile?: { sub?: string };
  /** The OIDC issuer that qualifies the subject; absent for device users and older sessions. */
  issuer?: string;
  /** Present for device-token users. */
  tokenId?: string;
  /** The account Velvet Core names this session's access token by (computed by the gateway). */
  accountPin?: string;
  authDisabled?: boolean;
  [key: string]: unknown;
}

interface SessionResponse {
  authenticated?: boolean;
  user?: SessionUser;
}

// Every session lookup ends: one that has not answered in 30 seconds (the gateway's own
// deadline) is aborted and fails like any other failed lookup. A caller's abort still aborts it.
const SESSION_LOOKUP_DEADLINE_MS = 30_000;
const withLookupDeadline = async <T>(
  signal: AbortSignal | undefined,
  lookup: (signal: AbortSignal) => Promise<T>
): Promise<T> => {
  const controller = new AbortController();
  const timer = setTimeout(
    () => controller.abort(new DOMException('The session lookup timed out.', 'TimeoutError')),
    SESSION_LOOKUP_DEADLINE_MS
  );
  const forward = () => controller.abort(signal?.reason);
  if (signal?.aborted) forward();
  else signal?.addEventListener('abort', forward, { once: true });
  try {
    return await lookup(controller.signal);
  } finally {
    clearTimeout(timer);
    signal?.removeEventListener('abort', forward);
  }
};

// The session's answer: the user, or null when the server says no one is signed in. A failed
// lookup (the network, a server error, or its deadline) throws: it is no answer about the session.
const readSessionUserWithin = async (signal: AbortSignal): Promise<SessionUser | null> => {
  const response = await fetch('/auth/user', {
    credentials: 'include',
    signal,
  });
  if (response.status >= 500) throw new Error('The session could not be read.');
  if (!response.ok) return null;
  const data = (await response.json()) as SessionResponse;
  return data.authenticated ? (data.user ?? null) : null;
};
const readSessionUser = (signal?: AbortSignal): Promise<SessionUser | null> =>
  withLookupDeadline(signal, readSessionUserWithin);

export const fetchSessionUser = async (signal?: AbortSignal): Promise<SessionUser | null> => {
  try {
    return await readSessionUser(signal);
  } catch {
    return null;
  }
};

// Playback, favorites and cache restore ask this too; reuse the session the app just loaded
// instead of asking the server again.
const SESSION_REUSE_MS = 30_000;

// A session check leaves the session unknown until /auth/user answers again. Protected routes
// wait (verifying) while the cached session is held. A retirement or evidence of an account
// change advances the generation even while a verification is pending.
let generation = 0;
let answered = 0;
const verificationListeners = new Set<() => void>();
const announceVerification = () => {
  for (const listener of [...verificationListeners]) listener();
};
/** Marks the session as being verified again; the caller refetches it. */
export const beginSessionVerification = (): void => {
  queuedCheck = undefined;
  generation++;
  announceVerification();
};
/** Whether a verification still waits for the session's answer. */
export const sessionVerifying = (): boolean => answered < generation;
export const subscribeSessionVerification = (listener: () => void): (() => void) => {
  verificationListeners.add(listener);
  return () => verificationListeners.delete(listener);
};
const settleVerification = (asked: number) => {
  if (asked <= answered) return;
  answered = asked;
  announceVerification();
};

export const sessionAuthQueryOptions = () =>
  queryOptions({
    queryKey: queryKeys.session(),
    // A failed lookup is not a sign-out: the last known session stays until a definite answer,
    // except during verification, when it answers signed-out.
    // A lookup settles only the generation it started in. If newer evidence arrived during
    // the lookup, ask again. The whole verification shares one deadline from its first lookup.
    // When it passes, the latest generation settles as signed-out.
    queryFn: ({ signal }) =>
      withLookupDeadline(signal, async (bounded) => {
        for (;;) {
          const asked = generation;
          let user: SessionUser | null = null;
          let failed = false;
          try {
            user = await readSessionUserWithin(bounded);
          } catch (error) {
            // A lookup superseded by a later one answers nothing.
            if (signal?.aborted) throw error;
            failed = true;
          }
          // Superseded after its answer was read: it still answers nothing.
          if (signal?.aborted) throw signal.reason;
          if (generation !== asked) {
            if (!bounded.aborted) continue;
            settleVerification(generation);
            return null;
          }
          if (!failed) {
            settleVerification(asked);
            return user;
          }
          // Signing out ends the page's own requests, so a failure then says nothing.
          if (asked > answered && !signingOut()) {
            settleVerification(asked);
            return null;
          }
          const known = queryClient.getQueryData<SessionUser | null>(queryKeys.session());
          return known === undefined ? null : known;
        }
      }),
    retry: false,
    staleTime: SESSION_REUSE_MS,
    refetchOnWindowFocus: true,
  });

// The signed-in user of a real OIDC session, or null. Auth-disabled development
// sessions have no Velvet Core subject, so their user details stay Browser-Stored Data.
export const getAuthenticatedSessionUser = async (
  options: { current?: boolean | 'immediate'; signal?: AbortSignal } = {}
): Promise<SessionUser | null> => {
  // During bootstrap there are no mounted readers to batch with. Timer tasks
  // can queue behind dozens of shell chunks, delaying both cookie checks.
  if (options.current === 'immediate')
    return withLookupDeadline(options.signal, getCurrentAccountSessionUser);
  if (options.current) return currentSessionBatch(options.signal);
  const user = await queryClient.fetchQuery(sessionAuthQueryOptions());
  return user != null && user.authDisabled !== true ? user : null;
};

// Share only checks queued before the request starts. A later caller must
// never reuse an already dispatched request, even when it is still pending.
// Cancellation belongs to each reader. Abort the transport only when all have left.
type SessionCheck = {
  controller: AbortController;
  readers: number;
  result: Promise<SessionUser | null>;
};
let queuedCheck: SessionCheck | undefined;

function queueCheck(): SessionCheck {
  const controller = new AbortController();
  // Gather query completions within a frame. The wait counts against the lookup deadline.
  const turn =
    typeof document !== 'undefined' && !document.hidden
      ? new Promise<void>((resolve) => setTimeout(resolve, 12))
      : Promise.resolve();
  const check: SessionCheck = {
    controller,
    readers: 0,
    result: withLookupDeadline(controller.signal, async (signal) => {
      await turn;
      if (queuedCheck === check) queuedCheck = undefined;
      signal.throwIfAborted();
      return getCurrentAccountSessionUser(signal);
    }),
  };
  return check;
}

async function currentSessionBatch(signal?: AbortSignal) {
  signal?.throwIfAborted();
  const check = (queuedCheck ??= queueCheck());
  check.readers++;
  if (!signal) return check.result;
  return new Promise<SessionUser | null>((resolve, reject) => {
    const abort = () => {
      reject(signal.reason);
      if (--check.readers === 0) {
        if (queuedCheck === check) queuedCheck = undefined;
        check.controller.abort();
      }
    };
    signal.addEventListener('abort', abort, { once: true });
    check.result.then(resolve, reject).finally(() => signal.removeEventListener('abort', abort));
  });
}

/** Private browser storage needs the cookie's current principal, even while the UI's
 * session query is fresh or an older query is still pending. A failed lookup is not
 * proof of signed-out use and must never select the anonymous storage bucket. */
const getCurrentAccountSessionUser = async (signal: AbortSignal): Promise<SessionUser | null> => {
  const response = await fetch('/auth/user', {
    credentials: 'include',
    cache: 'no-store',
    priority: 'high',
    signal,
  });
  if (!response.ok) throw new Error('The current account could not be verified.');
  const data: unknown = await response.json();
  if (!data || typeof data !== 'object' || !('authenticated' in data))
    throw new Error('The current account could not be verified.');
  if (data.authenticated === false) return null;
  if (
    data.authenticated !== true ||
    !('user' in data) ||
    !data.user ||
    typeof data.user !== 'object'
  )
    throw new Error('The current account could not be verified.');
  const user = data.user as SessionUser;
  if (user.authDisabled === true && typeof user.id === 'string' && user.id.trim()) return null;
  if (!accountSubject(user)) throw new Error('The current account could not be verified.');
  return user;
};

export const isSessionAuthenticated = async (): Promise<boolean> =>
  (await getAuthenticatedSessionUser()) !== null;
