import fs from 'node:fs';
import path from 'node:path';
import { Writable } from 'node:stream';
import { fileURLToPath } from 'node:url';

import { describe, expect, it, vi } from 'vitest';

import { createImmersivePlaybackGateway, immersiveCapabilities } from './immersive-playback.js';
import { coreTimedActionTrack } from './core-timed-action-track.fixture';

const owner = {
  'Velvet-Device-Credential': Buffer.from('velvet-k7m2qp:abcd-efgh-jkmn').toString('base64'),
  'Velvet-Device-Protocol': 'deovr',
};

const json = (body) =>
  new Response(JSON.stringify(body), {
    status: 200,
    headers: { 'content-type': 'application/json' },
  });

const gatewayWith = (fetchImpl) =>
  createImmersivePlaybackGateway({
    baseUrl: 'http://velvet:8080',
    token: 'protocol-secret-abcdef0123456789',
    protocolBase: '/deovr/m/grant',
    fetchImpl,
  });

const mockResponse = () => ({
  status: vi.fn().mockReturnThis(),
  setHeader: vi.fn(),
  removeHeader: vi.fn(),
  send: vi.fn(),
  json: vi.fn(),
  end: vi.fn(),
});

describe('DeoVR immersive playback', () => {
  it('asks Core only for whole bitrates within 1 to 200 Mbps', () => {
    for (const [query, expected] of [
      ['10000000.5', 10_000_000],
      ['500000', 500_000], // below 1 Mbps: as asked
      ['1500000.9', 1_500_000],
      ['0.5', 1000], // a positive fraction: the minimum, never unlimited
      ['999', 1000], // libx264 takes kbit/s: less than 1000 does not encode
      ['1000', 1000],
    ]) {
      const { maxBitrate } = immersiveCapabilities(
        { query: { maxBitrate: query } },
        { maxBitrate: 80_000_000 }
      );
      expect(maxBitrate, query).toBe(expected);
      expect(Number.isInteger(maxBitrate)).toBe(true);
    }
  });

  it('lets a request lower a sealed bitrate, never raise it', () => {
    // A reproduction: ?maxBitrate=10000000 on a rung sealed at 80 Mbps.
    expect(
      immersiveCapabilities({ query: { maxBitrate: '10000000' } }, { maxBitrate: 80_000_000 })
        .maxBitrate
    ).toBe(10_000_000);
    for (const ignored of ['0', '-5', 'nope', '']) {
      expect(
        immersiveCapabilities({ query: { maxBitrate: ignored } }, { maxBitrate: 80_000_000 })
          .maxBitrate
      ).toBe(80_000_000);
    }
  });

  it('takes a protocol route sealed bitrate over the query', () => {
    expect(
      immersiveCapabilities({ query: { maxBitrate: '200000000' } }, { maxBitrate: 80_000_000 })
        .maxBitrate
    ).toBe(80_000_000);
    expect(immersiveCapabilities({ query: { maxBitrate: '20000000' } }).maxBitrate).toBe(
      20_000_000
    );
  });

  it("forwards a DeoVR rung's sealed size, frame rate and level limits", async () => {
    // Direct play leaves unknown frame limits uncapped; each DeoVR rung seals its own limits.
    expect(immersiveCapabilities({ query: { viewport: '1832x1920' } })).toMatchObject({
      maxWidth: 0,
      maxHeight: 0,
    });
    expect(immersiveCapabilities({ query: {} }, { maxWidth: 8192, maxHeight: 4096 })).toMatchObject(
      {
        maxWidth: 8192,
        maxHeight: 4096,
      }
    );

    const plans = [];
    const fetchImpl = vi.fn(async (url, init) => {
      const path = new URL(String(url)).pathname;
      if (path.endsWith('/playback-plans')) {
        plans.push(JSON.parse(init.body));
        return json({ sessionId: 'session-1' });
      }
      return new Response('#EXTM3U\n', {
        headers: { 'content-type': 'application/vnd.apple.mpegurl' },
      });
    });
    const req = {
      method: 'GET',
      query: { maxFrameRate: '120', maxH264Level: '62', maxHevcLevel: '62' },
      headers: {},
      deovrUser: { userId: 'u', coreHeaders: owner },
    };
    await gatewayWith(fetchImpl).streamScene(req, mockResponse(), 'scene-1', {
      renditionId: 'rendition-8k',
      maxWidth: 8192,
      maxHeight: 4096,
      maxFrameRate: 60,
      maxH264Level: 52,
      maxHevcLevel: 61,
    });
    expect(plans[0]).toMatchObject({
      renditionId: 'rendition-8k',
      capabilities: {
        maxWidth: 8192,
        maxHeight: 4096,
        maxFrameRate: 60,
        maxH264Level: 52,
        maxHevcLevel: 61,
      },
    });

    // A fisheye rung names its projection and asks for immersive playback as a spatial VR player.
    await gatewayWith(fetchImpl).streamScene(req, mockResponse(), 'scene-1', {
      renditionId: 'rendition-8k',
      maxWidth: 8192,
      maxHeight: 4096,
      projection: 'fisheye_200',
      xrMode: 'immersive',
      devicePresentationClass: 'spatial_vr',
    });
    expect(plans[1]).toMatchObject({
      xrMode: 'immersive',
      capabilities: { devicePresentationClass: 'spatial_vr' },
    });
    expect(plans[1].capabilities.projections).toContain('fisheye_200');
    expect(plans[0]).not.toHaveProperty('xrMode');
  });

  it('streams the original file with byte ranges as the credential owner', async () => {
    const seen = [];
    const fetchImpl = vi.fn(async (url, init) => {
      seen.push({ path: new URL(String(url)).pathname, init });
      return new Response('2345', {
        status: 206,
        headers: {
          'content-type': 'video/mp4',
          'content-range': 'bytes 2-5/10',
          'accept-ranges': 'bytes',
          'content-length': '4',
        },
      });
    });
    const chunks = [];
    const headers = {};
    const res = new Writable({
      write(chunk, _encoding, callback) {
        chunks.push(chunk);
        callback();
      },
    });
    res.statusCode = 200;
    res.status = (code) => {
      res.statusCode = code;
      return res;
    };
    res.setHeader = (name, value) => {
      headers[name] = value;
    };
    const req = {
      method: 'GET',
      query: {},
      headers: { range: 'bytes=2-5' },
      deovrUser: { userId: 'u', coreHeaders: owner },
    };
    await gatewayWith(fetchImpl).streamOriginal(req, res, 'scene-1', 'rendition-8k');
    expect(seen[0].path).toBe('/api/v1/scenes/scene-1/renditions/rendition-8k/media');
    expect(seen[0].init.headers).toMatchObject({ ...owner, range: 'bytes=2-5' });
    expect(res.statusCode).toBe(206);
    expect(headers['content-range']).toBe('bytes 2-5/10');
    expect(Buffer.concat(chunks).toString()).toBe('2345');
  });

  it('reads the owner’s own user data with the player credential', async () => {
    const fetchImpl = vi.fn(async (url, init) => {
      expect(new URL(String(url)).pathname).toBe('/api/v1/favorites');
      expect(init.headers).toMatchObject(owner);
      return json({ items: [], nextCursor: null });
    });
    const gateway = gatewayWith(fetchImpl);
    await expect(
      gateway.fetchOwnerJson(
        { deovrUser: { userId: 'u', coreHeaders: owner } },
        '/api/v1/favorites'
      )
    ).resolves.toEqual({ items: [], nextCursor: null });
    await expect(
      gateway.fetchOwnerJson({ deovrUser: { userId: 'session' } }, '/api/v1/favorites')
    ).resolves.toBeNull();
  });

  it('plans a script session like its video and a one-eye picture on request', async () => {
    const plans = [];
    const fetchImpl = vi.fn(async (url, init) => {
      const path = new URL(String(url)).pathname;
      if (path.endsWith('/playback-plans')) {
        plans.push(JSON.parse(init.body));
        return json({ sessionId: 'session-1' });
      }
      if (path === '/api/v1/playback-sessions/session-1') {
        return json({
          status: 'ready',
          timedActions: [
            {
              axis: 'stroke',
              url: '/api/v1/playback-sessions/session-1/resources/script-1',
            },
          ],
        });
      }
      return new Response(null, { status: 200 });
    });
    const req = {
      method: 'GET',
      query: {},
      headers: {},
      deovrUser: { userId: 'u', coreHeaders: owner },
    };
    const gateway = gatewayWith(fetchImpl);
    await gateway.streamTimedAction(req, mockResponse(), 'scene-1', 'stroke', {
      projection: 'fisheye_200',
      xrMode: 'immersive',
      devicePresentationClass: 'spatial_vr',
    });
    expect(plans[0]).toMatchObject({
      xrMode: 'immersive',
      capabilities: { devicePresentationClass: 'spatial_vr' },
    });
    expect(plans[0].capabilities.projections).toContain('fisheye_200');
    await gateway.streamScene(req, mockResponse(), 'scene-1', {
      projection: 'rectilinear',
      vrViewModes: ['derived_2d'],
      flatEyeMode: 'left',
      videoCodecs: ['h264', 'hevc'],
    });
    expect(plans[1]).toMatchObject({
      flatEyeMode: 'left',
      capabilities: { vrViewModes: ['derived_2d'], videoCodecs: ['h264', 'hevc'] },
    });
    expect(plans[1]).not.toHaveProperty('xrMode');
  });
});

