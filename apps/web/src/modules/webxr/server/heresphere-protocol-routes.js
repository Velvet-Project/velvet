/**
 * HereSphere protocol adapter (`/heresphere/*`): library, scan data and video data in HereSphere's
 * JSON API version 1 (docs/heresphere-api-reference.md).
 *
 * Sign-in: a device credential, `username` and `password` (the code) in the JSON body, or the
 * `auth-token` header holding `username:code`, which `/heresphere/auth` hands back. Nothing new
 * is stored. A failed sign-in still answers HTTP 200, with `access` -1 (refused) or 0 (none).
 *
 * Media links are the DeoVR adapter's grant-sealed `/deovr/m/<grant>/...` routes
 * (headset-media-access.js); this router serves no media. Writes act for a player credential's
 * owner through Core: favorite and rating edits on a video POST, and playback events on the
 * grant-bound `/heresphere/e/<grant>` URL the video data names. All are refused with
 * authentication off. Tags and HSP are never accepted.
 */
import express from 'express';

import { consumeMountSlash } from '../../../server/mount-paths.js';
import { deovrDeviceKey } from './deovr-devices.js';
import { createFailedLoginLimiter } from './failed-login-limiter.js';
import {
  createAllScenesCache,
  createHeadsetLibrary,
  createHeadsetPageCursors,
} from './headset-library.js';
import { createHeadsetMediaAccess, verifyHeadsetGrant } from './headset-media-access.js';
import { addHereSphereMetadata, sendHereSphereScan } from './heresphere-metadata.js';
import { selectHeadsetPresentation, selectHeadsetRendition } from './headset-presentation.js';
import { previewHeadsetRungs } from './headset-media.js';
import { createPlaybackEventPlanner, readPlaybackEvent } from './headset-playback-events.js';
import { createOwnerUserData, historySceneDetails } from './headset-user-data.js';
import {
  HERESPHERE_JSON_VERSION,
  HERESPHERE_CAPABILITIES,
  heresphereListable,
  heresphereRatingEdit,
  heresphereSections,
  heresphereSignedOut,
  toHereSphereLibrary,
  toHereSphereScan,
  toHereSphereVideo,
} from './heresphere-transform.js';

// HereSphere's event server: /heresphere/e/<grant>, a grant for one scene's events only.
export const HERESPHERE_EVENTS_PATH = '/heresphere/e';
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;
// Read-only requests carry a credential and a flag or two.
const BODY_LIMIT = '16kb';
const THROTTLED = 'Too many authentication attempts, please try again later';
const WRITES_OFF = 'HereSphere writes need a media player code';

