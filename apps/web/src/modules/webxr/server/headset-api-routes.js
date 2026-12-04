/**
 * The VR Hub's JSON API (`/api/headset/v1/*`). Only a browser session signs in: device
 * credentials, `x-deovr-token` and Bearer headers never do. Core is read and written as that
 * session (headset-session-core.js), and every route answers 409 `plugin_disabled` unless an
 * enabled client plugin speaks `webxr-player-v1` at a supported API version.
 */
import express from 'express';

import { DEVELOPMENT_USER_ID } from '../../../server/device-identity.js';
import { createHeadsetLibrary } from './headset-library.js';
import { HeadsetRenewalUnavailableError, HeadsetSignedOutError } from './headset-session-core.js';
import {
  HeadsetCursorExpiredError,
  PersonalDataUnavailableError,
  mountHeadsetBrowseRoutes,
} from './headset-v1-browse-routes.js';
import { mountHeadsetSceneRoutes } from './headset-v1-scene-routes.js';

const API_VERSION = 'v1';
const HUB_CONTRACT = 'webxr-player-v1';
const SUPPORTED = new Set([API_VERSION]);
const BODY_LIMIT = '16kb';
const DEVELOPMENT_NAME = 'Development';
// Web's locales, as lingui.config.ts lists them (a test keeps the two equal).
export const HEADSET_LOCALES = Object.freeze([
  'en',
  'en-GB',
  'es',
  'fr',
  'de',
  'ja',
  'ru',
  'fa',
  'it',
  'pt',
  'ar',
  'he',
  'tlh',
]);
const DEFAULT_LOCALE = 'en';
const LOCALE_BY_TAG = new Map(HEADSET_LOCALES.map((locale) => [locale.toLowerCase(), locale]));

const noStore = (res) => {
  res.setHeader('Cache-Control', 'private, no-store');
  res.setHeader('Referrer-Policy', 'no-referrer');
};

/** The first Accept-Language entry Web has, by exact tag or primary subtag; else `en`. */
export function headsetLocale(header) {
  for (const part of String(header || '').split(',')) {
    const tag = part.split(';')[0].trim().toLowerCase();
    if (!tag) continue;
    const locale = LOCALE_BY_TAG.get(tag) || LOCALE_BY_TAG.get(tag.split('-')[0]);
    if (locale) return locale;
  }
  return DEFAULT_LOCALE;
}

/**
 * The API's own 16 KiB JSON parser. server.js mounts it at /api/headset/v1 before the global
 * parser; the router itself parses nothing. Only body errors are answered here.
 */
export function createHeadsetApiBodyParser() {
  const parseBody = express.json({ limit: BODY_LIMIT });
  // Express identifies error handlers by arity, so `next` must stay.
  const rejectBody = (error, _req, res, next) => {
    const tooLarge = error?.type === 'entity.too.large';
    // body-parser marks its own errors with a `type` and a 4xx status; anything else passes on.
    const bodyError = typeof error?.type === 'string' && error.status >= 400 && error.status < 500;
    if (!tooLarge && !bodyError) return next(error);
    noStore(res);
    return tooLarge
      ? res.status(413).json({ error: 'payload_too_large' })
      : res.status(400).json({ error: 'invalid_request' });
  };
  return [parseBody, rejectBody];
}

/** The signed-in viewer: the session's user, or the development user with authentication off. */
export function headsetViewer(req, { authDisabled = false } = {}) {
  const user = req.session?.user;
  if (user?.id) {
    return { userId: String(user.id), session: String(req.sessionID || ''), name: user.name };
  }
  return authDisabled
    ? { userId: DEVELOPMENT_USER_ID, session: '', name: DEVELOPMENT_NAME }
    : { userId: '', session: '', name: '' };
}

export function createHeadsetApiRouter({
  sessionCore,
  clientPluginHost,
  grants,
  identity,
  logger = console,
  now = () => Date.now(),
}) {
  const authDisabled = Boolean(identity?.authDisabled);
  const router = express.Router();
  router.use((_req, res, next) => {
    noStore(res);
    next();
  });
  // Only a browser session signs in here; device credentials are for /deovr and /heresphere.
  const sessionGate = (req, res, next) =>
    headsetViewer(req, { authDisabled }).userId
      ? next()
      : res.status(401).json({ error: 'signed_out' });
  const pluginGate = async (_req, res, next) => {
    let plugins;
    try {
      plugins = await clientPluginHost.apps();
    } catch (error) {
      logger.warn?.('Headset API plugin listing failed:', error?.message);
      res.setHeader('Retry-After', '5');
      return res.status(503).json({ error: 'unavailable' });
    }
    const on = (plugins || []).some(
      (plugin) => plugin?.contract === HUB_CONTRACT && SUPPORTED.has(plugin.apiVersion)
    );
    return on ? next() : res.status(409).json({ error: 'plugin_disabled' });
  };
  // Core as this session, once per request.
  const attach = async (req, res, next) => {
    try {
      req.headset = await sessionCore.forRequest(req, res);
      return next();
    } catch (error) {
      return next(error);
    }
  };
  router.use(sessionGate, pluginGate, attach);

  // `expiresAt` is reserved: the session's real end (re-check or absolute age) is not known here.
  router.get('/session', async (req, res, next) => {
    try {
      const { catalog, owner } = req.headset;
      const viewer = headsetViewer(req, { authDisabled });
      const personalization = owner
        ? await createHeadsetLibrary({ catalog, owner }).personalizationOn()
        : false;
      return res.json({
        apiVersion: API_VERSION,
        user: { name: String(viewer.name || '') },
        locale: headsetLocale(req.get('accept-language')),
        locales: HEADSET_LOCALES,
        personalization,
        expiresAt: null,
      });
    } catch (error) {
      return next(error);
    }
  });

  mountHeadsetBrowseRoutes(router, { logger, now });
  mountHeadsetSceneRoutes(router, {
    grants,
    identity,
    viewerOf: (req) => headsetViewer(req, { authDisabled }),
    logger,
    now,
  });

  router.use((_req, res) => res.status(404).json({ error: 'not_found' }));
  // Express identifies error handlers by arity, so `next` must stay.
  router.use((error, _req, res, next) => {
    if (res.headersSent) return next(error);
    if (error instanceof HeadsetSignedOutError) {
      res.setHeader('X-Velvet-Session-Expired', 'true');
      return res.status(401).json({ error: 'signed_out' });
    }
    if (error instanceof HeadsetRenewalUnavailableError) {
      res.setHeader('Retry-After', '5');
      return res.status(503).json({ error: 'session_renewal_unavailable' });
    }
    if (error instanceof PersonalDataUnavailableError) {
      return res.status(503).json({ error: 'personal_data_unavailable' });
    }
    // An expired Core cursor restarts the list.
    if (error instanceof HeadsetCursorExpiredError) {
      return res.status(409).json({ error: 'cursor_expired' });
    }
    const status = Number(error?.status);
    // A refused read is a scene or entity not shown.
    if (status >= 400 && status < 500) {
      return status === 404 || status === 403
        ? res.status(404).json({ error: 'not_found' })
        : res.status(400).json({ error: 'invalid_request' });
    }
    logger.error?.('Headset API error:', error?.message);
    return res.status(500).json({ error: 'request_failed' });
  });
  return router;
}
