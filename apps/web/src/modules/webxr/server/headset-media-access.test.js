// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import { createDeoVRMediaGrants } from './deovr-protocol-routes.js';
import {
  HEADSET_EVENTS_DELIVERY,
  HEADSET_MEDIA_BASE,
  HEADSET_SCENE_GRANT_SLACK_MS,
  createHeadsetMediaAccess,
  openBrowserSession,
  verifyHeadsetGrant,
} from './headset-media-access.js';

const sceneId = '22222222-2222-4222-8222-222222222222';
const renditionId = '44444444-4444-4444-8444-444444444444';
const grants = createDeoVRMediaGrants({ secret: 'headset-media-access-secret-0123456789' });
const grantOf = (url) => grants.verify(new URL(url).pathname.split('/')[3]);
const stream = {
  projection: 'cubemap_360',
  mode: 'immersive',
  device: 'unknown',
  maxWidth: 3840,
  maxBitrate: 80_000_000,
  fps: 60,
};

describe('createHeadsetMediaAccess', () => {
  it('serves every headset protocol from the DeoVR media routes', () => {
    expect(HEADSET_MEDIA_BASE).toBe('/deovr');
    expect(HEADSET_SCENE_GRANT_SLACK_MS).toBe(30 * 60 * 1000);
  });

  it('seals a player credential’s delivery in each media URL', () => {
    const access = createHeadsetMediaAccess({
      grants,
      baseUrl: 'https://velvet.example',
      user: { userId: 'u1', tokenId: 't1', credential: 'viewer:code', accountId: 'acct' },
    });
    const hls = access.hls(sceneId, renditionId, 2160, stream, { durationMs: 60_000 });
    expect(hls).toMatch(
      new RegExp(
        `^https://velvet\\.example/deovr/m/[^/]+/hls/${sceneId}/${renditionId}/2160/cubemap_360/immersive/unknown/master\\.m3u8$`
      )
    );
    expect(grantOf(hls)).toMatchObject({
      version: 2,
      userId: 'u1',
      tokenId: 't1',
      sceneId,
      credential: 'viewer:code',
      accountId: '',
      session: '',
      delivery: { kind: 'hls', renditionId, height: 2160, ...stream },
    });
    const original = access.original(sceneId, renditionId, 'mp4', { durationMs: 60_000 });
    expect(original).toMatch(/\/original\/[^/]+\/[^/]+\/video\.mp4$/);
    expect(grantOf(original).delivery).toEqual({ kind: 'original', renditionId });
    const script = access.funscript(sceneId, renditionId, 'twist', stream, { durationMs: 1 });
    expect(new URL(script).searchParams.get('axis')).toBe('twist');
    expect(grantOf(script).delivery).toEqual({
      kind: 'funscript',
      renditionId,
      axis: 'twist',
      projection: 'cubemap_360',
      mode: 'immersive',
    });
    const cover = access.resource('/api/v1/x', 'cover.jpg');
    expect(cover).toMatch(/^https:\/\/velvet\.example\/deovr\/m\/[^/]+\/resource\/cover\.jpg$/);
    expect(grantOf(cover)).toMatchObject({ path: '/api/v1/x', sceneId: '' });
    expect(access.resource('', 'cover.jpg')).toBeNull();
    expect(access.icon()).toBe('https://velvet.example/deovr/Icon');
    expect(access.navigate('https://velvet.example/heresphere/v/x')).toBe(
      'https://velvet.example/heresphere/v/x'
    );
  });

  it('binds a browser session’s grants to the session and its account', () => {
    const access = createHeadsetMediaAccess({
      grants,
      baseUrl: 'https://velvet.example',
      user: { userId: 'u2', tokenId: '', accountId: 'acct' },
      session: 'browser-session-1',
      navigate: (url) => `${url}?video=vr`,
    });
    expect(grantOf(access.resource('/api/v1/x', 'cover.jpg'))).toMatchObject({
      userId: 'u2',
      tokenId: '',
      accountId: 'acct',
      session: 'browser-session-1',
    });
    expect(access.navigate('https://velvet.example/deovr/video/x')).toBe(
      'https://velvet.example/deovr/video/x?video=vr'
    );
  });

  it('names an event server on a grant for one scene’s events only', () => {
    const access = createHeadsetMediaAccess({
      grants,
      baseUrl: 'https://velvet.example/',
      user: { userId: 'u1', tokenId: 't1', credential: 'viewer:code' },
      eventsPath: '/heresphere/e',
    });
    const events = access.playbackEvents(sceneId, { durationMs: 60_000.4 });
    expect(events).toMatch(/^https:\/\/velvet\.example\/heresphere\/e\/[^/]+$/);
    expect(grantOf(events)).toMatchObject({
      sceneId,
      tokenId: 't1',
      credential: 'viewer:code',
      path: '',
      delivery: { kind: HEADSET_EVENTS_DELIVERY, durationMs: 60_000 },
    });
    const noEvents = createHeadsetMediaAccess({
      grants,
      baseUrl: 'https://velvet.example',
      user: { userId: 'u1' },
    });
    expect(noEvents.playbackEvents(sceneId, {})).toBeNull();
  });
});

