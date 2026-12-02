/**
 * DeoVR protocol adapter (`/deovr/*`) over Velvet's canonical catalog and playback plans.
 *
 * Authentication (Device Identity, DeoVR adapter):
 * - a signed-in browser session (in-app haptics/funscript fetches), or
 * - a device credential (`username:code`) from DeoVR's login form (POST body), an
 *   `X-DeoVR-Token` header, or the `?token=` deep-link query. Query tokens are accepted only
 *   by this adapter. `deovr`-purpose credentials are accepted by the DeoVR and HereSphere adapters.
 *
 * Credential exposure: only DeoVR JSON *navigation* links (video detail, lists, studio, tag,
 * performer and playlist pages) repeat a query credential, because DeoVR fetches them as fresh
 * requests. Media links (thumbnails, the original file, HLS resources, seek and preview videos,
 * scripts) carry a short-lived HMAC grant bound to the user (and scene or resource path) instead
 * of the long-lived credential. A grant derived from a device credential carries that credential
 * encrypted under the grant key, never in the clear: each media request verifies it through
 * Velvet Server again and acts as its owner, so a revoked or expired credential, or
 * an owner who is gone, stops the media too.
 *
 * What DeoVR receives is described in docs/deovr-api-reference.md.
 */
import crypto from 'node:crypto';
import { Readable } from 'node:stream';

import express from 'express';

import { readDeoVRIdentityInput } from '../../../server/device-identity.js';
import { consumeMountSlash } from '../../../server/mount-paths.js';
import {
  DEOVR_DEVICE_PROFILES,
  DEOVR_BITRATE_RANGE,
  bitrateLimit,
  deovrDeviceKey,
  deovrDeviceProfile,
  fitsH264,
} from './deovr-devices.js';
import { createDeoVRLibrary, createDeoVRPageCursors } from './deovr-library-tabs.js';
import {
  HEADSET_SCENE_GRANT_SLACK_MS,
  createHeadsetMediaAccess,
  verifyHeadsetGrant,
} from './headset-media-access.js';
import { addressRateLimit } from '../../../server/address-rate-limit.js';
import {
  buildDeoVRLibrary,
  seekVideoState,
  selectDeoVRPresentation,
  selectDeoVRRendition,
  toDeoVRVideo,
  withNavigationCredential,
} from './deovr-transform.js';

export const DEOVR_MEDIA_GRANT_TTL_MS = 6 * 60 * 60 * 1000;
// A scene media grant lasts the scene's duration plus this, at most DEOVR_MEDIA_GRANT_TTL_MS.
export const DEOVR_SCENE_GRANT_SLACK_MS = HEADSET_SCENE_GRANT_SLACK_MS;
// How many favorites pages a favorite check reads at most (200 favorites each).
const FAVORITE_PAGES = 50;
const STABLE_ID = /^(?:\d+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12})$/i;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
const OPAQUE_ID = /^[A-Za-z0-9-]{1,128}$/;
const PLAYLIST_ID = /^[A-Za-z0-9][A-Za-z0-9-]{0,63}$/;
const PAGE = /^[1-9][0-9]{0,2}$/;
const PROJECTION = /^[a-z0-9_]{1,40}$/;
const STREAM_MODES = new Set(['immersive', 'flat', 'mono']);
const TIMED_ACTION_AXES = new Set([
  'stroke',
  'surge',
  'sway',
  'twist',
  'roll',
  'pitch',
  'vibrate',
  'valve',
  'suction',
  'lubricate',
]);
const ORIGINAL_FILE = /^video\.(?:mp4|mkv|webm)$/;
const RESOURCE_FILE = /^[a-z]{1,16}\.(?:jpg|mp4)$/;
const RESOURCE_HEADERS = [
  'content-type',
  'content-length',
  'content-range',
  'accept-ranges',
  'etag',
  'last-modified',
];
// Seek videos the gateway has just asked Core for, so reopening a scene does not ask again.
const SEEK_VIDEO_REQUEST_INTERVAL_MS = 10 * 60 * 1000;

const ICON_SVG = `<?xml version="1.0" encoding="UTF-8"?>
<svg width="256" height="256" viewBox="0 0 256 256" xmlns="http://www.w3.org/2000/svg">
  <rect width="256" height="256" rx="48" fill="#4c1d95"/>
  <path d="M96 64 L96 192 L196 128 Z" fill="white" opacity="0.9"/>
</svg>`;

