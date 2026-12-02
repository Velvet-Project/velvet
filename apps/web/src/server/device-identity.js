import {
  DEVICE_TOKEN_SCOPES,
  DeviceCredentialUnusableError,
  DeviceCredentialsThrottledError,
  DeviceCredentialsUnavailableError,
} from './core-device-credentials.js';
import { clientAddressKey } from './client-address.js';
import { createDeviceCredentialThrottle } from './device-credential-throttle.js';

// Shared identity for auth-disabled development so browser, DeoVR and Jellyfin/Emby requests
// resolve to the same user (favorites and progress stay consistent across protocols).
export const DEVELOPMENT_USER_ID = 'dev-user';

const HEADER_NAMES = {
  deovr: ['x-deovr-token', 'x-emby-token'],
  heresphere: ['auth-token'],
  jellyfin: ['x-emby-token', 'x-mediabrowser-token'],
  browser: ['x-deovr-token', 'x-emby-token', 'x-mediabrowser-token'],
};

function firstString(value) {
  if (Array.isArray(value)) {
    return firstString(value[0]);
  }
  return typeof value === 'string' ? value : null;
}

function readHeader(req, names) {
  for (const name of names) {
    const value = firstString(req?.headers?.[name] ?? req?.headers?.[name.toLowerCase()]);
    if (value) return value;
  }
  return null;
}

function readQuery(req, name) {
  return firstString(req?.query?.[name]);
}

function readBody(req, name) {
  return firstString(req?.body?.[name]);
}

function normalizeCredentialValue(value) {
  if (typeof value !== 'string') return null;
  const trimmed = value.trim();
  return trimmed.length > 0 ? trimmed : null;
}

// Device credentials are always `username:code`. The former opaque single-token form had no
// issuer or stored data anywhere, so it is not accepted.
export function parseDeviceCredential(raw) {
  const value = normalizeCredentialValue(raw);
  if (!value) return null;

  const colonIdx = value.indexOf(':');
  if (colonIdx <= 0) return null;

  const username = value.slice(0, colonIdx).trim();
  const code = value.slice(colonIdx + 1).trim();
  if (!username || !code) return null;
  return { kind: 'username-code', username, code };
}

// Login forms (Jellyfin AuthenticateByName, DeoVR login/password) send the username and the
// code separately; a full `username:code` pasted into the password field is accepted too.
export function parseUsernamePassword(username, password) {
  const normalizedUsername = normalizeCredentialValue(username);
  const normalizedPassword = normalizeCredentialValue(password);
  if (!normalizedPassword) return null;

  const pasted = parseDeviceCredential(normalizedPassword);
  if (pasted) return pasted;
  if (!normalizedUsername) return null;

  return {
    kind: 'username-code',
    username: normalizedUsername,
    code: normalizedPassword,
  };
}

function parseMediaBrowserAuthorization(value) {
  if (typeof value !== 'string' || !value.startsWith('MediaBrowser')) {
    return null;
  }

  const params = {};
  const matches = value.matchAll(/(\w+)=(?:"([^"]*)"|([^,\s]+))/g);
  for (const match of matches) {
    params[match[1].toLowerCase()] = match[2] ?? match[3] ?? '';
  }

  return {
    token: params.token || null,
    client: params.client || undefined,
    device: params.device || undefined,
    deviceId: params.deviceid || undefined,
    version: params.version || undefined,
  };
}

function readBearerAuthorization(value) {
  if (typeof value !== 'string') return null;
  const match = value.match(/^Bearer\s+(.+)$/i);
  return match ? match[1].trim() : null;
}

function stripEmptyClientMetadata(metadata) {
  const client = {};
  for (const [key, value] of Object.entries(metadata)) {
    if (value) client[key] = value;
  }
  return Object.keys(client).length > 0 ? client : null;
}

