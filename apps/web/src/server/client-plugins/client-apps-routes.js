import { Router } from 'express';

import { sanitizeAuthReturnTo } from '../auth-redirect.js';
import { ClientPluginIntegrityError } from './client-plugin-host.js';

const APP_PATH = /^\/([a-z][a-z0-9-]{1,31})(\/.*)?$/;
const FILE_PATH = /^[A-Za-z0-9][A-Za-z0-9._-]{0,99}(?:\/[A-Za-z0-9][A-Za-z0-9._-]{0,99})*$/;

export const TURNED_OFF_PAGE = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>App turned off</title>
<style>body{margin:0;display:grid;place-items:center;min-height:100vh;background:#0d0d10;color:#ece8f0;font:16px system-ui,sans-serif}a{color:#f0a0b8}</style>
</head><body><main><h1>This app is turned off or not installed.</h1>
<p>An administrator can turn it on in Administration → Plugins. <a href="/">Go to Home</a></p></main></body></html>`;

const UNAVAILABLE_PAGE = `<!doctype html>
<html lang="en"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width">
<title>Apps unavailable</title></head><body><p>Apps are unavailable right now. Try again in a moment.</p></body></html>`;

const signedIn = (req, authDisabled) => authDisabled || Boolean(req.session?.user?.id);
const querySuffix = (req) => {
  const index = req.originalUrl.indexOf('?');
  return index === -1 ? '' : req.originalUrl.slice(index);
};
const matchesEtag = (header, etag) =>
  String(header || '')
    .split(',')
    .map((value) => value.trim())
    .some((value) => value === '*' || value === etag || value === `W/${etag}`);

const sendHtml = (res, status, body) =>
  res.status(status).set('Content-Type', 'text/html; charset=utf-8').end(body);
const sendText = (res, status, body) =>
  res.status(status).set('Content-Type', 'text/plain; charset=utf-8').end(body);

export function createClientAppsRouter({ host, authDisabled = false, logger } = {}) {
  const router = Router();

  router.use(async (req, res) => {
    res.set('Cache-Control', 'private, no-cache');

    const match = req.path.match(APP_PATH);
    if (!match) return sendHtml(res, 404, TURNED_OFF_PAGE);
    const slug = match[1];
    const rest = match[2];
    const isEntry = rest === undefined || rest === '/';

    if (req.method !== 'GET' && req.method !== 'HEAD') {
      res.set('Allow', 'GET, HEAD');
      return sendText(res, 405, 'Method not allowed');
    }

    if (!signedIn(req, authDisabled)) {
      if (req.method === 'GET' && isEntry) {
        const returnTo = sanitizeAuthReturnTo(`/apps/${slug}/${querySuffix(req)}`);
        return res.redirect(302, `/auth/login?returnTo=${encodeURIComponent(returnTo)}`);
      }
      return res.status(401).json({ error: 'signed_out' });
    }

    if (rest === undefined) return res.redirect(308, `/apps/${slug}/${querySuffix(req)}`);

    const filePath = isEntry ? '' : rest.slice(1);
    if (!isEntry && !FILE_PATH.test(filePath)) return sendText(res, 404, 'Not found');

    if (!host) return sendHtml(res, 404, TURNED_OFF_PAGE);
    let app;
    try {
      app = await host.findBySlug(slug);
    } catch (error) {
      logger?.warn?.('Client app lookup failed', {
        path: `/apps/${slug}`,
        reason: error instanceof Error ? error.message : 'unknown',
      });
      return sendHtml(res, 503, UNAVAILABLE_PAGE);
    }
    if (!app) return sendHtml(res, 404, TURNED_OFF_PAGE);

    // The entry always comes from the listing, never from request input.
    const entry = app.files.get(isEntry ? app.entry : filePath);
    if (!entry) return sendText(res, 404, 'Not found');

    const etag = `"${entry.sha256}"`;
    res.set('ETag', etag);
    if (matchesEtag(req.get('If-None-Match'), etag)) return res.status(304).end();

    let bytes;
    try {
      bytes = await host.file(app, entry);
    } catch (error) {
      if (error instanceof ClientPluginIntegrityError) return sendText(res, 502, 'Bad gateway');
      logger?.warn?.('Client app file failed', {
        plugin: app.id,
        path: entry.path,
        reason: error instanceof Error ? error.message : 'unknown',
      });
      return sendHtml(res, 503, UNAVAILABLE_PAGE);
    }
    res.setHeader('Content-Type', entry.contentType);
    res.set('Content-Length', String(bytes.length));
    return res.status(200).end(req.method === 'HEAD' ? undefined : bytes);
  });

  return router;
}

export function createClientAppsListHandler({ host, authDisabled = false, logger } = {}) {
  return async (req, res) => {
    res.set('Cache-Control', 'private, no-store');
    if (!signedIn(req, authDisabled)) return res.status(401).json({ error: 'signed_out' });
    if (!host) return res.json({ items: [] });
    try {
      const apps = await host.apps();
      return res.json({
        items: apps.map(({ slug, name, contract, apiVersion }) => ({
          slug,
          name,
          contract,
          apiVersion,
        })),
      });
    } catch (error) {
      logger?.warn?.('Client app list failed', {
        reason: error instanceof Error ? error.message : 'unknown',
      });
      return res.status(503).json({ error: 'unavailable' });
    }
  };
}
