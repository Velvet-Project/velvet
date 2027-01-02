import crypto from 'crypto';
import { Readable } from 'stream';

import { answerPreparing, createFirstStreams } from '../../../server/protocol/first-stream.js';
import {
  createVelvetPlaybackClient,
  rewritePlaybackManifest,
} from '../../../server/protocol/velvet-playback-client.js';
import { HEADSET_HLS_HDR_FORMATS } from './deovr-devices.js';
import { HeadsetSignedOutError } from './headset-session-core.js';

const MEDIA_HEADERS = [
  'accept-ranges',
  'cache-control',
  'content-length',
  'content-range',
  'content-type',
  'etag',
  'last-modified',
];

// A session's states before it has published everything.
const PREPARING = new Set(['pending', 'running']);

const optionalDimension = (value, maximum) => {
  const parsed = Number.parseInt(String(value || ''), 10);
  return parsed > 0 ? Math.min(parsed, maximum) : 0;
};

const positiveNumber = (value) => {
  const number = Number(value);
  return Number.isFinite(number) && number > 0 ? number : 0;
};

// The bitrate Core is asked for. A protocol route seals its own (`sealed`); the request's query
// may only lower it, never raise it. Without a sealed bitrate the query
// chooses it, 80 Mbps by default. A whole number of bits a second, from 1000 (libx264 takes kbit/s,
// so less does not encode; a smaller positive value is that minimum, never unlimited) to 200 Mbps.
export function requestBitrate(sealed, requested) {
  const ceiling = positiveNumber(sealed);
  const asked = positiveNumber(requested);
  const chosen = ceiling ? (asked ? Math.min(ceiling, asked) : ceiling) : asked || 80_000_000;
  return Math.min(Math.max(Math.floor(chosen), 1000), 200_000_000);
}

// overrides lets a protocol route set the frame cap itself: DeoVR sends `viewport=`, never
// `screenWidth`, so its HLS rungs name their height.
// A projection the client renders itself can be named (`overrides.projection`, Core's exact
// presentation projection such as fisheye_200), so Core passes it through instead of deriving 2D.
export function immersiveCapabilities(req = {}, overrides = {}) {
  const query = { ...(req.query || {}) };
  if (overrides.maxWidth) query.screenWidth = overrides.maxWidth;
  if (overrides.maxHeight) query.screenHeight = overrides.maxHeight;
  const projections = ['rectilinear', 'equirectangular', 'fisheye'];
  if (overrides.projection && !projections.includes(overrides.projection)) {
    projections.push(overrides.projection);
  }
  return {
    containers: ['mp4', 'mkv', 'webm'],
    // A protocol route names its headset's codecs (DeoVR, deovr-devices.js); otherwise all four.
    videoCodecs: overrides.videoCodecs || ['h264', 'hevc', 'vp9', 'av1'],
    audioCodecs: ['aac', 'opus', 'ac3', 'eac3'],
    subtitleFormats: ['webvtt', 'vtt'],
    hdrFormats: HEADSET_HLS_HDR_FORMATS,
    // A headset that names no frame limit sends 0 (unknown), so Core
    // direct-plays 8K HEVC instead of converting it to fit 4096.
    maxWidth: optionalDimension(query.screenWidth || query.width, 8192),
    maxHeight: optionalDimension(query.screenHeight || query.height, 8192),
    maxBitrate: requestBitrate(overrides.maxBitrate, query.maxBitrate),
    maxFrameRate: positiveNumber(overrides.maxFrameRate),
    maxH264Level: positiveNumber(overrides.maxH264Level),
    maxHevcLevel: positiveNumber(overrides.maxHevcLevel),
    projections,
    stereoLayouts: ['mono', 'side_by_side', 'top_bottom'],
    // A protocol route can ask for one view mode only (DeoVR's one-eye picture: derived_2d).
    vrViewModes: overrides.vrViewModes || ['immersive', 'viewport_2d', 'derived_2d'],
    preferredSourceIds: [],
    allowRemux: true,
    allowTranscode: true,
    // A VR player (DeoVR) declares itself spatial VR, so Core can plan immersive playback.
    ...(overrides.devicePresentationClass
      ? { devicePresentationClass: overrides.devicePresentationClass }
      : {}),
  };
}

