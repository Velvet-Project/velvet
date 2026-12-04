// @vitest-environment node
import { createHash } from 'node:crypto';
import http from 'node:http';
import express from 'express';
import helmet from 'helmet';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import {
  buildClientAppContentSecurityDirectives,
  buildHelmetOptions,
} from '../../server-security.js';
import { createClientPluginHost } from '../client-plugin-host.js';
import {
  createClientAppsListHandler,
  createClientAppsRouter,
  TURNED_OFF_PAGE,
} from '../client-apps-routes.js';

const sha = (text) => createHash('sha256').update(text).digest('hex');
const INDEX = '<!doctype html><title>Hub</title>';
const JS = 'export const hub = 1;';
const entryOf = (path, body, contentType) => ({
  path,
  sha256: sha(body),
  contentType,
  size: Buffer.byteLength(body),
});
const item = () => ({
  id: 'app.velvetproject.webxr-hub',
  name: 'Velvet VR Hub',
  version: '0.1.0',
  digest: 'd'.repeat(64),
  contract: 'webxr-player-v1',
  slug: 'vr-hub',
  apiVersion: 'v1',
  entry: 'index.html',
  files: [
    entryOf('index.html', INDEX, 'text/html; charset=utf-8'),
    entryOf('assets/app.js', JS, 'text/javascript; charset=utf-8'),
  ],
});

let core;
let coreState;
let coreRequests;
let server;
let base;
let clock;
let logger;

const listen = (target) =>
  new Promise((resolve) => target.listen(0, '127.0.0.1', () => resolve(target.address().port)));

async function startApp({ host, authDisabled = false } = {}) {
  const app = express();
  app.use((req, _res, next) => {
    req.session = req.headers['x-test-signed-in'] === '1' ? { user: { id: 'u1' } } : {};
    next();
  });
  app.use(helmet(buildHelmetOptions({ nodeEnv: 'production' })));
  app.use(
    '/apps',
    helmet.contentSecurityPolicy({
      directives: buildClientAppContentSecurityDirectives({ nodeEnv: 'production' }),
    }),
    createClientAppsRouter({ host, authDisabled, logger })
  );
  app.get('/api/client-apps', createClientAppsListHandler({ host, authDisabled, logger }));
  app.get('/other', (_req, res) => res.send('other'));
  server = http.createServer(app);
  base = `http://127.0.0.1:${await listen(server)}`;
}

const makeHost = () =>
  createClientPluginHost({
    baseUrl: `http://127.0.0.1:${core.address().port}`,
    token: 'catalog-token',
    contractEnabled: () => true,
    now: () => clock,
  });

const get = (path, { signedIn = true, headers = {}, method = 'GET', redirect = 'manual' } = {}) =>
  fetch(`${base}${path}`, {
    method,
    redirect,
    headers: { ...(signedIn ? { 'x-test-signed-in': '1' } : {}), ...headers },
  });

// Sends the path unchanged, which fetch would normalize.
const raw = (path) =>
  new Promise((resolve, reject) => {
    const url = new URL(base);
    http
      .request(
        { host: url.hostname, port: url.port, path, headers: { 'x-test-signed-in': '1' } },
        (res) => {
          let body = '';
          res.on('data', (chunk) => (body += chunk));
          res.on('end', () => resolve({ status: res.statusCode, body, headers: res.headers }));
        }
      )
      .on('error', reject)
      .end();
  });

beforeEach(async () => {
  clock = 1000;
  logger = { warn: vi.fn(), error: vi.fn() };
  coreRequests = [];
  coreState = { listStatus: 200, items: [item()], files: { [sha(INDEX)]: INDEX, [sha(JS)]: JS } };
  core = http.createServer((req, res) => {
    coreRequests.push(req.url);
    if (req.url === '/api/v1/client-plugins') {
      res.writeHead(coreState.listStatus, { 'Content-Type': 'application/json' });
      res.end(JSON.stringify({ items: coreState.items }));
      return;
    }
    const body = coreState.files[req.url.split('/').pop()];
    res.writeHead(body === undefined ? 404 : 200);
    res.end(body);
  });
  await listen(core);
  await startApp({ host: makeHost() });
});

