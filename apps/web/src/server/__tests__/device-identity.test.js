import { describe, expect, it, vi } from 'vitest';

import {
  DEVELOPMENT_USER_ID,
  createDeviceIdentity,
  deviceOwnerKey,
  deviceOwnerKeys,
  parseDeviceCredential,
  parseUsernamePassword,
  readBrowserIdentityInput,
  readDeoVRIdentityInput,
  readHereSphereIdentityInput,
  readJellyfinIdentityInput,
} from '../device-identity.js';
import {
  DeviceCredentialUnusableError,
  DeviceCredentialsThrottledError,
  createUnavailableDeviceCredentials,
} from '../core-device-credentials.js';
import { clientAddressKey, parseTrustedProxies } from '../client-address.js';
import { createDeviceCredentialThrottle } from '../device-credential-throttle.js';

describe('deviceOwnerKey', () => {
  it('qualifies an OIDC subject by issuer and keeps a subject-only key for older rows', () => {
    const user = { id: 'shared', issuer: 'https://issuer-a.example' };
    expect(deviceOwnerKey(user)).toBe('oidc\0https://issuer-a.example\0shared');
    expect(deviceOwnerKeys(user)).toEqual(['oidc\0https://issuer-a.example\0shared', 'shared']);
    expect(deviceOwnerKey({ id: 'shared', issuer: 'https://issuer-b.example' })).not.toBe(
      deviceOwnerKey(user)
    );
    expect(deviceOwnerKey({ id: 'dev-user' })).toBe('dev-user');
    expect(deviceOwnerKeys({ id: 'dev-user' })).toEqual(['dev-user']);
    expect(deviceOwnerKey({ id: '  ', issuer: 'https://issuer-a.example' })).toBeNull();
  });
});

describe('parseDeviceCredential', () => {
  it('parses username/code credentials as a distinct validation intent', () => {
    expect(parseDeviceCredential('viewer:123456')).toEqual({
      kind: 'username-code',
      username: 'viewer',
      code: '123456',
    });
  });

  it('rejects opaque single-token credentials now that legacy tokens are retired', () => {
    expect(parseDeviceCredential('opaque-token')).toBeNull();
    expect(parseDeviceCredential(':123456')).toBeNull();
    expect(parseDeviceCredential('viewer:')).toBeNull();
  });
});

describe('parseUsernamePassword', () => {
  it('combines separate login fields or accepts a pasted username:code password', () => {
    expect(parseUsernamePassword('Viewer', 'abcd-efgh-jkmn')).toEqual({
      kind: 'username-code',
      username: 'Viewer',
      code: 'abcd-efgh-jkmn',
    });
    expect(parseUsernamePassword('ignored', 'viewer:abcd')).toEqual({
      kind: 'username-code',
      username: 'viewer',
      code: 'abcd',
    });
    expect(parseUsernamePassword('', 'abcd')).toBeNull();
    expect(parseUsernamePassword('viewer', '')).toBeNull();
  });
});

describe('identity input readers', () => {
  it('rejects browser query-token credentials by default', () => {
    const input = readBrowserIdentityInput({
      query: { token: 'viewer:123456' },
      headers: {},
      session: null,
    });

    expect(input.credential).toBeNull();
  });

  it('allows DeoVR query-token credentials for deep-link auth', () => {
    const input = readDeoVRIdentityInput({
      method: 'GET',
      query: { token: 'viewer:123456' },
      headers: {},
    });

    expect(input.credential).toEqual({
      kind: 'username-code',
      username: 'viewer',
      code: '123456',
    });
    expect(input.source).toBe('query');
  });

  it('extracts Jellyfin client metadata without performing route side effects', () => {
    const input = readJellyfinIdentityInput({
      query: {},
      headers: {
        authorization:
          'MediaBrowser Token="viewer:123456", Client="Infuse", Device="Apple TV", DeviceId="living-room", Version="8.0"',
      },
    });

    expect(input.credential).toEqual({
      kind: 'username-code',
      username: 'viewer',
      code: '123456',
    });
    expect(input.client).toEqual({
      client: 'Infuse',
      device: 'Apple TV',
      deviceId: 'living-room',
      version: '8.0',
    });
  });
});