describe('createHeadsetMediaAccess grant lifetimes', () => {
  it('gives events grants their own lifetime when asked, and media grants the scene’s', () => {
    const issue = vi.fn(() => 'grant');
    const make = (options) =>
      createHeadsetMediaAccess({
        grants: { issue },
        baseUrl: '',
        user: { userId: 'u' },
        eventsPath: '/e',
        ...options,
      });
    make({}).playbackEvents('s', { durationMs: 1000 });
    expect(issue.mock.lastCall[0].lifetimeMs).toBe(1000 + HEADSET_SCENE_GRANT_SLACK_MS);
    const access = make({ eventsLifetimeMs: 21_600_000 });
    access.playbackEvents('s', { durationMs: 1000 });
    expect(issue.mock.lastCall[0].lifetimeMs).toBe(21_600_000);
    access.original('s', 'r', 'mp4', { durationMs: 1000 });
    expect(issue.mock.lastCall[0].lifetimeMs).toBe(1000 + HEADSET_SCENE_GRANT_SLACK_MS);
  });
});

describe('openBrowserSession', () => {
  const stored = { user: { id: 'u1' }, tokens: { access_token: 'stored' } };
  const sessionStore = { get: (id, done) => done(null, id === 's1' ? { ...stored } : null) };

  it('is the request itself only when it carries the link’s own session', async () => {
    const own = { sessionStore, sessionID: 's1', session: { user: { id: 'u1' } } };
    expect(await openBrowserSession(own, 's1', 'u1')).toBe(own);
    const other = { sessionStore, sessionID: 's2', session: { user: { id: 'u1' } } };
    for (const req of [other, { sessionStore }]) {
      const session = await openBrowserSession(req, 's1', 'u1');
      expect(session).not.toBe(req);
      expect(session).toMatchObject({ sessionID: 's1', session: stored });
    }
  });

  it('is nothing for another user, a gone session or a store that fails', async () => {
    expect(await openBrowserSession({ sessionStore }, 's1', 'u2')).toBeNull();
    expect(await openBrowserSession({ sessionStore }, 's3', 'u1')).toBeNull();
    expect(await openBrowserSession({}, 's1', 'u1')).toBeNull();
    const failing = { get: (_id, done) => done(new Error('down'), stored) };
    expect(await openBrowserSession({ sessionStore: failing }, 's1', 'u1')).toBeNull();
  });
});

