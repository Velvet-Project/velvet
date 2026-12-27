// The Hub's scene routes (/api/headset/v1): the scene panel, playback and its events, the owner's
// writes (favorite, studio follow, Continue Watching, history) and handoff to an external player.
// All act as the session. Mounted by headset-api-routes.js, whose error handler answers the
// errors thrown here.
import { DEOVR_MEDIA_GRANT_TTL_MS } from './deovr-protocol-routes.js';
import { createHeadsetLibrary, quietly } from './headset-library.js';
import { createHeadsetMediaAccess, verifyHeadsetGrant } from './headset-media-access.js';
import { HEADSET_EVENT, createPlaybackEventPlanner } from './headset-playback-events.js';
import { headsetSeekSheet } from './headset-scene-extras.js';
import {
  HeadsetRenewalUnavailableError,
  HeadsetSignedOutError,
  SESSION_OWNER,
} from './headset-session-core.js';
import { createOwnerUserData, historySceneDetails } from './headset-user-data.js';
import { PersonalDataUnavailableError } from './headset-v1-browse-routes.js';
import { toV1Panel, toV1Play, v1SeekTimeline } from './headset-v1-transform.js';

// Where the Hub posts playback events; each URL ends in a grant for one scene's events.
export const HEADSET_EVENTS_PATH = '/api/headset/v1/events';
// A viewing's events grant lasts the grants' 6-hour cap: they open no media, and a long pause or
// a quality switch keeps one viewing (one counted play).
export const HEADSET_VIEWING_LIFETIME_MS = DEOVR_MEDIA_GRANT_TTL_MS;
const VIEWING_MAX = 4096;
const UUID = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i;
// Core's external playback handle.
const HANDOFF_ID = /^[a-f0-9]{32}$/;
const CORE_CODE = /^[a-z0-9_]{1,64}$/;
const VIDEO_CODECS = new Set(['h264', 'hevc', 'vp9', 'av1']);
const MAX_DIMENSION = 16_384;
const MAX_HEVC_LEVEL = 63;
// Core's EntityFavoriteInput name limit.
const NAME_MAX = 120;
const TARGET_MAX = 200;
// The Hub's event types as planner codes. A seek is a pause, so it saves at once unless a write
// happened in the last 2 s.
const EVENT_CODES = Object.freeze({
  start: HEADSET_EVENT.play,
  progress: HEADSET_EVENT.play,
  pause: HEADSET_EVENT.pause,
  seek: HEADSET_EVENT.pause,
  end: HEADSET_EVENT.close,
});
// Core's handoff refusals the Hub shows as Core names them.
const HANDOFF_PASSED = new Set([409, 422, 429]);
// Web's own timeline reader takes at most this many characters (generatedAssetContent.ts).
const SEEK_TIMELINE_MAX = 1_000_000;
const CONTENT_LENGTH = 'content-length';
// The timeline read is optional, so a slow one gives no sheet rather than a slow panel.
const SEEK_TIMEOUT_MS = 4000;

const httpError = (status) => Object.assign(new Error(`headset request ${status}`), { status });
const isSessionError = (error) =>
  error instanceof HeadsetSignedOutError || error instanceof HeadsetRenewalUnavailableError;
const isObject = (value) => value !== null && typeof value === 'object' && !Array.isArray(value);
const isInteger = (value, min, max) => Number.isInteger(value) && value >= min && value <= max;

const uuidParam = (req, name) => {
  const value = req.params[name];
  if (!UUID.test(value)) throw httpError(400);
  return value;
};