export function readBrowserIdentityInput(req) {
  const headerToken = readHeader(req, HEADER_NAMES.browser);
  const bearerToken = readBearerAuthorization(readHeader(req, ['authorization']));

  return {
    protocol: 'browser',
    sessionUser: req?.session?.user ?? null,
    credential: parseDeviceCredential(headerToken ?? bearerToken),
    rawToken: headerToken ?? bearerToken ?? null,
    source: headerToken || bearerToken ? 'header' : null,
    client: null,
  };
}

export function readDeoVRIdentityInput(req) {
  const username = readBody(req, 'login') ?? readBody(req, 'username');
  const password = readBody(req, 'password');
  const bodyCredential = parseUsernamePassword(username, password);
  if (bodyCredential) {
    return {
      protocol: 'deovr',
      credential: bodyCredential,
      rawToken: `${bodyCredential.username}:${bodyCredential.code}`,
      source: 'body',
      client: null,
    };
  }

  const headerToken = readHeader(req, HEADER_NAMES.deovr);
  const headerCredential = parseDeviceCredential(headerToken);
  if (headerCredential) {
    return {
      protocol: 'deovr',
      credential: headerCredential,
      rawToken: headerToken,
      source: 'header',
      client: null,
    };
  }

  const queryCredential = parseDeviceCredential(readQuery(req, 'token'));
  return {
    protocol: 'deovr',
    credential: queryCredential,
    rawToken: readQuery(req, 'token'),
    source: queryCredential ? 'query' : null,
    client: null,
  };
}

// HereSphere sends `username` and `password` in each POST body, or, after /heresphere/auth, an
// `auth-token` header holding the same `username:code`. Never a query credential.
export function readHereSphereIdentityInput(req) {
  const bodyCredential = parseUsernamePassword(
    readBody(req, 'username'),
    readBody(req, 'password')
  );
  if (bodyCredential) {
    return {
      protocol: 'heresphere',
      credential: bodyCredential,
      rawToken: `${bodyCredential.username}:${bodyCredential.code}`,
      source: 'body',
      client: null,
    };
  }
  const headerToken = readHeader(req, HEADER_NAMES.heresphere);
  const headerCredential = parseDeviceCredential(headerToken);
  return {
    protocol: 'heresphere',
    credential: headerCredential,
    rawToken: headerToken,
    source: headerCredential ? 'header' : null,
    client: null,
  };
}

export function readJellyfinIdentityInput(req) {
  const headerToken = readHeader(req, HEADER_NAMES.jellyfin);
  if (headerToken) {
    return {
      protocol: 'jellyfin',
      credential: parseDeviceCredential(headerToken),
      rawToken: headerToken,
      source: 'header',
      client: null,
    };
  }

  const mediaBrowserAuth = parseMediaBrowserAuthorization(readHeader(req, ['authorization']));
  if (mediaBrowserAuth) {
    return {
      protocol: 'jellyfin',
      credential: parseDeviceCredential(mediaBrowserAuth.token),
      rawToken: mediaBrowserAuth.token,
      source: 'authorization',
      client: stripEmptyClientMetadata({
        client: mediaBrowserAuth.client,
        device: mediaBrowserAuth.device,
        deviceId: mediaBrowserAuth.deviceId,
        version: mediaBrowserAuth.version,
      }),
    };
  }

  const queryCredential = parseDeviceCredential(readQuery(req, 'api_key'));
  return {
    protocol: 'jellyfin',
    credential: queryCredential,
    rawToken: readQuery(req, 'api_key'),
    source: queryCredential ? 'query' : null,
    client: null,
  };
}

