// Grant-sealed headset URLs and their checks. Every headset protocol links media to the DeoVR
// router's /deovr/m/<grant>/... routes; each URL has its own grant sealing what it opens.
import { parseDeviceCredential } from '../../../server/device-identity.js';

export const HEADSET_MEDIA_BASE = '/deovr';
// A scene grant lasts the scene's duration plus this (the grants cap it at 6 hours).
export const HEADSET_SCENE_GRANT_SLACK_MS = 30 * 60 * 1000;
// The delivery kind of a grant that opens one scene's playback events and no media.
export const HEADSET_EVENTS_DELIVERY = 'events';

const REFUSED = Object.freeze({ status: 'refused' });

export function createHeadsetMediaAccess({
  grants,
  baseUrl,
  user,
  session = '',
  navigate = (url) => url,
  // Where this protocol takes playback events (HereSphere: /heresphere/e); none without it.
  eventsPath = '',
  // An events grant's lifetime; 0 keeps the scene's.
  eventsLifetimeMs = 0,
}) {
  const { userId, tokenId = '', credential = '', accountId = '' } = user;
  const root = String(baseUrl || '').replace(/\/$/, '');
  const media = `${root}${HEADSET_MEDIA_BASE}`;
  // A player credential's grant names its credential; a browser session's names its account.
  const grantFor = (claims) =>
    grants.issue({
      userId,
      tokenId,
      credential,
      session,
      accountId: tokenId ? '' : accountId,
      ...claims,
    });
  const sceneGrant = (sceneId, { durationMs = 0 } = {}, delivery = null, lifetimeMs = 0) =>
    grantFor({
      sceneId,
      delivery,
      lifetimeMs: lifetimeMs || Number(durationMs || 0) + HEADSET_SCENE_GRANT_SLACK_MS,
    });
  const sceneMedia = (sceneId, options, delivery) =>
    `${media}/m/${sceneGrant(sceneId, options, delivery)}`;
  return {
    navigate,
    icon: () => `${media}/Icon`,
    resource: (path, file) => (path ? `${media}/m/${grantFor({ path })}/resource/${file}` : null),
    subtitle: (path, { durationMs = 0 } = {}) =>
      `${media}/m/${grantFor({ path, lifetimeMs: durationMs + HEADSET_SCENE_GRANT_SLACK_MS })}/resource/subtitle.vtt`,
    original: (sceneId, renditionId, extension, options) =>
      `${sceneMedia(sceneId, options, { kind: 'original', renditionId })}/original/${sceneId}/${renditionId}/video.${extension}`,
    hls: (sceneId, renditionId, height, stream, options) =>
      `${sceneMedia(sceneId, options, {
        kind: 'hls',
        renditionId,
        height,
        maxWidth: stream.maxWidth,
        maxBitrate: stream.maxBitrate,
        fps: stream.fps,
        ...(stream.hevcOnly ? { hevcOnly: true } : {}),
        ...(stream.maxHevcLevel === undefined ? {} : { maxHevcLevel: stream.maxHevcLevel }),
        projection: stream.projection,
        mode: stream.mode,
        device: stream.device,
      })}/hls/${sceneId}/${renditionId}/${height}/${stream.projection}/${stream.mode}/${stream.device}/master.m3u8`,
    funscript: (sceneId, renditionId, axis, stream, options) =>
      `${sceneMedia(sceneId, options, {
        kind: 'funscript',
        renditionId,
        axis,
        projection: stream.projection,
        mode: stream.mode,
      })}/funscript/${sceneId}?${new URLSearchParams({
        renditionId,
        axis,
        projection: stream.projection,
        mode: stream.mode,
      })}`,
    // The event server: a grant for this scene's events only, sealing Core's length for it.
    playbackEvents: (sceneId, options = {}) =>
      eventsPath
        ? `${root}${eventsPath}/${sceneGrant(
            sceneId,
            options,
            {
              kind: HEADSET_EVENTS_DELIVERY,
              durationMs: Math.max(0, Math.round(Number(options.durationMs) || 0)),
            },
            eventsLifetimeMs
          )}`
        : null,
  };
}

// Whether a browser session still exists and is the grant's user's: one read of the session
// store (express-session sets req.sessionStore on every request it handles). Without a store
// nothing can be checked, so the grant is refused.
export const browserSessionAlive = (req, sessionId, userId) =>
  new Promise((resolve) => {
    const store = req?.sessionStore;
    if (!store || typeof store.get !== 'function') return resolve(false);
    try {
      store.get(sessionId, (error, data) =>
        resolve(!error && String(data?.user?.id || '') === String(userId))
      );
    } catch {
      resolve(false);
    }
  });

/**
 * Checks a headset grant: signature, expiry and format 2; its binding (a player credential,
 * verified again through Core as `protocol`, or a live browser session; neither only with
 * authentication off); and its use. A media grant never opens playback events, and an events
 * grant (`use: 'events'`: one scene, no path) never opens media.
 */
export async function verifyHeadsetGrant({
  grants,
  identity,
  req,
  grant,
  protocol,
  use = 'media',
}) {
  const claims = grants.verify(grant);
  // A format 1 grant (an older video JSON, at most 6 hours old) opens nothing.
  if (!claims || claims.version < 2) return REFUSED;
  const events = claims.delivery?.kind === HEADSET_EVENTS_DELIVERY;
  if (use === 'events' ? !events || claims.path || !claims.sceneId : events) return REFUSED;
  // With authentication on, a grant names a player credential or a browser session, which
  // lasts only while the session does; a grant naming neither was issued with it off.
  if (!identity?.authDisabled) {
    if (!claims.tokenId && !claims.session) return REFUSED;
    if (claims.session && !(await browserSessionAlive(req, claims.session, claims.userId))) {
      return REFUSED;
    }
  }
  if (!claims.tokenId) return { status: 'ok', claims, coreHeaders: undefined };
  const credential = parseDeviceCredential(claims.credential);
  if (!credential) return REFUSED;
  const result = await identity.resolveCredential(credential, null, { protocol, req });
  if (result.status === 'unavailable') return { status: 'unavailable' };
  if (result.status === 'throttled') {
    return { status: 'throttled', retryAfterSeconds: result.retryAfterSeconds };
  }
  if (result.status !== 'authenticated' || result.actor.tokenId !== claims.tokenId) return REFUSED;
  return { status: 'ok', claims, coreHeaders: result.actor.coreHeaders };
}
