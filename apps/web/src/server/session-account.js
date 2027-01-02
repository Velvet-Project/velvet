import { createHash } from 'node:crypto';

/**
 * A browser session user's Velvet Core principal digest, for the acting-account contract:
 * the value the gateway names in Velvet-Acting-Account when it reads a scene for that user with
 * its own service credential (DeoVR from a browser session). Playback uses the session's token.
 *
 * Core computes it from the verified access token (sha256 of "oidc_user" NUL iss NUL sub), and it
 * is not the account pin (sha256 of "oidc" NUL iss NUL sub, account-pin.js). Rather than derive it,
 * the gateway asks Core once per access token: GET /api/v1/client-policy with the session's own
 * token answers the caller's `accountId`. The answer is cached on the session with a fingerprint
 * of the token it was asked for, never the token itself, so a refreshed or different token is
 * asked about again. Any failure answers no account: the read is then not counted as an open.
 */
const CLIENT_POLICY_PATH = '/api/v1/client-policy';
const PRINCIPAL_DIGEST = /^[0-9a-f]{64}$/;
// The lookup sits on the request path of a Hub or DeoVR read, at most once per access token; a
// slow Core costs that request at most this long, and the read is then not counted as an open.
const DEFAULT_TIMEOUT_MS = 1_000;

const fingerprint = (token) => createHash('sha256').update(token, 'utf8').digest('hex');

export function createSessionAccounts({
  baseUrl,
  fetchImpl = globalThis.fetch,
  timeoutMs = DEFAULT_TIMEOUT_MS,
} = {}) {
  const origin = String(baseUrl || '').replace(/\/$/, '');
  return {
    async accountIdFor(session) {
      const accessToken = session?.tokens?.access_token;
      if (!origin || typeof accessToken !== 'string' || !accessToken) return null;
      const tokenPrint = fingerprint(accessToken);
      const cached = session.velvetAccount;
      if (cached?.token === tokenPrint && PRINCIPAL_DIGEST.test(String(cached.accountId))) {
        return cached.accountId;
      }
      try {
        const response = await fetchImpl(new URL(CLIENT_POLICY_PATH, `${origin}/`), {
          method: 'GET',
          headers: {
            Accept: 'application/json',
            Authorization: `Bearer ${accessToken}`,
            'Velvet-API-Version': 'v1',
          },
          signal: AbortSignal.timeout(timeoutMs),
        });
        if (!response.ok) return null;
        const accountId = String((await response.json())?.accountId ?? '');
        if (!PRINCIPAL_DIGEST.test(accountId)) return null;
        session.velvetAccount = { token: tokenPrint, accountId };
        return accountId;
      } catch {
        return null;
      }
    },
  };
}
