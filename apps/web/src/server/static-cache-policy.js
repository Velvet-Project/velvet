// Cache-Control for files served from dist/, or null to keep serve-static's default
// (max-age=0 with an ETag, so the browser revalidates).

import { readFileSync } from 'node:fs';
import { readFile } from 'node:fs/promises';
import path from 'node:path';

import expressStaticGzip from 'express-static-gzip';

const IMMUTABLE = 'public, max-age=31536000, immutable';

// The SPA shell names the current hashed chunks, so it must be revalidated on every load.
const SPA_SHELL = 'no-cache';

// Vite emits build output as assets/[name]-[hash].[ext], where the hash is 8 base64url
// characters (letters, digits, `_` and `-`). Only Vite writes to dist/assets/; public/ has no
// assets/ directory, so nothing unhashed can match.
const HASHED_ASSET = /^\/assets\/[^/]+-[A-Za-z0-9_-]{8,}\.[A-Za-z0-9]+$/;

// Send only public build assets while the session check is pending. The final
// document (or login redirect) still waits for authorization. No API preloads.
export const entryHints = (distPath) => {
  let html;
  try {
    html = readFileSync(path.join(distPath, 'index.html'), 'utf8');
  } catch (error) {
    if (error.code === 'ENOENT') return undefined;
    throw error;
  }
  const link = [];
  for (const [, asset, ext] of html.matchAll(
    /(?:src|href)="(\/assets\/(?:index|velvet-entry|c)-[\w-]{8,}\.(js|css))"/g
  )) {
    // The classic bootstrap has no crossorigin attribute. Module scripts and CSS do.
    const mode = asset.startsWith('/assets/velvet-entry-') ? '' : '; crossorigin';
    link.push(`<${asset}>; rel=preload; as=${ext === 'js' ? 'script' : 'style'}${mode}`);
  }
  return link.length ? { link } : undefined;
};

export const staticCacheControl = (requestPath) => {
  if (requestPath === '/index.html') return SPA_SHELL;
  return HASHED_ASSET.test(requestPath) ? IMMUTABLE : null;
};

// Serves dist/ (precompressed .br/.gz first) with the cache policy above.
export const createDistStaticHandler = (distPath) => {
  const serve = expressStaticGzip(distPath, {
    enableBrotli: true,
    orderPreference: ['br', 'gz'],
    index: false,
  });
  return (req, res, next) => {
    const cacheControl = staticCacheControl(req.path);
    if (cacheControl) res.setHeader('Cache-Control', cacheControl);
    serve(req, res, next);
  };
};

// Client-side routes get index.html. A path with a file extension that the static handler did
// not find gets a 404 instead (index.html under a JS/CSS URL causes ERR_CONTENT_TYPE_MISMATCH),
// and that 404 must not inherit the immutable header set for hashed asset names.
export const createSpaFallbackHandler = (distPath) => {
  const indexPath = path.join(distPath, 'index.html');
  // A production image has one immutable build. Share only its HTML bytes,
  // never a session response. Express still handles ETag revalidation.
  let shell;
  return async (req, res) => {
    if (/\.[a-z0-9]+$/i.test(req.path)) {
      res.setHeader('Cache-Control', 'no-store');
      return res.status(404).send('Not found');
    }
    res.setHeader('Cache-Control', SPA_SHELL);
    shell ??= readFile(indexPath).catch((error) => {
      shell = undefined;
      throw error;
    });
    const html = await shell;
    if (res.locals.entryStarted !== undefined) {
      const total = performance.now() - res.locals.entryStarted;
      const session = res.locals.entrySessionMs;
      const timings = [`gateway;dur=${total.toFixed(1)}`];
      if (session !== undefined) timings.push(`session;dur=${session.toFixed(1)}`);
      if (req.renewalTiming) {
        for (const [phase, duration] of Object.entries(req.renewalTiming))
          timings.push(`oidc-${phase};dur=${duration}`);
      }
      res.setHeader('Server-Timing', timings.join(', '));
    }
    res.type('html').send(html);
  };
};