// `coreHeaders` make a Core call run as the credential's owner (core-device-credentials.js).
function createDeviceActor(tokenInfo, client = null) {
  return {
    kind: 'device',
    userId: tokenInfo.userId,
    name: tokenInfo.name || 'Device User',
    tokenId: tokenInfo.tokenId,
    deviceName: tokenInfo.deviceName,
    scope: tokenInfo.scope || DEVICE_TOKEN_SCOPES.device,
    ...(Number.isFinite(tokenInfo.expiresAt) ? { expiresAt: tokenInfo.expiresAt } : {}),
    ...(tokenInfo.coreHeaders ? { coreHeaders: tokenInfo.coreHeaders } : {}),
    ...(tokenInfo.accountId ? { accountId: tokenInfo.accountId } : {}),
    ...(client ? { client } : {}),
  };
}

export const DEVELOPMENT_BROWSER_USER = Object.freeze({
  id: DEVELOPMENT_USER_ID,
  email: 'local@localhost',
  name: 'Local User',
});

/**
 * The authenticated user that `requireAuth` attached to a request: the browser session user
 * (OIDC, or the development user when auth is disabled) or the stateless device-token user.
 * Returns null when neither is present; callers must not substitute a fixed user.
 */
export function resolveRequestUser(req) {
  return req?.session?.user || req?.user || null;
}

export function resolveRequestUserId(req) {
  return resolveRequestUser(req)?.id || null;
}

/**
 * Owner key for a device-token set. OIDC subjects are unique per issuer, so a session that
 * recorded an issuer owns `oidc\0<issuer>\0<id>`. Sessions from before issuers were stored,
 * and the auth-disabled development user, keep the bare id.
 */
export function deviceOwnerKey(user) {
  const id = typeof user?.id === 'string' ? user.id.trim() : '';
  if (!id) return null;
  const issuer = typeof user?.issuer === 'string' ? user.issuer.trim() : '';
  if (!issuer) return id;
  return `oidc\0${issuer}\0${id}`;
}

/** Keys to read or revoke: the current owner, then the pre-issuer subject when it differs. */
export function deviceOwnerKeys(user) {
  const primary = deviceOwnerKey(user);
  if (!primary) return [];
  const id = typeof user?.id === 'string' ? user.id.trim() : '';
  if (id && id !== primary) return [primary, id];
  return [primary];
}

// The player's budget key without trusted proxies: its socket address (IPv6 as its /64). The
// gateway passes `clientAddress` with VELVET_WEB_TRUSTED_PROXIES (client-address.js), never
// `req.ip`.
const socketAddressKey = (req) => (req ? clientAddressKey(req, null) : null);

/**
 * Resolve request identities. Every resolver is async and returns one of:
 * - `{ status: 'authenticated', actor }`
 * - `{ status: 'missing' }`     no credential supplied
 * - `{ status: 'invalid' }`     credential rejected (unknown, revoked, expired, wrong scope)
 * - `{ status: 'throttled', retryAfterSeconds }` too many rejected credentials from this client
 *   (IP, or username + IP), or a wrong credential for a username under attack from many IPs;
 *   adapters answer 429 in their protocol's shape. Valid credentials are never refused because
 *   of other clients' failures.
 *   Core's own guess budget (per player address and username) answers the same way.
 * - `{ status: 'unavailable' }` Core cannot verify credentials; adapters must fail closed with 503
 *
 * `tokenStore` verifies credentials through Velvet Server (createCoreDeviceCredentials). Which
 * credentials a protocol accepts (a deovr credential only on DeoVR and HereSphere) is Core's rule; the protocol
 * is passed along with the player's address, `clientAddress(req)` (client-address.js), which also
 * keys the local throttle. Core's budgets are the authoritative ones; the local throttle only
 * spares Core requests from a client that is already failing, and counts nothing but wrong
 * guesses Core confirmed: an unusable credential (revoked, expired, owner gone) or an outage is
 * never a guess. Every refusal reaches players as the same `invalid`.
 */
