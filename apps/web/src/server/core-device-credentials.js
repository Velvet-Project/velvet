import crypto from 'node:crypto';

/**
 * Media player credentials, verified by Velvet Server.
 *
 * Players (Jellyfin/Emby clients, DeoVR) sign in with a username and a 12-character code that the
 * signed-in account creates under Settings → Devices. Core stores and verifies them; the gateway
 * keeps nothing. To verify a credential, and to act as its owner afterwards, an adapter calls Core
 * with the protocol service token (VELVET_PROTOCOL_SERVICE_TOKEN) plus three headers:
 *
 * - `Velvet-Device-Credential`: base64 of `username:code`, as Basic authentication does;
 * - `Velvet-Device-Protocol`: `jellyfin`, `deovr`, `heresphere` or `browser` (a deovr credential
 *   is accepted only for `deovr` and `heresphere`);
 * - `Velvet-Device-Source`: the player's address, which keys Core's per-source guess budget.
 *
 * Core accepts those headers from no other identity. `coreHeaders` on a verified credential are
 * exactly those headers; adapters add them to the user-scoped calls they make for the player
 * (playback plans, sessions and resources) so Core runs them as the owner and revalidates the
 * credential and its owner on every call.
 */

export const DEVICE_TOKEN_SCOPES = Object.freeze({
  // General credential: Jellyfin/Emby clients, DeoVR and HereSphere.
  device: 'device',
  // Accepted only by the headset adapters, DeoVR and HereSphere.
  deovr: 'deovr',
});

export const DEVICE_CREDENTIAL_HEADER = 'Velvet-Device-Credential';
export const DEVICE_PROTOCOL_HEADER = 'Velvet-Device-Protocol';
export const DEVICE_SOURCE_HEADER = 'Velvet-Device-Source';
// Player calls run under the client policy's `protocol` device class.
export const DEVICE_CLASS_HEADER = 'Velvet-Device-Class';

const CURRENT_PATH = '/api/v1/account/device-credentials/current';
const LOGOUT_REVOCATION_PATH = '/api/v1/device-credentials/logout-revocations';
const DEFAULT_TIMEOUT_MS = 5_000;
// A successful verification is reused briefly so a player's burst of image and segment requests
// does not verify once per request. Every user-scoped call still carries the credential, and Core
// revalidates it there, so a revocation stops playback at once; only catalog reads made with the
// adapter's own catalog token can outlive it, by at most this long.
const DEFAULT_CACHE_TTL_MS = 10_000;
const MAX_CACHE_ENTRIES = 1_000;
const PROTOCOLS = new Set(['jellyfin', 'deovr', 'heresphere', 'browser']);

export class DeviceCredentialsUnavailableError extends Error {
  constructor(message = 'Media player credentials are unavailable') {
    super(message);
    this.name = 'DeviceCredentialsUnavailableError';
  }
}

// Core knows the credential but it cannot be used now (revoked, expired, owner not seen within the
// window, another protocol's). The player holds a real code, so this is never counted as a guess;
// players still get the same generic refusal as for a wrong code.
export class DeviceCredentialUnusableError extends Error {
  constructor() {
    super('Media player credential cannot be used');
    this.name = 'DeviceCredentialUnusableError';
  }
}

export class DeviceCredentialsThrottledError extends Error {
  constructor(retryAfterSeconds) {
    super('Too many failed media player sign-ins');
    this.name = 'DeviceCredentialsThrottledError';
    this.retryAfterSeconds = retryAfterSeconds;
  }
}

// The player's budget key from client-address.js: an IPv4 address or an IPv6 /64 prefix.
const sourceAddress = (value) => {
  const address = typeof value === 'string' ? value.trim().replace(/^::ffff:/i, '') : '';
  return address && address.length <= 64 && /^[0-9a-fA-F:.]+(?:\/64)?$/.test(address)
    ? address
    : '';
};

/** The headers that make one Core call run as the credential's owner. */
export function deviceCredentialHeaders(
  { username, code },
  { protocol = 'jellyfin', source } = {}
) {
  const headers = {
    [DEVICE_CREDENTIAL_HEADER]: Buffer.from(`${username}:${code}`, 'utf8').toString('base64'),
    [DEVICE_PROTOCOL_HEADER]: PROTOCOLS.has(protocol) ? protocol : 'jellyfin',
    [DEVICE_CLASS_HEADER]: 'protocol',
  };
  const address = sourceAddress(source);
  if (address) headers[DEVICE_SOURCE_HEADER] = address;
  return headers;
}

const retryAfterSeconds = (response) => {
  const seconds = Number.parseInt(response.headers.get('retry-after') || '', 10);
  return Number.isFinite(seconds) && seconds > 0 ? seconds : 60;
};

/**
 * Verifies credentials through Core. `validateUsernameCode` resolves to the device's token info,
 * or null when Core rejects the credential (one generic answer for every reason), and throws
 * DeviceCredentialsThrottledError when Core refuses the attempt by its guess budget or
 * DeviceCredentialsUnavailableError when Core cannot be asked; adapters then fail closed.
 */
