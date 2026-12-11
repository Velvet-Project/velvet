import { createHash } from 'node:crypto';

const textOf = (value) => (typeof value === 'string' ? value : null);

/**
 * The account Velvet Core names for an OIDC access token: the hex SHA-256 of "oidc" NUL iss
 * NUL sub, taken byte for byte from the token's claims as Core reads them once it has
 * verified the token. Browser settings requests send it back (expectedAccount), and Core
 * refuses a request whose pin is not its signed-in principal's, so the value must come from
 * the very token the gateway forwards to Core and never from the session's discovery issuer or
 * userinfo. Returns null for a token Core would not admit a principal for (not a JWT, or no
 * issuer, or a blank subject). The gateway received the token from the provider itself;
 * Core still verifies its signature on every request.
 */
export function accountPinFromAccessToken(accessToken) {
  if (typeof accessToken !== 'string') return null;
  const parts = accessToken.trim().split('.');
  if (parts.length !== 3) return null;
  let claims;
  try {
    claims = JSON.parse(Buffer.from(parts[1], 'base64url').toString('utf8'));
  } catch {
    return null;
  }
  if (!claims || typeof claims !== 'object') return null;
  const issuer = textOf(claims.iss);
  const subject = textOf(claims.sub);
  if (!issuer || !subject || !subject.trim()) return null;
  return createHash('sha256').update(`oidc\0${issuer}\0${subject}`, 'utf8').digest('hex');
}

/**
 * The user /auth/user answers with: an OIDC browser session's user carries the account pin of
 * the access token the gateway holds for it now, so a refreshed token is reflected on the next
 * lookup. Device-token users and sessions without an access token are not forwarded to Core
 * with a credential of their own, and carry none.
 */
export function sessionUserWithAccountPin(user, session) {
  if (!user || typeof user !== 'object') return user;
  const { accountPin: _ignored, ...rest } = user;
  if (user.tokenId) return rest;
  const accountPin =
    session?.administratorSession?.accountPin ||
    accountPinFromAccessToken(session?.tokens?.access_token);
  return accountPin ? { ...rest, accountPin } : rest;
}