export function createDeviceIdentity({
  authDisabled = false,
  tokenStore,
  throttle = createDeviceCredentialThrottle(),
  clientAddress = socketAddressKey,
}) {
  async function resolveCredential(
    credential,
    client = null,
    { protocol = 'browser', req = null } = {}
  ) {
    if (!credential || credential.kind !== 'username-code') {
      return { status: 'missing' };
    }

    const source = req ? clientAddress(req) : null;
    const throttleSubject = { ip: source, username: credential.username };
    const throttled = throttle?.check(throttleSubject);
    // A failing client is refused outright. A username under a distributed attack is not: valid
    // credentials must keep working, so the credential is still checked below.
    if (throttled?.blocked && throttled.scope !== 'username') {
      return { status: 'throttled', retryAfterSeconds: throttled.retryAfterSeconds };
    }

    let tokenInfo;
    try {
      tokenInfo = await tokenStore?.validateUsernameCode?.(credential.username, credential.code, {
        protocol,
        source,
      });
    } catch (error) {
      // Matched by name: a module graph reloaded in tests has its own error classes.
      if (error?.name === DeviceCredentialsThrottledError.name) {
        return { status: 'throttled', retryAfterSeconds: error.retryAfterSeconds };
      }
      if (error?.name === DeviceCredentialsUnavailableError.name) {
        return { status: 'unavailable' };
      }
      if (error?.name === DeviceCredentialUnusableError.name) {
        return { status: 'invalid' };
      }
      throw error;
    }

    if (!tokenInfo) {
      throttle?.recordFailure(throttleSubject);
      return throttled?.blocked
        ? { status: 'throttled', retryAfterSeconds: throttled.retryAfterSeconds }
        : { status: 'invalid' };
    }

    return {
      status: 'authenticated',
      actor: createDeviceActor(tokenInfo, client),
      credential,
    };
  }

  async function resolveBrowser(req) {
    if (authDisabled) {
      return {
        status: 'authenticated',
        actor: {
          kind: 'development',
          userId: DEVELOPMENT_BROWSER_USER.id,
          name: DEVELOPMENT_BROWSER_USER.name,
          email: DEVELOPMENT_BROWSER_USER.email,
        },
      };
    }

    const input = readBrowserIdentityInput(req);
    if (input.sessionUser) {
      return {
        status: 'authenticated',
        actor: {
          kind: 'session',
          userId: input.sessionUser.id,
          id: input.sessionUser.id,
          email: input.sessionUser.email,
          name: input.sessionUser.name,
        },
      };
    }

    return resolveCredential(input.credential, null, { protocol: 'browser', req });
  }

  async function resolveDeoVR(req) {
    if (authDisabled) {
      return {
        status: 'authenticated',
        actor: { kind: 'development', userId: DEVELOPMENT_USER_ID },
      };
    }

    const input = readDeoVRIdentityInput(req);
    return resolveCredential(input.credential, null, { protocol: 'deovr', req });
  }

  async function resolveHereSphere(req) {
    if (authDisabled) {
      return {
        status: 'authenticated',
        actor: { kind: 'development', userId: DEVELOPMENT_USER_ID },
      };
    }

    const input = readHereSphereIdentityInput(req);
    return resolveCredential(input.credential, null, { protocol: 'heresphere', req });
  }

  async function resolveJellyfin(req) {
    if (authDisabled) {
      return {
        status: 'authenticated',
        actor: {
          kind: 'development',
          userId: DEVELOPMENT_USER_ID,
          tokenId: 'dev-token',
          deviceName: 'Development',
          client: {
            client: 'Development',
            device: 'Development',
            deviceId: 'dev-device',
          },
        },
      };
    }

    const input = readJellyfinIdentityInput(req);
    return resolveCredential(input.credential, input.client, { protocol: 'jellyfin', req });
  }

  return {
    // Whether authentication is off (development): protocol adapters accept unbound grants then.
    authDisabled: Boolean(authDisabled),
    resolveCredential,
    resolveBrowser,
    resolveDeoVR,
    resolveHereSphere,
    resolveJellyfin,
  };
}
