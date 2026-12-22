// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';
import express from 'express';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { createNativeApiProxy, isCanonicalApiPath } from '../native-api-proxy.js';
import { createApiRateLimiter } from '../api-admission.js';

const servers = [];
const listen = async (handler) => {
  const server = http.createServer(handler);
  servers.push(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return `http://127.0.0.1:${server.address().port}`;
};
afterEach(async () => {
  await Promise.all(
    servers.splice(0).map(
      (server) =>
        new Promise((resolve) => {
          server.closeAllConnections();
          server.close(resolve);
        })
    )
  );
});

describe('native API on the Velvet origin', () => {
  it('only relays the instance proof for opted-in probes and strips credentials', async () => {
    const calls = [];
    const origin = await listen((req, res) => {
      calls.push(req);
      res.setHeader('Velvet-LAN-Instance', 'ABCDEFGHIJKLMNOPQRSTUVWXYZ');
      res.end('ok');
    });
    const app = express();
    app.use(createNativeApiProxy({ origin, mediaLan: true }));
    app.get('/healthz', (_, res) => res.send('READY'));
    const address = await listen(app);
    const health = await fetch(address + '/healthz');
    expect(await health.text()).toBe('READY');
    expect(calls).toHaveLength(0);
    const proof = await fetch(address + '/healthz', {
      headers: { 'Velvet-LAN-Probe': '1', Authorization: 'Bearer fixture', Cookie: 'fixture=1' },
    });
    expect(proof.headers.get('Velvet-LAN-Instance')).toBe('ABCDEFGHIJKLMNOPQRSTUVWXYZ');
    expect(calls).toHaveLength(1);
    expect(calls[0].url).toBe('/healthz');
    expect(calls[0].headers.authorization).toBeUndefined();
    expect(calls[0].headers.cookie).toBeUndefined();
  });
  it('rejects malformed capability paths before Web logging or login, even with a version header', async () => {
    let fellThrough = false;
    const app = express();
    app.use(createNativeApiProxy({ origin: 'http://127.0.0.1:1' }));
    app.use((_req, res) => {
      fellThrough = true;
      res.status(401).end();
    });
    const origin = await listen(app);
    for (const headers of [{}, { 'Velvet-API-Version': 'v1' }]) {
      const result = await fetch(`${origin}/api/v1/playback-grants/secret/video.json?extra=1`, {
        headers,
      });
      expect(result.status).toBe(404);
      expect(await result.text()).not.toContain('secret');
    }
    expect(fellThrough).toBe(false);
  });
  it.each(['playback-grants', 'protocol-resources'])(
    'streams only exact %s GET/HEAD routes without cookies or account credentials',
    async (kind) => {
      const observed = [];
      const upstream = await listen((req, res) => {
        observed.push({ url: req.url, method: req.method, headers: req.headers });
        res.writeHead(206, {
          'Content-Range': 'bytes 2-5/10',
          'Cache-Control': 'private, no-store',
        });
        res.end(req.method === 'HEAD' ? undefined : '2345');
      });
      const app = express();
      app.use(createNativeApiProxy({ origin: upstream }));
      app.use((_req, res) => res.status(401).end('web login'));
      const origin = await listen(app);
      const token = 'A'.repeat(43);
      const resource = `${origin}/api/v1/${kind}/${token}${kind === 'playback-grants' ? '/media.mp4' : ''}`;
      for (const method of ['GET', 'HEAD']) {
        const response = await fetch(resource, {
          method,
          headers: {
            Range: 'bytes=2-5',
            Cookie: 'private=session',
            Authorization: 'Bearer private-account',
          },
        });
        expect(response.status).toBe(206);
        expect(response.headers.get('content-range')).toBe('bytes 2-5/10');
        expect(await response.text()).toBe(method === 'HEAD' ? '' : '2345');
      }
      expect(observed).toHaveLength(2);
      for (const request of observed) {
        expect(request.headers.range).toBe('bytes=2-5');
        expect(request.headers.cookie).toBeUndefined();
        expect(request.headers.authorization).toBeUndefined();
      }
      for (const path of [
        `/api/v1/protocol-resources/${token}/extra`,
        `/api/v1/playback-grants/${token}/../libraries`,
        `/api/v1/playback-grants/${token}/secrets`,
        `/api/v1/playback-grants/short/media.mp4`,
      ]) {
        expect((await fetch(`${origin}${path}`)).status).not.toBe(206);
      }
      expect((await fetch(resource, { method: 'POST' })).status).not.toBe(206);
      expect(observed).toHaveLength(2);
    }
  );
  it('streams device-link GET/HEAD without credentials and refuses other link requests', async () => {
    const observed = [];
    const upstream = await listen((req, res) => {
      observed.push({ url: req.url, method: req.method, headers: req.headers });
      res.writeHead(200, { 'Content-Type': 'text/csv', 'Cache-Control': 'public, max-age=60' });
      res.end(req.method === 'HEAD' ? undefined : 'at,pos');
    });
    const admitted = [];
    let fellThrough = false;
    const app = express();
    app.use(
      createNativeApiProxy({
        origin: upstream,
        admission: (req, _res, next) => {
          admitted.push(req.originalUrl);
          next();
        },
      })
    );
    app.use((_req, res) => {
      fellThrough = true;
      res.status(401).end('web login');
    });
    const origin = await listen(app);
    const token = 'B'.repeat(43);
    for (const [method, file] of [
      ['GET', 'script.csv'],
      ['HEAD', 'script.funscript'],
    ]) {
      const response = await fetch(`${origin}/api/v1/timed-action-links/${token}/${file}`, {
        method,
        headers: { Cookie: 'private=session', Authorization: 'Bearer private-account' },
      });
      expect(response.status).toBe(200);
      expect(response.headers.get('cache-control')).toBe('private, no-store');
      expect(await response.text()).toBe(method === 'HEAD' ? '' : 'at,pos');
    }
    expect(observed.map((request) => request.method)).toEqual(['GET', 'HEAD']);
    for (const request of observed) {
      expect(request.headers.cookie).toBeUndefined();
      expect(request.headers.authorization).toBeUndefined();
    }
    expect(admitted).toEqual([]);
    for (const [method, path] of [
      ['POST', `/api/v1/timed-action-links/${token}/script.csv`],
      ['GET', `/api/v1/timed-action-links/${token}/script.csv?x=1`],
      ['GET', `/api/v1/timed-action-links/${token}/other.txt`],
      ['GET', `/api/v1/timed-action-links/short/script.csv`],
    ]) {
      const response = await fetch(`${origin}${path}`, {
        method,
        headers: { 'Velvet-API-Version': 'v1' },
      });
      expect(response.status).toBe(404);
      expect(response.headers.get('cache-control')).toBe('private, no-store');
      expect(await response.text()).not.toContain(token);
    }
    expect(observed).toHaveLength(2);
    expect(fellThrough).toBe(false);
  });
  it('streams device download files without credentials and refuses other paths', async () => {
    const observed = [];
    const upstream = await listen((req, res) => {
      observed.push({ url: req.url, method: req.method, headers: req.headers });
      res.writeHead(206, { 'Content-Type': 'video/iso.segment', 'Content-Range': 'bytes 0-1/4' });
      res.end(req.method === 'HEAD' ? undefined : 'ab');
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    app.use((_req, res) => res.status(401).end('web login'));
    const origin = await listen(app);
    const token = 'C'.repeat(43);
    const segment = 'a'.repeat(32);
    for (const [method, file] of [
      ['GET', segment],
      ['HEAD', 'master.m3u8'],
    ]) {
      const response = await fetch(`${origin}/api/v1/device-download-files/${token}/${file}`, {
        method,
        headers: { Range: 'bytes=0-1', Authorization: 'Bearer private-account' },
      });
      expect(response.status).toBe(206);
      expect(response.headers.get('cache-control')).toBe('private, no-store');
    }
    expect(observed.map((request) => request.headers.range)).toEqual(['bytes=0-1', 'bytes=0-1']);
    for (const request of observed) expect(request.headers.authorization).toBeUndefined();
    for (const [method, path] of [
      ['POST', `/api/v1/device-download-files/${token}/master.m3u8`],
      ['GET', `/api/v1/device-download-files/${token}/${segment.toUpperCase()}`],
      ['GET', `/api/v1/device-download-files/short/master.m3u8`],
    ]) {
      const response = await fetch(`${origin}${path}`, { method });
      expect(response.status).toBe(404);
      expect(await response.text()).not.toContain(token);
    }
    expect(observed).toHaveLength(2);
  });
  it('strips Connection-nominated headers in both directions', async () => {
    const upstream = await listen((req, res) => {
      res.writeHead(200, {
        'Content-Type': 'application/json',
        Connection: 'x-response-hop',
        'X-Response-Hop': 'private',
      });
      res.end(JSON.stringify({ privateHop: req.headers['x-private-hop'] ?? null }));
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    const origin = await listen(app);
    await new Promise((resolve, reject) => {
      const request = http.get(
        `${origin}/api/v1/libraries`,
        {
          headers: {
            'Velvet-API-Version': 'v1',
            Connection: 'x-private-hop',
            'X-Private-Hop': 'private',
          },
        },
        async (response) => {
          try {
            expect(response.headers['x-response-hop']).toBeUndefined();
            const chunks = [];
            for await (const chunk of response) chunks.push(chunk);
            expect(JSON.parse(Buffer.concat(chunks).toString())).toEqual({ privateHop: null });
            resolve();
          } catch (error) {
            reject(error);
          }
        }
      );
      request.on('error', reject);
    });
  });

  it('returns a safe API error if Server refuses the connection', async () => {
    const upstream = await listen((_req, res) => res.end());
    await new Promise((resolve) => servers.at(-1).close(resolve));
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    const origin = await listen(app);
    const response = await fetch(`${origin}/api/v1/libraries`, {
      headers: { 'Velvet-API-Version': 'v1' },
    });
    expect(response.status).toBe(502);
    expect(await response.json()).toEqual({
      error: {
        code: 'velvet_server_unavailable',
        message: 'Velvet Server could not be reached.',
        requestId: expect.stringMatching(/^[0-9a-f]{16}$/),
      },
    });
  });

  it('does not follow Server redirects or leak caller credentials to another origin', async () => {
    const upstream = await listen((_req, res) => {
      res.writeHead(307, { Location: 'https://other.example.test/redirect' });
      res.end();
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    const origin = await listen(app);
    const response = await fetch(`${origin}/api/v1/libraries`, {
      redirect: 'manual',
      headers: { 'Velvet-API-Version': 'v1', Authorization: 'Bearer native-fixture' },
    });
    expect(response.status).toBe(307);
    expect(response.headers.get('location')).toBe('https://other.example.test/redirect');
  });

  it('rejects paths escaping the versioned API boundary', async () => {
    let reachedServer = false;
    const upstream = await listen((_req, res) => {
      reachedServer = true;
      res.end();
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    const origin = await listen(app);
    const status = await new Promise((resolve, reject) => {
      const request = http.request(
        origin,
        { path: '/api/v1/../../readyz', headers: { 'Velvet-API-Version': 'v1' } },
        (response) => {
          response.resume();
          resolve(response.statusCode);
        }
      );
      request.on('error', reject);
      request.end();
    });
    expect(status).toBe(400);
    expect(reachedServer).toBe(false);
  });

  it('cancels the Server stream when the native client disconnects', async () => {
    let upstreamClosed;
    const closed = new Promise((resolve) => {
      upstreamClosed = resolve;
    });
    const upstream = await listen((_req, res) => {
      res.on('close', upstreamClosed);
      res.writeHead(200, { 'Content-Type': 'application/octet-stream' });
      res.write('first chunk');
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    const origin = await listen(app);
    await new Promise((resolve, reject) => {
      const request = http.get(
        `${origin}/api/v1/stream`,
        { headers: { 'Velvet-API-Version': 'v1' } },
        (response) => {
          response.once('data', () => {
            response.destroy();
            resolve();
          });
        }
      );
      request.on('error', reject);
    });
    await closed;
  });

  it.each([
    ['/api/v1/libraries', undefined],
    ['/api/v1/libraries', 'v2'],
    ['/api/v1/libraries', 'v1, v2'],
    ['/api/v10/libraries', 'v1'],
    ['/auth/login', 'v1'],
    ['/admin', 'v1'],
  ])('leaves %s with version %s on the existing Web path', async (path, version) => {
    const upstream = await listen((_req, res) => res.end('unexpected native routing'));
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    app.use((_req, res) => res.status(401).json({ webLogin: true }));
    const origin = await listen(app);
    const response = await fetch(`${origin}${path}`, {
      headers: version ? { 'Velvet-API-Version': version } : {},
    });
    expect(response.status).toBe(401);
    expect(await response.json()).toEqual({ webLogin: true });
  });

  it('preserves anonymous discovery and Server authentication errors without borrowing credentials', async () => {
    const upstream = await listen((req, res) => {
      expect(req.headers.authorization).toBeUndefined();
      expect(req.headers.cookie).toBeUndefined();
      res.writeHead(401, {
        'Content-Type': 'application/json',
        'WWW-Authenticate': 'Bearer',
        'Velvet-API-Version': 'v1',
        'Set-Cookie': 'unexpected=secret',
      });
      res.end(JSON.stringify({ error: { code: 'unauthorized' } }));
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    const origin = await listen(app);
    const response = await fetch(`${origin}/api/v1/auth/session`, {
      headers: { 'Velvet-API-Version': 'v1', Cookie: 'velvet.session=admin' },
    });
    expect(response.status).toBe(401);
    expect(response.headers.get('www-authenticate')).toBe('Bearer');
    expect(response.headers.get('velvet-api-version')).toBe('v1');
    expect(response.headers.get('set-cookie')).toBeNull();
    expect(await response.json()).toEqual({ error: { code: 'unauthorized' } });
  });

  it('streams request bytes unchanged and preserves partial-content and HEAD responses', async () => {
    const upstream = await listen(async (req, res) => {
      const chunks = [];
      for await (const chunk of req) chunks.push(chunk);
      expect(req.headers['x-forwarded-user']).toBeUndefined();
      expect(req.headers.forwarded).toBeUndefined();
      // Only the gateway names an acting account; a client's is never passed on.
      expect(req.headers['velvet-acting-account']).toBeUndefined();
      expect(req.headers['velvet-device-class']).toBe('ios');
      expect(req.headers.range).toBe('bytes=0-3');
      res.writeHead(206, {
        'Content-Type': 'application/octet-stream',
        'Content-Range': 'bytes 0-3/10',
        'Content-Length': '4',
      });
      res.end(req.method === 'HEAD' ? undefined : Buffer.concat(chunks));
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    app.use(express.json());
    const origin = await listen(app);
    for (const method of ['POST', 'HEAD']) {
      const response = await fetch(`${origin}/api/v1/native-fixture`, {
        method,
        headers: {
          'Velvet-API-Version': 'v1',
          'Velvet-Device-Class': 'ios',
          Range: 'bytes=0-3',
          'Content-Type': 'application/octet-stream',
          'X-Forwarded-User': 'admin',
          Forwarded: 'for=spoofed',
          'Velvet-Acting-Account': 'a'.repeat(64),
        },
        ...(method === 'POST' ? { body: new Uint8Array([0, 1, 254, 255]) } : {}),
      });
      expect(response.status).toBe(206);
      expect(response.headers.get('content-range')).toBe('bytes 0-3/10');
      expect(Array.from(new Uint8Array(await response.arrayBuffer()))).toEqual(
        method === 'POST' ? [0, 1, 254, 255] : []
      );
    }
  });

  it('returns a safe timeout without a Web login redirect', async () => {
    const upstream = await listen(() => {});
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream, timeoutMs: 20 }));
    const origin = await listen(app);
    const response = await fetch(`${origin}/api/v1/libraries`, {
      headers: { 'Velvet-API-Version': 'v1' },
    });
    expect(response.status).toBe(504);
    expect(response.headers.get('location')).toBeNull();
    expect(await response.json()).toEqual({
      error: {
        code: 'velvet_server_unavailable',
        message: 'Velvet Server did not respond in time.',
        requestId: expect.stringMatching(/^[0-9a-f]{16}$/),
      },
    });
  });

  it('names the host the app reached on problem report sends, never one the app wrote', async () => {
    const upstream = await listen((req, res) => {
      res.setHeader('Content-Type', 'application/json');
      res.end(JSON.stringify({ publicHost: req.headers['velvet-public-host'] ?? null }));
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    const origin = await listen(app);
    const send = async (path) =>
      (
        await fetch(`${origin}${path}`, {
          headers: { 'Velvet-API-Version': 'v1', 'Velvet-Public-Host': 'forged.example' },
        })
      ).json();
    expect(await send('/api/v1/problem-reports/status')).toEqual({ publicHost: '127.0.0.1' });
    expect(await send('/api/v1/system/descriptor')).toEqual({ publicHost: null });
  });

  it('forwards versioned discovery and caller authorization without browser cookies', async () => {
    const upstream = await listen((req, res) => {
      res.setHeader('Content-Type', 'application/json');
      res.end(
        JSON.stringify({
          url: req.url,
          authorization: req.headers.authorization ?? null,
          cookie: req.headers.cookie ?? null,
          version: req.headers['velvet-api-version'],
        })
      );
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream }));
    app.use((_req, res) => res.status(401).json({ webLogin: true }));
    const origin = await listen(app);
    const response = await fetch(`${origin}/api/v1/system/descriptor?device=ios`, {
      headers: {
        'Velvet-API-Version': 'v1',
        Authorization: 'Bearer native-fixture',
        Cookie: 'velvet.session=browser-fixture',
      },
    });
    expect(response.status).toBe(200);
    expect(await response.json()).toEqual({
      url: '/api/v1/system/descriptor?device=ios',
      authorization: 'Bearer native-fixture',
      cookie: null,
      version: 'v1',
    });
  });
  it('applies API admission to versioned passthrough but not to playback capability links', async () => {
    const upstream = await listen((_req, res) => res.end('{}'));
    const admitted = [];
    const app = express();
    app.use(
      createNativeApiProxy({
        origin: upstream,
        admission: (req, res, next) => {
          admitted.push(req.originalUrl);
          if (req.originalUrl.includes('limited')) {
            return res.status(429).json({ error: 'Too many requests, please try again later' });
          }
          return next();
        },
      })
    );
    const origin = await listen(app);

    const ok = await fetch(`${origin}/api/v1/libraries`, {
      headers: { 'Velvet-API-Version': 'v1' },
    });
    const limited = await fetch(`${origin}/api/v1/limited`, {
      headers: { 'Velvet-API-Version': 'v1' },
    });
    const grant = await fetch(`${origin}/api/v1/playback-grants/${'A'.repeat(43)}/video.json`);

    expect(ok.status).toBe(200);
    expect(limited.status).toBe(429);
    expect(grant.status).toBe(200);
    expect(admitted).toEqual(['/api/v1/libraries', '/api/v1/limited']);
  });

  it('gives a native request refused by API admission a request ID', async () => {
    const upstream = await listen((_req, res) => res.end('{}'));
    const app = express();
    app.use(
      createNativeApiProxy({ origin: upstream, admission: createApiRateLimiter({ browseMax: 1 }) })
    );
    const origin = await listen(app);
    const ask = () =>
      fetch(`${origin}/api/v1/libraries/library-1/scenes`, {
        headers: { 'Velvet-API-Version': 'v1', authorization: 'Bearer native' },
      });
    expect((await ask()).status).toBe(200);
    const refused = await ask();
    expect(refused.status).toBe(429);
    const body = await refused.json();
    expect(body.error).toMatchObject({ code: 'rate_limited' });
    expect(body.error.requestId).toMatch(/^[0-9a-f]{16}$/);
    // A refused spelling of a capability link (its token in the path) never reaches request logging.
    const nearMiss = await fetch(`${origin}/api/v1/%70layback-grants/${'A'.repeat(43)}/media.mp4`, {
      headers: { 'Velvet-API-Version': 'v1' },
    });
    expect(nearMiss.status).toBe(400);
    expect((await nearMiss.json()).error.requestId).toBe('');
  });

  it('refuses a path Server would route differently before admission sees it', async () => {
    let reachedServer = 0;
    const upstream = await listen((_req, res) => {
      reachedServer += 1;
      res.end('{}');
    });
    const admitted = [];
    const app = express();
    app.use(
      createNativeApiProxy({
        origin: upstream,
        admission: (req, _res, next) => {
          admitted.push(req.originalUrl);
          next();
        },
      })
    );
    const origin = await listen(app);
    const send = (path) =>
      new Promise((resolve, reject) => {
        const request = http.request(
          origin,
          { method: 'POST', path, headers: { 'Velvet-API-Version': 'v1' } },
          (response) => {
            response.resume();
            resolve(response.statusCode);
          }
        );
        request.on('error', reject);
        request.end('{"pin":"4826"}');
      });

    // The PIN verify route spelled so that only Server's decoding finds it.
    for (const path of [
      '/api/v1/account/personalization-pin/%76erify',
      '/api/v1/account/personalization-pin/%76%65rify',
      '/api/v1/account/%70ersonalization-pin/verify',
      '/api/v1/account/personalization-pin%2Fverify',
      '/api/v1/account/personalization-pin%2fverify',
      '/api/v1/account/personalization-pin/./verify',
      '/api/v1/account//personalization-pin/verify',
      '/api/v1/account/personalization-pin/verif%7E',
      '/api/v1/account/personalization-pin/%zz',
      '/api/v1/account/personalization-pin/verify%',
      '/api/v1/account/personalization-pin%5Cverify',
    ]) {
      expect(await send(path), path).toBe(400);
    }
    expect(admitted).toEqual([]);
    expect(reachedServer).toBe(0);

    // Canonical paths, including escapes Server does not decode into another route, pass.
    expect(await send('/api/v1/account/personalization-pin/verify')).toBe(200);
    expect(await send('/api/v1/libraries/library%20one/scenes')).toBe(200);
    expect(await send('/api/v1/admin/debug/pprof/')).toBe(200);
    expect(admitted).toEqual([
      '/api/v1/account/personalization-pin/verify',
      '/api/v1/libraries/library%20one/scenes',
      '/api/v1/admin/debug/pprof/',
    ]);
  });

  it('forwards exactly the request target admission classified, and refuses a raw #', async () => {
    const forwarded = [];
    const upstream = await listen((req, res) => {
      forwarded.push(req.url);
      res.end('{}');
    });
    const admitted = [];
    const app = express();
    app.use(
      createNativeApiProxy({
        origin: upstream,
        admission: (req, _res, next) => {
          admitted.push(req.originalUrl);
          next();
        },
      })
    );
    const origin = await listen(app);
    const send = (path) =>
      new Promise((resolve, reject) => {
        const request = http.request(
          origin,
          { method: 'POST', path, headers: { 'Velvet-API-Version': 'v1' } },
          (response) => {
            response.resume();
            resolve(response.statusCode);
          }
        );
        request.on('error', reject);
        request.end('{}');
      });

    for (const path of [
      '/api/v1/account/personalization-pin/verify#x',
      '/api/v1/account/personalization-pin/verify#',
      '/api/v1/account/personalization-pin/verify?a=1#x',
      '/api/v1/account/personalization-pin#/verify',
    ]) {
      expect(await send(path), path).toBe(400);
    }
    expect(admitted).toEqual([]);
    expect(forwarded).toEqual([]);

    const odd = [
      '/api/v1/account/personalization-pin/verify',
      '/api/v1/libraries?q=a?b&c=%23',
      '/api/v1/libraries/library%20one/scenes?x="y"',
      '/api/v1/libraries/a;b/scenes?sort=title|desc',
      '/api/v1/libraries/{id}/scenes?x=^',
      '/api/v1/libraries/%C3%A9t%C3%A9',
      '/api/v1/admin/debug/pprof/',
      '/api/v1?probe',
    ];
    for (const path of odd) expect(await send(path), path).toBe(200);
    expect(admitted).toEqual(odd);
    expect(forwarded).toEqual(admitted);
  });

  it('classifies every canonical form exactly as written', () => {
    expect(isCanonicalApiPath('/api/v1/account/personalization-pin/verify?x=%76')).toBe(true);
    expect(isCanonicalApiPath('/api/v1/scenes/%41bc')).toBe(false);
    expect(isCanonicalApiPath('/api/v1/scenes/abc%2e')).toBe(false);
    expect(isCanonicalApiPath('/api/v1/scenes/%C3%A9')).toBe(true);
  });

  it('rejects request bodies over the native cap before or while streaming', async () => {
    let received = 0;
    const upstream = await listen(async (req, res) => {
      for await (const chunk of req) received += chunk.length;
      res.end('{}');
    });
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream, maxBodyBytes: 16 }));
    const origin = await listen(app);

    const declared = await fetch(`${origin}/api/v1/extensions`, {
      method: 'POST',
      headers: { 'Velvet-API-Version': 'v1', 'Content-Type': 'application/octet-stream' },
      body: new Uint8Array(64),
    });
    expect(declared.status).toBe(413);
    expect(await declared.json()).toEqual({
      error: {
        code: 'payload_too_large',
        message: 'Request body is too large.',
        requestId: expect.stringMatching(/^[0-9a-f]{16}$/),
      },
    });

    const streamed = await fetch(`${origin}/api/v1/extensions`, {
      method: 'POST',
      headers: { 'Velvet-API-Version': 'v1', 'Content-Type': 'application/octet-stream' },
      body: new ReadableStream({
        start(controller) {
          for (let index = 0; index < 8; index += 1) controller.enqueue(new Uint8Array(8));
          controller.close();
        },
      }),
      duplex: 'half',
    });
    expect(streamed.status).toBe(413);
    expect(received).toBeLessThanOrEqual(64);

    const small = await fetch(`${origin}/api/v1/extensions`, {
      method: 'POST',
      headers: { 'Velvet-API-Version': 'v1', 'Content-Type': 'application/octet-stream' },
      body: new Uint8Array(16),
    });
    expect(small.status).toBe(200);
  });

  it('invalidates the gateway catalog cache after successful catalog mutations only', async () => {
    const upstream = await listen((req, res) => {
      res.statusCode = req.url.includes('fail') ? 409 : 200;
      res.end('{}');
    });
    const invalidateCatalog = vi.fn(async () => {});
    const app = express();
    app.use(createNativeApiProxy({ origin: upstream, invalidateCatalog }));
    const origin = await listen(app);
    const call = (method, path) =>
      fetch(`${origin}${path}`, { method, headers: { 'Velvet-API-Version': 'v1' } }).then(
        (response) => response.text()
      );

    await call('GET', '/api/v1/libraries');
    await call('HEAD', '/api/v1/libraries');
    await call('PATCH', '/api/v1/scenes/fail');
    await call('POST', '/api/v1/playback-sessions/s/activity');
    expect(invalidateCatalog).not.toHaveBeenCalled();

    await call('PATCH', '/api/v1/scenes/scene-1');
    await call('DELETE', '/api/v1/library-sources/source-1');
    expect(invalidateCatalog).toHaveBeenCalledTimes(2);
  });
});
