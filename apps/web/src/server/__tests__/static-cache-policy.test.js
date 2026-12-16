// @vitest-environment node
import fs from 'node:fs';
import { brotliCompressSync, gzipSync } from 'node:zlib';
import http from 'node:http';
import os from 'node:os';
import path from 'node:path';
import { once } from 'node:events';

import express from 'express';
import { afterAll, afterEach, beforeAll, describe, expect, it } from 'vitest';

import {
  createDistStaticHandler,
  entryHints,
  startGatewayTiming,
  createSpaFallbackHandler,
  staticCacheControl,
} from '../static-cache-policy.js';

const IMMUTABLE = 'public, max-age=31536000, immutable';

describe('static file cache policy', () => {
  // Vite's default output is assets/[name]-[hash].[ext] with an 8-character base64url hash.
  it.each([
    '/assets/App-BqD3OtW4.js',
    '/assets/index-Cx_9-aZk.css',
    '/assets/Settings-CaFYYwpn.js',
    '/assets/velvet-logo-D2a_c4Ef.svg',
    '/assets/haptics-worker-AbCdEf12.woff2',
  ])('caches Vite content-hashed asset %s for a year', (assetPath) => {
    expect(staticCacheControl(assetPath)).toBe(IMMUTABLE);
  });

  it('asks the browser to revalidate the SPA shell every time', () => {
    expect(staticCacheControl('/index.html')).toBe('no-cache');
  });

  it('leaves unversioned files to revalidate', () => {
    expect(staticCacheControl('/velvet-entry.js')).toBeNull();
    expect(staticCacheControl('/velvet-logo.svg')).toBeNull();
    expect(staticCacheControl('/assets/')).toBeNull();
  });
});