describe('HereSphere identity input', () => {
  it('reads the JSON body credential first, then the auth-token header', () => {
    expect(
      readHereSphereIdentityInput({
        body: { username: 'viewer', password: 'abcd-efgh-jkmn' },
        headers: { 'auth-token': 'other:code' },
      })
    ).toEqual({
      protocol: 'heresphere',
      credential: { kind: 'username-code', username: 'viewer', code: 'abcd-efgh-jkmn' },
      rawToken: 'viewer:abcd-efgh-jkmn',
      source: 'body',
      client: null,
    });
    expect(
      readHereSphereIdentityInput({ body: {}, headers: { 'auth-token': 'viewer:abcd-efgh-jkmn' } })
    ).toEqual({
      protocol: 'heresphere',
      credential: { kind: 'username-code', username: 'viewer', code: 'abcd-efgh-jkmn' },
      rawToken: 'viewer:abcd-efgh-jkmn',
      source: 'header',
      client: null,
    });
  });

  it('accepts a full username:code pasted into the password field', () => {
    expect(
      readHereSphereIdentityInput({ body: { password: 'viewer:abcd' }, headers: {} }).credential
    ).toEqual({ kind: 'username-code', username: 'viewer', code: 'abcd' });
  });

  it('never reads a credential from the query or another adapter’s header', () => {
    expect(
      readHereSphereIdentityInput({
        query: { token: 'viewer:abcd' },
        headers: { 'x-deovr-token': 'viewer:abcd', 'x-emby-token': 'viewer:abcd' },
      })
    ).toMatchObject({ credential: null, source: null });
  });

  it('reads no credential from a malformed auth-token', () => {
    for (const token of ['viewer', ':code', 'viewer:']) {
      expect(readHereSphereIdentityInput({ headers: { 'auth-token': token } })).toEqual({
        protocol: 'heresphere',
        credential: null,
        rawToken: token,
        source: null,
        client: null,
      });
    }
  });
});

