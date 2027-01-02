// Headset media as a browser session: plans, streams, scripts and pictures go to Core with the
// session's own access token, read from the session for every request. Without a usable one the
// request is refused. Tokens are never logged or returned.
import {
  HeadsetRenewalUnavailableError,
  HeadsetSignedOutError,
  createSessionFetch,
} from './headset-session-core.js';

// A player asks for many segments at once; each waits at most this long for the shared renewal.
const RENEWAL_WAIT_MS = 10_000;
// After a failed renewal the session's media do not ask the sign-in provider again for this long.
const RENEWAL_PAUSE_MS = 5_000;
const PAUSES_MAX = 1000;
const CORE_API = '/api/v1/';
const API_VERSION = 'v1';

const withTimeLimit = (promise, limitMs) => {
  let timer;
  const limit = new Promise((_resolve, reject) => {
    timer = setTimeout(() => reject(new Error('session renewal took too long')), limitMs);
  });
  return Promise.race([promise, limit]).finally(() => clearTimeout(timer));
};

export function createHeadsetSessionMedia({
  baseUrl,
  refreshSessionAccessToken,
  expireSession,
  fetchImpl = globalThis.fetch,
  logger = console,
  now = () => Date.now(),
  renewalWaitMs = RENEWAL_WAIT_MS,
  renewalPauseMs = RENEWAL_PAUSE_MS,
}) {
  const root = String(baseUrl || '').replace(/\/$/, '');
  const pausedUntil = new Map();
  const pause = (id) => {
    const at = now();
    if (pausedUntil.size >= PAUSES_MAX) {
      for (const [key, until] of pausedUntil) if (until <= at) pausedUntil.delete(key);
      if (pausedUntil.size >= PAUSES_MAX) pausedUntil.clear();
    }
    pausedUntil.set(id, at + renewalPauseMs);
  };

  // Parallel renewals of one session are already one call (oidc-session-refresh.js).
  const renew = async (request) => {
    const id = request.sessionID;
    if (pausedUntil.get(id) > now()) return null;
    try {
      const token = await withTimeLimit(refreshSessionAccessToken(request), renewalWaitMs);
      if (token) pausedUntil.delete(id);
      else pause(id);
      return token;
    } catch (error) {
      if (error?.error !== 'invalid_grant') pause(id);
      throw error;
    }
  };
  const sessionFetch = createSessionFetch({
    fetchImpl,
    refreshSessionAccessToken: typeof refreshSessionAccessToken === 'function' ? renew : undefined,
    expireSession,
    logger,
  });

  /** A fetch to Core as `request`'s session (openBrowserSession, or the browser's own request). */
  const fetchFor = (request, response) => {
    const send = sessionFetch(request, response);
    return async (url, init) => {
      if (!String(request?.session?.tokens?.access_token || '').trim()) {
        throw new HeadsetSignedOutError('signed out');
      }
      return send(url, init);
    };
  };

  return {
    fetchFor,
    /** A picture, preview or subtitle by its /api/v1 path. */
    fetchResource: (request, response, path, { method = 'GET', headers = {} } = {}) => {
      if (!String(path || '').startsWith(CORE_API)) {
        throw new Error('Velvet resource path is not authorized');
      }
      return fetchFor(request, response)(new URL(path, `${root}/`), {
        method,
        headers: { Accept: '*/*', 'Velvet-API-Version': API_VERSION, ...headers },
      });
    },
  };
}

/** Answers a media request its session could not make; false for any other error. */
export function answerSessionError(error, res, signedOut) {
  if (error instanceof HeadsetRenewalUnavailableError) {
    res.setHeader('Retry-After', '5');
    res.status(503).json({ error: 'session_renewal_unavailable' });
    return true;
  }
  if (error instanceof HeadsetSignedOutError) {
    signedOut();
    return true;
  }
  return false;
}