describe('dist static serving', () => {
  let distPath;
  const servers = [];

  beforeAll(() => {
    distPath = fs.mkdtempSync(path.join(os.tmpdir(), 'velvet-dist-'));
    fs.mkdirSync(path.join(distPath, 'assets'));
    fs.writeFileSync(path.join(distPath, 'assets', 'App-BqD3OtW4.js'), 'export {};\n');
    const asset = path.join(distPath, 'assets', 'App-BqD3OtW4.js');
    fs.writeFileSync(asset + '.br', brotliCompressSync(fs.readFileSync(asset)));
    fs.writeFileSync(asset + '.gz', gzipSync(fs.readFileSync(asset)));
    fs.writeFileSync(path.join(distPath, 'velvet-entry.js'), 'void 0;\n');
    fs.writeFileSync(path.join(distPath, 'index.html'), '<!doctype html><title>Velvet</title>\n');
  });

  afterAll(() => {
    fs.rmSync(distPath, { recursive: true, force: true });
  });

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

  it('only hints the entry script and public hashed entry assets', () => {
    const dir = path.join(distPath, 'hints');
    fs.mkdirSync(dir);
    expect(entryHints(dir)).toBeUndefined();
    fs.writeFileSync(
      path.join(dir, 'index.html'),
      '<script src="/assets/velvet-entry-Wq345678.js"></script>' +
        '<link rel="modulepreload" crossorigin href="/assets/c-Th345678.js">' +
        '<script type="module" crossorigin src="/assets/index-12_ab-CD.js"></script>' +
        '<link rel="stylesheet" crossorigin href="/assets/index-A1234567.css">' +
        '<link href="/api/v1/system/info"><script src="/assets/Admin-12345678.js"></script>'
    );
    expect(entryHints(dir).link).toEqual([
      '</assets/velvet-entry-Wq345678.js>; rel=preload; as=script',
      '</assets/c-Th345678.js>; rel=preload; as=script; crossorigin',
      '</assets/index-12_ab-CD.js>; rel=preload; as=script; crossorigin',
      '</assets/index-A1234567.css>; rel=preload; as=style; crossorigin',
    ]);
  });

  it('embeds public runtime config without allowing markup in the shell', async () => {
    const dir = fs.mkdtempSync(path.join(distPath, 'shell-'));
    fs.writeFileSync(path.join(dir, 'index.html'), '<meta name="velvet-config" content="">');
    const config = { VITE_APP_NAME: '"><script> & $& 🎬' };
    const handler = createSpaFallbackHandler(dir, config);
    const res = {
      setHeader() {},
      type() {
        return this;
      },
      send(html) {
        return html;
      },
    };
    const html = await handler({ path: '/' }, res);
    expect(html).not.toContain('<script>');
    expect(JSON.parse(decodeURIComponent(html.match(/content="([^"]+)"/)[1]))).toEqual(config);
  });

  const start = async () => {
    const app = express();
    app.use(createDistStaticHandler(distPath));
    app.use((req, res, next) => {
      if (req.path === '/renewed') req.renewalTiming = { discovery: 0, grant: 725, profile: 270 };
      startGatewayTiming(req, res);
      if (req.path === '/api/v1/system/info') {
        res.locals.upstreamMs = 1.25;
        req.renewalWaitMs = 321;
        res.locals.entrySessionMs = 322;
        return res.json({});
      }
      res.locals.entrySessionMs = 1.5;
      next();
    });
    app.get('/{*splat}', createSpaFallbackHandler(distPath));
    const server = http.createServer(app);
    servers.push(server);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    const base = `http://127.0.0.1:${server.address().port}`;
    return (requestPath, options) => fetch(`${base}${requestPath}`, options);
  };

  it.each([
    ['gzip, br', 'br'],
    ['gzip', 'gzip'],
  ])('negotiates %s for a hashed script', async (accept, encoding) => {
    const request = await start();
    const response = await request('/assets/App-BqD3OtW4.js', {
      headers: { 'Accept-Encoding': accept },
    });
    expect(response.headers.get('content-encoding')).toBe(encoding);
    expect(response.headers.get('vary')).toMatch(/accept-encoding/i);
    expect(await response.text()).toBe('export {};\n');
  });

  it('serves Vite hashed assets with the immutable policy', async () => {
    const get = await start();
    const response = await get('/assets/App-BqD3OtW4.js');
    expect(response.status).toBe(200);
    expect(response.headers.get('cache-control')).toBe(IMMUTABLE);
  });

  it('serves the SPA shell with no-cache for client routes and direct requests', async () => {
    const get = await start();
    for (const requestPath of ['/', '/scenes', '/index.html']) {
      const response = await get(requestPath);
      expect(response.status).toBe(200);
      expect(await response.text()).toContain('<title>Velvet</title>');
      expect(response.headers.get('cache-control')).toBe('no-cache');
    }
  });

  it('separates API session wait from upstream headers without leaking between requests', async () => {
    const get = await start();
    const info = await get('/api/v1/system/info');
    expect(info.headers.get('server-timing')).toContain(
      'session;dur=322, upstream;dur=1.3, oidc-wait;dur=321'
    );
    expect((await get('/')).headers.get('server-timing')).not.toContain('upstream');
  });

  it('reports slow renewal phases only on the request that renewed', async () => {
    const get = await start();
    const first = await get('/renewed');
    expect(first.headers.get('server-timing')).toContain(
      'oidc-discovery;dur=0, oidc-grant;dur=725, oidc-profile;dur=270'
    );
    expect((await get('/')).headers.get('server-timing')).not.toContain('oidc-');
  });

  it('revalidates the shared shell and reports gateway duration per request', async () => {
    const get = await start();
    const first = await get('/scenes');
    await first.text();
    expect(first.headers.get('server-timing')).toMatch(/^gateway;dur=[0-9.]+, session;dur=1\.5$/);
    const tag = first.headers.get('etag');
    expect(tag).toBeTruthy();
    const second = await get('/films', {
      headers: { 'If-None-Match': tag, 'Cache-Control': 'max-age=0' },
    });
    expect(second.status).toBe(304);
    expect(await second.text()).toBe('');
  });

  it('keeps unhashed public files on revalidation', async () => {
    const get = await start();
    const response = await get('/velvet-entry.js');
    expect(response.status).toBe(200);
    expect(response.headers.get('cache-control')).not.toContain('immutable');
  });

  it('never caches a 404 for a missing hashed asset', async () => {
    const get = await start();
    const response = await get('/assets/Missing-AAAAAAAA.js');
    expect(response.status).toBe(404);
    expect(response.headers.get('cache-control')).toBe('no-store');
  });
});
