// @vitest-environment node
import fs from 'node:fs';
import vm from 'node:vm';
import express from 'express';
import { describe, expect, it, vi } from 'vitest';

import {
  createDeviceIdentity,
  resolveRequestUser,
  resolveRequestUserId,
} from '../device-identity.js';
import {
  PERFORMANCE_JOURNEY_TIMINGS_MAX_BYTES,
  PERFORMANCE_JOURNEY_TIMINGS_PATH,
  createJourneyTimingsBodyParser,
} from '../performance-routes.js';
import { invalidatesCatalogReads, isCacheableCatalogRead } from '../velvet-api-cache.js';
import { createBrowserGatewayRoutes, matchGatewayRoute } from '../velvet-gateway-routes.js';
import {
  createVelvetServerGateway,
  createVelvetServerGatewayRequest,
  isVelvetAdministrator,
} from '../velvet-server-gateway.js';

const serverSource = fs.readFileSync(new URL('../server.js', import.meta.url), 'utf8');

const SUMMARY_PATH = '/api/v1/performance/journey-timings/summary';
const STARTUP_PATH = '/api/v1/performance/playback-startup';

function browserGuards() {
  const authStart = serverSource.indexOf('const requireAuth =');
  const authEnd = serverSource.indexOf('// Unified auth user accessor', authStart);
  const adminStart = serverSource.indexOf('const getAuthUserId =');
  const adminEnd = serverSource.indexOf('const browserOnlyDataTypes =', adminStart);
  return {
    requireAuth: vm.runInNewContext(`${serverSource.slice(authStart, authEnd)}\nrequireAuth`, {
      deviceIdentity: createDeviceIdentity({ authDisabled: false }),
    }),
    requireAdmin: vm.runInNewContext(`${serverSource.slice(adminStart, adminEnd)}\nrequireAdmin`, {
      AUTH_DISABLED: false,
      resolveRequestUser,
      resolveRequestUserId,
      isVelvetAdministrator,
    }),
  };
}

describe('performance routes through the Velvet Server gateway', () => {
  it('admits each performance operation only with its declared method', () => {
    for (const [method, path] of [
      ['POST', PERFORMANCE_JOURNEY_TIMINGS_PATH],
      ['GET', `${SUMMARY_PATH}?window=7d`],
      ['GET', STARTUP_PATH],
    ]) {
      const request = createVelvetServerGatewayRequest(
        { method, originalUrl: path, headers: {}, body: { samples: [] } },
        'https://server.example',
        'Bearer viewer'
      );
      expect(request.method).toBe(method);
      expect(request.url).toBe(`https://server.example${path}`);
      for (const wrongMethod of ['GET', 'POST', 'PUT', 'PATCH', 'DELETE'].filter(
        (value) => value !== method
      )) {
        expect(() =>
          createVelvetServerGatewayRequest(
            { method: wrongMethod, originalUrl: path, headers: {} },
            'https://server.example'
          )
        ).toThrow('Unsupported Velvet Server gateway request');
      }
    }
    expect(() =>
      createVelvetServerGatewayRequest(
        { method: 'GET', originalUrl: '/api/v1/performance/anything-else', headers: {} },
        'https://server.example'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('never caches performance reads or treats uploads as catalog writes', () => {
    for (const originalUrl of [`${SUMMARY_PATH}?window=24h`, STARTUP_PATH]) {
      expect(isCacheableCatalogRead({ method: 'GET', originalUrl })).toBe(false);
    }
    expect(
      invalidatesCatalogReads(
        { method: 'POST', originalUrl: PERFORMANCE_JOURNEY_TIMINGS_PATH },
        202
      )
    ).toBe(false);
  });

  it('mounts uploads in the authenticated read tier and summaries in the admin tier', () => {
    expect(matchGatewayRoute('POST', PERFORMANCE_JOURNEY_TIMINGS_PATH)).toMatchObject({
      tier: 'read',
      body: 'journeyTimings',
      noStore: true,
    });
    expect(matchGatewayRoute('GET', SUMMARY_PATH)).toMatchObject({ tier: 'admin', noStore: true });
    expect(matchGatewayRoute('GET', STARTUP_PATH)).toMatchObject({ tier: 'admin', noStore: true });
    expect(serverSource).toContain('journeyTimings: createJourneyTimingsBodyParser(),');
    // The 10 MB global parser must not consume the capped upload body first: the route's own
    // parser is mounted ahead of it (own-body-parsers.test.js covers the aliases).
    const ownParsers = serverSource.indexOf('mountOwnBodyParsers(app)');
    expect(ownParsers).toBeGreaterThan(-1);
    expect(ownParsers).toBeLessThan(serverSource.indexOf("express.json({ limit: '10mb'"));
  });

  it('enforces auth, admin tier, the 16 KiB body cap and no-store end to end', async () => {
    const upstream = vi.fn(async (request) =>
      request.method === 'POST'
        ? new Response(null, { status: 202 })
        : Response.json({ window: '24h', generatedAt: '2026-10-05T00:00:00Z', journeys: [] })
    );
    const gateway = createVelvetServerGateway({
      origin: 'http://server.invalid',
      serviceToken: 'must-not-elevate',
      fetchImpl: upstream,
    });
    const { requireAuth, requireAdmin } = browserGuards();
    const app = express();
    let session;
    app.use((req, _res, next) => {
      req.session = session;
      next();
    });
    app.use(
      createBrowserGatewayRoutes({
        requireAuth,
        requireAdmin,
        admission: (_req, _res, next) => next(),
        gateway,
        bodyParsers: { journeyTimings: createJourneyTimingsBodyParser() },
      })
    );
    const server = app.listen(0, '127.0.0.1');
    await new Promise((resolve) => server.once('listening', resolve));
    const base = `http://127.0.0.1:${server.address().port}`;
    const viewer = { user: { id: 'viewer', roles: ['user'] }, tokens: { access_token: 'v' } };
    const admin = { user: { id: 'admin', roles: ['admin'] }, tokens: { access_token: 'a' } };
    const batch = {
      samples: [{ journey: 'app_ready', platform: 'web', build: '1', durationMs: 900 }],
    };
    const post = (body) =>
      fetch(`${base}${PERFORMANCE_JOURNEY_TIMINGS_PATH}`, {
        method: 'POST',
        headers: { 'content-type': 'application/json' },
        body,
      });
    try {
      session = {};
      expect((await post(JSON.stringify(batch))).status).toBe(401);

      session = viewer;
      const accepted = await post(JSON.stringify(batch));
      expect(accepted.status).toBe(202);
      expect(accepted.headers.get('cache-control')).toBe('no-store');
      const forwarded = upstream.mock.calls.at(-1)[0];
      expect(forwarded.headers.get('authorization')).toBe('Bearer v');
      expect(await forwarded.json()).toEqual(batch);

      upstream.mockClear();
      const oversized = JSON.stringify({
        samples: [{ padding: 'x'.repeat(PERFORMANCE_JOURNEY_TIMINGS_MAX_BYTES) }],
      });
      expect((await post(oversized)).status).toBe(413);
      expect(upstream).not.toHaveBeenCalled();

      for (const path of [`${SUMMARY_PATH}?window=30d`, STARTUP_PATH]) {
        session = viewer;
        expect((await fetch(`${base}${path}`)).status).toBe(403);
        session = admin;
        const summary = await fetch(`${base}${path}`);
        expect(summary.status).toBe(200);
        expect(summary.headers.get('cache-control')).toBe('no-store');
      }
    } finally {
      await new Promise((resolve) => server.close(resolve));
    }
  });
});
