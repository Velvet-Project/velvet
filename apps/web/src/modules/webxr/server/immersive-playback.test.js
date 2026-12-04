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

  it.each([
    ['a DeoVR browser session', { deovrUser: { userId: 'viewer', accountId: 'd'.repeat(64) } }],
    ['a Hub user', { user: { id: 'viewer' } }, { actingAccount: 'd'.repeat(64) }],
  ])(
    'names %s’s Core account on the playback plan when no player credential is sent',
    async (_, who, options) => {
      const plans = [];
      const fetchImpl = vi.fn(async (url, init) => {
        const path = new URL(String(url)).pathname;
        if (path.endsWith('/playback-plans')) {
          plans.push(init.headers);
          return response({ sessionId: 'session-1' });
        }
        if (path.endsWith('/master.m3u8')) {
          return response('#EXTM3U\n', 'application/vnd.apple.mpegurl');
        }
        throw new Error(`unexpected ${path}`);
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
      await gateway.streamScene(
        { method: 'GET', query: { renditionId: 'rendition-1' }, headers: {}, ...who },
        res,
        'scene-1',
        options
      );
      expect(plans).toHaveLength(1);
      expect(plans[0]['Velvet-Acting-Account']).toBe('d'.repeat(64));
      expect(plans[0]).not.toHaveProperty('Velvet-Device-Credential');
    }
  );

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

    // A browser session keeps the protocol service identity.
    seen.length = 0;
    await gateway.streamScene({ ...req, deovrUser: { userId: 'session-user' } }, res, 'scene-1');
    expect(seen[0].headers).not.toHaveProperty('Velvet-Device-Credential');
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
