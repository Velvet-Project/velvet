// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import session from 'express-session';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { SESSION_COOKIE_NAME } from '../../../server/browser-session.js';
import { createDeviceIdentity } from '../../../server/device-identity.js';
import { createOidcSessionRenewal } from '../../../server/oidc-session-refresh.js';
import { resolveOidcSessionSettings } from '../../../server/oidc-session-settings.js';
import { createFirstStreams } from '../../../server/protocol/first-stream.js';
import { createSessionAccounts } from '../../../server/session-account.js';
import KeyValueSessionStore from '../../../server/session-store.js';
import { sessionBackend } from '../../../server/__tests__/helpers/session-backend.js';
import { createDeoVRMediaGrants, createDeoVRRouter } from './deovr-protocol-routes.js';
import { HEADSET_FIXTURE_IDS, sceneOf, summaryOf } from './headset-routes.fixture.js';
import { createHeadsetSessionMedia } from './headset-session-media.js';
import { createImmersivePlaybackGateway } from './immersive-playback.js';

const CORE = 'http://core.invalid';
const SERVICE = 'protocol-service-token-0123456789';
const { sceneId, renditionId } = HEADSET_FIXTURE_IDS;
const SUBTITLE = `/api/v1/libraries/lib/scenes/${sceneId}/subtitles/${renditionId}/content`;
const ORIGINAL = `/api/v1/scenes/${sceneId}/renditions/${renditionId}/media`;
const json = (status, body) =>
  new Response(JSON.stringify(body), {
    status,
    headers: { 'content-type': 'application/json' },
  });
const bytes = (status = 200) =>
  new Response(new Uint8Array([1, 2, 3]), { status, headers: { 'content-type': 'video/mp4' } });
const accountOf = (subject) => Buffer.from(subject).toString('hex').padEnd(64, '0').slice(0, 64);

// A Core double with what decides here: a token names a subject until it is expired, a playback
// session is its creator's alone, and a limit belongs to a subject.
function fakeCore() {
  const tokens = new Map([[SERVICE, 'service']]);
  const sessions = new Map();
  const revoked = [];
  const hold = { preparing: false };
  const denied = new Set();
  const calls = [];
  let count = 0;
  const fetchImpl = vi.fn(async (url, init = {}) => {
    const { pathname } = new URL(String(url));
    const token = String(init.headers?.Authorization || '').replace('Bearer ', '');
    const subject = tokens.get(token);
    calls.push({ path: pathname, token, subject, headers: init.headers, method: init.method });
    if (!subject) return json(401, {});
    if (pathname === '/api/v1/client-policy') return json(200, { accountId: accountOf(subject) });
    if (pathname.endsWith('/playback-plans')) {
      const sessionId = `session-${++count}`;
      sessions.set(sessionId, subject);
      return json(200, { sessionId });
    }
    const played = pathname.match(/\/playback-sessions\/([^/]+)(.*)$/);
    if (played) {
      const [, id, rest] = played;
      if (sessions.get(id) !== subject) return json(404, {});
      if (init.method === 'DELETE') {
        revoked.push([id, subject]);
        return new Response(null, { status: 204 });
      }
      if (rest === '/master.m3u8' && hold.preparing) return json(425, {});
      if (rest === '/master.m3u8') {
        return new Response(`#EXTM3U\n/api/v1/playback-sessions/${id}/resources/seg\n`, {
          status: 200,
          headers: { 'content-type': 'application/vnd.apple.mpegurl' },
        });
      }
      if (rest === '') {
        const url = `/api/v1/playback-sessions/${id}/resources/script`;
        return json(200, { status: 'ready', timedActions: [{ axis: 'stroke', url }] });
      }
      return bytes();
    }
    if (denied.has(subject)) return json(403, { error: { code: 'denied_by_policy' } });
    return bytes(init.headers?.range ? 206 : 200);
  });
  return { tokens, sessions, revoked, hold, denied, calls, fetchImpl };
}