// The timed-action track the script routes read is built from Core's
// published schema (PlaybackTimedActionResource in the SDK generated from openapi.yaml), never a
// hand-written object, so renaming a field in Core fails here instead of every script 404ing.
describe('timed-action track contract with Core', () => {
  const generatedTypes = path.resolve(
    path.dirname(fileURLToPath(import.meta.url)),
    '../../../platform/velvet/generated/types.gen.ts'
  );

  // A sample of a generated object type: every required field, strings set to `text`.
  const sampleOf = (typeName, text, overrides = {}) => {
    const source = fs.readFileSync(generatedTypes, 'utf8');
    const body = source.match(new RegExp(`export type ${typeName} = \\{([\\s\\S]*?)\\n\\};`));
    expect(body, `${typeName} in the generated SDK`).toBeTruthy();
    const sample = {};
    // Top-level fields only: `  name: type;` or a union over several lines.
    for (const [, name, optional, type] of body[1].matchAll(/^ {2}(\w+)(\?)?:\s*([^;]*)/gm)) {
      if (optional) continue;
      if (/^\s*$|^\s*\|/.test(type) || type.includes("'")) {
        const literal = body[1].slice(body[1].indexOf(`  ${name}:`)).match(/'([^']+)'/);
        sample[name] = literal[1];
      } else if (type.trim() === 'number') {
        sample[name] = 1;
      } else {
        sample[name] = text;
      }
    }
    return { ...sample, ...overrides };
  };

  it('finds the script resource in the track Core sends, for DeoVR and the Hub', async () => {
    const resourcePath = '/api/v1/playback-sessions/session-1/resources/script-1';
    // Every string field carries the resource path, so whichever field names it is the one read.
    const track = sampleOf('PlaybackTimedActionResource', resourcePath, { axis: 'stroke' });
    expect(Object.keys(track)).toContain('axis');
    const fetched = [];
    const fetchImpl = vi.fn(async (url) => {
      const pathname = new URL(String(url)).pathname;
      fetched.push(pathname);
      if (pathname.endsWith('/playback-plans')) return json({ sessionId: 'session-1' });
      if (pathname === '/api/v1/playback-sessions/session-1') {
        return json({ status: 'ready', timedActions: [track] });
      }
      return new Response(null, { status: 200 });
    });
    const res = mockResponse();
    // The DeoVR script route calls this.
    await gatewayWith(fetchImpl).streamTimedAction(
      { method: 'GET', query: {}, headers: {}, deovrUser: { userId: 'u', coreHeaders: owner } },
      res,
      'scene-1',
      'stroke'
    );
    expect(res.status).not.toHaveBeenCalledWith(404);
    expect(fetched).toContain(resourcePath);
  });

  it('serves the type-checked track Core sends (core-timed-action-track.fixture.ts)', async () => {
    // `satisfies PlaybackTimedActionResource` there: a renamed field fails the type check.
    const track = coreTimedActionTrack;
    const fetchImpl = vi.fn(async (url) => {
      const pathname = new URL(String(url)).pathname;
      if (pathname.endsWith('/playback-plans')) return json({ sessionId: 'session-1' });
      if (pathname === '/api/v1/playback-sessions/session-1') {
        return json({ status: 'ready', timedActions: [track] });
      }
      return new Response(null, { status: 200 });
    });
    const res = mockResponse();
    await gatewayWith(fetchImpl).streamTimedAction(
      { method: 'GET', query: {}, headers: {}, deovrUser: { userId: 'u', coreHeaders: owner } },
      res,
      'scene-1',
      'stroke'
    );
    expect(res.status).not.toHaveBeenCalledWith(404);
  });
});
