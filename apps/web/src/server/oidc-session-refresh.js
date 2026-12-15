// Browser OIDC session renewal: access-token refresh on expiry or a Velvet Server 401, and the periodic
// provider re-check of every session (see docs/oidc-providers.md).
//
// A session that holds a refresh token is re-checked at the provider with a refresh-token grant
// every `settings.recheckIntervalMs`. A rejected grant (`invalid_grant`: revoked, expired,
// account disabled) ends the session. Provider or network failures keep it while the last
// successful check is within one interval plus `settings.recheckGraceMs`; after that the
// session fails closed. A session without a refresh token ends `settings.sessionMaxAgeMs` after
// sign-in instead, regardless of cookie activity.
//
// Both renewal paths share one single-flight map per session, so a rotating refresh token is
// never redeemed twice.

import { isBrowserEntryRequest } from './auth-redirect.js';
import { extractSessionPermissions } from './oidc-permissions.js';

// One configured issuer/client per gateway. Share discovery, never session credentials.
export function createOidcDiscovery(discover, now = Date.now) {
  const ttl = 5 * 60_000;
  let cached;
  let pending;
  let expiresAt = 0;
  let timer;
  const refresh = () => {
    if (pending) return pending;
    clearTimeout(timer);
    pending = discover()
      .then((configuration) => {
        cached = configuration;
        expiresAt = now() + ttl;
        // Fetch only public issuer metadata ahead of expiry. On failure, keep the
        // original deadline and retry on demand. Never serve expired configuration.
        timer = setTimeout(() => void refresh().catch(() => {}), ttl - 30_000);
        timer.unref?.();
        return configuration;
      })
      .finally(() => {
        pending = undefined;
      });
    return pending;
  };
  return () => (now() < expiresAt ? Promise.resolve(cached) : refresh());
}

// After a failed re-check, wait this long before asking the provider again.
const RECHECK_RETRY_DELAY_MS = 60 * 1000;

const saveSession = (session) =>
  new Promise((resolve, reject) => {
    if (typeof session?.save !== 'function') {
      resolve();
      return;
    }
    session.save((error) => {
      if (error) reject(error);
      else resolve();
    });
  });

const reloadSession = (request) =>
  new Promise((resolve, reject) => {
    if (typeof request.session?.reload !== 'function') return resolve();
    const tracking = request.session.oidcSession;
    // Express replaces request.session with the persisted session on reload.
    request.session.reload((error) => {
      // Preserve the initial conservative window when migrating a legacy record. Reloading
      // that untracked record must not turn a failed check into a new freshness timestamp.
      if (!error && request.session && !request.session.oidcSession && tracking) {
        request.session.oidcSession = { ...tracking };
      }
      return error ? reject(error) : resolve();
    });
  }).catch((error) => {
    // A failed reload must not leave the captured authenticated copy on this request.
    request.session = null;
    throw error;
  });

const getExpiresAt = (tokens, nowMs) => {
  if (Number.isFinite(tokens?.expires_at)) return tokens.expires_at;
  if (Number.isFinite(tokens?.expires_in)) {
    return Math.floor(nowMs / 1000) + tokens.expires_in;
  }
  return undefined;
};

const isNonEmptyString = (value) => typeof value === 'string' && value.trim() !== '';

// Only a definitive refresh-grant rejection ends a session; everything else is retryable.
export const isRefreshGrantRejected = (error) => error?.error === 'invalid_grant';

const isOidcSession = (session) =>
  !session?.administratorSession &&
  Boolean(session?.user) &&
  isNonEmptyString(session?.tokens?.access_token);

/**
 * Ends the local browser session. Regenerating keeps a fresh, empty session on the request so
 * the rest of the request runs unauthenticated; the old session is removed from the store.
 */
export const endOidcSession = (request) =>
  new Promise((resolve, reject) => {
    const session = request?.session;
    const method =
      typeof session?.regenerate === 'function'
        ? 'regenerate'
        : typeof session?.destroy === 'function'
          ? 'destroy'
          : null;
    if (!method) {
      if (session) delete session.user;
      resolve();
      return;
    }
    session[method]((error) => (error ? reject(error) : resolve()));
  });