describe('createDeviceIdentity', () => {
  it('verifies username/code credentials through Core and keeps the owner headers', async () => {
    const coreHeaders = { 'Velvet-Device-Credential': 'opaque' };
    const tokenInfo = { userId: 'user-1', tokenId: 'token-1', deviceName: 'Quest', coreHeaders };
    const tokenStore = {
      validateUsernameCode: vi.fn(async () => tokenInfo),
    };
    const identity = createDeviceIdentity({ authDisabled: false, tokenStore });

    const result = await identity.resolveCredential(parseDeviceCredential('viewer:123456'), null, {
      req: { socket: { remoteAddress: '::ffff:198.51.100.3' } },
    });

    expect(tokenStore.validateUsernameCode).toHaveBeenCalledWith('viewer', '123456', {
      protocol: 'browser',
      source: '198.51.100.3',
    });
    expect(result).toEqual({
      status: 'authenticated',
      actor: {
        kind: 'device',
        userId: 'user-1',
        name: 'Device User',
        tokenId: 'token-1',
        deviceName: 'Quest',
        scope: 'device',
        coreHeaders,
      },
      credential: {
        kind: 'username-code',
        username: 'viewer',
        code: '123456',
      },
    });
  });

  it('names each adapter’s protocol so Core accepts DeoVR credentials only on DeoVR', async () => {
    const tokenStore = { validateUsernameCode: vi.fn(async () => null) };
    const identity = createDeviceIdentity({ authDisabled: false, tokenStore });

    await identity.resolveDeoVR({ query: { token: 'viewer:abcd' }, headers: {} });
    await identity.resolveJellyfin({ query: {}, headers: { 'x-emby-token': 'viewer:abcd' } });
    await identity.resolveBrowser({ query: {}, headers: { 'x-emby-token': 'viewer:abcd' } });

    expect(tokenStore.validateUsernameCode.mock.calls.map((call) => call[2].protocol)).toEqual([
      'deovr',
      'jellyfin',
      'browser',
    ]);
  });

  it('names the HereSphere protocol and shares the development user', async () => {
    const tokenStore = { validateUsernameCode: vi.fn(async () => null) };
    const identity = createDeviceIdentity({ authDisabled: false, tokenStore });

    await identity.resolveHereSphere({
      body: { username: 'viewer', password: 'abcd' },
      headers: {},
    });
    await identity.resolveHereSphere({ headers: { 'auth-token': 'viewer:abcd' } });
    expect(await identity.resolveHereSphere({ headers: {} })).toEqual({ status: 'missing' });

    expect(
      tokenStore.validateUsernameCode.mock.calls.map((call) => [call[0], call[1], call[2].protocol])
    ).toEqual([
      ['viewer', 'abcd', 'heresphere'],
      ['viewer', 'abcd', 'heresphere'],
    ]);
    const open = createDeviceIdentity({ authDisabled: true, tokenStore: null });
    expect((await open.resolveHereSphere({})).actor.userId).toBe(DEVELOPMENT_USER_ID);
  });

  it('answers a malformed auth-token as no credential and never asks Core', async () => {
    const tokenStore = { validateUsernameCode: vi.fn() };
    const identity = createDeviceIdentity({ authDisabled: false, tokenStore });
    for (const token of ['viewer', ':code', 'viewer:']) {
      expect(await identity.resolveHereSphere({ headers: { 'auth-token': token } })).toEqual({
        status: 'missing',
      });
    }
    expect(tokenStore.validateUsernameCode).not.toHaveBeenCalled();
  });

  it('gives HereSphere the bare development actor while authentication is off', async () => {
    const identity = createDeviceIdentity({ authDisabled: true, tokenStore: null });
    // No tokenId and no Core headers: the HereSphere router offers and accepts no writes.
    expect(await identity.resolveHereSphere({ headers: { 'auth-token': 'viewer:abcd' } })).toEqual({
      status: 'authenticated',
      actor: { kind: 'development', userId: DEVELOPMENT_USER_ID },
    });
    expect(identity.authDisabled).toBe(true);
  });

  it('answers throttled when Core refuses the attempt by its own guess budget', async () => {
    const identity = createDeviceIdentity({
      tokenStore: {
        validateUsernameCode: async () => {
          throw new DeviceCredentialsThrottledError(42);
        },
      },
    });
    expect(
      await identity.resolveJellyfin({ query: {}, headers: { 'x-emby-token': 'viewer:abcd' } })
    ).toEqual({ status: 'throttled', retryAfterSeconds: 42 });
  });

  it('reports missing, invalid and unavailable credentials distinctly', async () => {
    const unavailable = createDeviceIdentity({
      authDisabled: false,
      tokenStore: createUnavailableDeviceCredentials(),
    });
    const rejecting = createDeviceIdentity({
      authDisabled: false,
      tokenStore: { validateUsernameCode: async () => null },
    });
    const request = { query: {}, headers: { 'x-emby-token': 'viewer:abcd' } };

    expect(await rejecting.resolveJellyfin({ query: {}, headers: {} })).toEqual({
      status: 'missing',
    });
    expect(await rejecting.resolveJellyfin(request)).toEqual({ status: 'invalid' });
    expect(await unavailable.resolveJellyfin(request)).toEqual({ status: 'unavailable' });
    expect(
      await rejecting.resolveJellyfin({ query: {}, headers: { 'x-emby-token': 'x' } })
    ).toEqual({ status: 'missing' });
  });

  it('throttles repeated invalid header credentials per client IP on every protocol', async () => {
    const tokenStore = {
      validateUsernameCode: vi.fn(async (username) =>
        username === 'owner' ? { userId: 'user-1', tokenId: 'token-1' } : null
      ),
    };
    const identity = createDeviceIdentity({
      tokenStore,
      throttle: createDeviceCredentialThrottle({ maxFailuresPerIp: 3, maxFailuresPerUsername: 50 }),
    });
    const from = (ip, headers, query = {}) => ({ socket: { remoteAddress: ip }, headers, query });

    expect(
      (await identity.resolveBrowser(from('203.0.113.7', { 'x-emby-token': 'a:bad' }))).status
    ).toBe('invalid');
    expect(
      (
        await identity.resolveJellyfin(
          from('203.0.113.7', { authorization: 'MediaBrowser Token="b:bad"' })
        )
      ).status
    ).toBe('invalid');
    expect((await identity.resolveDeoVR(from('203.0.113.7', {}, { token: 'c:bad' }))).status).toBe(
      'invalid'
    );

    const valid = from('203.0.113.7', { 'x-deovr-token': 'owner:good' });
    const throttled = await identity.resolveDeoVR(valid);
    expect(throttled).toEqual({ status: 'throttled', retryAfterSeconds: expect.any(Number) });
    expect(throttled.retryAfterSeconds).toBeGreaterThan(0);
    // A throttled credential is never checked against the store.
    expect(tokenStore.validateUsernameCode).toHaveBeenCalledTimes(3);

    // Other clients, credential-less requests and session users are unaffected.
    expect((await identity.resolveDeoVR(from('198.51.100.4', valid.headers))).status).toBe(
      'authenticated'
    );
    expect(await identity.resolveBrowser(from('203.0.113.7', {}))).toEqual({ status: 'missing' });
    expect(
      (
        await identity.resolveBrowser({
          socket: { remoteAddress: '203.0.113.7' },
          headers: { 'x-emby-token': 'owner:good' },
          session: { user: { id: 'session-user' } },
        })
      ).status
    ).toBe('authenticated');
  });

  it('throttles only the failing client, never the user’s own devices elsewhere', async () => {
    const tokenStore = {
      validateUsernameCode: vi.fn(async (_username, code) =>
        code === 'good' ? { userId: 'user-1', tokenId: 'token-1' } : null
      ),
    };
    const identity = createDeviceIdentity({
      tokenStore,
      throttle: createDeviceCredentialThrottle({
        maxFailuresPerIp: 50,
        maxFailuresPerClient: 2,
        maxFailuresPerUsername: 2,
      }),
    });
    const attempt = (ip, code) =>
      identity.resolveJellyfin({
        socket: { remoteAddress: ip },
        query: {},
        headers: { 'x-emby-token': `viewer:${code}` },
      });

    for (let index = 0; index < 5; index += 1) {
      expect((await attempt('203.0.113.1', 'good')).status).toBe('authenticated');
    }
    expect((await attempt('203.0.113.66', 'bad')).status).toBe('invalid');
    expect((await attempt('203.0.113.66', 'bad')).status).toBe('invalid');
    expect((await attempt('203.0.113.66', 'bad')).status).toBe('throttled');
    expect((await attempt('203.0.113.66', 'good')).status).toBe('throttled');

    expect((await attempt('203.0.113.1', 'good')).status).toBe('authenticated');
  });

  it('lets valid credentials through while a username is attacked from many client IPs', async () => {
    const tokenStore = {
      validateUsernameCode: vi.fn(async (_username, code) =>
        code === 'good' ? { userId: 'user-1', tokenId: 'token-1' } : null
      ),
    };
    const identity = createDeviceIdentity({
      tokenStore,
      throttle: createDeviceCredentialThrottle({
        maxFailuresPerIp: 50,
        maxFailuresPerClient: 50,
        maxFailuresPerUsername: 3,
        minDistinctIpsPerUsername: 3,
      }),
    });
    const attempt = (ip, code) =>
      identity.resolveJellyfin({
        socket: { remoteAddress: ip },
        query: {},
        headers: { 'x-emby-token': `viewer:${code}` },
      });

    for (const ip of ['203.0.113.1', '203.0.113.2', '203.0.113.3']) {
      expect((await attempt(ip, 'bad')).status).toBe('invalid');
    }

    // Under a username-wide limit, further wrong codes are refused as throttled ...
    expect(await attempt('203.0.113.4', 'bad')).toEqual({
      status: 'throttled',
      retryAfterSeconds: expect.any(Number),
    });
    // ... while the owner's valid credential still succeeds from any client.
    expect((await attempt('198.51.100.7', 'good')).status).toBe('authenticated');
    expect((await attempt('203.0.113.1', 'good')).status).toBe('authenticated');
  });

  it('does not count unavailable storage as a failed credential', async () => {
    const identity = createDeviceIdentity({
      tokenStore: createUnavailableDeviceCredentials(),
      throttle: createDeviceCredentialThrottle({ maxFailuresPerIp: 1, maxFailuresPerUsername: 1 }),
    });
    const request = {
      socket: { remoteAddress: '203.0.113.1' },
      query: {},
      headers: { 'x-emby-token': 'viewer:abcd' },
    };

    expect((await identity.resolveJellyfin(request)).status).toBe('unavailable');
    expect((await identity.resolveJellyfin(request)).status).toBe('unavailable');
  });

  it('resolves every protocol to the shared development user when auth is disabled', async () => {
    const identity = createDeviceIdentity({ authDisabled: true, tokenStore: null });

    expect((await identity.resolveBrowser({})).actor.userId).toBe(DEVELOPMENT_USER_ID);
    expect((await identity.resolveDeoVR({})).actor.userId).toBe(DEVELOPMENT_USER_ID);
    expect((await identity.resolveJellyfin({})).actor.userId).toBe(DEVELOPMENT_USER_ID);
  });

  it('keys players by socket address and ignores a spoofed X-Forwarded-For', async () => {
    const tokenStore = { validateUsernameCode: vi.fn(async () => null) };
    const identity = createDeviceIdentity({
      tokenStore,
      throttle: createDeviceCredentialThrottle({ maxFailuresPerIp: 3, maxFailuresPerUsername: 50 }),
    });
    // One socket inventing a new forwarded address for every guess.
    for (let index = 0; index < 3; index += 1) {
      const result = await identity.resolveJellyfin({
        ip: `198.51.100.${index}`,
        socket: { remoteAddress: '203.0.113.9' },
        query: {},
        headers: { 'x-emby-token': `guess${index}:bad`, 'x-forwarded-for': `198.51.100.${index}` },
      });
      expect(result.status).toBe('invalid');
    }
    expect(
      (
        await identity.resolveJellyfin({
          socket: { remoteAddress: '203.0.113.9' },
          query: {},
          headers: { 'x-emby-token': 'guess9:bad', 'x-forwarded-for': '192.0.2.200' },
        })
      ).status
    ).toBe('throttled');
    expect(tokenStore.validateUsernameCode.mock.calls.map((call) => call[2].source)).toEqual([
      '203.0.113.9',
      '203.0.113.9',
      '203.0.113.9',
    ]);
  });

  it('reads X-Forwarded-For only behind a trusted proxy and folds IPv6 to its /64', async () => {
    const trusted = parseTrustedProxies('10.0.0.5');
    const tokenStore = { validateUsernameCode: vi.fn(async () => null) };
    const identity = createDeviceIdentity({
      tokenStore,
      clientAddress: (req) => clientAddressKey(req, trusted),
    });
    await identity.resolveJellyfin({
      socket: { remoteAddress: '::ffff:10.0.0.5' },
      query: {},
      headers: { 'x-emby-token': 'a:bad', 'x-forwarded-for': '2001:db8:1:2:3:4:5:6' },
    });
    await identity.resolveJellyfin({
      socket: { remoteAddress: '192.0.2.44' },
      query: {},
      headers: { 'x-emby-token': 'b:bad', 'x-forwarded-for': '198.51.100.1' },
    });
    expect(tokenStore.validateUsernameCode.mock.calls.map((call) => call[2].source)).toEqual([
      '2001:db8:1:2::/64',
      '192.0.2.44',
    ]);
  });

  it('never counts a credential Core knows but refuses, so a household is not locked out', async () => {
    const tokenStore = {
      validateUsernameCode: vi.fn(async (_username, code) => {
        if (code === 'revoked') throw new DeviceCredentialUnusableError();
        return code === 'good' ? { userId: 'user-1', tokenId: 'token-2' } : null;
      }),
    };
    const identity = createDeviceIdentity({ tokenStore });
    const from = (code) => ({
      socket: { remoteAddress: '192.0.2.10' },
      query: {},
      headers: { 'x-emby-token': `velvet-k7m2qp:${code}` },
    });
    for (let index = 0; index < 50; index += 1) {
      expect(await identity.resolveJellyfin(from('revoked'))).toEqual({ status: 'invalid' });
    }
    expect((await identity.resolveJellyfin(from('good'))).status).toBe('authenticated');
  });

  it('never counts a Core outage as a guess', async () => {
    const identity = createDeviceIdentity({
      tokenStore: createUnavailableDeviceCredentials(),
      throttle: createDeviceCredentialThrottle({ maxFailuresPerIp: 1, maxFailuresPerClient: 1 }),
    });
    const request = {
      socket: { remoteAddress: '192.0.2.11' },
      query: {},
      headers: { 'x-emby-token': 'velvet-k7m2qp:abcd' },
    };
    for (let index = 0; index < 5; index += 1) {
      expect((await identity.resolveJellyfin(request)).status).toBe('unavailable');
    }
  });
});
