import crypto from 'node:crypto';

import { createCoreDeviceCredentials } from '../server/core-device-credentials.js';

export const FAKE_PROTOCOL_SERVICE_TOKEN = 'protocol-secret-abcdef0123456789';
export const FAKE_OWNER_ACCOUNT = 'b'.repeat(64);
export const FAKE_CORE_ORIGIN = 'http://velvet-server:8080';

const normalizeCode = (code) => String(code).toLowerCase().replace(/[\s-]/g, '');

const json = (status, body, headers = {}) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', ...headers },
  });

/**
 * Velvet Server as the gateway's adapters see it, for media player credentials.
 *
 * - `GET /api/v1/account/device-credentials/current`: the protocol service token plus the
 *   credential headers; 401 `authentication_required` for a wrong guess, 401
 *   `device_credential_unusable` for a revoked credential or another protocol's, 503 during an
 *   outage.
 * - Playback (plans, session manifests, resources) and catalog resources: with credential headers
 *   the call runs as the owner and the credential is checked again on every call, as Core does;
 *   without them it runs as the protocol service. Every owner-checked call is recorded in
 *   `ownerCalls`.
 *
 * `verifier` is the real Core client. Pass `cacheTtlMs` to use the production cache (default
 * 10 s); 0 turns it off.
 */
export function createFakeCoreDeviceCredentials({ cacheTtlMs = 0 } = {}) {
  const records = new Map();
  const calls = [];
  const ownerCalls = [];
  let unavailable = false;

  const lookup = (headers) => {
    const decoded = Buffer.from(headers['Velvet-Device-Credential'] || '', 'base64').toString();
    const separator = decoded.indexOf(':');
    if (separator < 1) return { outcome: 'guess' };
    const username = decoded.slice(0, separator).trim().toLowerCase();
    const record = records.get(`${username}:${normalizeCode(decoded.slice(separator + 1))}`);
    if (!record) return { outcome: 'guess' };
    if (
      record.revoked ||
      (record.purpose === 'deovr' &&
        !['deovr', 'heresphere'].includes(headers['Velvet-Device-Protocol']))
    ) {
      return { outcome: 'unusable', record };
    }
    return { outcome: 'ok', record };
  };

  const refuse = (outcome) =>
    json(401, {
      error: {
        code: outcome === 'unusable' ? 'device_credential_unusable' : 'authentication_required',
      },
    });

  const playback = (path, method) => {
    if (/\/playback-plans$/.test(path) && method === 'POST') {
      return json(200, {
        sessionId: 'session-1',
        rendition: { id: 'rendition-1' },
        intent: 'direct',
        masterManifestUrl: '/api/v1/playback-sessions/session-1/master.m3u8',
      });
    }
    if (/\/playback-sessions\/[^/]+\/master\.m3u8$/.test(path)) {
      return new Response('#EXTM3U\n/api/v1/playback-sessions/session-1/resources/segment-1\n', {
        status: 200,
        headers: { 'content-type': 'application/vnd.apple.mpegurl' },
      });
    }
    if (/\/playback-sessions\/[^/]+\/resources\/[^/]+$/.test(path)) {
      return new Response('segment-bytes', {
        status: 200,
        headers: { 'content-type': 'video/mp2t' },
      });
    }
    if (/\/playback-sessions\/[^/]+$/.test(path) && method === 'DELETE') {
      return new Response(null, { status: 204 });
    }
    if (/\/playback-sessions\/[^/]+$/.test(path)) {
      return json(200, {
        status: 'ready',
        timedActions: [
          { axis: 'stroke', url: '/api/v1/playback-sessions/session-1/resources/script-1' },
        ],
      });
    }
    if (/\/generated-assets\/|\/images\//.test(path)) {
      return new Response(new Uint8Array([0xff, 0xd8]), {
        status: 200,
        headers: { 'content-type': 'image/jpeg' },
      });
    }
    return null;
  };

  const fetchImpl = async (url, init = {}) => {
    const headers = init.headers || {};
    const { pathname } = new URL(String(url));
    const method = init.method || 'GET';
    calls.push({ url: String(url), path: pathname, method, headers });
    if (unavailable) throw new Error('connect ECONNREFUSED');
    if (headers.Authorization !== `Bearer ${FAKE_PROTOCOL_SERVICE_TOKEN}`) {
      return refuse('guess');
    }
    const presented = Boolean(headers['Velvet-Device-Credential']);
    if (presented) {
      const { outcome, record } = lookup(headers);
      if (outcome !== 'ok') return refuse(outcome);
      if (pathname === '/api/v1/account/device-credentials/current') {
        return json(200, {
          credential: {
            id: record.id,
            deviceName: record.deviceName,
            purpose: record.purpose,
            createdAt: '2026-11-12T10:00:00Z',
            lastUsedAt: null,
            expiresAt: '2027-05-11T10:00:00Z',
          },
          accountId: record.accountId,
        });
      }
      ownerCalls.push({ path: pathname, method, headers });
    } else if (pathname === '/api/v1/account/device-credentials/current') {
      return json(403, { error: { code: 'device_credential_forbidden' } });
    }
    return playback(pathname, method) || json(404, { error: { code: 'not_found' } });
  };

  return {
    calls,
    ownerCalls,
    fetchImpl,
    verifier: createCoreDeviceCredentials({
      baseUrl: FAKE_CORE_ORIGIN,
      serviceToken: FAKE_PROTOCOL_SERVICE_TOKEN,
      fetchImpl,
      cacheTtlMs,
    }),
    create({
      username = 'velvet-k7m2qp',
      deviceName = 'Infuse',
      purpose = 'general',
      accountId = FAKE_OWNER_ACCOUNT,
    } = {}) {
      const id = crypto.randomUUID();
      const alphabet = 'abcdefghjkmnpqrstuvwxyz23456789';
      const raw = Array.from({ length: 12 }, () => alphabet[crypto.randomInt(alphabet.length)]);
      const code = raw.join('').match(/.{4}/g).join('-');
      records.set(`${username}:${normalizeCode(code)}`, {
        id,
        deviceName,
        purpose,
        accountId,
        revoked: false,
      });
      return { id, username, code, userId: accountId.slice(0, 32) };
    },
    revoke(id) {
      for (const record of records.values()) if (record.id === id) record.revoked = true;
    },
    setUnavailable(value) {
      unavailable = value;
    },
  };
}