export function createImmersivePlaybackGateway({
  baseUrl,
  token,
  protocolBase,
  fetchImpl = globalThis.fetch,
  // A browser session's Core access (headset-session-media.js).
  sessionMedia = null,
  // Only with authentication off does a call without an owner run as the protocol service.
  authDisabled = false,
  firstStreams = createFirstStreams(),
} = {}) {
  const playback = createVelvetPlaybackClient({ baseUrl, token, fetchImpl });
  if (!String(token || '').trim()) throw new Error('Immersive playback requires a credential');

  // A session handle proves the session is the owner's. A protocol route also binds it to what
  // its grant opens (`binding`: the scene and the sealed delivery), so a handle made for one
  // rung, rendition or scene is refused with any other grant.
  const sign = (sessionId, userId, binding = '') => {
    const proof = crypto
      .createHmac('sha256', token)
      .update(`${String(userId)}\n${sessionId}${binding ? `\n${binding}` : ''}`)
      .digest('base64url');
    return `${sessionId}.${proof}`;
  };
  const verify = (value, userId, binding = '') => {
    const suppliedValue = String(value || '');
    const splitAt = suppliedValue.lastIndexOf('.');
    if (splitAt < 1) return null;
    const sessionId = suppliedValue.slice(0, splitAt);
    const supplied = Buffer.from(suppliedValue.slice(splitAt + 1));
    const expected = Buffer.from(sign(sessionId, userId, binding).slice(splitAt + 1));
    return supplied.length === expected.length && crypto.timingSafeEqual(supplied, expected)
      ? sessionId
      : null;
  };
  // Whom Core sees. A player's credential headers (DeoVR, HereSphere) make the protocol service's
  // call run as the credential's owner, revalidated by Core. A browser session (req.headsetSession)
  // calls with its own token, so its own policy, opens and playback sessions apply. Anything else
  // is refused, never run as the service.
  const coreFor = (req, res = req.res) => {
    const headers =
      req.deovrUser?.coreHeaders || req.heresphereUser?.coreHeaders || req.user?.coreHeaders;
    if (headers) return { client: playback, headers };
    if (authDisabled) return { client: playback, headers: {} };
    if (!req.headsetSession || !sessionMedia) throw new HeadsetSignedOutError('signed out');
    return {
      client: createVelvetPlaybackClient({
        baseUrl,
        // Replaced by the session's own token on every call.
        token: 'session',
        fetchImpl: sessionMedia.fetchFor(req.headsetSession, res),
      }),
      headers: {},
    };
  };
  const ownerId = (req) =>
    req.deovrUser?.userId || req.session?.user?.id || req.user?.id || 'immersive-local';
  // Who a stream is for: the person and the sign-in (player code or browser session) they use.
  const loginOf = (req) =>
    JSON.stringify([
      ownerId(req),
      req.deovrUser?.tokenId || '',
      req.headsetSession?.sessionID || '',
    ]);
  // What is played and how. Two headsets can use one player code, so there the link counts too: it
  // is made for one headset and never the same twice. A browser session is one headset's, and the
  // Hub's next try comes with a new link.
  const deliveryOf = (req, sceneId, options) => [
    req.headsetSession ? '' : req.deovrMediaGrant || '',
    sceneId,
    options,
    immersiveCapabilities(req, options),
    req.query,
  ];
  // Ends a session nobody asks for anymore, as whoever it was made for; their answer is long over.
  const endSession = (req) => {
    const { client, headers } = coreFor(req, { setHeader: () => undefined });
    return (sessionId) => client.revoke(sessionId, { headers });
  };
  const routeBase = (req) =>
    typeof protocolBase === 'function' ? protocolBase(req) : String(protocolBase || '/deovr');

  // One Core call as a player credential's owner: { status, headers, json }. Null without the
  // owner's headers, so it never runs as the protocol service.
  const ownerRequest = async (coreHeaders, path, { method = 'GET', body } = {}) => {
    if (!coreHeaders) return null;
    const upstream = await playback.fetchPath(path, {
      method,
      ...(body === undefined ? {} : { body }),
      headers: { Accept: 'application/json', ...coreHeaders },
    });
    const text = await upstream.text();
    let json;
    try {
      json = text ? JSON.parse(text) : null;
    } catch {
      json = null;
    }
    return { status: upstream.status, headers: upstream.headers, json };
  };
  // An owner read: the JSON, or an error carrying Core's status. Null without owner headers.
  const ownerJson = async (coreHeaders, path) => {
    const answer = await ownerRequest(coreHeaders, path);
    if (!answer) return null;
    if (answer.status < 200 || answer.status >= 300) {
      const error = new Error(`Velvet owner request failed (${answer.status})`);
      error.status = answer.status;
      throw error;
    }
    return answer.json;
  };

  const proxy = async (upstream, req, res, handle) => {
    res.status(upstream.status);
    for (const name of MEDIA_HEADERS) {
      const value = upstream.headers.get(name);
      if (value) res.setHeader(name, value);
    }
    if (req.method === 'HEAD' || !upstream.body) return res.end();
    const contentType = upstream.headers.get('content-type') || '';
    if (contentType.includes('mpegurl')) {
      const manifest = await upstream.text();
      if (Buffer.byteLength(manifest) > 8 * 1024 * 1024) {
        return res.status(502).json({ error: 'Playback manifest exceeded its supported size' });
      }
      res.removeHeader('content-length');
      return res.send(rewritePlaybackManifest(manifest, routeBase(req), handle));
    }
    await new Promise((resolve, reject) => {
      const stream = Readable.fromWeb(upstream.body);
      stream.once('error', reject);
      res.once('close', () => stream.destroy());
      res.once('finish', resolve);
      stream.pipe(res);
    });
  };

  const requestPlan = async (req, sceneId, options, previewOnly = false) => {
    const { client, headers } = coreFor(req);
    // A protocol route names the rendition itself (sealed in its grant); only a caller that
    // does not (the Hub) takes it from the query.
    const renditionId = Object.hasOwn(options, 'renditionId')
      ? options.renditionId
      : req.query?.renditionId;
    return client.createPlan(sceneId, {
      renditionId: String(renditionId || ''),
      capabilities: immersiveCapabilities(req, options),
      headers,
      xrMode: options.xrMode || '',
      flatEyeMode: options.flatEyeMode || '',
      previewOnly,
    });
  };

  const createSession = async (req, sceneId, options = {}) => {
    const plan = await requestPlan(req, sceneId, options);
    return { plan, handle: sign(plan.sessionId, ownerId(req)) };
  };

  return {
    createSession,
    previewScene: (req, sceneId, options) => requestPlan(req, sceneId, options, true),
    // Artwork and seek assets for a player, as its owner (the owner's image policy applies).
    fetchArtwork(req, path, { method = 'GET', headers = {} } = {}) {
      const core = coreFor(req);
      return core.client.fetchPath(path, { method, headers: { ...headers, ...core.headers } });
    },
    // Owner-scoped Core JSON (the player's own favorites, history, playlists, settings), read
    // with the player credential. Null without one: a browser session's user data is not here.
    async fetchOwnerJson(req, path) {
      if (!req.deovrUser?.coreHeaders && !req.user?.coreHeaders) return null;
      const core = coreFor(req);
      const upstream = await core.client.fetchPath(path, {
        headers: { Accept: 'application/json', ...core.headers },
      });
      if (!upstream.ok) {
        const error = new Error(`Velvet owner request failed (${upstream.status})`);
        error.status = upstream.status;
        throw error;
      }
      return upstream.json();
    },
    ownerRequest,
    ownerJson,
    // Asks Core for a rendition's seek video as the player's owner, so Core's per-credential
    // bounds apply. Resolves to the HTTP status (202 asked, 429 over a bound).
    async requestSeekVideo(req, sceneId, renditionId) {
      const core = coreFor(req);
      const upstream = await core.client.fetchPath(
        `/api/v1/scenes/${encodeURIComponent(sceneId)}/renditions/${encodeURIComponent(
          renditionId
        )}/seek-video`,
        { method: 'POST', headers: { Accept: 'application/json', ...core.headers } }
      );
      return {
        status: upstream.status,
        retryAfter: Number(upstream.headers.get('retry-after')) || 0,
      };
    },
    // The original file, inline with byte ranges, for players that decode it directly.
    async streamOriginal(req, res, sceneId, renditionId) {
      const headers = {};
      for (const name of ['range', 'if-range', 'if-none-match', 'if-modified-since']) {
        if (req.headers?.[name]) headers[name] = req.headers[name];
      }
      const core = coreFor(req);
      const upstream = await core.client.fetchPath(
        `/api/v1/scenes/${encodeURIComponent(sceneId)}/renditions/${encodeURIComponent(
          renditionId
        )}/media`,
        {
          method: req.method === 'HEAD' ? 'HEAD' : 'GET',
          headers: { ...headers, ...core.headers },
        }
      );
      await proxy(upstream, req, res, '');
    },
    async streamScene(req, res, sceneId, options = {}) {
      const userId = ownerId(req);
      const binding = String(options.binding || '');
      let handle = String(req.query?.playSessionId || '');
      let sessionId = verify(handle, userId, binding);
      // A bound request presents its own session or none: another handle is refused.
      if (!sessionId && handle && binding) {
        return res.status(404).json({ error: 'Playback session not found' });
      }
      const head = req.method === 'HEAD';
      const { client, headers } = coreFor(req);
      const login = loginOf(req);
      const ask = (id, waiting) =>
        client.fetchMaster(id, { method: head ? 'HEAD' : 'GET', headers, ...waiting });
      let upstream;
      if (sessionId) {
        upstream = await firstStreams.ready({ login, sessionId, ask, response: res });
      } else {
        ({ sessionId, upstream } = await firstStreams.open({
          login,
          delivery: deliveryOf(req, sceneId, options),
          start: async () => (await createSession(req, sceneId, options)).plan.sessionId,
          ask,
          end: endSession(req),
          response: res,
          head,
        }));
        handle = sign(sessionId, userId, binding);
      }
      if (!upstream) return undefined;
      if (upstream.preparing) return answerPreparing(res);
      return proxy(upstream, req, res, handle);
    },
    // options are the video's own plan options (projection, view mode), so a script session is
    // planned like the video it goes with and never needs a conversion Core cannot make.
    async streamTimedAction(req, res, sceneId, axis = 'stroke', options = {}) {
      const { client, headers } = coreFor(req);
      const { sessionId, upstream: script } = await firstStreams.open({
        login: loginOf(req),
        delivery: ['script', ...deliveryOf(req, sceneId, options)],
        start: async () => (await createSession(req, sceneId, options)).plan.sessionId,
        // Core lists a session's scripts from its first playlist on.
        ask: async (id, { signal }) => {
          let manifest;
          try {
            manifest = await client.getSession(id, { headers, signal });
          } catch (error) {
            if (error.status === 404) return { status: 404 };
            throw error;
          }
          // Core names the track's content `url` (PlaybackTimedActionResource). The DeoVR and Hub
          // script routes both read it here.
          const track = (manifest.timedActions || []).find((item) => item.axis === axis);
          const resource = /\/resources\/([^/?]+)/.exec(String(track?.url || ''))?.[1];
          if (resource) return { status: 200, resource };
          if (manifest.status === 'failed') return { status: 409 };
          const preparing = PREPARING.has(manifest.status) && !manifest.timedActions?.length;
          return { status: preparing ? 425 : 404 };
        },
        response: res,
      });
      if (!script) return undefined;
      if (script.preparing) return answerPreparing(res);
      if (!script.resource) {
        return script.status === 409
          ? res.status(409).json({ error: 'Timed action could not be prepared' })
          : res.status(404).json({ error: 'Timed action not found' });
      }
      const upstream = await client.fetchResource(sessionId, script.resource, {
        method: 'GET',
        headers,
      });
      return proxy(upstream, req, res, '');
    },
    async streamResource(req, res, sessionId, resourceId, { binding = '' } = {}) {
      const handle = String(req.query?.playSessionId || '');
      if (verify(handle, ownerId(req), String(binding || '')) !== sessionId) {
        return res.status(404).json({ error: 'Playback resource not found' });
      }
      const headers = {};
      for (const name of ['range', 'if-none-match', 'if-modified-since']) {
        if (req.headers[name]) headers[name] = req.headers[name];
      }
      const core = coreFor(req);
      const upstream = await core.client.fetchResource(sessionId, resourceId, {
        method: req.method === 'HEAD' ? 'HEAD' : 'GET',
        headers: { ...headers, ...core.headers },
      });
      await proxy(upstream, req, res, handle);
    },
  };
}
