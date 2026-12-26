// @vitest-environment node
import fs from 'node:fs';
import http from 'node:http';
import { once } from 'node:events';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import express from 'express';
import { afterEach, describe, expect, it } from 'vitest';

import { mountOwnBodyParsers } from '../own-body-parsers.js';
import {
  PERFORMANCE_JOURNEY_TIMINGS_PATH,
  createJourneyTimingsBodyParser,
} from '../performance-routes.js';
import {
  PERSONALIZATION_PIN_VERIFY_PATH,
  createPersonalizationPinBodyParser,
} from '../personalization-pin-routes.js';
import { createBrowserGatewayRoutes, gatewayRouteFor } from '../velvet-gateway-routes.js';

// Journey timings (16 KiB) and personalization PIN verify (1 KiB) read their bodies with their own
// small parsers, mounted before the gateway's 10 MiB global parser for every alias Express routes
// to them (any case, trailing slash, any method). Canonical requests keep the gateway chain:
// requireAuth, admission (the PIN limiter), the route's parser, then the gateway.

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const MiB = 1024 * 1024;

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

// The gateway as server.js assembles it, with spies on the global parser, admission and gateway.
const startGateway = async () => {
  const seen = { globalParsed: [], admitted: [], forwarded: [] };
  const app = express();
  app.set('trust proxy', 1);
  mountOwnBodyParsers(app);
  const globalParser = express.json({ limit: '10mb' });
  app.use((req, res, next) => {
    // A stream still unread here is one the global parser is about to read.
    if (!req.readableEnded && Number(req.headers['content-length'] ?? 0) > 0) {
      seen.globalParsed.push(`${req.method} ${req.path}`);
    }
    globalParser(req, res, next);
  });
  app.use(
    createBrowserGatewayRoutes({
      requireAuth: (_req, _res, next) => next(),
      requireAdmin: (_req, _res, next) => next(),
      admission: (req, _res, next) => {
        seen.admitted.push(req.path);
        next();
      },
      gateway: (req, res) => {
        const entry = gatewayRouteFor(req);
        seen.forwarded.push({ path: req.path, entry: entry?.path ?? null, body: req.body });
        res.status(entry ? 200 : 405).json({ forwarded: Boolean(entry) });
      },
      bodyParsers: {
        journeyTimings: createJourneyTimingsBodyParser(),
        personalizationPin: createPersonalizationPinBodyParser(),
      },
    })
  );
  app.use((_req, res) => res.sendStatus(404));
  const server = http.createServer(app);
  servers.push(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  const origin = `http://127.0.0.1:${server.address().port}`;
  const send = (pathname, body, method = 'POST') =>
    fetch(`${origin}${pathname}`, {
      method,
      headers: { 'Content-Type': 'application/json' },
      body,
    });
  return { send, seen };
};

const aliases = [
  '/api/v1/performance/journey-timings/',
  '/API/V1/performance/journey-timings',
  '/Api/V1/Performance/Journey-Timings/',
  '/api/v1/account/personalization-pin/verify/',
  '/API/v1/account/personalization-pin/verify',
  '/Api/V1/Account/Personalization-Pin/Verify/',
];

describe('own body parsers ahead of the global parser', () => {
  it.each(aliases)('answers 413 at %s without the 10 MiB parser', async (pathname) => {
    const { send, seen } = await startGateway();
    const oversized = JSON.stringify({ samples: [], padding: 'x'.repeat(MiB) });

    const response = await send(pathname, oversized);

    expect(response.status).toBe(413);
    expect((await response.json()).error.code).toBe('payload_too_large');
    expect(seen.globalParsed).toEqual([]);
    expect(seen.admitted).toEqual([]);
    expect(seen.forwarded).toEqual([]);
  });

  it.each(['PUT', 'PATCH'])(
    'reads a %s body at a canonical path with the small parser too',
    async (method) => {
      const { send, seen } = await startGateway();
      const oversized = JSON.stringify({ padding: 'x'.repeat(MiB) });

      const response = await send(PERFORMANCE_JOURNEY_TIMINGS_PATH, oversized, method);

      expect(response.status).toBe(413);
      expect(seen.globalParsed).toEqual([]);
    }
  );

  it('forwards a canonical journey-timings upload through admission with its parsed body', async () => {
    const { send, seen } = await startGateway();
    const body = { samples: [{ journey: 'scene_open', durationMs: 12 }] };

    const response = await send(PERFORMANCE_JOURNEY_TIMINGS_PATH, JSON.stringify(body));

    expect(response.status).toBe(200);
    expect(seen.admitted).toEqual([PERFORMANCE_JOURNEY_TIMINGS_PATH]);
    expect(seen.forwarded).toEqual([
      { path: PERFORMANCE_JOURNEY_TIMINGS_PATH, entry: PERFORMANCE_JOURNEY_TIMINGS_PATH, body },
    ]);
    expect(seen.globalParsed).toEqual([]);
  });

  it('forwards a canonical PIN verify through admission (the PIN limiter) with its parsed body', async () => {
    const { send, seen } = await startGateway();
    const body = { pin: '1234' };

    const response = await send(PERSONALIZATION_PIN_VERIFY_PATH, JSON.stringify(body));

    expect(response.status).toBe(200);
    expect(seen.admitted).toEqual([PERSONALIZATION_PIN_VERIFY_PATH]);
    expect(seen.forwarded).toEqual([
      { path: PERSONALIZATION_PIN_VERIFY_PATH, entry: PERSONALIZATION_PIN_VERIFY_PATH, body },
    ]);
  });

  it.each([PERFORMANCE_JOURNEY_TIMINGS_PATH, PERSONALIZATION_PIN_VERIFY_PATH])(
    'still answers 413 for an oversized canonical body at %s',
    async (pathname) => {
      const { send, seen } = await startGateway();
      const response = await send(pathname, JSON.stringify({ padding: 'x'.repeat(MiB) }));
      expect(response.status).toBe(413);
      expect(seen.forwarded).toEqual([]);
      expect(seen.globalParsed).toEqual([]);
    }
  );

  it('leaves a small alias body to the gateway, which forwards nothing', async () => {
    const { send, seen } = await startGateway();
    const response = await send('/API/V1/performance/journey-timings/', '{"samples":[]}');
    expect(response.status).toBe(405);
    expect(seen.forwarded).toEqual([
      { path: '/API/V1/performance/journey-timings/', entry: null, body: { samples: [] } },
    ]);
  });

  it('keeps the global parser for every other path', async () => {
    const { send, seen } = await startGateway();
    await send('/api/v1/scenes/search', JSON.stringify({ q: 'room' }));
    expect(seen.globalParsed).toEqual(['POST /api/v1/scenes/search']);
  });

  it('mounts them before the global parser in server.js, with no exact-path exemption left', () => {
    const source = fs.readFileSync(path.resolve(__dirname, '../server.js'), 'utf8');
    const mounted = source.indexOf('mountOwnBodyParsers(app)');
    const globalParser = source.indexOf("express.json({ limit: '10mb'");

    expect(mounted).toBeGreaterThan(-1);
    expect(mounted).toBeLessThan(globalParser);
    expect(source).not.toContain('OWN_BODY_PARSER_PATHS');
  });
});