export const createOidcSessionRenewal = ({ getOidcClient, settings, now = Date.now, logger }) => {
  const pendingRenewals = new Map();
  let reportedMissingRefreshToken = false;
  let reportedShortRefreshLifetime = false;

  // Reload adopts ordinary persisted changes. The adapter's atomic generation comparison,
  // including after asynchronous UserInfo, is what fences this save against logout.
  const commitRenewedSession = async (request, subjectId, apply) => {
    try {
      await reloadSession(request);
    } catch {
      return false;
    }
    if (!request.session?.user?.id || request.session.user.id !== subjectId) return false;
    await apply(request.session);
    try {
      await saveSession(request.session);
    } catch (error) {
      if (error?.code === 'SESSION_FENCED') return false;
      throw error;
    }
    return true;
  };

  const refreshProfile = async (session, configuration, accessToken) => {
    const fetchUserInfo = getOidcClient?.()?.fetchUserInfo;
    if (typeof fetchUserInfo !== 'function' || !session?.user?.id) return false;
    try {
      const profile = await fetchUserInfo(configuration, accessToken, session.user.id);
      if (!profile || profile.sub !== session.user.id) return false;
      session.user = {
        ...session.user,
        email: profile.email ?? session.user.email,
        name: profile.name || profile.preferred_username || profile.email || session.user.name,
        profile,
      };
      return true;
    } catch (error) {
      logger?.warn?.('OIDC session re-check could not refresh the user profile', {
        error: error?.message || String(error),
      });
      return false;
    }
  };

  const markChecked = (session) => {
    const checkedAt = now();
    const loginAt = Number.isFinite(session.oidcSession?.loginAt)
      ? session.oidcSession.loginAt
      : checkedAt;
    session.oidcSession = { loginAt, checkedAt };
  };

  const recordCheckFailure = (session) => {
    const checkedAt = Number.isFinite(session.oidcSession?.checkedAt)
      ? session.oidcSession.checkedAt
      : now();
    session.oidcSession = {
      ...session.oidcSession,
      loginAt: Number.isFinite(session.oidcSession?.loginAt) ? session.oidcSession.loginAt : now(),
      checkedAt,
      retryAt: now() + RECHECK_RETRY_DELAY_MS,
    };
  };

  const markCheckFailed = async (session) => {
    if (!session) return;
    recordCheckFailure(session);
    try {
      await saveSession(session);
    } catch {
      // The retry delay is best-effort; the grace limit still applies on the next request.
    }
  };

  // Runs `adopt` and, when it does not adopt, a refresh-token grant — once per session at a
  // time. Resolves to { tokens } (null when there is nothing to renew) or rejects with the
  // provider error. Joined callers reload their own session copy afterwards.
  const renew = (request, adopt, { tokenExpiry = false, early = false } = {}) => {
    const key = request.sessionID || request.session;
    const existing = pendingRenewals.get(key);
    if (existing) {
      const started = now();
      return {
        pending: existing.finally(() => {
          request.renewalWaitMs = now() - started;
        }),
        joined: true,
      };
    }

    const oidcClient = getOidcClient?.();
    const pending = (async () => {
      await reloadSession(request);
      const currentSession = request.session;
      if (adopt(currentSession)) {
        return { tokens: currentSession.tokens, permissions: currentSession.user?.permissions };
      }
      const refreshToken = currentSession?.tokens?.refresh_token;
      if (!isNonEmptyString(refreshToken)) return { tokens: null };
      if (!oidcClient?.refreshTokenGrant) {
        // OIDC is not initialized (startup discovery failed): the provider is unreachable.
        if (!early) await markCheckFailed(currentSession);
        return { tokens: null, failed: true };
      }
      let tokens;
      let configuration;
      const started = now();
      let discovered;
      try {
        configuration = await oidcClient.discovery();
        discovered = now();
        tokens = await oidcClient.refreshTokenGrant(configuration, refreshToken);
      } catch (error) {
        if (!isRefreshGrantRejected(error) && !early) await markCheckFailed(currentSession);
        throw error;
      }
      if (!isNonEmptyString(tokens?.access_token)) {
        if (!early) await markCheckFailed(currentSession);
        return { tokens: null, failed: true };
      }
      const granted = now();
      const expiresAt = getExpiresAt(tokens, granted);
      const subjectId = currentSession?.user?.id;
      const nextTokens = {
        access_token: tokens.access_token,
        // Rotating providers return a new refresh token; the old one is no longer valid.
        refresh_token: isNonEmptyString(tokens.refresh_token) ? tokens.refresh_token : refreshToken,
        ...(expiresAt === undefined ? {} : { expires_at: expiresAt }),
      };
      // Keep single-flight active through persistence, not only the grant call.
      let profileFresh = false;
      const saved = await commitRenewedSession(request, subjectId, async (session) => {
        session.tokens = nextTokens;
        // Use the full new grant, before discarding scope/ID-token metadata. Prior token
        // permissions never carry forward, and do not depend on UserInfo freshness.
        session.user.permissions = extractSessionPermissions(tokens);
        // A short-lived access token may expire several times per profile interval.
        // Never move checkedAt on a token-only grant. A due check, retry or 401
        // still requires subject-matched UserInfo, including after a slow grant.
        const state = session.oidcSession;
        if (
          tokenExpiry &&
          !state?.retryAt &&
          Number.isFinite(state?.checkedAt) &&
          session.user.profile?.sub === subjectId &&
          now() - state.checkedAt < settings.recheckIntervalMs
        ) {
          profileFresh = true;
          return;
        }
        profileFresh = await refreshProfile(session, configuration, tokens.access_token);
        if (profileFresh) markChecked(session);
        // Early attempts have a separate store claim for backoff. Never let a
        // speculative failure defer a required check, even after token rotation.
        else if (!early) recordCheckFailure(session);
      });
      const finished = now();
      request.renewalTiming = {
        discovery: discovered - started,
        grant: granted - discovered,
        profile: finished - granted,
      };
      if (finished - started >= 500) {
        logger?.warn?.('Slow OIDC session renewal', {
          discoveryMs: discovered - started,
          grantMs: granted - discovered,
          profileAndSaveMs: finished - granted,
        });
      }
      if (!saved) return { tokens: null, ended: true };
      // Successful grants retain rotated credentials even when profile refresh fails. Only
      // subject-matched UserInfo renews the whole-session authorization grace window.
      return {
        tokens: request.session.tokens,
        permissions: request.session.user.permissions,
        failed: !profileFresh,
      };
    })();
    pendingRenewals.set(key, pending);
    const settle = () => {
      if (pendingRenewals.get(key) === pending) pendingRenewals.delete(key);
    };
    pending.then(settle, settle);
    return { pending, joined: false };
  };

  /** Renews the access token after Velvet Server rejected it. Returns the new token or null. */
  const refreshAccessToken = async (request) => {
    const session = request?.session;
    const previousAccessToken = session?.tokens?.access_token;
    if (!session || !getOidcClient?.()?.refreshTokenGrant) return null;

    // A request may receive its 401 after another request has already rotated and saved the
    // tokens. Adopt that renewal instead of replaying its old grant.
    const { pending, joined } = renew(request, (current) => {
      const currentToken = current?.tokens?.access_token;
      return isNonEmptyString(currentToken) && currentToken !== previousAccessToken;
    });
    const { tokens, permissions } = await pending;
    if (!isNonEmptyString(tokens?.access_token)) return null;

    if (joined) {
      if (typeof request.session?.reload === 'function') {
        try {
          await reloadSession(request);
        } catch {
          return null;
        }
        return request.session?.user ? request.session?.tokens?.access_token || null : null;
      }
      if (!request.session?.user) return null;
      request.session.tokens = { ...tokens };
      request.session.user.permissions = permissions;
      await saveSession(request.session);
    }
    return tokens.access_token;
  };

  /**
   * Decides whether the request's browser session is still valid: 'active' or 'expired'.
   * Renew when the periodic check is due or Core needs a fresh access token.
   */
  const recheckSession = async (request, needsAccessToken = false) => {
    const session = request?.session;
    if (!isOidcSession(session)) return 'active';
    const currentTime = now();

    if (!Number.isFinite(session.oidcSession?.loginAt)) {
      // Sessions created before re-checks existed: start tracking now and re-check at once.
      session.oidcSession = {
        loginAt: currentTime,
        checkedAt: currentTime - settings.recheckIntervalMs,
      };
    }
    const state = session.oidcSession;

    if (!isNonEmptyString(session.tokens.refresh_token)) {
      return currentTime - state.loginAt >= settings.sessionMaxAgeMs ? 'expired' : 'active';
    }

    const checkedAt = Number.isFinite(state.checkedAt) ? state.checkedAt : state.loginAt;
    // A current profile can outlive its access token. Renew before forwarding a
    // burst of API requests, but leave unknown expiries to the existing 401 path.
    const expired = (tokens) =>
      needsAccessToken &&
      Number.isFinite(tokens?.expires_at) &&
      tokens.expires_at * 1000 <= currentTime;
    if (currentTime - checkedAt < settings.recheckIntervalMs && !expired(session.tokens)) {
      // Overlap issuer discovery with the shell download. Only the subsequent API
      // request may redeem the rotating token, and it joins this discovery.
      if (
        isBrowserEntryRequest(request) &&
        session.tokens.expires_at * 1000 <= currentTime &&
        !(state.retryAt > currentTime)
      ) {
        void getOidcClient?.()
          ?.discovery()
          .catch(() => {});
      }
      return 'active';
    }

    const graceLimit = settings.recheckIntervalMs + settings.recheckGraceMs;
    const withinGrace = (lastCheckedAt) =>
      now() - lastCheckedAt < graceLimit ? 'active' : 'expired';

    if (Number.isFinite(state.retryAt) && currentTime < state.retryAt) {
      return withinGrace(checkedAt);
    }

    const { pending, joined } = renew(
      request,
      (current) => {
        const currentCheckedAt = current?.oidcSession?.checkedAt;
        return (
          Number.isFinite(currentCheckedAt) &&
          !expired(current.tokens) &&
          now() - currentCheckedAt < settings.recheckIntervalMs
        );
      },
      { tokenExpiry: expired(session.tokens) }
    );

    let outcome;
    try {
      const result = await pending;
      if (result.ended) outcome = 'ended';
      else outcome = result.failed ? 'unavailable' : 'checked';
    } catch (error) {
      if (isRefreshGrantRejected(error)) {
        outcome = 'rejected';
      } else {
        outcome = 'unavailable';
        logger?.warn?.('OIDC session re-check failed; retrying', {
          request_id: request.requestId,
          error: error?.message || String(error),
        });
      }
    }

    if (joined) {
      try {
        await reloadSession(request);
      } catch {
        // reloadSession has dropped this request's stale authentication.
      }
    }

    if (!request.session?.user || outcome === 'rejected' || outcome === 'ended') return 'expired';
    if (outcome === 'checked') return 'active';
    const lastCheckedAt = request.session?.oidcSession?.checkedAt;
    return withinGrace(Number.isFinite(lastCheckedAt) ? lastCheckedAt : checkedAt);
  };

  /**
   * Records the sign-in on a freshly regenerated session and reports its mode. Logs never
   * include tokens or user identifiers.
   */
  const beginSession = (session, tokens) => {
    const loginAt = now();
    session.oidcSession = { loginAt, checkedAt: loginAt };
    const expiresAt = getExpiresAt(tokens, loginAt);
    if (session.tokens && expiresAt !== undefined) session.tokens.expires_at = expiresAt;
    const hasRefreshToken = isNonEmptyString(tokens?.refresh_token);
    const mode = hasRefreshToken ? 'provider-recheck' : 'absolute-age';

    logger?.info?.('OIDC browser session started', {
      mode,
      ...(hasRefreshToken
        ? { recheck_minutes: settings.recheckMinutes }
        : { max_age_hours: settings.sessionMaxAgeHours }),
    });

    if (!hasRefreshToken && settings.requestOfflineAccess && !reportedMissingRefreshToken) {
      reportedMissingRefreshToken = true;
      logger?.error?.(
        'OIDC provider granted no refresh token although offline_access was requested; ' +
          `browser sessions end ${settings.sessionMaxAgeHours} hours after sign-in without ` +
          'provider re-checks. Allow offline_access for this client or set ' +
          'VELVET_OIDC_OFFLINE_ACCESS=false.'
      );
    }

    const refreshLifetime = tokens?.refresh_expires_in;
    if (
      hasRefreshToken &&
      Number.isFinite(refreshLifetime) &&
      refreshLifetime > 0 &&
      refreshLifetime < settings.minimumRefreshLifetimeSeconds &&
      !reportedShortRefreshLifetime
    ) {
      reportedShortRefreshLifetime = true;
      logger?.error?.(
        `OIDC refresh token lifetime (${refreshLifetime}s) is shorter than the re-check ` +
          `interval plus one hour (${settings.minimumRefreshLifetimeSeconds}s); idle browser ` +
          'sessions will end early. Raise the provider refresh-token lifetime or lower ' +
          'VELVET_OIDC_RECHECK_MINUTES.'
      );
    }
    return mode;
  };

  // Only successful browsing traffic can trigger work. Never keep an idle
  // account alive with a timer, or change when foreground checks are required.
  const scheduleRenewal = (request, response) => {
    const session = request.session;
    if (
      !isOidcSession(session) ||
      !session._sessionGeneration ||
      !isNonEmptyString(session.tokens.refresh_token) ||
      session.oidcSession?.retryAt ||
      pendingRenewals.has(request.sessionID)
    ) {
      return;
    }
    const profileDue = session.oidcSession?.checkedAt + settings.recheckIntervalMs;
    const tokenDue = Number.isFinite(session.tokens.expires_at)
      ? session.tokens.expires_at * 1000
      : Infinity;
    const deadline = Math.min(profileDue, tokenDue);
    const remaining = deadline - now();
    if (!(remaining >= 15_000 && remaining <= 60_000)) return;

    response.once('finish', async () => {
      if (
        response.statusCode < 200 ||
        response.statusCode >= 300 ||
        !request.session ||
        deadline - now() < 15_000 ||
        pendingRenewals.has(request.sessionID)
      )
        return;
      try {
        if (!(await request.sessionStore.claimEarlyRenewal(session._sessionGeneration))) return;
        // The response can finish after another request rotated the grant or
        // logged out. renew reloads from the fenced store before doing work.
        const { pending } = renew(
          request,
          (current) =>
            current._sessionGeneration !== session._sessionGeneration ||
            current.tokens?.access_token !== session.tokens.access_token ||
            current.tokens?.refresh_token !== session.tokens.refresh_token ||
            current.oidcSession?.checkedAt !== session.oidcSession.checkedAt ||
            Boolean(current.oidcSession?.retryAt),
          { tokenExpiry: profileDue - now() > 60_000, early: true }
        );
        await pending;
      } catch (error) {
        if (isRefreshGrantRejected(error) && request.session) {
          request.session.destroy((failure) => {
            if (failure) logger?.error?.('Could not remove rejected OIDC session');
          });
        } else {
          logger?.warn?.('Early OIDC renewal unavailable');
        }
      }
    });
  };

  return { refreshAccessToken, recheckSession, beginSession, scheduleRenewal };
};