afterEach(async () => {
  await Promise.all([server, core].map((s) => new Promise((resolve) => s.close(resolve))));
});

const fileRequests = () => coreRequests.filter((url) => url !== '/api/v1/client-plugins');

describe('/apps sign-in', () => {
  it('redirects a signed-out entry GET to login and answers 401 for files', async () => {
    const entry = await get('/apps/vr-hub/?scene=s1', { signedIn: false });
    expect(entry.status).toBe(302);
    expect(entry.headers.get('location')).toBe(
      '/auth/login?returnTo=%2Fapps%2Fvr-hub%2F%3Fscene%3Ds1'
    );
    const asset = await get('/apps/vr-hub/assets/app.js', { signedIn: false });
    expect(asset.status).toBe(401);
    expect(await asset.json()).toEqual({ error: 'signed_out' });
    expect(coreRequests).toEqual([]);
  });

  it('accepts requests without a session when auth is disabled', async () => {
    await new Promise((resolve) => server.close(resolve));
    await startApp({ host: makeHost(), authDisabled: true });
    expect((await get('/apps/vr-hub/', { signedIn: false })).status).toBe(200);
  });
});

describe('/apps serving', () => {
  it('redirects a missing trailing slash with 308 and keeps the query', async () => {
    const res = await get('/apps/vr-hub?scene=s1');
    expect(res.status).toBe(308);
    expect(res.headers.get('location')).toBe('/apps/vr-hub/?scene=s1');
  });

  it('serves the entry with its CSP and no Permissions-Policy', async () => {
    const res = await get('/apps/vr-hub/');
    expect(res.status).toBe(200);
    expect(await res.text()).toBe(INDEX);
    expect(res.headers.get('content-type')).toBe('text/html; charset=utf-8');
    expect(res.headers.get('etag')).toBe(`"${sha(INDEX)}"`);
    expect(res.headers.get('cache-control')).toBe('private, no-cache');
    expect(res.headers.get('content-security-policy')).toContain("'wasm-unsafe-eval'");
    expect(res.headers.get('permissions-policy')).toBeNull();
    const other = await get('/other');
    expect(other.headers.get('content-security-policy')).not.toContain('wasm-unsafe-eval');
  });

  it('serves a file by path and answers 304 for a matching ETag', async () => {
    const res = await get('/apps/vr-hub/assets/app.js');
    expect(res.status).toBe(200);
    expect(res.headers.get('content-type')).toBe('text/javascript; charset=utf-8');
    expect(await res.text()).toBe(JS);
    const cached = await get('/apps/vr-hub/assets/app.js', {
      headers: { 'If-None-Match': `"${sha(JS)}"` },
    });
    expect(cached.status).toBe(304);
    expect(await cached.text()).toBe('');
  });

  it('answers the turned-off page for an unknown slug', async () => {
    const res = await get('/apps/other/');
    expect(res.status).toBe(404);
    expect(await res.text()).toContain('turned off or not installed');
    expect(TURNED_OFF_PAGE).toContain('turned off or not installed');
  });

  it('stops serving cached bytes once the plugin leaves the listing', async () => {
    expect((await get('/apps/vr-hub/assets/app.js')).status).toBe(200);
    coreState.items = [];
    expect((await get('/apps/vr-hub/assets/app.js')).status).toBe(200);
    clock += 2001;
    const res = await get('/apps/vr-hub/assets/app.js');
    expect(res.status).toBe(404);
    expect(await res.text()).toContain('turned off or not installed');
  });

  it('answers 502 for tampered bytes and recovers when Core is fixed', async () => {
    coreState.files[sha(JS)] = 'tampered';
    expect((await get('/apps/vr-hub/assets/app.js')).status).toBe(502);
    coreState.files[sha(JS)] = JS;
    expect((await get('/apps/vr-hub/assets/app.js')).status).toBe(200);
  });

  it.each([
    '/apps/vr-hub/../x',
    '/apps/vr-hub/%2e%2e/x',
    '/apps/vr-hub/.env',
    '/apps/vr-hub/a//b',
    '/apps/vr-hub/a%2Fb',
  ])('answers 404 without asking Core for %s', async (path) => {
    const res = await raw(path);
    expect(res.status).toBe(404);
    expect(res.body).toBe('Not found');
    expect(fileRequests()).toEqual([]);
  });

  it('rejects other methods and serves HEAD without a body', async () => {
    const post = await get('/apps/vr-hub/', { method: 'POST' });
    expect(post.status).toBe(405);
    expect(post.headers.get('allow')).toBe('GET, HEAD');
    const head = await get('/apps/vr-hub/', { method: 'HEAD' });
    expect(head.status).toBe(200);
    expect(head.headers.get('content-length')).toBe(String(Buffer.byteLength(INDEX)));
    expect(await head.text()).toBe('');
  });

  it('answers 503 when Core is down without logging the token or query', async () => {
    coreState.listStatus = 500;
    const res = await get('/apps/vr-hub/?scene=secret');
    expect(res.status).toBe(503);
    expect(await res.text()).toContain('unavailable right now');
    const logged = JSON.stringify(logger.warn.mock.calls);
    expect(logged).not.toContain('catalog-token');
    expect(logged).not.toContain('scene');
  });

  it('answers the turned-off page when Core is not configured', async () => {
    await new Promise((resolve) => server.close(resolve));
    await startApp({ host: null });
    const res = await get('/apps/vr-hub/');
    expect(res.status).toBe(404);
    expect(await res.text()).toContain('turned off or not installed');
  });
});

