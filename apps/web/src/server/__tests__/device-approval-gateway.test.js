// @vitest-environment node
import express from 'express';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { createApiRateLimiter } from '../api-admission.js';
import { createBrowserGatewayRoutes, matchGatewayRoute } from '../velvet-gateway-routes.js';
import { createVelvetServerGateway } from '../velvet-server-gateway.js';

const APPROVE_PATH = '/api/v1/account/device-pairings/quick-connect/approve';
const PAIRING_PATH = '/api/v1/account/device-pairings';

const servers = [];
afterEach(async () => {
  vi.restoreAllMocks();
  await Promise.all(servers.splice(0).map((server) => new Promise((done) => server.close(done))));
});

// The gateway as server.js mounts it, with a viewer session and a fake Velvet Server that answers
// every approval with "no device is waiting".
const startGateway = async ({ attempts = 3 } = {}) => {
  const upstream = vi.fn(async (request) =>
    request.url.endsWith('/approve')
      ? Response.json({ error: { code: 'quick_connect_code_not_found' } }, { status: 404 })
      : Response.json(
          { code: 'abcd-efgh-jkmn', expiresAt: '2026-11-28T10:15:00Z' },
          { status: 201 }
        )
  );
  const app = express();
  app.set('trust proxy', 1);
  app.use(express.json());
  app.use((req, _res, next) => {
    req.session = { user: { id: 'viewer', roles: ['user'] }, tokens: { access_token: 'v' } };
    next();
  });
  app.use(
    createBrowserGatewayRoutes({
      requireAuth: (_req, _res, next) => next(),
      requireAdmin: (_req, res) => res.sendStatus(403),
      admission: createApiRateLimiter({ browseMax: 100, deviceApprovalMax: attempts }),
      gateway: createVelvetServerGateway({ origin: 'http://server.invalid', fetchImpl: upstream }),
    })
  );
  const server = app.listen(0, '::');
  servers.push(server);
  await new Promise((resolve) => server.once('listening', resolve));
  const port = server.address().port;
  const hosts = { ipv4: `http://127.0.0.1:${port}`, ipv6: `http://[::1]:${port}` };
  const post = (path, body, from = 'ipv4') =>
    fetch(`${hosts[from]}${path}`, {
      method: 'POST',
      headers: { 'content-type': 'application/json' },
      body: JSON.stringify(body),
    });
  return { upstream, post, hosts };
};

describe('pairing players through the Web gateway', () => {
  it('forwards pairing operations with no-store and keeps administration for administrators', () => {
    for (const [method, path, tier] of [
      ['POST', PAIRING_PATH, 'read'],
      ['POST', APPROVE_PATH, 'read'],
      ['POST', '/api/v1/account/device-credentials/revoke-all', 'read'],
      ['GET', '/api/v1/admin/device-credentials', 'admin'],
      ['DELETE', '/api/v1/admin/device-credentials/0c0c0c0c-0000-4000-8000-000000000001', 'admin'],
    ]) {
      const route = matchGatewayRoute(method, path);
      expect(route, `${method} ${path}`).not.toBeNull();
      expect(route.tier).toBe(tier);
      expect(route.noStore).toBe(true);
    }
    expect(matchGatewayRoute('POST', APPROVE_PATH).admission).toBe('deviceApproval');
    expect(matchGatewayRoute('POST', PAIRING_PATH).admission).toBe('browse');
  });

  it('budgets QuickConnect approvals per client address, not pairing codes', async () => {
    const { upstream, post } = await startGateway({ attempts: 3 });
    for (let attempt = 0; attempt < 3; attempt += 1) {
      expect((await post(APPROVE_PATH, { code: '123456' })).status).toBe(404);
    }
    const limited = await post(APPROVE_PATH, { code: '654321' });
    expect(limited.status).toBe(429);
    expect(limited.headers.get('cache-control')).toBe('no-store');
    expect(Number(limited.headers.get('retry-after'))).toBeGreaterThan(0);
    expect((await limited.json()).error).toMatchObject({ code: 'quick_connect_rate_limited' });
    expect(upstream).toHaveBeenCalledTimes(3);

    // Another address keeps its own budget; making pairing codes is not charged to it.
    expect((await post(APPROVE_PATH, { code: '123456' }, 'ipv6')).status).toBe(404);
    const created = await post(PAIRING_PATH, {});
    expect(created.status).toBe(201);
    expect(created.headers.get('cache-control')).toBe('no-store');
  });
});
