// @vitest-environment node
import http from 'node:http';
import { once } from 'node:events';
import { createHash, randomUUID } from 'node:crypto';
import { constants, createGunzip, gunzipSync, gzipSync } from 'node:zlib';
import express from 'express';
import { afterEach, describe, expect, it } from 'vitest';
import { createNativeApiProxy } from '../native-api-proxy.js';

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

const LIBRARY = '/api/v1/libraries/00000000-0000-4000-8000-000000000001';
const SCENES = `${LIBRARY}/scenes?limit=60`;
const JSON_TYPE = 'application/json; charset=utf-8';
const page = JSON.stringify({
  items: Array.from({ length: 60 }, (_, index) => ({ id: randomUUID(), title: `Scene ${index}` })),
});

const gateway = async (core) => {
  const app = express();
  app.use(createNativeApiProxy({ origin: await listen(core) }));
  app.use((_req, res) => res.status(404).end());
  return listen(app);
};
// Like Core: a body over 2 KiB is chunked, a smaller one has a Content-Length.
const answer =
  (body = page, headers = {}, status = 200) =>
  (_req, res) => {
    const small = Buffer.byteLength(body) <= 2048;
    res.writeHead(status, {
      'Content-Type': JSON_TYPE,
      ...(small ? { 'Content-Length': Buffer.byteLength(body) } : {}),
      ...headers,
    });
    res.end(body);
  };
// The raw answer: fetch would decode it.
const send = (origin, path = SCENES, { method = 'GET', headers = {} } = {}) =>
  new Promise((resolve, reject) => {
    const request = http.request(
      origin + path,
      { method, headers: { 'Velvet-API-Version': 'v1', 'Accept-Encoding': 'gzip', ...headers } },
      async (response) => {
        try {
          const chunks = [];
          for await (const chunk of response) chunks.push(chunk);
          resolve({
            status: response.statusCode,
            headers: response.headers,
            body: Buffer.concat(chunks),
          });
        } catch (error) {
          reject(error);
        }
      }
    );
    request.on('error', reject);
    request.end();
  });