/**
 * The key DeoVR media grants are signed with, from VELVET_DEVICE_TOKEN_SECRET.
 * In production the adapter does not start without the secret: a random key would break every
 * signed media URL a headset holds on the next restart. Elsewhere a random key is used, with a
 * warning. Returns null when the adapter must not start.
 */
export function resolveDeoVRGrantKey({
  secret,
  production,
  logger = console,
  random = crypto.randomBytes,
}) {
  if (secret) {
    return crypto.createHmac('sha256', secret).update('deovr-media-grant-v1').digest();
  }
  if (production) {
    logger.error?.(
      'DeoVR adapter disabled: set VELVET_DEVICE_TOKEN_SECRET so DeoVR media URLs survive restarts'
    );
    return null;
  }
  logger.warn?.(
    'VELVET_DEVICE_TOKEN_SECRET is unset; DeoVR media URLs stop working when the gateway restarts'
  );
  return random(32);
}

// The media grant format (see issue): 2 seals the delivery a grant opens.
export const DEOVR_MEDIA_GRANT_VERSION = 2;

// The video a script session is planned with: small and fixed, never from the query.
export const DEOVR_SCRIPT_SESSION = Object.freeze({
  maxWidth: 1280,
  maxHeight: 1280,
  maxBitrate: 8_000_000,
});

export function createDeoVRMediaGrants({
  secret,
  now = () => Date.now(),
  ttlMs = DEOVR_MEDIA_GRANT_TTL_MS,
}) {
  if (!secret) throw new Error('DeoVR media grants require a secret');
  const sign = (payload) => crypto.createHmac('sha256', secret).update(payload).digest('base64url');
  const sealKey = crypto.createHmac('sha256', secret).update('deovr-grant-credential-v1').digest();
  const seal = (credential) => {
    const iv = crypto.randomBytes(12);
    const cipher = crypto.createCipheriv('aes-256-gcm', sealKey, iv);
    const sealed = Buffer.concat([cipher.update(credential, 'utf8'), cipher.final()]);
    return Buffer.concat([iv, cipher.getAuthTag(), sealed]).toString('base64url');
  };
  const open = (value) => {
    try {
      const raw = Buffer.from(String(value || ''), 'base64url');
      if (raw.length < 29) return '';
      const decipher = crypto.createDecipheriv('aes-256-gcm', sealKey, raw.subarray(0, 12));
      decipher.setAuthTag(raw.subarray(12, 28));
      return Buffer.concat([decipher.update(raw.subarray(28)), decipher.final()]).toString('utf8');
    } catch {
      return '';
    }
  };

  return {
    /**
     * A signed media grant. Format 2 adds `delivery`, the one media
     * the grant opens, sealed so a URL edit cannot change it: `{kind: 'original', renditionId}`,
     * `{kind: 'hls', renditionId, height, maxWidth, maxBitrate, projection, mode, device}` or
     * `{kind: 'funscript', renditionId, axis, projection, mode}`. A format 1 grant (none) opens
     * nothing. A browser session's grant seals its session id
     * (`session`), so signing out revokes it.
     */
    issue({
      userId,
      tokenId = '',
      accountId = '',
      sceneId = '',
      path = '',
      credential = '',
      session = '',
      delivery = null,
      lifetimeMs = ttlMs,
    }) {
      const payload = Buffer.from(
        JSON.stringify({
          v: DEOVR_MEDIA_GRANT_VERSION,
          u: String(userId),
          t: String(tokenId || ''),
          s: String(sceneId || ''),
          p: String(path || ''),
          ...(credential ? { c: seal(String(credential)) } : {}),
          ...(accountId ? { a: String(accountId) } : {}),
          ...(session ? { x: seal(String(session)) } : {}),
          ...(delivery ? { d: delivery } : {}),
          e: Math.floor((now() + Math.min(Math.max(lifetimeMs, 60_000), ttlMs)) / 1000),
        })
      ).toString('base64url');
      return `${payload}.${sign(payload)}`;
    },
    verify(grant) {
      const value = String(grant || '');
      const splitAt = value.lastIndexOf('.');
      if (splitAt < 1) return null;
      const payload = value.slice(0, splitAt);
      const supplied = Buffer.from(value.slice(splitAt + 1));
      const expected = Buffer.from(sign(payload));
      if (supplied.length !== expected.length || !crypto.timingSafeEqual(supplied, expected)) {
        return null;
      }
      try {
        const claims = JSON.parse(Buffer.from(payload, 'base64url').toString('utf8'));
        if (!claims?.u || !Number.isFinite(claims.e) || claims.e * 1000 <= now()) return null;
        return {
          version: Number.isInteger(claims.v) ? claims.v : 1,
          userId: claims.u,
          tokenId: claims.t || '',
          sceneId: claims.s || '',
          path: claims.p || '',
          credential: claims.c ? open(claims.c) : '',
          accountId: claims.a || '',
          session: claims.x ? open(claims.x) : '',
          delivery: claims.d && typeof claims.d === 'object' ? claims.d : null,
        };
      } catch {
        return null;
      }
    },
  };
}