/** The play body's measured limits, chosen quality and viewing; null when any part is invalid. */
function readPlayBody(body) {
  if (!isObject(body) || !isObject(body.limits)) return null;
  const { quality, viewing } = body;
  if (quality !== undefined && !(typeof quality === 'string' && UUID.test(quality))) return null;
  if (viewing !== undefined && !(typeof viewing === 'string' && viewing.length <= VIEWING_MAX)) {
    return null;
  }
  const { maxWidth, maxHeight, videoCodecs, maxHevcLevel } = body.limits;
  if (!isInteger(maxWidth, 1, MAX_DIMENSION) || !isInteger(maxHeight, 1, MAX_DIMENSION)) {
    return null;
  }
  if (
    !Array.isArray(videoCodecs) ||
    !videoCodecs.every((codec) => VIDEO_CODECS.has(codec)) ||
    new Set(videoCodecs).size !== videoCodecs.length
  ) {
    return null;
  }
  if (maxHevcLevel !== undefined && !isInteger(maxHevcLevel, 0, MAX_HEVC_LEVEL)) return null;
  return {
    qualityId: quality || '',
    viewing: viewing || '',
    limits: {
      maxWidth,
      maxHeight,
      videoCodecs: [...videoCodecs],
      ...(maxHevcLevel === undefined ? {} : { maxHevcLevel }),
    },
  };
}

/** An event body as the planner reads it, `{ event, timeMs }`; null when invalid. */
function readEvent(body) {
  const type = body?.type;
  const position = body?.positionMs;
  if (typeof type !== 'string' || !Object.hasOwn(EVENT_CODES, type)) return null;
  if (typeof position !== 'number' || !Number.isFinite(position) || position < 0) return null;
  return { event: EVENT_CODES[type], timeMs: Math.round(position) };
}

/** A trimmed name of 1 to 120 characters, or '' when there is none. */
const readName = (body) => {
  const name = typeof body?.name === 'string' ? body.name.trim() : '';
  return name.length <= NAME_MAX ? name : '';
};

/** A response's text, read up to `max` bytes; null when it is longer. */
async function readCappedText(response, max) {
  const reader = response.body?.getReader();
  if (!reader) return null;
  const chunks = [];
  let size = 0;
  for (;;) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > max) {
      await reader.cancel();
      return null;
    }
    chunks.push(value);
  }
  return Buffer.concat(chunks).toString('utf8');
}

const libraryPathOf = async (catalog) =>
  `/api/v1/libraries/${encodeURIComponent(await catalog.getLibraryId())}`;