describe('headset media as the browser session', () => {
  let core;
  let backend;
  let provider;
  let grantTokens;
  let app;
  let server;
  let origin;
  let logger;
  let catalog;
  let clock;

  const start = async ({ renewalWaitMs, authDisabled = false } = {}) => {
    const store = new KeyValueSessionStore({ store: backend });
    const renewal = createOidcSessionRenewal({
      getOidcClient: () => provider,
      settings: resolveOidcSessionSettings({}),
      logger,
    });
    const sessionMedia = createHeadsetSessionMedia({
      baseUrl: CORE,
      fetchImpl: core.fetchImpl,
      refreshSessionAccessToken: renewal.refreshAccessToken,
      expireSession: (request) =>
        new Promise((resolve) =>
          request.session?.destroy ? request.session.destroy(() => resolve()) : resolve()
        ),
      logger,
      now: () => clock,
      renewalWaitMs,
    });
    app = express();
    app.use(
      session({
        store,
        secret: 'fixture-session-secret-with-at-least-32-chars',
        name: SESSION_COOKIE_NAME,
        resave: false,
        saveUninitialized: false,
        cookie: { maxAge: 86_400_000 },
      })
    );
    app.post('/login/:subject', (req, res) => {
      const { subject } = req.params;
      req.session.user = { id: subject };
      req.session.tokens = { access_token: `${subject}-1`, refresh_token: `${subject}-refresh` };
      res.json({ id: req.sessionID });
    });
    app.post('/logout', (req, res) => req.session.destroy(() => res.sendStatus(204)));
    app.use(
      '/deovr',
      createDeoVRRouter({
        catalog,
        playback: createImmersivePlaybackGateway({
          baseUrl: CORE,
          token: SERVICE,
          protocolBase: (req) => `/deovr/m/${req.deovrMediaGrant}`,
          fetchImpl: core.fetchImpl,
          sessionMedia,
          authDisabled,
          firstStreams: createFirstStreams({ shareMs: 60, totalMs: 200, pauseMs: 5 }),
        }),
        identity: createDeviceIdentity({
          authDisabled,
          tokenStore: { verifyCredential: async () => ({ status: 'invalid' }) },
        }),
        grants: createDeoVRMediaGrants({ secret: 'deovr-grant-secret-0123456789abcdef' }),
        logger,
        sessionAccounts: createSessionAccounts({ baseUrl: CORE, fetchImpl: core.fetchImpl }),
        sessionMedia,
        loginRateLimiter: (_req, _res, next) => next(),
      })
    );
    server = http.createServer(app);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    origin = `http://127.0.0.1:${server.address().port}`;
  };
  const stop = async () => {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  };

  beforeEach(() => {
    clock = 1_000_000;
    core = fakeCore();
    core.tokens.set('ada-1', 'ada').set('ben-1', 'ben');
    backend = sessionBackend();
    grantTokens = 1;
    logger = { error: vi.fn(), warn: vi.fn(), info: vi.fn() };
    provider = {
      discovery: vi.fn(async () => ({})),
      refreshTokenGrant: vi.fn(async (_configuration, refresh) => {
        const subject = refresh.replace('-refresh', '');
        const token = `${subject}-${++grantTokens}`;
        core.tokens.set(token, subject);
        return { access_token: token, refresh_token: refresh };
      }),
    };
    catalog = {
      getLibraryId: vi.fn(async () => 'lib'),
      getSceneDetails: vi.fn(async (id) => ({
        scene: sceneOf(id),
        summary: {
          ...summaryOf(id),
        },
        markers: [],
      })),
      fetchResource: vi.fn(async () => bytes()),
    };
  });
  afterEach(stop);

  const local = (url) =>
    new URL(new URL(url, origin).pathname + new URL(url, origin).search, origin);
  const get = (url, { cookie, ...init } = {}) =>
    fetch(local(url), { ...init, headers: { ...(cookie ? { cookie } : {}), ...init.headers } });
  const login = async (subject) => {
    const response = await fetch(`${origin}/login/${subject}`, { method: 'POST' });
    const cookie = response.headers.get('set-cookie').split(';')[0];
    return { cookie, id: (await response.json()).id };
  };
  const videoOf = async (cookie) => {
    const response = await get(`/deovr/video/${sceneId}`, { cookie });
    expect(response.status).toBe(200);
    const video = await response.json();
    const sources = (name) =>
      video.encodings.find((encoding) => encoding.name === name)?.videoSources[0].url;
    return {
      original: video.encodings.find((encoding) => encoding.name !== 'hls')?.videoSources[0].url,
      hls: sources('hls'),
      script: video.fleshlight[0].url,
      art: video.thumbnailUrl,
      text: JSON.stringify(video),
    };
  };
  const segmentOf = async (hls) => {
    const manifest = await get(hls);
    expect(manifest.status).toBe(200);
    return (await manifest.text()).split('\n').find((line) => line.includes('/Playback/'));
  };
  const expire = (subject) => {
    for (const [token, owner] of core.tokens) if (owner === subject) core.tokens.delete(token);
  };
  const subtitleGrant = (userId, sessionId) =>
    `/deovr/m/${createDeoVRMediaGrants({ secret: 'deovr-grant-secret-0123456789abcdef' }).issue({
      userId,
      session: sessionId,
      path: SUBTITLE,
    })}/resource/subtitle.vtt`;

  it('sends every media request with the session’s own token, with no cookie too', async () => {
    await start();
    const { cookie, id } = await login('ada');
    const video = await videoOf(cookie);
    core.calls.length = 0;
    const segment = await segmentOf(video.hls);
    for (const url of [
      segment,
      video.original,
      video.script,
      video.art,
      subtitleGrant('ada', id),
    ]) {
      expect((await get(url)).status, url).toBe(200);
      expect((await get(url, { cookie })).status, url).toBe(200);
    }
    expect((await get(`/deovr/funscript/${sceneId}`, { cookie })).status).toBe(200);
    expect(core.calls.length).toBeGreaterThan(15);
    for (const call of core.calls) {
      expect(call, call.path).toMatchObject({ token: 'ada-1', subject: 'ada' });
      expect(call.headers).not.toHaveProperty('Velvet-Acting-Account');
    }
    expect(catalog.fetchResource).not.toHaveBeenCalled();
  });

  it('applies one account’s limit to that account only', async () => {
    await start();
    core.denied.add('ada');
    const ada = await videoOf((await login('ada')).cookie);
    const ben = await videoOf((await login('ben')).cookie);
    expect((await get(ada.original)).status).toBe(403);
    expect((await get(ada.art)).status).toBe(502);
    expect((await get(ben.original)).status).toBe(200);
    expect((await get(ben.art)).status).toBe(200);
  });

  it('renews once for many segments at once, and plays one title on across it', async () => {
    await start();
    const { cookie } = await login('ada');
    const video = await videoOf(cookie);
    const segment = await segmentOf(video.hls);
    expire('ada');
    const answers = await Promise.all(
      Array.from({ length: 30 }, (_, index) => get(segment, index % 2 ? { cookie } : {}))
    );
    expect(answers.map((answer) => answer.status)).toEqual(Array(30).fill(200));
    expect(provider.refreshTokenGrant).toHaveBeenCalledTimes(1);
    // The renewed token is the stored session's: nothing renews again.
    const together = await Promise.all(
      [segment, video.hls, video.script, video.original].map((url) => get(url))
    );
    expect(together.map((answer) => answer.status)).toEqual([200, 200, 200, 200]);
    expect(provider.refreshTokenGrant).toHaveBeenCalledTimes(1);
  });

  it('does not storm the sign-in provider when a renewal fails, and recovers', async () => {
    await start();
    const { original } = await videoOf((await login('ada')).cookie);
    expire('ada');
    const grant = provider.refreshTokenGrant.getMockImplementation();
    provider.refreshTokenGrant.mockRejectedValue(new Error('provider down'));
    const first = await Promise.all(Array.from({ length: 10 }, () => get(original)));
    for (const answer of first) {
      expect(answer.status).toBe(503);
      expect(answer.headers.get('retry-after')).toBe('5');
    }
    for (let index = 0; index < 10; index += 1) expect((await get(original)).status).toBe(503);
    expect(provider.refreshTokenGrant).toHaveBeenCalledTimes(1);
    expect(core.calls.every((call) => call.subject !== 'service')).toBe(true);
    provider.refreshTokenGrant.mockImplementation(grant);
    clock += 5_001;
    expect((await get(original)).status).toBe(200);
  });

  it('gives up waiting for a renewal that hangs', async () => {
    await start({ renewalWaitMs: 50 });
    const { original } = await videoOf((await login('ada')).cookie);
    expire('ada');
    provider.refreshTokenGrant.mockReturnValue(new Promise(() => {}));
    const answers = await Promise.all([get(original), get(original), get(original)]);
    expect(answers.map((answer) => answer.status)).toEqual([503, 503, 503]);
    expect(provider.refreshTokenGrant).toHaveBeenCalledTimes(1);
  });

  it('refuses after sign-out, also when it happens during a renewal', async () => {
    await start();
    const { cookie, id } = await login('ada');
    const { original } = await videoOf(cookie);
    expire('ada');
    let finish;
    provider.refreshTokenGrant.mockImplementation(
      () =>
        new Promise((resolve) => {
          finish = () => {
            core.tokens.set('ada-late', 'ada');
            resolve({ access_token: 'ada-late', refresh_token: 'ada-refresh' });
          };
        })
    );
    const waiting = get(original);
    await vi.waitFor(() => expect(finish).toBeTypeOf('function'));
    await fetch(`${origin}/logout`, { method: 'POST', headers: { cookie } });
    finish();
    expect((await waiting).status).not.toBe(200);
    // The late renewal did not bring the session back.
    expect([...backend.records.keys()].some((key) => key.includes(id))).toBe(false);
    expect((await get(original)).status).toBe(404);
    expect(core.calls.some((call) => call.token === 'ada-late')).toBe(false);
  });

  it('goes on in the same session when the same browser asks through a new link', async () => {
    await start();
    const { cookie } = await login('ada');
    core.hold.preparing = true;
    // Past the gateway's own limit, as for a title that is slow to prepare.
    expect((await get((await videoOf(cookie)).hls)).status).toBe(503);
    core.hold.preparing = false;
    const again = await videoOf(cookie);
    expect((await get(again.hls)).status).toBe(200);
    expect(core.sessions.size).toBe(1);
    // Another browser of the same person is another headset.
    const other = await videoOf((await login('ada')).cookie);
    expect((await get(other.hls)).status).toBe(200);
    expect(core.sessions.size).toBe(2);
  });

  it('stops sharing a new stream at once on sign-out', async () => {
    await start();
    const { cookie } = await login('ada');
    const { hls } = await videoOf(cookie);
    for (let index = 0; index < 2; index += 1) expect((await get(hls)).status).toBe(200);
    expect(core.sessions.size).toBe(1);
    await fetch(`${origin}/logout`, { method: 'POST', headers: { cookie } });
    const asked = core.calls.length;
    expect((await get(hls)).status).toBe(404);
    expect(core.calls).toHaveLength(asked);
  });

  it('ends an abandoned stream as the person it was made for, also after a renewal', async () => {
    await start();
    const { hls } = await videoOf((await login('ada')).cookie);
    core.hold.preparing = true;
    await expect(get(hls, { signal: AbortSignal.timeout(30) })).rejects.toThrow();
    expire('ada');
    await vi.waitFor(() => expect(core.revoked).toEqual([['session-1', 'ada']]));
    expect(core.calls.at(-1).token).toBe('ada-2');
  });

  it('ends the session when the provider refuses the person', async () => {
    await start();
    const { cookie, id } = await login('ada');
    const { original, hls } = await videoOf(cookie);
    expire('ada');
    provider.refreshTokenGrant.mockRejectedValue(
      Object.assign(new Error('refused'), { error: 'invalid_grant' })
    );
    expect((await get(original)).status).toBe(404);
    expect([...backend.records.keys()].some((key) => key.includes(id))).toBe(false);
    expect((await get(hls)).status).toBe(404);
    expect(provider.refreshTokenGrant).toHaveBeenCalledTimes(1);
  });

  it('lets the link’s session decide, not the cookie that comes with it', async () => {
    await start();
    const ada = await login('ada');
    const ben = await login('ben');
    const video = await videoOf(ada.cookie);
    const segment = await segmentOf(video.hls);
    core.calls.length = 0;
    for (const url of [video.original, segment]) {
      expect((await get(url, { cookie: ben.cookie })).status).toBe(200);
    }
    expect(core.calls.map((call) => call.subject)).toEqual(['ada', 'ada']);
    // It opens nothing once the link's own person signs out.
    await fetch(`${origin}/logout`, { method: 'POST', headers: { cookie: ada.cookie } });
    for (const url of [video.original, segment, video.art]) {
      expect((await get(url, { cookie: ben.cookie })).status).toBe(404);
    }
  });

  it('refuses a segment whose playback session the service made, and plays anew', async () => {
    await start();
    const { hls } = await videoOf((await login('ada')).cookie);
    const segment = await segmentOf(hls);
    // As a session from before the update: the service identity's in Core.
    for (const id of core.sessions.keys()) core.sessions.set(id, 'service');
    expect((await get(segment)).status).toBe(404);
    expect((await get(await segmentOf(hls))).status).toBe(200);
    expect(core.calls.every((call) => call.subject !== 'service')).toBe(true);
  });

  it('refuses a session without a Core token instead of using the service', async () => {
    await start();
    const { cookie, id } = await login('ada');
    const video = await videoOf(cookie);
    const key = [...backend.records.keys()].find((name) => name.includes(id));
    const { tokens: _tokens, ...rest } = JSON.parse(backend.records.get(key));
    backend.records.set(key, JSON.stringify(rest));
    core.calls.length = 0;
    for (const url of [video.original, video.hls, video.script, video.art]) {
      expect((await get(url)).status, url).toBe(404);
    }
    expect((await get(`/deovr/funscript/${sceneId}`, { cookie })).status).toBe(401);
    expect(core.calls).toEqual([]);
    expect(catalog.fetchResource).not.toHaveBeenCalled();
  });

  it('lets a long original outlive its token; the next range renews', async () => {
    await start();
    const { original } = await videoOf((await login('ada')).cookie);
    let feed;
    core.fetchImpl.mockImplementationOnce(
      async () =>
        new Response(
          new ReadableStream({
            start(controller) {
              feed = controller;
              controller.enqueue(new TextEncoder().encode('first '));
            },
          }),
          { status: 200, headers: { 'content-type': 'video/mp4' } }
        )
    );
    const long = await get(original);
    expire('ada');
    expect((await get(original, { headers: { range: 'bytes=10-' } })).status).toBe(206);
    expect(provider.refreshTokenGrant).toHaveBeenCalledTimes(1);
    expect(core.calls.at(-1)).toMatchObject({ path: ORIGINAL, token: 'ada-2' });
    expect(core.calls.at(-1).headers.range).toBe('bytes=10-');
    feed.enqueue(new TextEncoder().encode('last'));
    feed.close();
    expect(await long.text()).toBe('first last');
  });

  it('shows no token in links, answers, headers or logs', async () => {
    await start();
    const { cookie } = await login('ada');
    const video = await videoOf(cookie);
    const seen = [video.text];
    const note = async (url) => {
      const answer = await get(url);
      seen.push(JSON.stringify([...answer.headers]), await answer.text());
    };
    for (const url of [video.hls, video.original, video.script, video.art]) await note(url);
    expire('ada');
    provider.refreshTokenGrant.mockRejectedValueOnce(new Error('provider down'));
    for (const url of [video.hls, video.original]) await note(url);
    clock += 5_001;
    provider.refreshTokenGrant.mockRejectedValueOnce(
      Object.assign(new Error('refused'), { error: 'invalid_grant' })
    );
    for (const url of [video.hls, video.original]) await note(url);
    seen.push(
      JSON.stringify([logger.error, logger.warn, logger.info].map((log) => log.mock.calls))
    );
    for (const text of seen) expect(text).not.toMatch(/ada-\d|ada-refresh|protocol-service-token/);
  });

  it('keeps the service identity only while authentication is off', async () => {
    await start({ authDisabled: true });
    const video = await videoOf();
    expect((await get(await segmentOf(video.hls))).status).toBe(200);
    expect((await get(video.original)).status).toBe(200);
    expect((await get(video.art)).status).toBe(200);
    expect(core.calls.every((call) => call.subject === 'service')).toBe(true);
    expect(catalog.fetchResource).toHaveBeenCalledTimes(1);
  });
});
