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
  CSP_REPORT_MAX_BYTES,
  CSP_REPORT_PATH,
  TRUSTED_TYPES_REPORT_ONLY_POLICY,
  buildCspReportLogEntries,
  createCspReportRoute,
  mountCspReports,
  trustedTypesReportOnly,
} from '../csp-reports.js';
import { parseTrustedProxies } from '../client-address.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

// Trusted Types starts report-only: browsers that support it report DOM-XSS sinks that
// would be blocked, nothing is blocked, and browsers without it ignore the header. Enforcing is
// a separate step after a clean report period.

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

const listen = async (app) => {
  const server = http.createServer(app);
  servers.push(server);
  server.listen(0, '127.0.0.1');
  await once(server, 'listening');
  return `http://127.0.0.1:${server.address().port}`;
};

const startReports = async (options) => {
  const app = express();
  app.post(CSP_REPORT_PATH, ...createCspReportRoute(options));
  const origin = await listen(app);
  return (body, type = 'application/csp-report') =>
    fetch(`${origin}${CSP_REPORT_PATH}`, {
      method: 'POST',
      headers: { 'Content-Type': type },
      body,
    });
};

const trustedTypesViolation = {
  'csp-report': {
    'document-uri': 'https://velvet.example/scene/1?token=alice:secret#frag',
    'effective-directive': 'require-trusted-types-for',
    'blocked-uri': 'trusted-types-sink',
    'source-file': 'https://velvet.example/assets/App-BqD3OtW4.js?v=1',
    'line-number': 12,
    'column-number': 345,
    'script-sample': 'Element innerHTML|<img src=x onerror=steal()>',
    disposition: 'report',
  },
};

describe('Trusted Types report-only header', () => {
  it('asks for Trusted Types on script sinks without enforcing, reporting to the gateway', async () => {
    const app = express();
    app.use(trustedTypesReportOnly);
    app.get('/', (_req, res) => res.send('ok'));
    const origin = await listen(app);

    const response = await fetch(`${origin}/`);

    expect(response.headers.get('content-security-policy-report-only')).toBe(
      TRUSTED_TYPES_REPORT_ONLY_POLICY
    );
    expect(TRUSTED_TYPES_REPORT_ONLY_POLICY).toBe(
      `require-trusted-types-for 'script'; report-uri ${CSP_REPORT_PATH}`
    );
    // The enforcing policy is helmet's; this middleware never sets it.
    expect(response.headers.get('content-security-policy')).toBeNull();
  });
});

describe('CSP report collection', () => {
  it('logs only allowlisted fields, without query strings or the script sample', async () => {
    const log = vi.fn();
    const send = await startReports({ log });

    const response = await send(JSON.stringify(trustedTypesViolation));

    expect(response.status).toBe(204);
    expect(log).toHaveBeenCalledTimes(1);
    expect(log).toHaveBeenCalledWith({
      effectiveDirective: 'require-trusted-types-for',
      blockedUri: 'trusted-types-sink',
      documentUri: 'https://velvet.example/scene/1',
      sourceFile: 'https://velvet.example/assets/App-BqD3OtW4.js',
      lineNumber: 12,
      columnNumber: 345,
      disposition: 'report',
    });
    const logged = JSON.stringify(log.mock.calls);
    expect(logged).not.toContain('secret');
    expect(logged).not.toContain('steal');
  });

  it('accepts Reporting API batches and ignores other report types', () => {
    const entries = buildCspReportLogEntries([
      { type: 'deprecation', body: { id: 'x' } },
      {
        type: 'csp-violation',
        body: {
          documentURL: 'https://velvet.example/',
          effectiveDirective: 'require-trusted-types-for',
          blockedURL: 'trusted-types-sink',
          disposition: 'report',
        },
      },
    ]);

    expect(entries).toEqual([
      {
        effectiveDirective: 'require-trusted-types-for',
        blockedUri: 'trusted-types-sink',
        documentUri: 'https://velvet.example/',
        disposition: 'report',
      },
    ]);
  });

  it('strips control characters and bounds field length', () => {
    const [entry] = buildCspReportLogEntries({
      'csp-report': {
        'effective-directive': `require-trusted-types-for\n${'x'.repeat(500)}`,
      },
    });

    expect(entry.effectiveDirective).not.toContain('\n');
    expect(entry.effectiveDirective.length).toBeLessThanOrEqual(200);
  });

  it('rejects bodies over the size cap without logging', async () => {
    const log = vi.fn();
    const send = await startReports({ log });

    const response = await send(
      JSON.stringify({ 'csp-report': { padding: 'x'.repeat(CSP_REPORT_MAX_BYTES) } })
    );

    expect(response.status).toBe(413);
    expect(log).not.toHaveBeenCalled();
  });

  it('rejects payloads that are not reports', async () => {
    const log = vi.fn();
    const send = await startReports({ log });

    expect((await send('"just a string"')).status).toBe(400);
    expect((await send('{not json')).status).toBe(400);
    expect(log).not.toHaveBeenCalled();
  });

  it('rate limits each client', async () => {
    const log = vi.fn();
    const send = await startReports({
      log,
      rateLimiter: rateLimit({ windowMs: 60_000, max: 1, standardHeaders: true }),
    });

    expect((await send(JSON.stringify(trustedTypesViolation))).status).toBe(204);
    expect((await send(JSON.stringify(trustedTypesViolation))).status).toBe(429);
    expect(log).toHaveBeenCalledTimes(1);
  });
});