describe('native API compression', () => {
  it('sends a large JSON page gzipped, identical once decoded', async () => {
    const origin = await gateway(answer());
    const result = await send(origin);
    expect(result.headers['content-encoding']).toBe('gzip');
    expect(result.headers['content-type']).toBe(JSON_TYPE);
    expect(result.headers['content-length']).toBeUndefined();
    expect(result.headers.vary).toBe('Accept-Encoding');
    expect(result.body.length).toBeLessThan(page.length / 1.5);
    expect(gunzipSync(result.body).toString()).toBe(page);
  });

  it('drops the length Core declared for the uncompressed body', async () => {
    const origin = await gateway(answer(page, { 'Content-Length': page.length }));
    const result = await send(origin);
    expect(result.headers['content-encoding']).toBe('gzip');
    expect(result.headers['content-length']).toBeUndefined();
    expect(gunzipSync(result.body).toString()).toBe(page);
  });

  it.each([
    `/api/v1/libraries`,
    `${LIBRARY}/search?q=river`,
    `${LIBRARY}/recommendations?limit=100`,
    `${LIBRARY}/scenes/${randomUUID()}/recommendations?limit=12`,
    `${LIBRARY}/entity-directory/summary?kind=performer`,
    `${LIBRARY}/featured-categories`,
    `/api/v1/scenes/${randomUUID()}`,
    `/api/v1/scenes/${randomUUID()}/markers`,
    `/api/v1/entities/${randomUUID()}`,
    '/api/v1/favorites/scene',
    '/api/v1/history?limit=50',
    '/api/v1/playlists',
    '/api/v1/system/info',
  ])('compresses the catalog read %s', async (path) => {
    const origin = await gateway(answer(page, { 'Cache-Control': 'private, no-store' }));
    const result = await send(origin, path);
    expect(result.headers['content-encoding']).toBe('gzip');
    expect(result.headers['cache-control']).toBe('private, no-store');
  });

  it.each([
    ['', false],
    ['identity', false],
    ['br', false],
    ['gzip;q=0', false],
    ['gzip;q=0, *', false],
    ['gzip', true],
    ['gzip, deflate, br', true],
    ['GZIP;q=0.8', true],
  ])('follows Accept-Encoding "%s"', async (accepted, compressed) => {
    const origin = await gateway(answer());
    const result = await send(origin, SCENES, { headers: { 'Accept-Encoding': accepted } });
    expect(result.headers['content-encoding']).toBe(compressed ? 'gzip' : undefined);
    expect(result.headers.vary).toBe('Accept-Encoding');
    expect((compressed ? gunzipSync(result.body) : result.body).toString()).toBe(page);
  });

  it('leaves a small body and its length alone', async () => {
    const origin = await gateway(answer('{"items":[]}', { ETag: '"small"' }));
    const result = await send(origin);
    expect(result.headers['content-encoding']).toBeUndefined();
    expect(result.headers['content-length']).toBe('12');
    expect(result.headers.etag).toBe('"small"');
    expect(result.body.toString()).toBe('{"items":[]}');
  });

  // Tokens, pairing codes, grants and links must not share a compressed body with other input.
  it.each([
    ['POST', '/api/v1/auth/administrator'],
    ['GET', '/api/v1/auth/administrator/session'],
    ['GET', '/api/v1/account/device-credentials'],
    ['GET', '/api/v1/account/device-credentials/current'],
    ['POST', '/api/v1/device-pairing/codes'],
    ['GET', '/api/v1/admin/device-credentials'],
    ['POST', '/api/v1/playback-sessions'],
    ['GET', `/api/v1/playback-sessions/${randomUUID()}`],
    ['GET', `/api/v1/playback-grants/${'A'.repeat(43)}/video.json`],
    ['GET', `/api/v1/protocol-resources/${'A'.repeat(43)}`],
    ['GET', '/api/v1/external-playback'],
    ['GET', '/api/v1/offline-authorization'],
    ['GET', `/api/v1/device-downloads/${randomUUID()}`],
    ['GET', '/api/v1/user-data/consent'],
    ['GET', '/api/v1/extensions'],
    ['GET', `${LIBRARY}/metadata/providers`],
    ['POST', `${LIBRARY}/scenes`],
    ['GET', `/api/v1/scenes/${randomUUID()}/renditions/${randomUUID()}/original`],
    ['GET', `${LIBRARY}/a-route-added-later`],
    ['GET', '/api/v1/a-route-added-later'],
  ])('never compresses %s %s', async (method, path) => {
    const origin = await gateway(answer());
    const result = await send(origin, path, { method });
    expect(result.status).toBe(200);
    expect(result.headers['content-encoding']).toBeUndefined();
    expect(result.body.toString()).toBe(page);
  });

  it.each([
    'image/jpeg',
    'video/mp4',
    'text/vtt; charset=utf-8',
    'text/event-stream',
    'application/x-ndjson',
    'application/vnd.apple.mpegurl',
    'application/prs.funscript+json',
    'application/octet-stream',
  ])('never compresses %s', async (type) => {
    const origin = await gateway(answer(page, { 'Content-Type': type, ETag: '"bytes"' }));
    const result = await send(origin);
    expect(result.headers['content-encoding']).toBeUndefined();
    expect(result.headers.etag).toBe('"bytes"');
    expect(result.headers.vary).toBeUndefined();
    expect(result.body.toString()).toBe(page);
  });

  it('keeps exact bytes for downloads, ranges, encoded bodies and no-transform', async () => {
    const encoded = gzipSync(page);
    for (const [core, headers] of [
      [answer(page, { 'Content-Disposition': 'attachment; filename="export.json"' }), {}],
      [answer(page, { 'Cache-Control': 'private, no-transform' }), {}],
      [answer(page, { 'Content-Range': 'bytes 0-1/2' }, 206), { Range: 'bytes=0-1' }],
      [answer(page), { Range: 'bytes=0-1' }],
      [answer(page, {}, 500), {}],
    ]) {
      const result = await send(await gateway(core), SCENES, { headers });
      expect(result.headers['content-encoding']).toBeUndefined();
      const hash = (value) => createHash('sha256').update(value).digest('hex');
      expect(hash(result.body)).toBe(hash(page));
    }
    const result = await send(await gateway(answer(encoded, { 'Content-Encoding': 'gzip' })));
    expect(result.headers['content-encoding']).toBe('gzip');
    expect(result.body.equals(encoded)).toBe(true);
  });

  it('weakens the ETag, keeps other headers and revalidates to a matching 304', async () => {
    const seen = [];
    const origin = await gateway((req, res) => {
      const match = req.headers['if-none-match'];
      seen.push(match);
      const headers = {
        ETag: '"v1"',
        'Cache-Control': 'private, no-cache',
        Vary: 'Authorization',
      };
      if (match) return res.writeHead(304, headers).end();
      return answer(page, headers)(req, res);
    });
    const first = await send(origin);
    expect(first.headers).toMatchObject({
      etag: 'W/"v1"',
      'cache-control': 'private, no-cache',
      vary: 'Authorization, Accept-Encoding',
    });
    for (const etag of ['W/"v1"', '"v1"']) {
      const again = await send(origin, SCENES, { headers: { 'If-None-Match': etag } });
      expect(again.status).toBe(304);
      // The tag the client holds, or a cache could not refresh its copy.
      expect(again.headers.etag).toBe(etag);
      expect(again.headers['cache-control']).toBe('private, no-cache');
      expect(again.headers.vary).toBe('Authorization, Accept-Encoding');
      expect(again.headers['content-encoding']).toBeUndefined();
      expect(again.body).toHaveLength(0);
    }
    expect(seen).toEqual([undefined, 'W/"v1"', '"v1"']);
  });

  it('leaves the 304 of an image under a scene as Core sent it', async () => {
    const origin = await gateway((_req, res) => res.writeHead(304, { ETag: '"image"' }).end());
    const result = await send(origin, `/api/v1/scenes/${randomUUID()}/clip-thumbnails/1000`, {
      headers: { 'If-None-Match': '"image"' },
    });
    expect(result.headers.etag).toBe('"image"');
    expect(result.headers.vary).toBeUndefined();
  });

  it('keeps an already weak ETag and a Vary that covers the encoding', async () => {
    const origin = await gateway(answer(page, { ETag: 'W/"v1"', Vary: 'accept-encoding' }));
    const { headers } = await send(origin);
    expect(headers.etag).toBe('W/"v1"');
    expect(headers.vary).toBe('accept-encoding');
  });

  it('answers HEAD without a body or an encoding', async () => {
    const origin = await gateway((_req, res) => {
      res.writeHead(200, { 'Content-Type': JSON_TYPE, 'Content-Length': page.length }).end();
    });
    const result = await send(origin, SCENES, { method: 'HEAD' });
    expect(result.status).toBe(200);
    expect(result.headers['content-encoding']).toBeUndefined();
    expect(result.headers['content-length']).toBe(String(page.length));
    expect(result.headers.vary).toBe('Accept-Encoding');
    expect(result.body).toHaveLength(0);
  });

  const open = (origin) =>
    new Promise((resolve, reject) => {
      const request = http.get(
        origin + SCENES,
        { headers: { 'Velvet-API-Version': 'v1', 'Accept-Encoding': 'gzip' } },
        resolve
      );
      request.on('error', reject);
    });

  it('passes each part on while Core is still writing', async () => {
    let finish;
    const origin = await gateway((_req, res) => {
      res.writeHead(200, { 'Content-Type': JSON_TYPE });
      res.write('{"items":[1');
      finish = () => res.end(']}');
    });
    const response = await open(origin);
    const decoded = response.pipe(createGunzip({ finishFlush: constants.Z_SYNC_FLUSH }));
    const [first] = await once(decoded, 'data');
    expect(first.toString()).toBe('{"items":[1');
    finish();
    const [last] = await once(decoded, 'data');
    expect(last.toString()).toBe(']}');
  });

  it('stops reading from Core while the client does not read', async () => {
    const total = 64 * 1024 * 1024;
    let sent = 0;
    const origin = await gateway((_req, res) => {
      res.writeHead(200, { 'Content-Type': JSON_TYPE });
      const write = () => {
        while (sent < total) {
          // Random text, so that compression does not hide the volume.
          const chunk = Buffer.from(Array.from({ length: 1500 }, () => randomUUID()).join(''));
          sent += chunk.length;
          if (!res.write(chunk)) return res.once('drain', write);
        }
        return res.end();
      };
      write();
    });
    const response = await open(origin);
    response.pause();
    let before;
    do {
      before = sent;
      await new Promise((resolve) => setTimeout(resolve, 300));
    } while (sent !== before);
    expect(sent).toBeLessThan(total / 2);
    response.destroy();
  });

  it('cancels the Core request when the client disconnects midway', async () => {
    let closed;
    const upstreamClosed = new Promise((resolve) => (closed = resolve));
    const origin = await gateway((_req, res) => {
      res.once('close', () => closed(res.writableFinished));
      res.writeHead(200, { 'Content-Type': JSON_TYPE });
      res.write(page);
    });
    const response = await open(origin);
    await once(response, 'data');
    response.destroy();
    expect(await upstreamClosed).toBe(false);
  });

  it('cuts the client off, not a complete-looking body, when Core fails midway', async () => {
    const origin = await gateway((_req, res) => {
      res.writeHead(200, { 'Content-Type': JSON_TYPE });
      res.write(page, () => setTimeout(() => res.destroy(), 20));
    });
    await expect(send(origin)).rejects.toThrow();
    // The gateway still serves the next request.
    await expect(send(origin)).rejects.toThrow(/aborted|hang up|reset/i);
  });
});
