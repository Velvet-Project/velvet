// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import {
  DeviceCredentialUnusableError,
  DeviceCredentialsThrottledError,
  DeviceCredentialsUnavailableError,
  createCoreDeviceCredentials,
  createUnavailableDeviceCredentials,
  deviceCredentialHeaders,
} from '../core-device-credentials.js';
import { createFakeCoreDeviceCredentials } from '../../test/fakeCoreDeviceCredentials.js';

const SERVICE_TOKEN = 'protocol-service-token-0123456789abcdef';
const current = {
  credential: {
    id: '7f1b2c3d-0000-4000-8000-000000000001',
    deviceName: 'Living room TV',
    purpose: 'general',
    createdAt: '2026-11-12T10:00:00Z',
    lastUsedAt: null,
    expiresAt: '2027-05-11T10:00:00Z',
  },
  accountId: 'a'.repeat(64),
};

const respond = (status, body, headers = {}) =>
  new Response(body === undefined ? null : JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json', ...headers },
  });

describe('createCoreDeviceCredentials', () => {
  it('verifies through Core with the protocol service token and the credential headers', async () => {
    const fetchImpl = vi.fn(async () => respond(200, current));
    const credentials = createCoreDeviceCredentials({
      baseUrl: 'http://velvet-server:8080/',
      serviceToken: SERVICE_TOKEN,
      fetchImpl,
    });

    const info = await credentials.validateUsernameCode('velvet-k7m2qp', 'abcd-efgh-jkmn', {
      protocol: 'deovr',
      source: '::ffff:198.51.100.7',
    });

    const [url, init] = fetchImpl.mock.calls[0];
    expect(String(url)).toBe('http://velvet-server:8080/api/v1/account/device-credentials/current');
    expect(init.headers).toMatchObject({
      Authorization: `Bearer ${SERVICE_TOKEN}`,
      'Velvet-API-Version': 'v1',
      'Velvet-Device-Credential': Buffer.from('velvet-k7m2qp:abcd-efgh-jkmn').toString('base64'),
      'Velvet-Device-Protocol': 'deovr',
      'Velvet-Device-Source': '198.51.100.7',
      'Velvet-Device-Class': 'protocol',
    });
    expect(info).toEqual({
      userId: 'a'.repeat(32),
      // The full owner digest, for Velvet-Acting-Account on catalog reads.
      accountId: 'a'.repeat(64),
      tokenId: current.credential.id,
      name: 'Living room TV',
      deviceName: 'Living room TV',
      scope: 'device',
      expiresAt: Date.parse('2027-05-11T10:00:00Z'),
      coreHeaders: deviceCredentialHeaders(
        { username: 'velvet-k7m2qp', code: 'abcd-efgh-jkmn' },
        { protocol: 'deovr', source: '198.51.100.7' }
      ),
    });
  });

  it('answers null for every rejection and never caches one', async () => {
    const fetchImpl = vi.fn(async () =>
      respond(401, { error: { code: 'authentication_required' } })
    );
    const credentials = createCoreDeviceCredentials({
      baseUrl: 'http://core',
      serviceToken: SERVICE_TOKEN,
      fetchImpl,
    });
    expect(await credentials.validateUsernameCode('velvet-x', 'wrong')).toBeNull();
    expect(await credentials.validateUsernameCode('velvet-x', 'wrong')).toBeNull();
    expect(fetchImpl).toHaveBeenCalledTimes(2);
  });

  it('reports Core throttling and outages so adapters answer 429 and fail closed', async () => {
    const throttled = createCoreDeviceCredentials({
      baseUrl: 'http://core',
      serviceToken: SERVICE_TOKEN,
      fetchImpl: async () => respond(429, {}, { 'retry-after': '120' }),
    });
    await expect(throttled.validateUsernameCode('u', 'c')).rejects.toMatchObject({
      name: 'DeviceCredentialsThrottledError',
      retryAfterSeconds: 120,
    });
    for (const fetchImpl of [
      async () => respond(503, {}),
      async () => {
        throw new Error('connect ECONNREFUSED');
      },
      async () => respond(200, { credential: {} }),
    ]) {
      const credentials = createCoreDeviceCredentials({
        baseUrl: 'http://core',
        serviceToken: SERVICE_TOKEN,
        fetchImpl,
      });
      await expect(credentials.validateUsernameCode('u', 'c')).rejects.toBeInstanceOf(
        DeviceCredentialsUnavailableError
      );
    }
    expect(new DeviceCredentialsThrottledError(5)).toBeInstanceOf(Error);
  });

  it('reuses a success briefly and asks Core again once it lapses', async () => {
    let clock = 1_000;
    const fetchImpl = vi.fn(async () => respond(200, current));
    const credentials = createCoreDeviceCredentials({
      baseUrl: 'http://core',
      serviceToken: SERVICE_TOKEN,
      fetchImpl,
      cacheTtlMs: 10_000,
      now: () => clock,
    });
    await credentials.validateUsernameCode('velvet-x', 'code', { protocol: 'jellyfin' });
    const again = await credentials.validateUsernameCode('VELVET-X', 'code', {
      protocol: 'jellyfin',
      source: '203.0.113.5',
    });
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    expect(again.coreHeaders['Velvet-Device-Source']).toBe('203.0.113.5');
    // Another protocol is verified separately: Core decides what each protocol accepts.
    await credentials.validateUsernameCode('velvet-x', 'code', { protocol: 'deovr' });
    expect(fetchImpl).toHaveBeenCalledTimes(2);
    clock += 10_001;
    await credentials.validateUsernameCode('velvet-x', 'code', { protocol: 'jellyfin' });
    expect(fetchImpl).toHaveBeenCalledTimes(3);
  });

  it('is unavailable without a server URL or protocol service token', async () => {
    for (const options of [{ baseUrl: 'http://core' }, { serviceToken: SERVICE_TOKEN }]) {
      const credentials = createCoreDeviceCredentials(options);
      expect(credentials.isAvailable()).toBe(false);
      await expect(credentials.validateUsernameCode('u', 'c')).rejects.toBeInstanceOf(
        DeviceCredentialsUnavailableError
      );
    }
    expect(createUnavailableDeviceCredentials('off').unavailableReason).toBe('off');
  });

  it('drops a source that is not an address', () => {
    const headers = deviceCredentialHeaders({ username: 'u', code: 'c' }, { source: 'evil\r\nX' });
    expect(headers).not.toHaveProperty('Velvet-Device-Source');
    expect(headers['Velvet-Device-Protocol']).toBe('jellyfin');
  });

  it('names the HereSphere protocol, where Core also accepts DeoVR credentials', async () => {
    expect(
      deviceCredentialHeaders({ username: 'u', code: 'c' }, { protocol: 'heresphere' })[
        'Velvet-Device-Protocol'
      ]
    ).toBe('heresphere');
    const core = createFakeCoreDeviceCredentials();
    const quest = core.create({ username: 'viewer', purpose: 'deovr' });
    const info = await core.verifier.validateUsernameCode('viewer', quest.code, {
      protocol: 'heresphere',
    });
    expect(info).toMatchObject({ tokenId: quest.id, scope: 'deovr' });
    expect(info.coreHeaders['Velvet-Device-Protocol']).toBe('heresphere');
    await expect(
      core.verifier.validateUsernameCode('viewer', quest.code, { protocol: 'jellyfin' })
    ).rejects.toBeInstanceOf(DeviceCredentialUnusableError);
  });

  it('tells an unusable credential from a wrong guess, and an outage from both', async () => {
    const answers = {
      unusable: () => respond(401, { error: { code: 'device_credential_unusable' } }),
      guess: () => respond(401, { error: { code: 'authentication_required' } }),
      outage: () => respond(503, { error: { code: 'device_credentials_unavailable' } }),
    };
    let next = 'unusable';
    const credentials = createCoreDeviceCredentials({
      baseUrl: 'http://core',
      serviceToken: SERVICE_TOKEN,
      fetchImpl: async () => answers[next](),
    });
    await expect(credentials.validateUsernameCode('u', 'c')).rejects.toBeInstanceOf(
      DeviceCredentialUnusableError
    );
    next = 'guess';
    expect(await credentials.validateUsernameCode('u', 'c')).toBeNull();
    next = 'outage';
    await expect(credentials.validateUsernameCode('u', 'c')).rejects.toBeInstanceOf(
      DeviceCredentialsUnavailableError
    );
  });

  it('forwards an IPv6 client as its /64 and always names the protocol device class', () => {
    const headers = deviceCredentialHeaders(
      { username: 'u', code: 'c' },
      { protocol: 'deovr', source: '2001:db8:1:2::/64' }
    );
    expect(headers).toMatchObject({
      'Velvet-Device-Source': '2001:db8:1:2::/64',
      'Velvet-Device-Class': 'protocol',
      'Velvet-Device-Protocol': 'deovr',
    });
    expect(
      deviceCredentialHeaders({ username: 'u', code: 'c' }, { source: '2001:db8::/48' })
    ).not.toHaveProperty('Velvet-Device-Source');
  });

  it('relays a logout token as the protocol service and forgets cached verifications', async () => {
    const fetchImpl = vi.fn(async (url) =>
      String(url).endsWith('/logout-revocations')
        ? respond(200, { revoked: 3 })
        : respond(200, current)
    );
    const credentials = createCoreDeviceCredentials({
      baseUrl: 'http://core',
      serviceToken: SERVICE_TOKEN,
      fetchImpl,
    });
    await credentials.validateUsernameCode('velvet-x', 'code');
    expect(await credentials.revokeOnLogout('header.payload.signature')).toBe(3);
    const [url, init] = fetchImpl.mock.calls[1];
    expect(String(url)).toBe('http://core/api/v1/device-credentials/logout-revocations');
    // The gateway sends the token, never an account.
    expect(init).toMatchObject({
      method: 'POST',
      body: JSON.stringify({ logoutToken: 'header.payload.signature' }),
    });
    expect(init.headers.Authorization).toBe(`Bearer ${SERVICE_TOKEN}`);
    await credentials.validateUsernameCode('velvet-x', 'code');
    expect(fetchImpl).toHaveBeenCalledTimes(3);

    const replayed = createCoreDeviceCredentials({
      baseUrl: 'http://core',
      serviceToken: SERVICE_TOKEN,
      fetchImpl: async () => respond(409, { error: { code: 'logout_token_replayed' } }),
    });
    expect(await replayed.revokeOnLogout('header.payload.signature')).toBe(0);

    for (const status of [400, 403, 503]) {
      const failing = createCoreDeviceCredentials({
        baseUrl: 'http://core',
        serviceToken: SERVICE_TOKEN,
        fetchImpl: async () => respond(status, {}),
      });
      await expect(failing.revokeOnLogout('header.payload.signature')).rejects.toBeInstanceOf(
        DeviceCredentialsUnavailableError
      );
    }
    await expect(credentials.revokeOnLogout('')).rejects.toBeInstanceOf(
      DeviceCredentialsUnavailableError
    );
  });
});
