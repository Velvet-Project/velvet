import { describe, expect, it, vi } from 'vitest';

import { createImmersivePlaybackGateway, immersiveCapabilities } from './immersive-playback.js';

const response = (body, contentType = 'application/json') =>
  new Response(typeof body === 'string' ? body : JSON.stringify(body), {
    status: 200,
    headers: { 'content-type': contentType },
  });

describe('immersive playback gateway', () => {
  it('bounds headset capabilities and preserves immersive layouts', () => {
    expect(
      immersiveCapabilities({ query: { screenWidth: '9000', screenHeight: '2160' } })
    ).toMatchObject({
      maxWidth: 8192,
      maxHeight: 2160,
      stereoLayouts: ['mono', 'side_by_side', 'top_bottom'],
      vrViewModes: ['immersive', 'viewport_2d', 'derived_2d'],
    });
  });

  it('sends an unknown frame limit when the headset names none, so 8K direct-plays', () => {
    expect(immersiveCapabilities({ query: {} })).toMatchObject({
      maxWidth: 0,
      maxHeight: 0,
      videoCodecs: expect.arrayContaining(['hevc']),
    });
  });

  it('previews the sealed rung as the HereSphere owner without requesting a session', async () => {
    const fetchImpl = vi.fn(async () => response({ sessionId: '', expectedWidth: 5792 }));
    const gateway = createImmersivePlaybackGateway({
      baseUrl: 'http://velvet:8080',
      token: 'protocol-secret-abcdef0123456789',
      fetchImpl,
    });
    const coreHeaders = {
      'Velvet-Device-Protocol': 'heresphere',
      'Velvet-Device-Class': 'protocol',
    };
    const preview = await gateway.previewScene({ heresphereUser: { coreHeaders } }, 'scene-1', {
      renditionId: 'rendition-1',
      maxWidth: 8192,
      maxHeight: 4096,
      videoCodecs: ['hevc'],
      maxHevcLevel: 61,
    });
    expect(preview.expectedWidth).toBe(5792);
    expect(fetchImpl).toHaveBeenCalledTimes(1);
    const [url, request] = fetchImpl.mock.lastCall;
    expect(url.pathname).toBe('/api/v1/scenes/scene-1/playback-plans');
    expect(request.headers).toMatchObject(coreHeaders);
    expect(JSON.parse(request.body)).toMatchObject({
      renditionId: 'rendition-1',
      previewOnly: true,
      capabilities: { maxWidth: 8192, maxHeight: 4096, videoCodecs: ['hevc'], maxHevcLevel: 61 },
    });
  });

  it('creates an exact rendition plan and rewrites opaque resources with owner proof', async () => {
    const fetchImpl = vi.fn(async (url, init) => {
      const path = new URL(String(url)).pathname;
      if (path.endsWith('/playback-plans')) {
        expect(JSON.parse(init.body).renditionId).toBe('rendition-1');
        return response({ sessionId: 'session-1' });
      }
      if (path.endsWith('/master.m3u8')) {
        return response(
          '#EXTM3U\n/api/v1/playback-sessions/session-1/resources/resource-1\n',
          'application/vnd.apple.mpegurl'
        );
      }
      throw new Error(`unexpected ${path}`);
    });
    const gateway = createImmersivePlaybackGateway({
      baseUrl: 'http://velvet:8080',
      token: 'protocol-secret-abcdef0123456789',
      protocolBase: '/deovr',
      fetchImpl,
      authDisabled: true,
    });
    const req = {
      method: 'GET',
      query: { renditionId: 'rendition-1' },
      headers: {},
      deovrUser: { userId: 'viewer' },
    };
    const headers = new Map();
    const res = {
      status: vi.fn().mockReturnThis(),
      setHeader: (name, value) => headers.set(name, value),
      removeHeader: vi.fn(),
      send: vi.fn(),
      json: vi.fn(),
      end: vi.fn(),
    };
    await gateway.streamScene(req, res, 'scene-1');
    expect(res.send).toHaveBeenCalledWith(
      expect.stringMatching(/\/deovr\/Playback\/session-1\/resources\/resource-1\?playSessionId=/)
    );
  });

  it('refuses a call that has neither a player credential nor a session', async () => {
    const fetchImpl = vi.fn();
    const gateway = createImmersivePlaybackGateway({
      baseUrl: 'http://velvet:8080',
      token: 'protocol-secret-abcdef0123456789',
      protocolBase: '/deovr',
      fetchImpl,
    });
    const req = {
      method: 'GET',
      query: {},
      headers: {},
      deovrUser: { userId: 'viewer', accountId: 'd'.repeat(64) },
    };
    for (const call of [
      () => gateway.streamScene(req, {}, 'scene-1'),
      () => gateway.streamOriginal(req, {}, 'scene-1', 'rendition-1'),
      () => gateway.streamTimedAction(req, {}, 'scene-1'),
      () => gateway.previewScene(req, 'scene-1', {}),
      () => gateway.requestSeekVideo(req, 'scene-1', 'rendition-1'),
      async () => gateway.fetchArtwork(req, '/api/v1/art'),
    ]) {
      await expect(call()).rejects.toThrow('signed out');
    }
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  it('runs a player’s timed action, HLS resource and artwork as the credential owner', async () => {
    const owner = {
      'Velvet-Device-Credential': Buffer.from('velvet-k7m2qp:abcd-efgh-jkmn').toString('base64'),
      'Velvet-Device-Protocol': 'browser',
      'Velvet-Device-Class': 'protocol',
    };
    const seen = [];
    const fetchImpl = vi.fn(async (url, init) => {
      const path = new URL(String(url)).pathname;
      seen.push({ path, method: init.method, headers: init.headers });
      if (path.endsWith('/playback-plans')) return response({ sessionId: 'session-1' });
      if (path === '/api/v1/playback-sessions/session-1') {
        return response({
          status: 'ready',
          timedActions: [
            {
              axis: 'stroke',
              url: '/api/v1/playback-sessions/session-1/resources/script-1',
            },
          ],
        });
      }
      return response('bytes', 'application/octet-stream');
    });
    const gateway = createImmersivePlaybackGateway({
      baseUrl: 'http://velvet:8080',
      token: 'protocol-secret-abcdef0123456789',
      protocolBase: '/deovr',
      fetchImpl,
    });
    const res = () => ({
      status: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      removeHeader: vi.fn(),
      send: vi.fn(),
      json: vi.fn(),
      end: vi.fn(),
    });
    // A Hub request authenticated by the player credential (req.user, not req.deovrUser).
    const req = {
      method: 'HEAD',
      query: {},
      headers: {},
      user: { id: 'viewer', coreHeaders: owner },
    };
    await gateway.streamTimedAction(req, res(), 'scene-1', 'stroke');
    const handle = await gateway.createSession(req, 'scene-1');
    await gateway.streamResource(
      { ...req, query: { playSessionId: handle.handle }, headers: { range: 'bytes=0-9' } },
      res(),
      'session-1',
      'segment-1'
    );
    await gateway.fetchArtwork(req, '/api/v1/libraries/lib/images/art/original');
    expect(seen.map((call) => call.path)).toEqual([
      '/api/v1/scenes/scene-1/playback-plans',
      '/api/v1/playback-sessions/session-1',
      '/api/v1/playback-sessions/session-1/resources/script-1',
      '/api/v1/scenes/scene-1/playback-plans',
      '/api/v1/playback-sessions/session-1/resources/segment-1',
      '/api/v1/libraries/lib/images/art/original',
    ]);
    for (const call of seen) {
      expect(call.headers).toMatchObject({
        ...owner,
        Authorization: 'Bearer protocol-secret-abcdef0123456789',
      });
    }
    expect(seen[4].headers.range).toBe('bytes=0-9');
    expect(() => gateway.fetchArtwork(req, 'http://elsewhere/art')).toThrow(
      'Velvet resource path is not authorized'
    );
  });

  it('runs a DeoVR player’s plan and master manifest as the credential owner', async () => {
    const owner = {
      'Velvet-Device-Credential': Buffer.from('velvet-k7m2qp:abcd-efgh-jkmn').toString('base64'),
      'Velvet-Device-Protocol': 'deovr',
    };
    const seen = [];
    const fetchImpl = vi.fn(async (url, init) => {
      const path = new URL(String(url)).pathname;
      seen.push({ path, headers: init.headers });
      if (path.endsWith('/playback-plans')) return response({ sessionId: 'session-1' });
      if (path.endsWith('/master.m3u8')) return response('#EXTM3U\n', 'application/x-mpegurl');
      return response('segment', 'video/mp2t');
    });
    const gateway = createImmersivePlaybackGateway({
      baseUrl: 'http://velvet:8080',
      token: 'protocol-secret-abcdef0123456789',
      protocolBase: '/deovr',
      fetchImpl,
    });
    const res = {
      status: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      removeHeader: vi.fn(),
      send: vi.fn(),
      json: vi.fn(),
      end: vi.fn(),
    };
    const req = {
      method: 'HEAD',
      query: {},
      headers: {},
      deovrUser: { userId: 'viewer', coreHeaders: owner },
    };
    await gateway.streamScene(req, res, 'scene-1');
    expect(seen.map((call) => call.path)).toEqual([
      '/api/v1/scenes/scene-1/playback-plans',
      '/api/v1/playback-sessions/session-1/master.m3u8',
    ]);
    for (const call of seen) {
      expect(call.headers).toMatchObject({
        ...owner,
        Authorization: 'Bearer protocol-secret-abcdef0123456789',
      });
    }
  });

  it('shares a new stream only within one sign-in of one person', async () => {
    let sessions = 0;
    const fetchImpl = async (url) =>
      String(url).endsWith('/playback-plans')
        ? response({ sessionId: `session-${++sessions}` })
        : response('#EXTM3U\n', 'application/x-mpegurl');
    const gateway = createImmersivePlaybackGateway({
      baseUrl: 'http://velvet:8080',
      token: 'protocol-secret-abcdef0123456789',
      protocolBase: '/deovr',
      fetchImpl,
      sessionMedia: { fetchFor: () => fetchImpl },
    });
    const ask = async (who, query = {}) => {
      const res = { status: vi.fn(), setHeader: vi.fn(), removeHeader: vi.fn(), send: vi.fn() };
      await gateway.streamScene({ method: 'GET', headers: {}, query, ...who }, res, 'scene-1');
      return sessions;
    };
    const code = (userId, tokenId) => ({
      deovrUser: { userId, tokenId, coreHeaders: { code: tokenId } },
    });
    const browser = (session) => ({
      deovrUser: { userId: 'ada', tokenId: '' },
      headsetSession: { sessionID: session },
    });
    expect(await ask(code('ada', 'headset-1'))).toBe(1);
    expect(await ask(code('ada', 'headset-1'))).toBe(1);
    expect(await ask(code('ada', 'headset-2'))).toBe(2);
    expect(await ask(code('ben', 'headset-1'))).toBe(3);
    expect(await ask(browser('browser-1'))).toBe(4);
    expect(await ask(browser('browser-1'))).toBe(4);
    expect(await ask(browser('browser-2'))).toBe(5);
    expect(await ask(browser('browser-2'), { maxBitrate: '2000000' })).toBe(6);
  });

  it('calls Core as the credential owner and returns its answer, never as the service', async () => {
    const fetchImpl = vi.fn(async (url, init) => {
      const path = new URL(String(url)).pathname;
      if (init.method === 'PUT') return new Response(null, { status: 204 });
      if (path === '/api/v1/user-data') return response({ clearGenerations: { resume: 2 } });
      return new Response('down', { status: 503 });
    });
    const gateway = createImmersivePlaybackGateway({
      baseUrl: 'http://velvet:8080',
      token: 'protocol-secret-abcdef0123456789',
      protocolBase: '/deovr',
      fetchImpl,
    });
    const owner = {
      'Velvet-Device-Credential': 'dmlld2VyOmNvZGU=',
      'Velvet-Device-Protocol': 'heresphere',
    };

    expect(await gateway.ownerRequest(owner, '/api/v1/user-data')).toMatchObject({
      status: 200,
      json: { clearGenerations: { resume: 2 } },
    });
    const put = await gateway.ownerRequest(owner, '/api/v1/history/s1?clearGeneration=2', {
      method: 'PUT',
      body: { plays: 1, watchedSeconds: 3 },
    });
    expect(put).toMatchObject({ status: 204, json: null });
    const [, init] = fetchImpl.mock.calls[1];
    expect(init.method).toBe('PUT');
    expect(JSON.parse(init.body)).toEqual({ plays: 1, watchedSeconds: 3 });
    expect(init.headers).toMatchObject({
      ...owner,
      Accept: 'application/json',
      'Content-Type': 'application/json',
    });
    expect(await gateway.ownerRequest(owner, '/api/v1/history')).toMatchObject({
      status: 503,
      json: null,
    });
    await expect(gateway.ownerJson(owner, '/api/v1/history')).rejects.toMatchObject({
      status: 503,
    });
    expect(await gateway.ownerJson(owner, '/api/v1/user-data')).toEqual({
      clearGenerations: { resume: 2 },
    });
    expect(await gateway.ownerRequest(null, '/api/v1/user-data')).toBeNull();
    expect(await gateway.ownerJson(undefined, '/api/v1/user-data')).toBeNull();
    expect(fetchImpl).toHaveBeenCalledTimes(5);
  });
});