// Panel, playback, events, personal writes and handoff (SP-01, SP-08, SP-11, SP-13, PD-01,
// PD-04, PD-08/09).
export function mountHeadsetSceneRoutes(
  router,
  { grants, identity, viewerOf, logger = console, now = () => Date.now() }
) {
  const authDisabled = Boolean(identity?.authDisabled);
  const planner = createPlaybackEventPlanner({ now });
  const handle = (answer) => async (req, res, next) => {
    try {
      return await answer(req, res);
    } catch (error) {
      return next(error);
    }
  };
  // Writes act as the session's owner, never with authentication off.
  const canWrite = (req) => !authDisabled && Boolean(req.headset.owner && req.headset.ownerRequest);
  const unavailable = (res) => {
    res.setHeader('Retry-After', '5');
    return res.status(503).json({ error: 'unavailable' });
  };

  const sceneDetails = async (req) => {
    const sceneId = uuidParam(req, 'sceneId');
    const details = await req.headset.catalog.getSceneDetails(sceneId, {
      actingAccount: req.headset.accountId,
    });
    if (!details?.scene) throw httpError(404);
    return details;
  };

  // The owner's resume point in ms; null when there is none or it cannot be read (ER-09).
  const resumeOf = async (req, sceneId) => {
    const { catalog, owner } = req.headset;
    if (!owner) return null;
    const point = await quietly(async () =>
      owner.json(`${await libraryPathOf(catalog)}/scenes/${encodeURIComponent(sceneId)}/resume`)
    );
    const position = Number(point?.positionMs);
    return point && Number.isFinite(position) && position >= 0 ? position : null;
  };

  // The panel's seek preview sheet; null when there is none or it cannot be read.
  const seekSheetOf = async (req, details) => {
    const timeline = v1SeekTimeline(details);
    if (!timeline) return null;
    const sheet = await quietly(async () => {
      const response = await req.headset.catalog.fetchResource(timeline, {
        signal: AbortSignal.timeout(SEEK_TIMEOUT_MS),
      });
      if (!response.ok || Number(response.headers.get(CONTENT_LENGTH)) > SEEK_TIMELINE_MAX) {
        await response.body?.cancel();
        return null;
      }
      const text = await readCappedText(response, SEEK_TIMELINE_MAX);
      return text === null ? null : headsetSeekSheet(text, timeline);
    });
    return sheet ?? null;
  };

  // This viewing's events URL from its first play, kept while it is still this session's own
  // grant for this scene and account; '' otherwise, so a fresh one is issued.
  const ownViewing = async (req, viewing, sceneId) => {
    const prefix = `${HEADSET_EVENTS_PATH}/`;
    if (!viewing.startsWith(prefix)) return '';
    const verified = await verifyHeadsetGrant({
      grants,
      identity,
      req,
      grant: viewing.slice(prefix.length),
      protocol: 'hub',
      use: 'events',
    });
    const claims = verified.status === 'ok' ? verified.claims : null;
    const viewer = viewerOf(req);
    const own =
      claims &&
      !claims.tokenId &&
      claims.sceneId === sceneId &&
      String(claims.userId) === viewer.userId &&
      claims.session === viewer.session &&
      claims.accountId === req.headset.accountId;
    return own ? viewing : '';
  };

  // Whether the owner follows a studio (a studio favorite); null when it cannot be read.
  const followsStudio = async (owner, studioId) => {
    const follows = await quietly(() => owner.json('/api/v1/favorites/studios'));
    return follows ? (follows.items || []).some((entry) => entry?.id === studioId) : null;
  };

  // Owner writes as the session (createOwnerUserData, which reads a thrown request as
  // 'unavailable'): a session that ends meanwhile is the answer instead.
  const asOwner = async (req, write) => {
    if (!canWrite(req)) throw new PersonalDataUnavailableError();
    const { catalog, ownerRequest } = req.headset;
    let ended = null;
    const request = async (...args) => {
      try {
        return await ownerRequest(...args);
      } catch (error) {
        if (isSessionError(error)) ended = error;
        throw error;
      }
    };
    const userData = createOwnerUserData({
      request,
      coreHeaders: SESSION_OWNER,
      libraryId: await catalog.getLibraryId(),
      logger,
    });
    const result = await write(userData);
    if (ended) throw ended;
    return result;
  };

  // A write's outcome: 503 when user data is off or unreachable (PD-09), 502 when not saved.
  const answerWrite = (res, outcome, body) => {
    if (outcome === 'saved') return body === undefined ? res.status(204).end() : res.json(body);
    if (outcome === 'unavailable') {
      return res.status(503).json({ error: 'personal_data_unavailable' });
    }
    return res.status(502).json({ error: 'not_saved' });
  };

  router.get(
    '/scenes/:sceneId',
    handle(async (req, res) => {
      const details = await sceneDetails(req);
      const { catalog, owner } = req.headset;
      const library = createHeadsetLibrary({ catalog, owner, logger });
      const sceneId = details.scene.id;
      const studioId = details.summary?.studios?.[0]?.id;
      const [favorite, studioFollowed, resumeMs, personalization, seek] = await Promise.all([
        owner ? library.isFavorite(sceneId) : null,
        owner && studioId ? followsStudio(owner, studioId) : null,
        resumeOf(req, sceneId),
        owner ? library.personalizationOn() : false,
        seekSheetOf(req, details),
      ]);
      return res.json(
        toV1Panel(details, { favorite, studioFollowed, resumeMs, personalization, seek })
      );
    })
  );

  // The Hub's measured limits only pick a device profile; Core's sealed grants keep their
  // ceilings. Media and event URLs are root-relative, so they share the Hub's origin.
  router.post(
    '/scenes/:sceneId/play',
    handle(async (req, res) => {
      const body = readPlayBody(req.body);
      if (!body) throw httpError(400);
      const { accountId } = req.headset;
      // A session grant without the account would play without the account's policy.
      if (!authDisabled && !accountId) return unavailable(res);
      const details = await sceneDetails(req);
      const { playable, reason } = toV1Panel(details);
      const viewer = viewerOf(req);
      const access = createHeadsetMediaAccess({
        grants,
        baseUrl: '',
        user: { userId: viewer.userId, tokenId: '', accountId },
        session: viewer.session,
        eventsPath: canWrite(req) ? HEADSET_EVENTS_PATH : '',
        eventsLifetimeMs: HEADSET_VIEWING_LIFETIME_MS,
      });
      const events =
        playable && canWrite(req) && body.viewing
          ? await ownViewing(req, body.viewing, details.scene.id)
          : '';
      const play = playable
        ? toV1Play(details, {
            access,
            limits: body.limits,
            qualityId: body.qualityId,
            resumeMs: await resumeOf(req, details.scene.id),
            events,
          })
        : null;
      if (!play)
        return res.status(422).json({ error: 'not_playable', reason: reason || 'no_file' });
      return res.json(play);
    })
  );

  // Saves what an event calls for unless its play is unrecorded, as HereSphere does. Only the
  // outcome names are logged.
  const savePlayback = async (req, sceneId, writes) => {
    const { catalog, ownerRequest } = req.headset;
    const read = (path) => ownerRequest(SESSION_OWNER, path);
    if (!(await planner.mayRecord(req.params.grant, read))) return;
    const outcomes = await asOwner(req, async (userData) => {
      const saved = [];
      if (writes.history) {
        // A play's first entry names the scene; later writes keep what the plugin has.
        const details =
          writes.history.plays > 0
            ? historySceneDetails(
                (await quietly(() => catalog.listScenesByIds([sceneId])))?.[0] || null
              )
            : {};
        saved.push(await userData.recordHistory(sceneId, { ...writes.history, ...details }));
      }
      if (writes.resume) {
        saved.push(
          await userData.putResume(sceneId, writes.resume.positionMs, writes.resume.durationMs)
        );
      }
      return saved;
    });
    if (outcomes.some((outcome) => outcome !== 'saved')) {
      logger.warn?.('Headset playback not saved:', outcomes.join(', '));
    }
  };

  // Playback events (PD-04), on the URL a play answer names. Only this session's own grant
  // opens them: its user and its session.
  router.post(
    '/events/:grant',
    handle(async (req, res) => {
      if (!canWrite(req)) throw new PersonalDataUnavailableError();
      const event = readEvent(req.body);
      if (!event) throw httpError(400);
      const viewer = viewerOf(req);
      const verified = await verifyHeadsetGrant({
        grants,
        identity,
        req,
        grant: req.params.grant,
        protocol: 'hub',
        use: 'events',
      });
      const claims = verified.status === 'ok' ? verified.claims : null;
      if (
        !claims ||
        claims.tokenId ||
        String(claims.userId) !== viewer.userId ||
        claims.session !== viewer.session ||
        claims.accountId !== req.headset.accountId
      ) {
        throw httpError(404);
      }
      // The length Core gave when the grant was made; never the Hub's.
      const durationMs = Math.max(0, Number(claims.delivery.durationMs) || 0);
      const writes = planner.plan(req.params.grant, event, durationMs);
      if (writes.history || writes.resume) await savePlayback(req, claims.sceneId, writes);
      // A dropped write still answers 204: the Hub reads nothing back.
      return res.status(204).end();
    })
  );

  for (const [method, on] of [
    ['put', true],
    ['delete', false],
  ]) {
    router[method](
      '/scenes/:sceneId/favorite',
      handle(async (req, res) => {
        const sceneId = uuidParam(req, 'sceneId');
        const outcome = await asOwner(req, (userData) => userData.setFavorite(sceneId, on));
        return answerWrite(res, outcome, { favorite: on });
      })
    );
    // A follow is a studio favorite, named as the panel shows it.
    router[method](
      '/studios/:studioId/follow',
      handle(async (req, res) => {
        const studioId = uuidParam(req, 'studioId');
        const name = on ? readName(req.body) : '';
        if (on && !name) throw httpError(400);
        const outcome = await asOwner(req, (userData) =>
          userData.setEntityFavorite('studios', studioId, on, on ? { name } : {})
        );
        return answerWrite(res, outcome, { followed: on });
      })
    );
  }

  // Hides a scene from Continue Watching; its resume point stays, as on Web.
  router.delete(
    '/lists/continue/:sceneId',
    handle(async (req, res) => {
      const sceneId = uuidParam(req, 'sceneId');
      return answerWrite(res, await asOwner(req, (userData) => userData.hideContinue(sceneId)));
    })
  );

  // The Hub asks before it clears.
  router.delete(
    '/history',
    handle(async (req, res) =>
      answerWrite(
        res,
        await asOwner(req, (userData) => userData.clearHistory(req.headset.accountId))
      )
    )
  );

  // Core's external playback as the session (SP-13). Request and response bodies are never
  // logged: a launch URL is a bearer capability, returned once.
  const handoffCall = async (req, path, options) => {
    if (!canWrite(req)) throw new PersonalDataUnavailableError();
    return req.headset.ownerRequest(SESSION_OWNER, path, options);
  };
  const handoffRefused = (res, answer) => {
    if (HANDOFF_PASSED.has(answer.status)) {
      const code = String(answer.json?.error?.code || '');
      const retryAfter = answer.headers?.get?.('retry-after');
      if (retryAfter) res.setHeader('Retry-After', retryAfter);
      return res.status(answer.status).json({ error: CORE_CODE.test(code) ? code : 'refused' });
    }
    if (answer.status === 400) return res.status(400).json({ error: 'invalid_request' });
    if (answer.status === 403 || answer.status === 404) {
      return res.status(404).json({ error: 'not_found' });
    }
    logger.warn?.('Headset handoff failed:', answer.status);
    return unavailable(res);
  };
  const ok = (answer) => answer.status >= 200 && answer.status < 300;

  router.get(
    '/handoff/targets',
    handle(async (req, res) => {
      const answer = await handoffCall(req, '/api/v1/playback-targets');
      if (!ok(answer)) return handoffRefused(res, answer);
      return res.json({
        items: (answer.json?.items || []).map((target) => ({
          id: String(target?.id || ''),
          name: String(target?.name || ''),
        })),
      });
    })
  );

  router.post(
    '/scenes/:sceneId/handoff',
    handle(async (req, res) => {
      const sceneId = uuidParam(req, 'sceneId');
      const { targetId, renditionId } = isObject(req.body) ? req.body : {};
      if (typeof targetId !== 'string' || !targetId || targetId.length > TARGET_MAX) {
        throw httpError(400);
      }
      if (
        renditionId !== undefined &&
        !(typeof renditionId === 'string' && UUID.test(renditionId))
      ) {
        throw httpError(400);
      }
      if (!canWrite(req)) throw new PersonalDataUnavailableError();
      if (!req.headset.accountId) return unavailable(res);
      const answer = await handoffCall(
        req,
        `/api/v1/scenes/${encodeURIComponent(sceneId)}/external-playback`,
        {
          method: 'POST',
          body: { targetId, ...(renditionId ? { renditionId } : {}), xrMode: 'immersive' },
        }
      );
      if (!ok(answer)) return handoffRefused(res, answer);
      const { id, launchUrl, expiresAt } = answer.json || {};
      return res.status(201).json({ id, launchUrl, expiresAt });
    })
  );

  // Revocation handles only; Core never lists launch URLs.
  router.get(
    '/handoffs',
    handle(async (req, res) => {
      const answer = await handoffCall(req, '/api/v1/external-playback');
      if (!ok(answer)) return handoffRefused(res, answer);
      return res.json({
        items: (answer.json?.items || []).map(({ id, targetId, sceneId, expiresAt } = {}) => ({
          id,
          targetId,
          sceneId,
          expiresAt,
        })),
      });
    })
  );

  router.delete(
    '/handoffs/:grantId',
    handle(async (req, res) => {
      const { grantId } = req.params;
      if (!HANDOFF_ID.test(grantId)) throw httpError(404);
      const answer = await handoffCall(req, `/api/v1/external-playback/${grantId}`, {
        method: 'DELETE',
      });
      if (!ok(answer)) return handoffRefused(res, answer);
      return res.status(204).end();
    })
  );
}