export function createHereSphereRouter({
  catalog,
  playback,
  identity,
  grants,
  publicUrl = '',
  logger = console,
  now = () => Date.now(),
  allScenesCache = createAllScenesCache({ now }),
  // The gateway's VELVET_WEB_TRUSTED_PROXIES list: the failed-login budget is per client address.
  trustedProxies = null,
  // `{ gate, recordFailure }`; a bare middleware gates without counting (tests).
  loginRateLimiter = createFailedLoginLimiter({
    windowMs: 15 * 60 * 1000,
    max: 20,
    trustedProxies,
    message: { access: -1, error: THROTTLED },
  }),
}) {
  const router = express.Router();
  const limiter =
    typeof loginRateLimiter === 'function'
      ? { gate: loginRateLimiter, recordFailure() {} }
      : loginRateLimiter;
  // Every response names the API version, errors included. Only authenticated scans may be revalidated.
  router.use((_req, res, next) => {
    res.setHeader('HereSphere-JSON-Version', HERESPHERE_JSON_VERSION);
    res.setHeader('Cache-Control', 'private, no-store');
    res.setHeader('Referrer-Policy', 'no-referrer');
    next();
  });
  router.use(consumeMountSlash);
  // HereSphere's content type is unconfirmed, so every body is read as JSON.
  const parseBody = express.json({ limit: BODY_LIMIT, type: () => true });

  const baseUrlOf = (req) =>
    publicUrl ? publicUrl.replace(/\/$/, '') : `${req.protocol}://${req.get('host')}`;
  const videoOf = (req) =>
    req.query.video === 'vr' || req.query.video === 'flat' ? req.query.video : '';

  async function resolveUser(req, res, next) {
    try {
      const result = await identity.resolveHereSphere(req);
      req.heresphereAuthState = result.status;
      // Only a refused credential counts against the address.
      if (result.status === 'invalid') limiter.recordFailure(req);
      if (result.status === 'throttled') {
        res.setHeader('Retry-After', String(result.retryAfterSeconds));
        return res.status(429).json({ access: -1, error: THROTTLED });
      }
      if (result.status === 'unavailable') {
        res.setHeader('Retry-After', '30');
        return res
          .status(503)
          .json({ access: -1, error: 'Device authentication is temporarily unavailable' });
      }
      if (result.status === 'authenticated') {
        req.heresphereUser = {
          userId: result.actor.userId,
          deviceName: result.actor.deviceName,
          accountId: result.actor.accountId || '',
          tokenId: result.actor.tokenId || '',
          coreHeaders: result.actor.coreHeaders,
          credential: result.credential
            ? `${result.credential.username}:${result.credential.code}`
            : '',
        };
      }
      return next();
    } catch (error) {
      return next(error);
    }
  }

  // HereSphere's signed-out access: -1 for a refused credential, 0 for none.
  const signedOutAccess = (req) => (req.heresphereAuthState === 'invalid' ? -1 : 0);
  // Writes act for a player credential's owner, and never with authentication off: then any
  // site could post as the development user, since /heresphere skips the cross-site check.
  const canWrite = (user) =>
    !identity?.authDisabled &&
    Boolean(user?.tokenId && user?.coreHeaders && playback?.ownerRequest);
  // A favorite edit: a POST naming isFavorite. Ratings are read by heresphereRatingEdit; tags,
  // hsp are ignored. Deletion is explicitly refused before any edit.
  const favoriteEdit = (req) =>
    req.method === 'POST' && typeof req.body?.isFavorite === 'boolean' ? req.body.isFavorite : null;

  const accessFor = (req) =>
    createHeadsetMediaAccess({
      grants,
      baseUrl: baseUrlOf(req),
      user: req.heresphereUser,
      // Playback events are writes: only a viewer who may write gets an event server.
      eventsPath: canWrite(req.heresphereUser) ? HERESPHERE_EVENTS_PATH : '',
    });

  // The owner's favorites, history and playlists through Core, as the player credential's owner.
  const ownerFor = (req) => {
    const headers = req.heresphereUser.coreHeaders;
    return headers && playback?.ownerJson
      ? { json: (path) => playback.ownerJson(headers, path) }
      : null;
  };

  // One cursor store for this router; it holds no person's data.
  const pageCursors = createHeadsetPageCursors();
  // Include the same availability filter on batched playlist/history reads.
  const playableCatalog = {
    ...catalog,
    listScenePage: (query) => catalog.listScenePage({ ...query, availableOnly: true }),
    listScenesByIds: (ids) => catalog.listScenesByIds(ids, { availableOnly: true }),
  };
  // Only the shared catalog walk is coalesced. Owner rails and grants never are.
  const walks = new Map();
  const libraryFor = (req, linksOnly = false) => {
    const video = videoOf(req);
    const library = createHeadsetLibrary({
      catalog: playableCatalog,
      owner: ownerFor(req),
      video,
      cursors: pageCursors,
      allScenesCache,
      listable: heresphereListable,
      logger,
    });
    return {
      ...library,
      allScenes() {
        const key = linksOnly ? 'links:' + video : video;
        if (!walks.has(key)) {
          walks.set(
            key,
            library.allScenes({ requireComplete: true, linksOnly }).finally(() => walks.delete(key))
          );
        }
        return walks.get(key);
      },
    };
  };

  async function libraryHandler(req, res) {
    if (!req.heresphereUser) return res.json(heresphereSignedOut(signedOutAccess(req)));
    try {
      const sections = await heresphereSections(libraryFor(req, true));
      const baseUrl = baseUrlOf(req);
      const filter = videoOf(req) ? `?video=${videoOf(req)}` : '';
      return res.json({
        ...toHereSphereLibrary(sections, { baseUrl }),
        limitPageRequests: true,
        scanDoc: `${baseUrl}/heresphere/scan${filter}`,
      });
    } catch (error) {
      logger.error?.('HereSphere library error:', error.message);
      return res.set('Retry-After', '10').status(503).json({ error: 'Failed to load library' });
    }
  }

  // The token is the credential itself; HereSphere sends it back as `auth-token`.
  function authHandler(req, res) {
    if (!req.heresphereUser) return res.json({ 'auth-token': '', access: -1 });
    return res.json({ 'auth-token': req.heresphereUser.credential, access: 1 });
  }

  async function scanHandler(req, res) {
    if (!req.heresphereUser) return res.json({ access: signedOutAccess(req), scanData: [] });
    try {
      const library = libraryFor(req);
      const [sections, favorites, ratings] = await Promise.all([
        heresphereSections(library),
        library.favoriteIds({ unknownAsNull: true }),
        library.ratings({ unknownAsNull: true }),
      ]);
      const baseUrl = baseUrlOf(req);
      const tagDefinitions = Object.create(null);
      const scan = {
        ...toHereSphereScan(sections, {
          baseUrl,
          favorites: favorites ?? new Set(),
          ratings: ratings ?? new Map(),
          tagDefinitions,
        }),
        tagDefinitions,
        writeFavorite: canWrite(req.heresphereUser) && favorites !== null,
        writeRating: canWrite(req.heresphereUser) && ratings !== null,
        writeTags: false,
        writeHsJson: false,
      };
      return await sendHereSphereScan(req, res, scan, {
        access: accessFor(req),
        baseUrl,
        now: now(),
        ttlMs: grants.ttlMs,
      });
    } catch (error) {
      logger.error?.('HereSphere scan error:', error.message);
      return res.set('Retry-After', '10').status(503).json({ error: 'Failed to load scan data' });
    }
  }

  // Adds or removes the owner's favorite; answers what the favorite now is.
  async function saveFavorite(req, sceneId, wanted, current) {
    try {
      const userData = createOwnerUserData({
        request: playback.ownerRequest,
        coreHeaders: req.heresphereUser.coreHeaders,
        libraryId: await catalog.getLibraryId(),
        logger,
      });
      const outcome = await userData.setFavorite(sceneId, wanted);
      if (outcome === 'saved') return wanted;
      logger.warn?.('HereSphere favorite not saved:', outcome);
    } catch (error) {
      logger.warn?.('HereSphere favorite not saved:', error.message);
    }
    return current;
  }

  // Sets or clears the owner's rating; answers what the rating now is.
  async function saveRating(req, sceneId, wanted, current) {
    try {
      const userData = createOwnerUserData({
        request: playback.ownerRequest,
        coreHeaders: req.heresphereUser.coreHeaders,
        libraryId: await catalog.getLibraryId(),
        logger,
      });
      const outcome = await userData.setRating(sceneId, wanted);
      if (outcome === 'saved') return wanted;
      logger.warn?.('HereSphere rating not saved:', outcome);
    } catch (error) {
      logger.warn?.('HereSphere rating not saved:', error.message);
    }
    return current;
  }

  // Never perform subtitle lookups for scans or edits. A missing optional
  // service must not prevent playback. Issue only scene-bound Core URLs.
  async function subtitlesFor(req, scene) {
    const owner = ownerFor(req);
    if (!owner) return [];
    try {
      const libraryId = scene.library?.id || (await catalog.getLibraryId());
      if (!/^[a-zA-Z0-9-]+$/.test(libraryId) || !UUID.test(scene.id)) return [];
      const path = `/api/v1/libraries/${libraryId}/scenes/${scene.id}/subtitles`;
      const tracks = await owner.json(path);
      return (tracks?.items || [])
        .filter(
          (track) =>
            track.libraryId === libraryId && track.sceneId === scene.id && UUID.test(track.id)
        )
        .map((track) => ({
          language: track.language,
          name: track.label || track.language,
          path: `${path}/${track.id}/content`,
        }));
    } catch {
      return [];
    }
  }

  async function videoHandler(req, res) {
    // Any 2xx for a delete makes both clients discard their local entry.
    if (req.method === 'POST' && req.body?.deleteFile === true) {
      return res.status(403).json({ error: 'File deletion is disabled' });
    }
    if (!req.heresphereUser) return res.json({ access: signedOutAccess(req) });
    const wanted = favoriteEdit(req);
    const wantedRating = req.method === 'POST' ? heresphereRatingEdit(req.body) : undefined;
    if ((wanted !== null || wantedRating !== undefined) && !canWrite(req.heresphereUser)) {
      return res.status(403).json({ error: WRITES_OFF });
    }
    try {
      // Each viewer reads for their owner, so one viewer cannot use up another's probe share.
      const details = await catalog.getSceneDetails(req.params.sceneId, {
        actingAccount: req.heresphereUser.accountId,
      });
      if (!details?.scene) return res.status(404).json({ error: 'Scene not found' });
      const presentation = selectHeadsetPresentation(details.scene, HERESPHERE_CAPABILITIES);
      if (!selectHeadsetRendition(presentation)) {
        return res.status(404).json({ error: 'Scene media unavailable' });
      }
      const library = libraryFor(req);
      const needsMedia = req.method === 'POST' && req.body?.needsMediaSource !== false;
      // OpenXR sends just HereSphere/1.0. Use an explicit headset model
      // from the paired device label only when the client omits it.
      const detected = deovrDeviceKey(req.get('user-agent'));
      const model = req.heresphereUser.deviceName?.match(
        /\b(?:quest\s*(?:3s?|2|pro)|pico\s*4|vision\s*pro|visionos|win64|windows nt)\b/i
      );
      const deviceKey = detected === 'unknown' ? deovrDeviceKey(model?.[0]) : detected;
      // One favorites read that stops at this scene, and the rating; each null when Core cannot say.
      const [favoriteRead, rated, subtitles, rungs] = await Promise.all([
        library.isFavorite(details.scene.id),
        library.rating(details.scene.id),
        needsMedia ? subtitlesFor(req, details.scene) : [],
        needsMedia &&
          previewHeadsetRungs(
            details.scene,
            { deviceKey, capabilities: HERESPHERE_CAPABILITIES },
            (id, options) => playback?.previewScene?.(req, id, options)
          ),
      ]);
      let isFavorite = favoriteRead;
      // HereSphere may repeat the current value; only a change is written.
      if (wanted !== null && isFavorite !== wanted) {
        isFavorite = await saveFavorite(req, details.scene.id, wanted, isFavorite);
      }
      // Ratings are offered only when Core read this owner's rating (user data serves ratings).
      const writeRating = canWrite(req.heresphereUser) && rated !== null;
      let rating = rated?.rating ?? null;
      // HereSphere may repeat the current value; only a change is written.
      if (writeRating && wantedRating !== undefined && wantedRating !== rating) {
        rating = await saveRating(req, details.scene.id, wantedRating, rating);
      }
      const access = accessFor(req);
      const video = toHereSphereVideo(details, {
        access,
        isFavorite: Boolean(isFavorite),
        deviceKey,
        needsMedia,
        rungs,
        writeFavorite: canWrite(req.heresphereUser),
        rating,
        writeRating,
      });
      if (!video)
        return res.status(404).json({ error: 'This scene cannot be played in HereSphere' });
      video.tagDefinitions = Object.create(null);
      addHereSphereMetadata(video, video.tagDefinitions);
      video.writeHsJson = false;
      if (rated && rating === null) video.userRating = 0;
      if (subtitles.length) {
        video.subtitles = subtitles.map(({ name, language, path }) => ({
          name,
          language,
          url: access.subtitle(path, { durationMs: video.duration }),
        }));
      }
      return res.json(video);
    } catch (error) {
      if (error?.status === 404) return res.status(404).json({ error: 'Scene not found' });
      logger.error?.('HereSphere video error:', error.message);
      return res.status(500).json({ error: 'Failed to load video data' });
    }
  }

  const planner = createPlaybackEventPlanner({ now });

  // Saves what an event calls for, only while the owner has personalization on.
  async function savePlayback(coreHeaders, sceneId, writes) {
    const owner = { json: (path) => playback.ownerJson(coreHeaders, path) };
    if (!(await createHeadsetLibrary({ catalog, owner }).personalizationOn())) return;
    const userData = createOwnerUserData({
      request: playback.ownerRequest,
      coreHeaders,
      libraryId: await catalog.getLibraryId(),
      logger,
    });
    const outcomes = [];
    if (writes.history) {
      // A play's first entry names the scene; later writes keep what the plugin has.
      const details =
        writes.history.plays > 0
          ? historySceneDetails(
              (await catalog.listScenesByIds([sceneId]).catch(() => []))[0] || null
            )
          : {};
      outcomes.push(await userData.recordHistory(sceneId, { ...writes.history, ...details }));
    }
    if (writes.resume) {
      outcomes.push(
        await userData.putResume(sceneId, writes.resume.positionMs, writes.resume.durationMs)
      );
    }
    if (outcomes.some((outcome) => outcome !== 'saved')) {
      logger.warn?.('HereSphere playback not saved:', outcomes.join(', '));
    }
  }

  // HereSphere's playback events, posted to the event server its video data names.
  async function eventHandler(req, res) {
    if (identity?.authDisabled) return res.status(403).json({ error: WRITES_OFF });
    const event = readPlaybackEvent(req.body);
    if (!event) return res.status(400).json({ error: 'Invalid request' });
    let verified;
    try {
      verified = await verifyHeadsetGrant({
        grants,
        identity,
        req,
        grant: req.params.grant,
        protocol: 'heresphere',
        use: 'events',
      });
    } catch (error) {
      logger.error?.('HereSphere event error:', error.message);
      return res.status(500).json({ error: 'Request failed' });
    }
    if (verified.status === 'unavailable') {
      res.setHeader('Retry-After', '30');
      return res.status(503).json({ error: 'Device authentication is temporarily unavailable' });
    }
    if (verified.status === 'throttled') {
      res.setHeader('Retry-After', String(verified.retryAfterSeconds));
      return res.status(429).json({ error: THROTTLED });
    }
    if (verified.status !== 'ok' || !verified.coreHeaders || !playback?.ownerRequest) {
      return res.status(404).json({ error: 'Not found' });
    }
    const { claims, coreHeaders } = verified;
    // The length Core gave when the grant was made; never the app's.
    const durationMs = Math.max(0, Number(claims.delivery.durationMs) || 0);
    const writes = planner.plan(req.params.grant, event, durationMs);
    if (writes.history || writes.resume) {
      try {
        await savePlayback(coreHeaders, claims.sceneId, writes);
      } catch (error) {
        logger.warn?.('HereSphere playback not saved:', error.message);
      }
    }
    // HereSphere reads nothing back.
    return res.status(200).end();
  }

  router.param('sceneId', (req, res, next, value) =>
    UUID.test(value) ? next() : res.status(400).json({ error: 'Invalid scene ID' })
  );

  // HEAD answers the headers only: no sign-in, no library reads.
  router.head('/', (_req, res) => res.type('json').end());

  // Every other route shares the failed-login limiter; their HEAD goes to the GET handlers.
  const json = [limiter.gate, parseBody, resolveUser];
  for (const method of ['get', 'post']) {
    router[method]('/', ...json, libraryHandler);
    router[method]('/scan', ...json, scanHandler);
    router[method]('/v/:sceneId', ...json, videoHandler);
  }
  router.post('/auth', ...json, authHandler);
  // Events carry no credential: the grant in the path is the authority.
  router.post('/e/:grant', parseBody, eventHandler);

  // Nothing under /heresphere falls through to the web app.
  router.use((_req, res) => res.status(404).json({ error: 'Not found' }));
  // A body that is not JSON, or too large, still answers in JSON with the version header.
  router.use((error, _req, res, next) => {
    if (res.headersSent) return next(error);
    const status = Number(error?.status);
    if (status >= 400 && status < 500) return res.status(status).json({ error: 'Invalid request' });
    logger.error?.('HereSphere error:', error?.message);
    return res.status(500).json({ error: 'Request failed' });
  });

  return router;
}