// The gateway as server.js assembles it: `trust proxy` is one hop, and the report route is
// mounted before the global 10 MiB JSON parser.
const startGateway = async ({ trustedProxies = '', ...options } = {}) => {
  const app = express();
  app.set('trust proxy', 1);
  mountCspReports(app, { trustedProxies: parseTrustedProxies(trustedProxies), ...options });
  app.use(express.json({ limit: '10mb' }));
  app.use((_req, res) => res.sendStatus(404));
  const origin = await listen(app);
  return (path, body, headers = {}) =>
    fetch(`${origin}${path}`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/csp-report', ...headers },
      body,
    });
};

describe('CSP report endpoint in the gateway chain', () => {
  it('keeps one budget for an untrusted peer that rotates X-Forwarded-For', async () => {
    const log = vi.fn();
    const send = await startGateway({ log, max: 2 });
    const report = JSON.stringify(trustedTypesViolation);

    const statuses = [];
    for (let attempt = 0; attempt < 4; attempt += 1) {
      const forwarded = { 'X-Forwarded-For': `203.0.113.${attempt + 1}` };
      statuses.push((await send(CSP_REPORT_PATH, report, forwarded)).status);
    }

    expect(statuses).toEqual([204, 204, 429, 429]);
    expect(log).toHaveBeenCalledTimes(2);
  });

  it('budgets each forwarded client separately behind a trusted proxy', async () => {
    const log = vi.fn();
    const send = await startGateway({ log, max: 1, trustedProxies: '127.0.0.1' });
    const report = JSON.stringify(trustedTypesViolation);

    const first = await send(CSP_REPORT_PATH, report, { 'X-Forwarded-For': '203.0.113.1' });
    const second = await send(CSP_REPORT_PATH, report, { 'X-Forwarded-For': '203.0.113.2' });
    const repeat = await send(CSP_REPORT_PATH, report, { 'X-Forwarded-For': '203.0.113.1' });

    expect([first.status, second.status, repeat.status]).toEqual([204, 204, 429]);
  });

  it.each(['/api/csp-report', '/api/csp-report/', '/API/CSP-REPORT', '/Api/Csp-Report/'])(
    'applies the small body cap before any other parser at %s',
    async (path) => {
      const log = vi.fn();
      const send = await startGateway({ log });
      const oversized = JSON.stringify({
        'csp-report': { 'effective-directive': 'x', padding: 'x'.repeat(1024 * 1024) },
      });

      const response = await send(path, oversized, { 'Content-Type': 'application/json' });

      expect(response.status).toBe(413);
      expect(log).not.toHaveBeenCalled();
    }
  );

  it('is mounted before the global JSON parser in server.js', () => {
    const source = fs.readFileSync(path.resolve(__dirname, '../server.js'), 'utf8');
    const mounted = source.indexOf('mountCspReports(app');
    const globalParser = source.indexOf("express.json({ limit: '10mb'");

    expect(mounted).toBeGreaterThan(-1);
    expect(globalParser).toBeGreaterThan(-1);
    expect(mounted).toBeLessThan(globalParser);
  });

  it('keeps Unicode line separators out of log fields', () => {
    const [entry] = buildCspReportLogEntries({
      'csp-report': {
        'effective-directive': 'require-trusted-types-for\u2028forged\u2029line\u0085next',
        'blocked-uri': 'trusted-types-sink\u2028forged',
      },
    });

    expect(entry.effectiveDirective).toBe('require-trusted-types-for forged line next');
    expect(entry.blockedUri).toBe('trusted-types-sink forged');
    expect(JSON.stringify(entry)).not.toMatch(/[\u0085\u2028\u2029]/);
  });
});
