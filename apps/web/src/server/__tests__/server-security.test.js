// @vitest-environment node
import fs from 'node:fs';
import http from 'node:http';
import { once } from 'node:events';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import express from 'express';
import helmet from 'helmet';
import { describe, expect, it } from 'vitest';

import { buildClientAppContentSecurityDirectives, buildHelmetOptions } from '../server-security.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));

describe('buildHelmetOptions', () => {
  it('allows the configured OIDC authority for auth callbacks', () => {
    const options = buildHelmetOptions({
      oidcAuthority: 'https://auth.example.test',
    });

    expect(options.contentSecurityPolicy.directives.connectSrc).toContain(
      'https://auth.example.test'
    );
  });

  it('lets the sign-out form follow the redirect to the OIDC provider logout', () => {
    const options = buildHelmetOptions({
      oidcAuthority: 'https://auth.example.test/application/o/velvet/',
    });

    expect(options.contentSecurityPolicy.directives.formAction).toEqual([
      "'self'",
      'https://auth.example.test',
    ]);
    expect(buildHelmetOptions({}).contentSecurityPolicy.directives.formAction).toEqual(["'self'"]);
  });

  it('allows neither JavaScript eval nor WebAssembly compilation', () => {
    const options = buildHelmetOptions({
      oidcAuthority: '',
    });

    expect(options.contentSecurityPolicy.directives.scriptSrc).not.toContain("'wasm-unsafe-eval'");
    expect(options.contentSecurityPolicy.directives.scriptSrc).not.toContain("'unsafe-eval'");
  });

  it('sends a strict Content-Security-Policy header from the gateway', async () => {
    const app = express();
    app.use(helmet(buildHelmetOptions({ oidcAuthority: '' })));
    app.get('/', (_req, res) => res.send('ok'));
    const server = http.createServer(app);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    try {
      const response = await fetch(`http://127.0.0.1:${server.address().port}/`);
      const policy = Object.fromEntries(
        response.headers
          .get('content-security-policy')
          .split(';')
          .map((directive) => directive.trim().split(/\s+/))
          .map(([name, ...values]) => [name, values])
      );

      // On a plain HTTP page it would send the app's own scripts and styles to HTTPS: a blank page.
      expect(policy).not.toHaveProperty('upgrade-insecure-requests');
      expect(policy['script-src']).toEqual(["'self'"]);
      expect(policy['script-src']).not.toContain("'unsafe-inline'");
      expect(policy['script-src-attr']).toEqual(["'none'"]);
      expect(policy['frame-ancestors']).toEqual(["'none'"]);
      expect(policy['object-src']).toEqual(["'none'"]);
      expect(policy['base-uri']).toEqual(["'self'"]);
    } finally {
      server.close();
    }
  });

  it('asks for HTTPS on its own host name only, not on names below it', async () => {
    const app = express();
    app.use(helmet(buildHelmetOptions()));
    app.get('/', (_req, res) => res.send('ok'));
    const server = http.createServer(app);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    try {
      const response = await fetch(`http://127.0.0.1:${server.address().port}/`);
      expect(response.headers.get('strict-transport-security')).toBe('max-age=31536000');
    } finally {
      server.close();
    }
  });

  it('keeps index.html free of inline scripts', () => {
    const html = fs.readFileSync(path.resolve(__dirname, '../../../index.html'), 'utf8');
    const scripts = [...html.matchAll(/<script\b([^>]*)>([\s\S]*?)<\/script>/gi)];

    expect(scripts.length).toBeGreaterThan(0);
    for (const [, attributes, body] of scripts) {
      expect(attributes).toMatch(/\bsrc=/);
      expect(body.trim()).toBe('');
    }
  });
});

describe('buildClientAppContentSecurityDirectives', () => {
  it('adds only WebAssembly compilation to the Web policy', () => {
    const web = buildHelmetOptions({
      oidcAuthority: 'https://auth.example.test',
    }).contentSecurityPolicy.directives;
    const apps = buildClientAppContentSecurityDirectives({
      oidcAuthority: 'https://auth.example.test',
    });
    expect(apps.scriptSrc).toEqual(["'self'", "'wasm-unsafe-eval'"]);
    expect(apps.scriptSrc).not.toContain("'unsafe-eval'");
    expect({ ...apps, scriptSrc: web.scriptSrc }).toEqual(web);
  });

  it('replaces the Web header on /apps only', async () => {
    const app = express();
    app.use(helmet(buildHelmetOptions({ oidcAuthority: '' })));
    app.use(
      '/apps',
      helmet.contentSecurityPolicy({
        directives: buildClientAppContentSecurityDirectives({}),
      })
    );
    app.get('/{*splat}', (_req, res) => res.send('ok'));
    const server = http.createServer(app);
    server.listen(0, '127.0.0.1');
    await once(server, 'listening');
    try {
      const base = `http://127.0.0.1:${server.address().port}`;
      const web = (await fetch(`${base}/`)).headers.get('content-security-policy');
      const apps = (await fetch(`${base}/apps/vr-hub/`)).headers.get('content-security-policy');
      expect(web).not.toContain('wasm-unsafe-eval');
      expect(apps).toContain("script-src 'self' 'wasm-unsafe-eval'");
      expect(apps).not.toContain('upgrade-insecure-requests');
      expect(apps.match(/default-src/g)).toHaveLength(1);
      expect(apps).toContain("frame-ancestors 'none'");
    } finally {
      server.close();
    }
  });
});
