// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';

import express from 'express';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { createDeviceIdentity } from '../../../server/device-identity.js';
import { createFirstStreams } from '../../../server/protocol/first-stream.js';
import {
  FAKE_CORE_ORIGIN,
  FAKE_PROTOCOL_SERVICE_TOKEN,
  createFakeCoreDeviceCredentials,
} from '../../../test/fakeCoreDeviceCredentials.js';
import { createDeoVRMediaGrants, createDeoVRRouter } from './deovr-protocol-routes.js';
import { HEADSET_FIXTURE_IDS, sceneOf, summaryOf } from './headset-routes.fixture.js';
import { createImmersivePlaybackGateway } from './immersive-playback.js';

const { sceneId } = HEADSET_FIXTURE_IDS;
const json = (status, body) => new Response(JSON.stringify(body), { status });
const soon = (ms) => new Promise((resolve) => setTimeout(resolve, ms));

// The DeoVR media routes, which HereSphere's and the Hub's links use too, before a Core double
// whose new sessions answer 425 until `core.publish()`.
describe('the first start of a headset stream', () => {
  let server;
  let origin;
  let core;
  let device;
  let sessions;
  let masters;
  let revoked;
  let published;
  let refuse;
  let status;
  let scripts;
  let hold;
  let silent;
  let endedAs;

  beforeEach(async () => {
    core = createFakeCoreDeviceCredentials();
    device = core.create({ username: 'viewer', deviceName: 'Quest', purpose: 'deovr' });
    [sessions, masters, revoked, published, refuse] = [[], [], [], false, 0];
    [status, scripts, hold, silent, endedAs] = ['running', 0, 20, false, null];
    const fetchImpl = async (url, init = {}) => {
      const allowed = await core.fetchImpl(url, init);
      if (!allowed.ok && allowed.status !== 404) return allowed;
      init.signal?.throwIfAborted();
      const { pathname, search } = new URL(String(url));
      if (pathname.endsWith('/playback-plans')) {
        sessions.push(`session-${sessions.length + 1}`);
        return json(200, { sessionId: sessions.at(-1) });
      }
      const session = pathname.match(/\/playback-sessions\/([^/]+)/)?.[1];
      if (session && pathname.endsWith(session) && init.method !== 'DELETE') {
        scripts += 1;
        // A Core that says nothing, until the gateway gives up on it.
        if (silent) {
          await Promise.race([once(init.signal || new EventTarget(), 'abort'), soon(1_000)]);
          init.signal?.throwIfAborted();
        }
        const url = `/api/v1/playback-sessions/${session}/resources/script`;
        const timedActions = published ? [{ axis: 'stroke', url }] : [];
        return json(200, { status, timedActions });
      }
      if (init.method === 'DELETE') {
        revoked.push(session);
        endedAs = init.headers;
        return new Response(null, { status: 204 });
      }
      if (pathname.endsWith('/master.m3u8')) {
        masters.push({ session, search, method: init.method });
        if (refuse) return json(refuse, {});
        // Core holds the question, here for 20 ms, then answers 425.
        if (!published) await Promise.race([soon(hold), once(init.signal, 'abort')]);
        init.signal.throwIfAborted();
        if (!published) return json(425, { error: { code: 'playback_preparing' } });
        return new Response(`#EXTM3U\n/api/v1/playback-sessions/${session}/resources/seg\n`, {
          headers: { 'content-type': 'application/vnd.apple.mpegurl' },
        });
      }
      return allowed;
    };
    const app = express();
    app.use(
      '/deovr',
      createDeoVRRouter({
        catalog: {
          getLibraryId: async () => 'lib',
          getSceneDetails: async (id) => ({
            scene: sceneOf(id),
            summary: summaryOf(id),
            markers: [],
          }),
        },
        playback: createImmersivePlaybackGateway({
          baseUrl: FAKE_CORE_ORIGIN,
          token: FAKE_PROTOCOL_SERVICE_TOKEN,
          protocolBase: (req) => `/deovr/m/${req.deovrMediaGrant}`,
          fetchImpl,
          firstStreams: createFirstStreams({ askMs: 200, totalMs: 100, pauseMs: 5, shareMs: 60 }),
        }),
        identity: createDeviceIdentity({ tokenStore: core.verifier }),
        grants: createDeoVRMediaGrants({ secret: 'deovr-grant-secret-0123456789abcdef' }),
        logger: { error: vi.fn() },
        loginRateLimiter: (_req, _res, next) => next(),
      })
    );
    server = http.createServer(app);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    origin = `http://127.0.0.1:${server.address().port}`;
  });
  afterEach(async () => {
    server.closeAllConnections();
    await new Promise((resolve) => server.close(resolve));
  });

  const videoJson = async () => {
    const token = encodeURIComponent(`viewer:${device.code}`);
    return (await fetch(`${origin}/deovr/video/${sceneId}?token=${token}`)).json();
  };
  const links = async () =>
    (await videoJson()).encodings
      .find((encoding) => encoding.name === 'hls')
      .videoSources.map(({ url }) => url);

  it('holds the answer until the playlist is there, in one session', async () => {
    const [stream] = await links();
    setTimeout(() => (published = true), 30);
    const answer = await fetch(stream);
    expect(answer.status).toBe(200);
    expect(await answer.text()).toContain('/Playback/session-1/resources/seg?playSessionId=');
    expect(sessions).toEqual(['session-1']);
    expect(masters.length).toBeGreaterThan(1);
    expect(masters.every(({ search }) => search === '?wait=1')).toBe(true);
  });

  it('goes on in the same session when a title takes longer than Core holds', async () => {
    const [stream] = await links();
    setTimeout(() => (published = true), 60);
    expect((await fetch(stream)).status).toBe(200);
    expect(sessions).toHaveLength(1);
    // Asked again after each hold, not in between.
    expect(masters.length).toBeGreaterThanOrEqual(2);
    expect(masters.length).toBeLessThanOrEqual(4);
  });

  it('lets a player that gives up earlier go on where it was', async () => {
    const [stream] = await links();
    await expect(fetch(stream, { signal: AbortSignal.timeout(15) })).rejects.toThrow();
    await expect(fetch(stream, { signal: AbortSignal.timeout(15) })).rejects.toThrow();
    published = true;
    expect((await fetch(stream)).status).toBe(200);
    await soon(120);
    expect([sessions, revoked]).toEqual([['session-1'], []]);
  });

  it('stops asking Core when its player leaves while waiting', async () => {
    hold = 5_000;
    const [stream] = await links();
    await expect(fetch(stream, { signal: AbortSignal.timeout(15) })).rejects.toThrow();
    await soon(30);
    expect(masters).toHaveLength(1);
    await vi.waitFor(() => expect(revoked).toEqual(['session-1']));
  });

  it('answers 503 past its limit, and eight requests in a row stay in one session', async () => {
    const [stream] = await links();
    for (let index = 0; index < 8; index += 1) {
      const answer = await fetch(stream);
      expect([answer.status, answer.headers.get('retry-after')]).toEqual([503, '1']);
    }
    published = true;
    expect((await fetch(stream)).status).toBe(200);
    expect(sessions).toHaveLength(1);
  });

  it('starts one session for a HEAD and the GET after it', async () => {
    published = true;
    const [stream, other] = await links();
    expect((await fetch(stream, { method: 'HEAD' })).status).toBe(200);
    expect((await fetch(stream)).status).toBe(200);
    expect(sessions).toHaveLength(1);
    expect(masters.map(({ method }) => method)).toEqual(['HEAD', 'GET']);
    // Another size is another stream, and so is the same one on another headset with this code.
    expect((await fetch(other)).status).toBe(200);
    expect(sessions).toHaveLength(2);
    expect((await fetch((await links())[0])).status).toBe(200);
    expect(sessions).toHaveLength(3);
  });

  it('gives two requests within a second one session', async () => {
    const [stream] = await links();
    setTimeout(() => (published = true), 30);
    const answers = await Promise.all([fetch(stream), fetch(stream)]);
    expect(answers.map(({ status }) => status)).toEqual([200, 200]);
    expect(sessions).toHaveLength(1);
  });

  it('ends the session of a player that hung up and did not come back', async () => {
    const [stream] = await links();
    await expect(fetch(stream, { signal: AbortSignal.timeout(20) })).rejects.toThrow();
    await vi.waitFor(() => expect(revoked).toEqual(['session-1']));
    expect(sessions).toHaveLength(1);
    // Ended as the owner of the player's code: Core knows the session under no other name.
    expect(endedAs).toMatchObject({
      'Velvet-Device-Credential': Buffer.from(`viewer:${device.code}`).toString('base64'),
      'Velvet-Device-Protocol': 'deovr',
    });
  });

  it('never ends one that plays, after a slow start, a hang-up and a seek', async () => {
    const [stream] = await links();
    await expect(fetch(stream, { signal: AbortSignal.timeout(15) })).rejects.toThrow();
    setTimeout(() => (published = true), 40);
    const waiting = fetch(stream);
    await expect(fetch(stream, { signal: AbortSignal.timeout(15) })).rejects.toThrow();
    const playlist = await (await waiting).text();
    const segment = playlist.split('\n').find((line) => line.includes('/Playback/'));
    await fetch(new URL(segment, origin), { headers: { range: 'bytes=900-' } });
    await soon(120);
    expect([sessions.length, revoked]).toEqual([1, []]);
  });

  it('stops sharing at once when the player’s code is revoked', async () => {
    published = true;
    const [stream] = await links();
    expect((await fetch(stream)).status).toBe(200);
    core.revoke(device.id);
    const asked = masters.length;
    expect((await fetch(stream)).status).toBe(404);
    expect(masters).toHaveLength(asked);
  });

  it('applies a changed rule to a shared stream at once', async () => {
    published = true;
    const [stream] = await links();
    expect((await fetch(stream)).status).toBe(200);
    // Core checks its rules on every request and refuses the session.
    refuse = 403;
    expect((await fetch(stream)).status).toBe(403);
    refuse = 0;
    expect((await fetch(stream)).status).toBe(200);
    expect(sessions).toHaveLength(2);
  });

  it.each([403, 409])('passes a %i on once; the next request starts anew', async (status) => {
    const [stream] = await links();
    refuse = status;
    expect((await fetch(stream)).status).toBe(status);
    expect([sessions.length, masters.length]).toEqual([1, 1]);
    refuse = 0;
    published = true;
    expect((await fetch(stream)).status).toBe(200);
    expect(sessions).toHaveLength(2);
  });

  it('waits for a script in one session, and serves it while the video is still being made', async () => {
    const script = (await videoJson()).fleshlight[0].url;
    for (let index = 0; index < 3; index += 1) {
      const answer = await fetch(script);
      expect([answer.status, answer.headers.get('retry-after')]).toEqual([503, '1']);
    }
    setTimeout(() => (published = true), 20);
    expect((await fetch(script)).status).toBe(200);
    expect(sessions).toHaveLength(1);
    // Nothing is ended: a later request can find it made.
    await soon(120);
    expect(revoked).toEqual([]);
  });

  it('limits the wait for a script, and ends it when the player leaves', async () => {
    silent = true;
    const script = (await videoJson()).fleshlight[0].url;
    const before = Date.now();
    expect((await fetch(script)).status).toBe(503);
    expect(Date.now() - before).toBeLessThan(600);
    // More hang-ups than one sign-in may have requests waiting: none keeps its place.
    await Promise.all(
      Array.from({ length: 8 }, () =>
        expect(fetch(script, { signal: AbortSignal.timeout(20) })).rejects.toThrow()
      )
    );
    await soon(20);
    setTimeout(() => (published = true), 30);
    const [stream] = await links();
    expect((await fetch(stream)).status).toBe(200);
    expect(masters.every(({ search }) => search === '?wait=1')).toBe(true);
  });

  it('asks once for a script that failed or is not there', async () => {
    const script = (await videoJson()).fleshlight[0].url;
    status = 'failed';
    expect((await fetch(script)).status).toBe(409);
    status = 'ready';
    expect((await fetch(script)).status).toBe(404);
    expect([sessions.length, scripts]).toEqual([2, 2]);
  });
});