export function createCoreDeviceCredentials({
  baseUrl,
  serviceToken,
  fetchImpl = globalThis.fetch,
  timeoutMs = DEFAULT_TIMEOUT_MS,
  cacheTtlMs = DEFAULT_CACHE_TTL_MS,
  now = Date.now,
} = {}) {
  const origin = String(baseUrl || '').replace(/\/$/, '');
  const token = String(serviceToken || '').trim();
  if (!origin || !token) {
    return createUnavailableDeviceCredentials(
      'Media player credentials need VELVET_SERVER_URL and VELVET_PROTOCOL_SERVICE_TOKEN'
    );
  }
  const cache = new Map();

  const cacheKey = (username, code, protocol) =>
    crypto
      .createHash('sha256')
      .update(`${protocol}\u0000${username.trim().toLowerCase()}\u0000${code}`)
      .digest('hex');

  const remember = (key, info) => {
    cache.delete(key);
    cache.set(key, { info, until: now() + cacheTtlMs });
    while (cache.size > MAX_CACHE_ENTRIES) cache.delete(cache.keys().next().value);
  };

  async function validateUsernameCode(username, code, { protocol = 'jellyfin', source } = {}) {
    if (typeof username !== 'string' || typeof code !== 'string' || !username || !code) {
      return null;
    }
    const key = cacheKey(username, code, protocol);
    const cached = cache.get(key);
    if (cached && cached.until > now()) {
      return {
        ...cached.info,
        coreHeaders: deviceCredentialHeaders({ username, code }, { protocol, source }),
      };
    }
    cache.delete(key);

    const coreHeaders = deviceCredentialHeaders({ username, code }, { protocol, source });
    let response;
    try {
      response = await fetchImpl(new URL(CURRENT_PATH, `${origin}/`), {
        method: 'GET',
        headers: {
          Accept: 'application/json',
          Authorization: `Bearer ${token}`,
          'Velvet-API-Version': 'v1',
          ...coreHeaders,
        },
        signal: AbortSignal.timeout(timeoutMs),
      });
    } catch {
      throw new DeviceCredentialsUnavailableError();
    }
    if (response.status === 401) {
      let code = '';
      try {
        code = (await response.json())?.error?.code || '';
      } catch {
        // An unreadable refusal is treated as a wrong guess.
      }
      if (code === 'device_credential_unusable') throw new DeviceCredentialUnusableError();
      return null;
    }
    if (response.status === 429) {
      await response.body?.cancel?.();
      throw new DeviceCredentialsThrottledError(retryAfterSeconds(response));
    }
    if (!response.ok) {
      await response.body?.cancel?.();
      throw new DeviceCredentialsUnavailableError();
    }
    let body;
    try {
      body = await response.json();
    } catch {
      throw new DeviceCredentialsUnavailableError();
    }
    const credential = body?.credential;
    if (!credential?.id || !/^[0-9a-f]{64}$/.test(String(body.accountId))) {
      throw new DeviceCredentialsUnavailableError();
    }
    const expiresAt = Date.parse(credential.expiresAt);
    const info = {
      // A Jellyfin-shaped (32 hex) user id from the owner's account id: every device of one
      // account shares it, and it names nobody outside this gateway.
      userId: body.accountId.slice(0, 32),
      // The owner's principal digest, which names the owner to Core on the catalog reads this
      // gateway makes for the player with its own credential (Velvet-Acting-Account).
      accountId: body.accountId,
      tokenId: credential.id,
      name: credential.deviceName,
      deviceName: credential.deviceName,
      scope:
        credential.purpose === 'deovr' ? DEVICE_TOKEN_SCOPES.deovr : DEVICE_TOKEN_SCOPES.device,
      ...(Number.isFinite(expiresAt) ? { expiresAt } : {}),
    };
    remember(key, info);
    return { ...info, coreHeaders };
  }

  /**
   * Relays an identity provider's back-channel logout token to Velvet Server, which verifies it
   * itself and revokes the player credentials of the account it names (the gateway cannot name
   * one). Resolves to the number revoked, 0 when Velvet Server already handled this token;
   * throws DeviceCredentialsUnavailableError for anything else, so the logout answers 400 and the
   * provider retries.
   */
  async function revokeOnLogout(logoutToken) {
    if (typeof logoutToken !== 'string' || !logoutToken)
      throw new DeviceCredentialsUnavailableError();
    let response;
    try {
      response = await fetchImpl(new URL(LOGOUT_REVOCATION_PATH, `${origin}/`), {
        method: 'POST',
        headers: {
          Accept: 'application/json',
          'Content-Type': 'application/json',
          Authorization: `Bearer ${token}`,
          'Velvet-API-Version': 'v1',
        },
        body: JSON.stringify({ logoutToken }),
        signal: AbortSignal.timeout(timeoutMs),
      });
    } catch {
      throw new DeviceCredentialsUnavailableError();
    }
    if (response.status === 409) {
      await response.body?.cancel?.();
      return 0;
    }
    if (!response.ok) {
      await response.body?.cancel?.();
      throw new DeviceCredentialsUnavailableError();
    }
    // Drop cached verifications so no revoked credential is reused from this process's cache.
    cache.clear();
    try {
      return Number((await response.json())?.revoked) || 0;
    } catch {
      return 0;
    }
  }

  return {
    isAvailable: () => true,
    unavailableReason: null,
    validateUsernameCode,
    revokeOnLogout,
  };
}

export function createUnavailableDeviceCredentials(
  reason = 'Media player credentials are unavailable'
) {
  return {
    isAvailable: () => false,
    unavailableReason: reason,
    validateUsernameCode: async () => {
      throw new DeviceCredentialsUnavailableError(reason);
    },
    revokeOnLogout: async () => {
      throw new DeviceCredentialsUnavailableError(reason);
    },
  };
}
