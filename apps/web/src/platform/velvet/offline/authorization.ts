import type { OfflineAuthorizationContext } from '../generated/types.gen.js';

export type OfflineMediaIdentity = Readonly<{
  libraryId: string;
  sceneId: string;
  editionId: string;
  presentationId: string;
  renditionId: string;
  sha256: string;
  sizeBytes: number;
}>;
export type OfflinePlaybackPermissions = Readonly<{
  immersive: boolean;
  passthrough: boolean;
  mixedReality: boolean;
}>;
export type OfflineGrant = OfflineMediaIdentity &
  Readonly<{
    version: 'v1';
    iss: string;
    sub: string;
    environment: 'production' | 'demo';
    policyRevision: number;
    iat: number;
    exp: number;
    permissions: OfflinePlaybackPermissions;
  }>;
export class OfflineAuthorizationError extends Error {
  readonly code: 'invalid' | 'expired' | 'identity' | 'signature' | 'clock' | 'unsupported';
  constructor(code: 'invalid' | 'expired' | 'identity' | 'signature' | 'clock' | 'unsupported') {
    super(`Offline authorization: ${code}`);
    this.code = code;
  }
}
const reject = (code: OfflineAuthorizationError['code']): never => {
  throw new OfflineAuthorizationError(code);
};
const decode = (value: string): Uint8Array<ArrayBuffer> => {
  if (!/^[A-Za-z0-9_-]+$/.test(value)) return reject('invalid');
  try {
    return Uint8Array.from(atob(value.replace(/-/g, '+').replace(/_/g, '/')), (c) =>
      c.charCodeAt(0)
    );
  } catch {
    return reject('invalid');
  }
};
const hex = (value: ArrayBuffer): string =>
  Array.from(new Uint8Array(value), (byte) => byte.toString(16).padStart(2, '0')).join('');
const text = (value: unknown, max = 64): value is string =>
  typeof value === 'string' && value.length > 0 && value.length <= max;

/** Verify before each local playback admission and at expiry during playback.
 * `trusted` must be pinned through this account's authenticated server connection,
 * independently of the token. Observed online denials/sign-out retire it immediately.
 * `lastObservedTime` is the durable high-water clock for detecting clock rollback.
 */
export async function verifyOfflineAuthorization(
  token: string,
  trusted: OfflineAuthorizationContext,
  media: OfflineMediaIdentity,
  now: number,
  lastObservedTime = 0
): Promise<OfflineGrant> {
  if (
    !Number.isSafeInteger(now) ||
    now < 0 ||
    !Number.isSafeInteger(lastObservedTime) ||
    lastObservedTime < 0 ||
    now < lastObservedTime
  )
    reject('clock');
  if (
    !text(token, 8192) ||
    trusted.version !== 'v1' ||
    !['production', 'demo'].includes(trusted.environment) ||
    !/^[0-9a-f]{64}$/.test(trusted.serverId) ||
    !/^[0-9a-f]{64}$/.test(trusted.subject) ||
    !Number.isSafeInteger(trusted.maximumLifetimeSeconds) ||
    trusted.maximumLifetimeSeconds < 1 ||
    trusted.maximumLifetimeSeconds > 2592000
  )
    reject('invalid');
  const parts = token.split('.');
  if (parts.length !== 3) reject('invalid');
  let header: Record<string, unknown>, grant: OfflineGrant;
  try {
    header = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(decode(parts[0])));
    grant = JSON.parse(new TextDecoder('utf-8', { fatal: true }).decode(decode(parts[1])));
  } catch {
    return reject('invalid');
  }
  if (
    !header ||
    !grant ||
    header.alg !== 'ES256' ||
    header.typ !== 'velvet-offline+jwt' ||
    header.kid !== trusted.serverId ||
    header.crit !== undefined ||
    header.b64 !== undefined ||
    grant.version !== 'v1'
  )
    reject('invalid');
  if (!globalThis.crypto?.subtle) reject('unsupported');
  const publicKey = decode(trusted.publicKey);
  if (hex(await crypto.subtle.digest('SHA-256', publicKey)) !== trusted.serverId)
    reject('identity');
  let verified: boolean;
  try {
    const key = await crypto.subtle.importKey(
      'spki',
      publicKey,
      { name: 'ECDSA', namedCurve: 'P-256' },
      false,
      ['verify']
    );
    const signature = decode(parts[2]);
    verified =
      signature.length === 64 &&
      (await crypto.subtle.verify(
        { name: 'ECDSA', hash: 'SHA-256' },
        key,
        signature,
        new TextEncoder().encode(parts[0] + '.' + parts[1])
      ));
  } catch {
    return reject('signature');
  }
  if (!verified) reject('signature');
  if (
    grant.iss !== trusted.serverId ||
    grant.sub !== trusted.subject ||
    grant.environment !== trusted.environment
  )
    reject('identity');
  for (const key of [
    'libraryId',
    'sceneId',
    'editionId',
    'presentationId',
    'renditionId',
  ] as const) {
    if (!text(grant[key]) || grant[key] !== media[key]) reject('identity');
  }
  if (
    !/^[0-9a-f]{64}$/.test(grant.sha256) ||
    grant.sha256 !== media.sha256 ||
    !Number.isSafeInteger(grant.sizeBytes) ||
    grant.sizeBytes < 1 ||
    grant.sizeBytes !== media.sizeBytes
  )
    reject('identity');
  if (
    ![grant.iat, grant.exp].every((x) => Number.isSafeInteger(x) && x >= 0) ||
    !Number.isInteger(grant.policyRevision) ||
    grant.policyRevision < 0 ||
    grant.exp <= grant.iat ||
    grant.exp - grant.iat > trusted.maximumLifetimeSeconds ||
    !grant.permissions ||
    !['immersive', 'passthrough', 'mixedReality'].every(
      (key) => typeof grant.permissions[key as keyof OfflinePlaybackPermissions] === 'boolean'
    )
  )
    reject('invalid');
  if (grant.iat > now) reject('clock');
  if (grant.exp <= now) reject('expired');
  return Object.freeze({ ...grant, permissions: Object.freeze({ ...grant.permissions }) });
}
