// @vitest-environment node
import fs from 'node:fs';
import http from 'node:http';
import { once } from 'node:events';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import express from 'express';
import rateLimit from 'express-rate-limit';
import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  VIEWPORT_BEACON_MAX_BYTES,
  VIEWPORT_BEACON_PATH,
  createViewportBeaconRoute,
  mountViewportBeacon,
} from '../client-debug.js';
import { parseTrustedProxies } from '../client-address.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

const servers = [];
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

const start = async (options) => {
  const app = express();
  app.post(VIEWPORT_BEACON_PATH, ...createViewportBeaconRoute(options));
  const server = http.createServer(app);
  servers.push(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const url = `http://127.0.0.1:${server.address().port}${VIEWPORT_BEACON_PATH}`;
  return (body, type = 'application/json') =>
    fetch(url, { method: 'POST', headers: { 'Content-Type': type }, body });
};

describe('client viewport beacon', () => {
  it('logs only allowlisted numeric fields', async () => {
    const log = vi.fn();
    const send = await start({ log });

    const response = await send(
      JSON.stringify({
        source: 'spa-entry-beacon',
        path: '/deovr?token=alice:secret',
        viewport: '1280x720',
        screen: '1920x1080',
        dpr: 2,
        userAgent: 'x'.repeat(200),
      })
    );

    expect(response.status).toBe(204);
    expect(log).toHaveBeenCalledWith({
      source: 'spa-entry-beacon',
      viewportWidth: 1280,
      viewportHeight: 720,
      screenWidth: 1920,
      screenHeight: 1080,
      dpr: 2,
    });
    expect(JSON.stringify(log.mock.calls)).not.toContain('secret');
  });

  it('rejects bodies over the small size cap without logging', async () => {
    const log = vi.fn();
    const send = await start({ log });

    const response = await send(
      JSON.stringify({ viewport: '1x1', padding: 'x'.repeat(VIEWPORT_BEACON_MAX_BYTES) })
    );

    expect(response.status).toBe(413);
    expect(log).not.toHaveBeenCalled();
  });

  it('rejects non-object payloads', async () => {
    const send = await start({ log: vi.fn() });
    expect((await send('[1,2,3]')).status).toBe(400);
    expect((await send('{not json')).status).toBe(400);
  });

  it('rate limits repeated beacons from one client', async () => {
    const send = await start({
      log: vi.fn(),
      rateLimiter: rateLimit({ windowMs: 60_000, max: 2, standardHeaders: true }),
    });
    const body = JSON.stringify({ viewport: '1x1' });

    expect((await send(body)).status).toBe(204);
    expect((await send(body)).status).toBe(204);
    expect((await send(body)).status).toBe(429);
  });
});

// The gateway as server.js assembles it: `trust proxy` is one hop, and the beacon is mounted
// before the global 10 MiB JSON parser.
const startGateway = async ({ trustedProxies = '', ...options } = {}) => {
  const app = express();
  app.set('trust proxy', 1);
  mountViewportBeacon(app, { trustedProxies: parseTrustedProxies(trustedProxies), ...options });
  app.use(express.json({ limit: '10mb' }));
  app.use((_req, res) => res.sendStatus(404));
  const server = http.createServer(app);
  servers.push(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const origin = `http://127.0.0.1:${server.address().port}`;
  return (pathname, body, headers = {}) =>
    fetch(`${origin}${pathname}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json', ...headers },
      body,
    });
};

describe('viewport beacon in the gateway chain', () => {
  const beacon = JSON.stringify({ viewport: '1280x720', screen: '1920x1080', dpr: 2 });

  it('keeps one budget for an untrusted peer that rotates X-Forwarded-For', async () => {
    const log = vi.fn();
    const send = await startGateway({ log, max: 2 });

    const statuses = [];
    for (let attempt = 0; attempt < 4; attempt += 1) {
      const forwarded = { 'X-Forwarded-For': `203.0.113.${attempt + 1}` };
      statuses.push((await send(VIEWPORT_BEACON_PATH, beacon, forwarded)).status);
    }

    expect(statuses).toEqual([204, 204, 429, 429]);
    expect(log).toHaveBeenCalledTimes(2);
  });

  it('budgets each forwarded client separately behind a trusted proxy', async () => {
    const send = await startGateway({ log: vi.fn(), max: 1, trustedProxies: '127.0.0.1' });
    const statuses = [];
    for (const client of ['203.0.113.1', '203.0.113.2', '203.0.113.1']) {
      statuses.push(
        (await send(VIEWPORT_BEACON_PATH, beacon, { 'X-Forwarded-For': client })).status
      );
    }
    expect(statuses).toEqual([204, 204, 429]);
  });

  it.each([
    '/api/client-debug/viewport',
    '/api/client-debug/viewport/',
    '/API/CLIENT-DEBUG/VIEWPORT',
    '/Api/Client-Debug/Viewport/',
  ])('applies the small body cap before any other parser at %s', async (pathname) => {
    const log = vi.fn();
    const send = await startGateway({ log });
    const oversized = JSON.stringify({ viewport: '1x1', padding: 'x'.repeat(1024 * 1024) });

    expect((await send(pathname, oversized)).status).toBe(413);
    expect(log).not.toHaveBeenCalled();
  });

  it('accepts a normal beacon at a path alias', async () => {
    const log = vi.fn();
    const send = await startGateway({ log });
    expect((await send('/API/CLIENT-DEBUG/VIEWPORT/', beacon)).status).toBe(204);
    expect(log).toHaveBeenCalledTimes(1);
  });

  it('logs no free text: an unknown source falls back to the allowlisted name', async () => {
    const log = vi.fn();
    const send = await startGateway({ log });
    const forged = JSON.stringify({ source: 'spa-entry-beacon\u2028forged\u0085line', dpr: 1 });

    await send(VIEWPORT_BEACON_PATH, forged);

    expect(log).toHaveBeenCalledWith(expect.objectContaining({ source: 'browser-viewport' }));
    expect(JSON.stringify(log.mock.calls)).not.toMatch(/forged|[\u0085\u2028\u2029]/);
  });

  it('is mounted before the global JSON parser in server.js, with no exact-path exemption', () => {
    const source = fs.readFileSync(path.resolve(__dirname, '../server.js'), 'utf8');
    const mounted = source.indexOf('mountViewportBeacon(app');
    const globalParser = source.indexOf("express.json({ limit: '10mb'");

    expect(mounted).toBeGreaterThan(-1);
    expect(mounted).toBeLessThan(globalParser);
    expect(source).not.toContain('VIEWPORT_BEACON_PATH');
  });
});