describe('/apps extra cases', () => {
  it.each(['/apps', '/apps/'])('answers the turned-off page for %s', async (path) => {
    const res = await get(path);
    expect(res.status).toBe(404);
    expect(await res.text()).toContain('turned off or not installed');
  });

  it('redirects a signed-out entry without a trailing slash to login', async () => {
    const res = await get('/apps/vr-hub', { signedIn: false });
    expect(res.status).toBe(302);
    expect(res.headers.get('location')).toBe('/auth/login?returnTo=%2Fapps%2Fvr-hub%2F');
  });

  it.each([`W/"${sha(JS)}"`, '*'])('answers 304 for If-None-Match %s', async (value) => {
    const res = await get('/apps/vr-hub/assets/app.js', { headers: { 'If-None-Match': value } });
    expect(res.status).toBe(304);
  });

  it('answers the 503 page when a file fetch fails for a non-integrity reason', async () => {
    delete coreState.files[sha(JS)];
    const res = await get('/apps/vr-hub/assets/app.js');
    expect(res.status).toBe(503);
    expect(await res.text()).toContain('unavailable right now');
  });

  it('keeps the manifest content type verbatim', async () => {
    coreState.items[0].files[1].contentType = 'application/x-custom';
    const res = await get('/apps/vr-hub/assets/app.js');
    expect(res.headers.get('content-type')).toBe('application/x-custom');
  });

  it('with no host, redirects signed-out entry GETs and rejects POST with 405', async () => {
    await new Promise((resolve) => server.close(resolve));
    await startApp({ host: null });
    const entry = await get('/apps/vr-hub/', { signedIn: false });
    expect(entry.status).toBe(302);
    const post = await get('/apps/vr-hub/', { method: 'POST' });
    expect(post.status).toBe(405);
    expect(post.headers.get('allow')).toBe('GET, HEAD');
  });
});

describe('/api/client-apps', () => {
  it('requires a signed-in session', async () => {
    const res = await get('/api/client-apps', { signedIn: false });
    expect(res.status).toBe(401);
  });

  it('lists enabled apps without caching', async () => {
    const res = await get('/api/client-apps');
    expect(res.status).toBe(200);
    expect(res.headers.get('cache-control')).toBe('private, no-store');
    expect(await res.json()).toEqual({
      items: [
        { slug: 'vr-hub', name: 'Velvet VR Hub', contract: 'webxr-player-v1', apiVersion: 'v1' },
      ],
    });
  });

  it('lists nothing when Core is not configured', async () => {
    await new Promise((resolve) => server.close(resolve));
    await startApp({ host: null });
    expect(await (await get('/api/client-apps')).json()).toEqual({ items: [] });
  });

  it('answers 503 when Core is down', async () => {
    coreState.listStatus = 500;
    const res = await get('/api/client-apps');
    expect(res.status).toBe(503);
    expect(await res.json()).toEqual({ error: 'unavailable' });
  });
});