export function createDeoVRRouter({
  catalog,
  playback,
  identity,
  grants,
  publicUrl = '',
  logger = console,
  now = () => Date.now(),
  // The gateway's VELVET_WEB_TRUSTED_PROXIES list: the failed-login budget is per client address
  // (client-address.js), never req.ip.
  trustedProxies = null,
  loginRateLimiter = addressRateLimit({
    windowMs: 15 * 60 * 1000,
    max: 20,
    trustedProxies,
    // Count only rejected credentials so normal browsing is never throttled.
    skipSuccessfulRequests: true,
    requestWasSuccessful: (req) => req.deovrAuthState !== 'invalid',
    message: { error: 'Too many authentication attempts, please try again later' },
  }),
  // A browser session user's Core principal digest (session-account.js), so the session's video
  // detail and play count as that user's scene opens.
  sessionAccounts = null,
}) {
  const router = express.Router();
  // Media URLs carry bearer grants and navigation links may carry a query credential: no DeoVR
  // response lets a Referer header take its URL anywhere.
  router.use((_req, res, next) => {
    res.setHeader('Referrer-Policy', 'no-referrer');
    next();
  });
  // With authentication on, every grant names who may use it: a player credential (tokenId) or
  // a browser session. A grant naming neither was issued while authentication was off.
  const authEnabled = !identity?.authDisabled;
  router.use(consumeMountSlash);
  const bodyParsers = [
    express.json({ limit: '4kb' }),
    express.urlencoded({ extended: false, limit: '4kb' }),
  ];

  const baseUrlOf = (req) =>
    publicUrl ? publicUrl.replace(/\/$/, '') : `${req.protocol}://${req.get('host')}`;

  const sendUnavailable = (res) => {
    res.setHeader('Retry-After', '30');
    return res.status(503).json({ error: 'Device authentication is temporarily unavailable' });
  };

  async function resolveUser(req, res, next) {
    try {
      if (req.session?.user?.id) {
        req.deovrAuthState = 'authenticated';
        const accountId = (await sessionAccounts?.accountIdFor(req.session)) || '';
        req.deovrUser = { userId: req.session.user.id, tokenId: '', accountId };
        return next();
      }
      const result = await identity.resolveDeoVR(req);
      req.deovrAuthState = result.status;
      if (result.status === 'throttled') {
        res.setHeader('Retry-After', String(result.retryAfterSeconds));
        res.setHeader('Cache-Control', 'private, no-store');
        return res.status(429).json({
          authorized: '-1',
          scenes: [],
          error: 'Too many authentication attempts, please try again later',
        });
      }
      if (result.status === 'authenticated') {
        req.deovrUser = {
          userId: result.actor.userId,
          accountId: result.actor.accountId,
          tokenId: result.actor.tokenId || '',
          coreHeaders: result.actor.coreHeaders,
          credential: result.credential
            ? `${result.credential.username}:${result.credential.code}`
            : '',
        };
        const input = readDeoVRIdentityInput(req);
        // Only a query credential is repeated, and only into navigation links.
        req.deovrNavigationCredential = input.source === 'query' ? input.rawToken : null;
      }
      return next();
    } catch (error) {
      return next(error);
    }
  }

  const requireUser = (req, res, next) => {
    if (req.deovrAuthState === 'unavailable') return sendUnavailable(res);
    if (!req.deovrUser) return res.status(401).json({ error: 'Authentication required' });
    return next();
  };

  // The video type a request narrows lists to, kept on its navigation links.
  const videoOf = (req) =>
    req.query.video === 'vr' || req.query.video === 'flat' ? req.query.video : '';

  const accessFor = (req) => {
    const video = videoOf(req);
    return createHeadsetMediaAccess({
      grants,
      baseUrl: baseUrlOf(req),
      user: req.deovrUser,
      // A browser session's grants carry its session id, so signing out revokes them. With
      // authentication off there is no sign-out, and no session to bind.
      session: authEnabled && !req.deovrUser.tokenId && req.sessionID ? String(req.sessionID) : '',
      navigate: (url) => {
        const target = new URL(url);
        if (video) target.searchParams.set('video', video);
        return withNavigationCredential(target.toString(), req.deovrNavigationCredential);
      },
    });
  };

  // The player owner's user data, through Core, with the player credential. A browser session
  // or a server without the playback client has none here.
  const ownerFor = (req) =>
    req.deovrUser?.coreHeaders && playback?.fetchOwnerJson
      ? { json: (path) => playback.fetchOwnerJson(req, path) }
      : null;

  // Numbered list pages remember the Core cursor that starts each page. Only catalog lists are
  // paged this way; they hold no person's data.
  const pageCursors = createDeoVRPageCursors();
  const libraryFor = (req) =>
    createDeoVRLibrary({
      catalog,
      owner: ownerFor(req),
      access: accessFor(req),
      baseUrl: baseUrlOf(req),
      video: videoOf(req),
      cursors: pageCursors,
    });

  const validId = (pattern, message) => (req, res, next, value) =>
    pattern.test(value) ? next() : res.status(400).json({ error: message });
  router.param('sceneId', validId(STABLE_ID, 'Invalid scene ID'));
  router.param('studioId', validId(UUID, 'Invalid studio ID'));
  router.param('tagId', validId(UUID, 'Invalid tag ID'));
  router.param('performerId', validId(UUID, 'Invalid performer ID'));
  router.param('playlistId', validId(PLAYLIST_ID, 'Invalid playlist ID'));
  router.param('renditionId', validId(UUID, 'Invalid rendition ID'));
  router.param('numericId', validId(/^[1-9][0-9]{0,15}$/, 'Invalid scene number'));
  router.param('sessionId', validId(OPAQUE_ID, 'Invalid playback session'));
  router.param('resourceId', validId(OPAQUE_ID, 'Invalid playback resource'));

  const pageOf = (req) => {
    const value = req.params.page || '1';
    // A page past the last numbered one is answered empty by the list, never as the last page.
    return PAGE.test(value) ? Number(value) : 0;
  };
  const listName = (req, fallback) =>
    typeof req.query.name === 'string' && req.query.name.trim()
      ? req.query.name.trim().slice(0, 120)
      : fallback;

  async function libraryHandler(req, res) {
    res.setHeader('Cache-Control', 'private, no-store');
    if (req.deovrAuthState === 'unavailable') return sendUnavailable(res);
    if (!req.deovrUser) {
      return res.json({
        authorized: req.deovrAuthState === 'invalid' ? '-1' : '0',
        scenes: [],
      });
    }
    try {
      return res.json(buildDeoVRLibrary(await libraryFor(req).home()));
    } catch (error) {
      logger.error?.('DeoVR library error:', error.message);
      return res.status(500).json({ authorized: '0', scenes: [], error: 'Failed to load library' });
    }
  }

  const listHandler = (load) => async (req, res) => {
    res.setHeader('Cache-Control', 'private, no-store');
    if (!pageOf(req)) return res.status(404).json({ error: 'List not found' });
    try {
      const tab = await load(req, libraryFor(req));
      if (!tab) return res.status(404).json({ error: 'List not found' });
      return res.json(buildDeoVRLibrary([tab]));
    } catch (error) {
      logger.error?.('DeoVR browse error:', error.message);
      return res.status(500).json({ error: 'Failed to load library' });
    }
  };

  // Whether the owner favorited the scene: every page of the owner's favorites, 200 at a time.
  const isOwnerFavorite = async (req, sceneId) => {
    const owner = ownerFor(req);
    if (!owner) return false;
    try {
      const libraryId = await catalog.getLibraryId();
      let cursor = '';
      for (let page = 0; page < FAVORITE_PAGES; page += 1) {
        const parameters = new URLSearchParams({ limit: '200' });
        if (cursor) parameters.set('cursor', cursor);
        const result = await owner.json(
          `/api/v1/libraries/${encodeURIComponent(libraryId)}/favorites?${parameters}`
        );
        if ((result?.items || []).some((entry) => entry.scene?.id === sceneId)) return true;
        cursor = result?.nextCursor || '';
        if (!cursor) return false;
      }
      return false;
    } catch {
      return false;
    }
  };

  // A scene without a seek video gets one on demand (VR ones also come from Core's walk). A
  // failed one is asked for again; Core retries it only while it has automatic attempts left.
  // The request runs as the player's owner, so Core's per-credential rate and per-account quota
  // apply; over a bound Core answers 429 and this credential stops asking until Retry-After. A
  // browser session has no player credential, so it never asks: its requests would all count
  // against the gateway's service identity.
  const seekVideoRequests = new Map();
  const seekVideoBackoff = new Map();
  const requestSeekVideo = (req, scene) => {
    if (!req.deovrUser.coreHeaders || !playback?.requestSeekVideo) return;
    const rendition = selectDeoVRRendition(selectDeoVRPresentation(scene));
    if (!rendition) return;
    if (!['missing', 'stale', 'failed'].includes(seekVideoState(rendition))) return;
    const at = now();
    const requester = req.deovrUser.tokenId || req.deovrUser.userId;
    if (seekVideoBackoff.get(requester) > at) return;
    const key = `${scene.id}:${rendition.id}`;
    if (seekVideoRequests.get(key) > at - SEEK_VIDEO_REQUEST_INTERVAL_MS) return;
    if (seekVideoRequests.size > 1000) seekVideoRequests.clear();
    if (seekVideoBackoff.size > 1000) seekVideoBackoff.clear();
    seekVideoRequests.set(key, at);
    playback
      .requestSeekVideo(req, scene.id, rendition.id)
      .then((result) => {
        if (result?.status === 429) {
          seekVideoBackoff.set(requester, at + Math.max(60, result.retryAfter || 0) * 1000);
        }
      })
      .catch(() => undefined);
  };

  async function videoHandler(req, res) {
    res.setHeader('Cache-Control', 'private, no-store');
    try {
      // /deovr/number/:numericId maps DeoVR's numeric id back to the scene through Core.
      const sceneId = req.params.numericId
        ? await catalog.resolveSceneNumber(req.params.numericId)
        : req.params.sceneId;
      if (!sceneId) return res.status(404).json({ error: 'Scene not found' });
      // Each viewer reads for their owner, so one viewer cannot use up another's probe share.
      const details = await catalog.getSceneDetails(sceneId, {
        actingAccount: req.deovrUser.accountId,
      });
      if (!details?.scene) return res.status(404).json({ error: 'Scene not found' });
      const isFavorite = await isOwnerFavorite(req, details.scene.id);
      // The headset's decoders, from DeoVR's User-Agent, decide the sources offered.
      const video = toDeoVRVideo(details, {
        access: accessFor(req),
        isFavorite,
        deviceKey: deovrDeviceKey(req.get('user-agent')),
        // A request may lower the rung bitrate (never raise it); it is sealed in each grant.
        maxBitrate: bitrateLimit(req.query.maxBitrate),
      });
      // A scene with only presentations DeoVR cannot show (a cubemap) is not offered at all.
      if (!video) return res.status(404).json({ error: 'This scene cannot be played in DeoVR' });
      requestSeekVideo(req, details.scene);
      return res.json(video);
    } catch (error) {
      if (error?.status === 404) return res.status(404).json({ error: 'Scene not found' });
      logger.error?.('DeoVR video detail error:', error.message);
      return res.status(500).json({ error: 'Failed to load video details' });
    }
  }

  // Media grant: verifies signature/expiry, then the originating device credential through
  // Velvet Server, whose owner the media request then acts as.
  async function requireMediaGrant(req, res, next) {
    res.setHeader('Cache-Control', 'private, no-store');
    let verified;
    try {
      verified = await verifyHeadsetGrant({
        grants,
        identity,
        req,
        grant: req.params.grant,
        protocol: 'deovr',
      });
    } catch (error) {
      return next(error);
    }
    if (verified.status === 'unavailable') return sendUnavailable(res);
    if (verified.status === 'throttled') {
      res.setHeader('Retry-After', String(verified.retryAfterSeconds));
      return res.status(429).json({ error: 'Too many authentication attempts' });
    }
    if (verified.status !== 'ok') return res.status(404).json({ error: 'Media not found' });
    const { claims, coreHeaders } = verified;
    // A scene route needs a grant for that scene. A path-only artwork grant must not
    // select a different scene on the stream, original, HLS or funscript route.
    if (req.params.sceneId && claims.sceneId !== req.params.sceneId) {
      return res.status(404).json({ error: 'Media not found' });
    }
    // A credential grant plays as the credential's owner (coreHeaders); a session grant names the
    // session user's Core account instead.
    req.deovrUser = {
      userId: claims.userId,
      tokenId: claims.tokenId,
      coreHeaders,
      ...(claims.tokenId ? {} : { accountId: claims.accountId }),
    };
    req.deovrMediaGrant = req.params.grant;
    req.deovrMediaClaims = claims;
    return next();
  }

  // The delivery a grant seals, when it is of this kind; null otherwise.
  const sealedDelivery = (req, kind) => {
    const claims = req.deovrMediaClaims;
    return claims?.delivery?.kind === kind ? claims.delivery : null;
  };

  // What a session handle is bound to (see immersive-playback.js sign): the grant's scene and
  // sealed delivery. A handle made under one grant is refused with any other: another rung,
  // rendition or scene.
  const sessionBinding = (req) => {
    const claims = req.deovrMediaClaims;
    const delivery = claims.delivery || {};
    const sealed = Object.keys(delivery)
      .sort()
      .map((key) => `${key}=${String(delivery[key])}`)
      .join('&');
    return `deovr-v2\n${claims.sceneId}\n${sealed}`;
  };

  const requirePlayback = (_req, res, next) =>
    playback ? next() : res.status(503).json({ error: 'Velvet playback is not configured' });

  const mediaFailure = (label) => (error, _req, res, next) => {
    logger.error?.(`DeoVR ${label} error:`, error.message);
    if (res.headersSent) return next(error);
    return res.status(502).json({ error: `Failed to load ${label}` });
  };

  // What Core is asked to deliver, so the stream matches the video JSON (deovrPlayback):
  // immersive (VR and packed-stereo films: the whole frame, as a spatial VR player), flat (a flat
  // mono film, natively), or mono (right-eye-first: a derived 2D picture of one eye only).
  const streamOptions = (projection, mode) => {
    if (mode === 'immersive') {
      return { projection, xrMode: 'immersive', devicePresentationClass: 'spatial_vr' };
    }
    if (mode === 'mono') {
      return { projection, vrViewModes: ['derived_2d'], flatEyeMode: 'left' };
    }
    return { projection };
  };

  const axisOf = (req) => {
    const axis = typeof req.query.axis === 'string' ? req.query.axis : 'stroke';
    return TIMED_ACTION_AXES.has(axis) ? axis : null;
  };

  const funscriptHandler = (req, res, next) => {
    // A grant seals the script: its rendition, axis and session options. Only a funscript grant
    // or the signed-in browser session (its own route, without a grant) opens one.
    const claims = req.deovrMediaClaims;
    const sealed = sealedDelivery(req, 'funscript');
    if (claims && !sealed) {
      return res.status(404).json({ error: 'Media not found' });
    }
    const axis = sealed ? String(sealed.axis || '') : axisOf(req);
    if (!axis || !TIMED_ACTION_AXES.has(axis)) {
      return res.status(400).json({ error: 'Invalid timed action axis' });
    }
    // The query only names the sealed script; it cannot pick another axis or rendition.
    if (
      sealed &&
      ((typeof req.query.axis === 'string' && req.query.axis !== axis) ||
        (typeof req.query.renditionId === 'string' && req.query.renditionId !== sealed.renditionId))
    ) {
      return res.status(404).json({ error: 'Media not found' });
    }
    const query = (name) => (typeof req.query[name] === 'string' ? req.query[name] : '');
    const projection = sealed ? String(sealed.projection || '') : query('projection');
    const mode = sealed ? String(sealed.mode || '') : query('mode');
    if ((projection && !PROJECTION.test(projection)) || (mode && !STREAM_MODES.has(mode))) {
      return res.status(400).json({ error: 'Invalid playback options' });
    }
    // A script session is planned like its video, so a fisheye scene never needs a 2D conversion.
    const renditionId = sealed
      ? String(sealed.renditionId || '')
      : typeof req.query.renditionId === 'string'
        ? req.query.renditionId
        : '';
    // The script's session never sizes its video from the query: a small, fixed picture, so
    // serving a script never starts a large conversion. Core has no script-only plan; a source
    // within it is copied, anything else is converted small.
    const options = {
      renditionId,
      ...DEOVR_SCRIPT_SESSION,
      ...(projection && mode ? streamOptions(projection, mode) : {}),
    };
    return playback.streamTimedAction(req, res, req.params.sceneId, axis, options).catch(next);
  };

  // Navigation (JSON) routes. POST carries DeoVR's login form (login/password).
  // Every credential-bearing route shares the failed-login limiter (query tokens included).
  router.get('/', loginRateLimiter, resolveUser, libraryHandler);
  router.post('/', loginRateLimiter, ...bodyParsers, resolveUser, libraryHandler);
  for (const method of ['get', 'post']) {
    const parsers = method === 'post' ? [loginRateLimiter, ...bodyParsers] : [loginRateLimiter];
    const json = [...parsers, resolveUser, requireUser];
    router[method]('/video/:sceneId', ...json, videoHandler);
    router[method]('/number/:numericId', ...json, videoHandler);
    // Selection pages of their own, opened by URL (a deovr:// deep link or DeoVR's browser).
    for (const suffix of ['', '/:page']) {
      router[method](
        `/browse/:list${suffix}`,
        ...json,
        listHandler((req, library) => library.listPage(req.params.list, pageOf(req)))
      );
      for (const kind of ['studio', 'tag', 'performer']) {
        router[method](
          `/${kind}/:${kind}Id${suffix}`,
          ...json,
          listHandler((req, library) =>
            library.entityScenes(
              kind,
              req.params[`${kind}Id`],
              listName(req, kind === 'tag' ? 'Category' : kind[0].toUpperCase() + kind.slice(1)),
              pageOf(req)
            )
          )
        );
      }
      router[method](
        `/playlist/:playlistId${suffix}`,
        ...json,
        listHandler((req, library) =>
          library.playlist(req.params.playlistId, listName(req, ''), pageOf(req))
        )
      );
    }
  }

  router.get('/Icon', (_req, res) => {
    res.setHeader('Content-Type', 'image/svg+xml');
    res.setHeader('Cache-Control', 'public, max-age=86400');
    res.send(ICON_SVG);
  });

  // In-app (browser session) funscript fetches for haptics.
  router.get(
    '/funscript/:sceneId',
    resolveUser,
    requireUser,
    requirePlayback,
    funscriptHandler,
    mediaFailure('funscript')
  );

  // Grant-authorized media routes.
  for (const method of ['get', 'head']) {
    // The original file, direct.
    router[method](
      '/m/:grant/original/:sceneId/:renditionId/:file',
      requireMediaGrant,
      requirePlayback,
      (req, res, next) => {
        // Only a grant sealed for this rendition's original opens it: the JSON offers the
        // original only when the headset plays it (directOriginal), and an HLS or older grant
        // must not reach a withheld one.
        const sealed = sealedDelivery(req, 'original');
        if (
          !ORIGINAL_FILE.test(req.params.file) ||
          !sealed ||
          sealed.renditionId !== req.params.renditionId
        ) {
          return res.status(404).json({ error: 'Media not found' });
        }
        return playback
          .streamOriginal(req, res, req.params.sceneId, req.params.renditionId)
          .catch(next);
      },
      mediaFailure('original')
    );
    // One rung of the HLS ladder: Core's plan capped at this height.
    router[method](
      '/m/:grant/hls/:sceneId/:renditionId/:height/:projection/:mode/:device/master.m3u8',
      requireMediaGrant,
      requirePlayback,
      (req, res, next) => {
        // The rung is what the grant seals; the URL's segments only name it. A grant for
        // another rung, rendition, mode or headset, or an older grant, opens nothing.
        const sealed = sealedDelivery(req, 'hls');
        const { height, maxWidth, maxBitrate, fps, projection, mode, device } = sealed || {};
        if (
          !sealed ||
          sealed.renditionId !== req.params.renditionId ||
          String(height) !== req.params.height ||
          projection !== req.params.projection ||
          mode !== req.params.mode ||
          device !== req.params.device ||
          !Number.isInteger(height) ||
          height < 144 ||
          height > 8192 ||
          !Number.isInteger(maxWidth) ||
          maxWidth < 144 ||
          !Number.isInteger(maxBitrate) ||
          maxBitrate < DEOVR_BITRATE_RANGE.min ||
          maxBitrate > DEOVR_BITRATE_RANGE.max ||
          !(Number.isFinite(fps) && fps > 0 && fps <= 1000) ||
          !PROJECTION.test(projection) ||
          !STREAM_MODES.has(mode) ||
          !Object.hasOwn(DEOVR_DEVICE_PROFILES, device)
        ) {
          return res.status(404).json({ error: 'Media not found' });
        }
        // The headset's codecs and size limits, the rung's box (within H.264 level 5.2 for
        // an H.264 rung, hlsRungs), and the delivery the JSON describes.
        const profile = deovrDeviceProfile(device);
        const width = Math.min(maxWidth, profile.maxWidth);
        const rungHeight = Math.min(height, profile.maxHeight);
        // A rung whose box allows a frame past H.264 level 5.2 at the frame rate it was fitted
        // for (a side past 4096, more than 36,864 macroblocks, or more than 2,073,600 a second)
        // is a copy rung: Core is not offered H.264, so it copies the source or refuses, and never
        // converts it to H.264 too large to decode. Core keeps the source frame rate. Every
        // ladder also has an H.264 rung within level 5.2 (hlsRungs).
        const videoCodecs = fitsH264(width, rungHeight, fps)
          ? profile.videoCodecs
          : profile.videoCodecs.filter((codec) => codec !== 'h264');
        return playback
          .streamScene(req, res, req.params.sceneId, {
            renditionId: req.params.renditionId,
            maxHeight: rungHeight,
            maxWidth: width,
            maxBitrate,
            maxFrameRate: fps,
            maxH264Level: videoCodecs.includes('h264') ? 52 : 0,
            videoCodecs,
            binding: sessionBinding(req),
            ...streamOptions(projection, mode),
          })
          .catch(next);
      },
      mediaFailure('stream')
    );
    router[method](
      '/m/:grant/Playback/:sessionId/resources/:resourceId',
      requireMediaGrant,
      requirePlayback,
      (req, res, next) => {
        // A session's segments, through the grant of the HLS rung whose playlist listed them.
        if (!sealedDelivery(req, 'hls')) {
          return res.status(404).json({ error: 'Media not found' });
        }
        return playback
          .streamResource(req, res, req.params.sessionId, req.params.resourceId, {
            binding: sessionBinding(req),
          })
          .catch(next);
      },
      mediaFailure('playback resource')
    );
  }
  router.get(
    '/m/:grant/funscript/:sceneId',
    requireMediaGrant,
    requirePlayback,
    funscriptHandler,
    mediaFailure('funscript')
  );

  // Artwork, preview and seek videos, with byte ranges.
  const resourceHandler = async (req, res, next) => {
    try {
      const { path } = req.deovrMediaClaims;
      if (!path || (req.params.file && !RESOURCE_FILE.test(req.params.file))) {
        return res.status(404).json({ error: 'Media not found' });
      }
      const headers = {};
      for (const name of ['range', 'if-range', 'if-none-match', 'if-modified-since']) {
        if (req.headers[name]) headers[name] = req.headers[name];
      }
      const method = req.method === 'HEAD' ? 'HEAD' : 'GET';
      // A player's artwork goes to Core as its owner, so the owner's image policy applies.
      const upstream =
        req.deovrUser?.coreHeaders && playback?.fetchArtwork
          ? await playback.fetchArtwork(req, path, { method, headers })
          : await catalog.fetchResource(path, { method, headers });
      if (![200, 206, 304].includes(upstream.status)) {
        return res.status(upstream.status === 404 ? 404 : 502).json({ error: 'Media not found' });
      }
      for (const name of RESOURCE_HEADERS) {
        const value = upstream.headers.get(name);
        if (value) res.setHeader(name, value);
      }
      res.setHeader('Cache-Control', 'private, max-age=300');
      res.status(upstream.status);
      if (method === 'HEAD' || !upstream.body || upstream.status === 304) return res.end();
      await new Promise((resolve, reject) => {
        const stream = Readable.fromWeb(upstream.body);
        stream.once('error', reject);
        res.once('close', () => stream.destroy());
        res.once('finish', resolve);
        stream.pipe(res);
      });
      return undefined;
    } catch (error) {
      return next(error);
    }
  };
  for (const method of ['get', 'head']) {
    router[method]('/m/:grant/resource', requireMediaGrant, resourceHandler, mediaFailure('image'));
    router[method](
      '/m/:grant/resource/:file',
      requireMediaGrant,
      resourceHandler,
      mediaFailure('image')
    );
  }

  return router;
}