describe('verifyHeadsetGrant', () => {
  const identity = (overrides = {}) => ({
    authDisabled: false,
    resolveCredential: vi.fn(async (credential, _client, { protocol }) =>
      credential.code === 'good'
        ? {
            status: 'authenticated',
            actor: { tokenId: 't1', coreHeaders: { 'Velvet-Device-Protocol': protocol } },
          }
        : { status: 'invalid' }
    ),
    ...overrides,
  });
  const issue = (claims = {}) =>
    grants.issue({ userId: 'u1', tokenId: 't1', credential: 'viewer:good', sceneId, ...claims });
  const media = () => issue({ delivery: { kind: 'hls', renditionId } });
  const events = () => issue({ delivery: { kind: HEADSET_EVENTS_DELIVERY, durationMs: 1000 } });
  const verify = (grant, options = {}) =>
    verifyHeadsetGrant({
      grants,
      identity: identity(),
      req: {},
      grant,
      protocol: 'deovr',
      ...options,
    });

  it('opens a media grant as its credential’s owner, on the protocol asked for', async () => {
    const owner = identity();
    const result = await verifyHeadsetGrant({
      grants,
      identity: owner,
      req: {},
      grant: media(),
      protocol: 'deovr',
    });
    expect(result).toMatchObject({
      status: 'ok',
      claims: { sceneId, tokenId: 't1' },
      coreHeaders: { 'Velvet-Device-Protocol': 'deovr' },
    });
    expect(owner.resolveCredential.mock.calls[0][0]).toEqual({
      kind: 'username-code',
      username: 'viewer',
      code: 'good',
    });
  });

  it('keeps event grants and media grants apart', async () => {
    expect((await verify(events())).status).toBe('refused');
    expect(await verify(events(), { use: 'events', protocol: 'heresphere' })).toMatchObject({
      status: 'ok',
      coreHeaders: { 'Velvet-Device-Protocol': 'heresphere' },
    });
    expect((await verify(media(), { use: 'events' })).status).toBe('refused');
    expect((await verify(issue({ path: '/api/v1/x' }), { use: 'events' })).status).toBe('refused');
    const withPath = issue({ path: '/api/v1/x', delivery: { kind: HEADSET_EVENTS_DELIVERY } });
    expect((await verify(withPath, { use: 'events' })).status).toBe('refused');
    const noScene = issue({ sceneId: '', delivery: { kind: HEADSET_EVENTS_DELIVERY } });
    expect((await verify(noScene, { use: 'events' })).status).toBe('refused');
  });

  it('refuses a tampered grant, a refused credential and another credential’s grant', async () => {
    expect((await verify(`${media()}x`)).status).toBe('refused');
    expect(
      (await verify(issue({ credential: 'viewer:bad', delivery: { kind: 'hls' } }))).status
    ).toBe('refused');
    expect((await verify(issue({ credential: '', delivery: { kind: 'hls' } }))).status).toBe(
      'refused'
    );
    const other = identity({
      resolveCredential: vi.fn(async () => ({
        status: 'authenticated',
        actor: { tokenId: 't2', coreHeaders: {} },
      })),
    });
    expect((await verify(media(), { identity: other })).status).toBe('refused');
  });

  it('passes an outage and a throttle on', async () => {
    const down = identity({ resolveCredential: vi.fn(async () => ({ status: 'unavailable' })) });
    expect(await verify(media(), { identity: down })).toEqual({ status: 'unavailable' });
    const busy = identity({
      resolveCredential: vi.fn(async () => ({ status: 'throttled', retryAfterSeconds: 9 })),
    });
    expect(await verify(media(), { identity: busy })).toEqual({
      status: 'throttled',
      retryAfterSeconds: 9,
    });
  });

  it('needs a player credential or a live browser session unless authentication is off', async () => {
    const unbound = grants.issue({ userId: 'u1', sceneId, delivery: { kind: 'hls' } });
    expect((await verify(unbound)).status).toBe('refused');
    expect(await verify(unbound, { identity: identity({ authDisabled: true }) })).toMatchObject({
      status: 'ok',
      coreHeaders: undefined,
    });
    const session = grants.issue({
      userId: 'u1',
      session: 's1',
      sceneId,
      delivery: { kind: 'hls' },
    });
    const store = (userId) => ({
      sessionStore: { get: (_id, done) => done(null, { user: { id: userId } }) },
    });
    expect((await verify(session, { req: store('u1') })).status).toBe('ok');
    expect((await verify(session, { req: store('u2') })).status).toBe('refused');
    expect((await verify(session, { req: {} })).status).toBe('refused');
  });
});