export const createOidcSessionAccessTokenRefresher = ({ getOidcClient, now, logger }) =>
  createOidcSessionRenewal({
    getOidcClient,
    settings: null,
    now,
    logger,
  }).refreshAccessToken;

/**
 * Re-checks the browser session on each request (except the sign-in and sign-out routes) and
 * ends it with the same signal as an unrecoverable Velvet Server 401: the session is removed
 * and the response carries `X-Velvet-Session-Expired: true`, so the browser guard starts its
 * logout flow when the request is then refused.
 */
export const createOidcSessionRecheckMiddleware = ({ renewal, logger }) => {
  return async (request, response, next) => {
    if (!request.session || request.path?.startsWith('/auth/')) return next();
    try {
      const state = await renewal.recheckSession(request, request.path?.startsWith('/api/v1/'));
      if (state === 'active' && request.method === 'GET' && request.path?.startsWith('/api/v1/')) {
        renewal.scheduleRenewal(request, response);
      }
      if (state === 'expired') {
        response.setHeader('X-Velvet-Session-Expired', 'true');
        await endOidcSession(request);
      }
    } catch (error) {
      logger?.error?.('OIDC session re-check could not complete', {
        request_id: request.requestId,
        error: error?.message || String(error),
      });
    }
    return next();
  };
};
