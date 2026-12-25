import http from 'node:http';
import https from 'node:https';
import { pipeline } from 'node:stream';
import { constants, createGzip } from 'node:zlib';
import { withoutForwardedHeaders } from './client-address.js';
import { requestLogger } from './logger.js';
import { invalidatesCatalogReads } from './velvet-api-cache.js';
import { getVelvetServerOrigin } from './velvet-server-gateway.js';

const API_PATH = /^\/api\/v1(?:\/|\?|$)/;
// Deliberately narrow: a native player cannot add Web cookies or version headers.
// Server validates these scene-scoped capabilities, not an anonymous API session.
const PLAYBACK_GRANT_PATH =
  /^\/api\/v1\/playback-grants\/[A-Za-z0-9_-]{43}\/(?:video\.json|media\.mp4)$/;
const DEVICE_LINK_PATH =
  /^\/api\/v1\/timed-action-links\/[A-Za-z0-9_-]{43}\/script\.(?:funscript|csv)$/;
const DEVICE_DOWNLOAD_PATH =
  /^\/api\/v1\/device-download-files\/[A-Za-z0-9_-]{43}\/(?:master\.m3u8|[0-9a-f]{32})$/;
const CAPABILITY_PATHS = [
  {
    prefix: '/api/v1/protocol-resources/',
    path: /^\/api\/v1\/protocol-resources\/[A-Za-z0-9_-]{43}$/,
    message: 'Resource link unavailable.',
  },
  {
    prefix: '/api/v1/playback-grants/',
    path: PLAYBACK_GRANT_PATH,
    message: 'Playback link unavailable.',
  },
  {
    prefix: '/api/v1/timed-action-links/',
    path: DEVICE_LINK_PATH,
    message: 'The device link is unavailable.',
  },
  {
    prefix: '/api/v1/device-download-files/',
    path: DEVICE_DOWNLOAD_PATH,
    message: 'The download link is unavailable.',
  },
];
// Catalog and list reads that hold no credentials. Everything else stays uncompressed: a token,
// pairing code or grant must not share a compressed body with input someone else chose (BREACH).
const COMPRESSIBLE_PATHS = [
  /^\/api\/v1\/(?:system\/info|libraries|history|continue|clips)$/,
  /^\/api\/v1\/(?:favorites|playlists)(?:\/[^/]+)?$/,
  /^\/api\/v1\/entities\/[^/]+$/,
  /^\/api\/v1\/scenes\/[^/]+(?:\/(?:files|markers|relationships\/[^/]+))?$/,
  /^\/api\/v1\/libraries\/[^/]+(?:\/(?:search|favorites|continue|account-recommendations|recommendations|featured-categories))?$/,
  /^\/api\/v1\/libraries\/[^/]+\/(?:scenes|entities)(?:\/[^/]+\/recommendations)?$/,
  /^\/api\/v1\/libraries\/[^/]+\/(?:entities|entity-directory|galleries)(?:\/[^/]+)?$/,
];
// Core declares a length only for bodies up to about this size; longer ones are chunked.
const MIN_COMPRESSED_BYTES = 2048;
const GZIP_OPTIONS = {
  // Level 4 costs about twice the CPU for 7% fewer bytes.
  level: 3,
  // Pass on each part Core sends instead of holding it back for a fuller block.
  flush: constants.Z_SYNC_FLUSH,
};
const HOP_HEADERS = [
  'connection',
  'keep-alive',
  'proxy-authenticate',
  'proxy-authorization',
  'te',
  'trailer',
  'transfer-encoding',
  'upgrade',
];

const forwardedHeaders = (headers, response = false) => {
  const excluded = new Set([
    ...HOP_HEADERS,
    ...String(headers.connection ?? '')
      .toLowerCase()
      .split(',')
      .map((name) => name.trim()),
    // Velvet-Acting-Account is the gateway's own to set; a client never sends it on.
    ...(response ? ['set-cookie'] : ['host', 'cookie', 'expect', 'velvet-acting-account']),
  ]);
  // Forwarded headers never pass through, either way (client-address.js owns them).
  return Object.fromEntries(
    Object.entries(withoutForwardedHeaders(headers)).filter(([name]) => !excluded.has(name))
  );
};

// Sets the headers a compressible answer needs and returns whether to gzip its body.
const negotiateGzip = (request, requestTarget, status, headers) => {
  if (
    !['GET', 'HEAD'].includes(request.method) ||
    ![200, 304].includes(status) ||
    !COMPRESSIBLE_PATHS.some((path) => path.test(requestTarget.split('?', 1)[0])) ||
    (status === 200 && !/^application\/json\s*(?:;|$)/i.test(headers['content-type'] ?? '')) ||
    headers['content-encoding'] ||
    headers['content-disposition'] ||
    /\bno-transform\b/i.test(headers['cache-control'] ?? '')
  ) {
    return false;
  }
  if (!/(?:^|,)\s*(?:\*|accept-encoding)\s*(?:,|$)/i.test(headers.vary ?? '')) {
    headers.vary = headers.vary ? `${headers.vary}, Accept-Encoding` : 'Accept-Encoding';
  }
  const weakEtag = headers.etag?.startsWith('"') ? `W/${headers.etag}` : headers.etag;
  if (status === 304) {
    // Name the tag the client holds, or its cache may not refresh the stored answer.
    if (weakEtag && request.headers['if-none-match']?.includes(weakEtag)) headers.etag = weakEtag;
    return false;
  }
  if (
    request.method === 'HEAD' ||
    request.headers.range ||
    Number(headers['content-length']) <= MIN_COMPRESSED_BYTES ||
    !request.headers['accept-encoding'] ||
    request.acceptsEncodings('gzip') !== 'gzip'
  ) {
    return false;
  }
  if (weakEtag) headers.etag = weakEtag;
  delete headers['content-length'];
  headers['content-encoding'] = 'gzip';
  return true;
};

// A path is canonical when Velvet Server's router reads it as written: every percent escape is
// well formed and decodes to neither an unreserved character (RFC 3986: letters, digits, - . _ ~)
// nor a path separator, and no segment is empty, '.' or '..', and no backslash appears.
const UNRESERVED_OR_SEPARATOR = /^[A-Za-z0-9\-._~/\\]$/;
export const isCanonicalApiPath = (originalUrl = '') => {
  const path = String(originalUrl).split('?', 1)[0];
  if (path.includes('\\')) return false;
  for (const match of path.matchAll(/%(.{0,2})/g)) {
    if (!/^[0-9A-Fa-f]{2}$/.test(match[1])) return false;
    if (UNRESERVED_OR_SEPARATOR.test(String.fromCharCode(parseInt(match[1], 16)))) return false;
  }
  // Only a trailing slash may leave an empty segment.
  const segments = path.split('/').slice(1);
  return segments.every((segment, index) =>
    segment === '' ? index === segments.length - 1 : segment !== '.' && segment !== '..'
  );
};

// Velvet Server's largest accepted request body is 90 MiB (extension packages, Stash imports).
export const DEFAULT_NATIVE_API_MAX_BODY_BYTES = 96 * 1024 * 1024;

// This is transport only: Velvet Server is the authentication and authorization boundary for
// every `Velvet-API-Version: v1` request — Web never attaches a session, gateway token or
// allowlist decision here, and never borrows Web credentials. Web still protects itself:
// versioned passthrough goes through the shared API admission (rate limits) and a body cap,
// and successful catalog mutations advance the gateway's catalog cache generation so browser
// reads served from `velvet-api-cache` cannot go stale after a native write.
// Mount before session handling and body parsers so native requests remain stateless streams.
// Native transport covers long import/restore commands too, matching Web's longest allowance.
export const createNativeApiProxy = ({
  origin: originValue,
  mediaLan = false,
  timeoutMs = 30 * 60_000,
  admission = null,
  maxBodyBytes = DEFAULT_NATIVE_API_MAX_BODY_BYTES,
  invalidateCatalog = null,
}) => {
  const origin = getVelvetServerOrigin(originValue);
  return (request, response, next) => {
    // Only the optional probe needs the Server instance. Ordinary Web health
    // checks stay independent. Never forward client credentials or a supplied URL.
    if (
      mediaLan &&
      origin &&
      request.method === 'GET' &&
      request.originalUrl === '/healthz' &&
      request.headers['velvet-lan-probe'] === '1'
    ) {
      const probe = async () => {
        try {
          const result = await fetch(new URL('/healthz', origin), {
            headers: { 'Velvet-LAN-Probe': '1' },
            redirect: 'error',
            signal: AbortSignal.timeout(900),
          });
          const instance = result.headers.get('Velvet-LAN-Instance');
          await result.body?.cancel();
          if (result.status === 200 && /^[A-Z2-7]{26}$/.test(instance ?? '')) {
            response.set('Velvet-LAN-Instance', instance);
          }
        } catch {
          // No confirmation means normal routing.
        }
        response.set('Cache-Control', 'no-store');
        next();
      };
      if (admission)
        return admission(request, response, (error) => (error ? next(error) : probe()));
      return probe();
    }
    const capability = CAPABILITY_PATHS.find(({ prefix }) =>
      request.originalUrl.startsWith(prefix)
    );
    const isGrant =
      Boolean(capability?.path.test(request.originalUrl)) &&
      ['GET', 'HEAD'].includes(request.method);
    // Reserved capability paths must never reach Web request logging or login redirects.
    if (capability && !isGrant) {
      response.set('Cache-Control', 'private, no-store');
      return response
        .status(404)
        .json({ error: { code: 'playback_not_found', message: capability.message } });
    }
    if (
      !isGrant &&
      (request.headers['velvet-api-version'] !== 'v1' || !API_PATH.test(request.originalUrl))
    ) {
      return next();
    }
    const fail = (status, code, message) => {
      if (response.destroyed || response.writableEnded) return;
      if (response.headersSent) return response.destroy();
      response
        .status(status)
        .json({ error: { code, message, requestId: request.requestId || '' } });
    };
    // Admission classifies this request target, and exactly these bytes are forwarded. A raw '#'
    // is refused: URL parsing would drop the fragment and forward another path than the one
    // admission classified. Velvet Server routes on the decoded, cleaned path, so a path whose
    // encoding Server would read as another route (an encoded unreserved character or separator,
    // a dot or empty segment) could slip past a route's own budget, and is refused too.
    const requestTarget = request.originalUrl;
    if (requestTarget.includes('#') || (!isGrant && !isCanonicalApiPath(requestTarget))) {
      return fail(400, 'invalid_request', 'Invalid API path.');
    }
    if (!isGrant) {
      // Mounted before Web's own request logging: a canonical native API request gets its request
      // ID (which its API errors carry) and its request log here. Capability links, whose paths
      // hold their tokens, and refused spellings of them never reach request logging.
      requestLogger(request, response, () => {});
    }
    // Capability links keep their dedicated, unthrottled media path; versioned API calls are
    // admitted through the same rate limits as the rest of Web's API surface.
    if (!isGrant && admission) {
      return admission(request, response, (error) =>
        error ? next(error) : forward(request, response, fail, isGrant, requestTarget)
      );
    }
    return forward(request, response, fail, isGrant, requestTarget);
  };

  function forward(request, response, fail, isGrant, requestTarget) {
    if (!origin) return fail(503, 'velvet_server_unavailable', 'Velvet Server is not configured.');
    const declaredLength = Number(request.headers['content-length']);
    if (Number.isFinite(declaredLength) && declaredLength > maxBodyBytes) {
      return fail(413, 'payload_too_large', 'Request body is too large.');
    }

    let target;
    try {
      if (!requestTarget.startsWith('/') || requestTarget.includes('#'))
        throw new Error('Invalid native API path');
      target = new URL(requestTarget, origin);
      const decodedPath = decodeURIComponent(target.pathname);
      if (
        target.origin !== origin ||
        !API_PATH.test(target.pathname) ||
        !API_PATH.test(decodedPath) ||
        decodedPath.includes('\\') ||
        decodedPath.split('/').some((segment) => segment === '..' || segment === '.')
      ) {
        throw new Error('Invalid native API path');
      }
    } catch {
      return fail(400, 'invalid_request', 'Invalid API path.');
    }

    const transport = target.protocol === 'https:' ? https : http;
    const headers = forwardedHeaders(request.headers);
    if (isGrant) delete headers.authorization;
    // Core redacts its own public name from problem reports: the host the app
    // reached, as the trusted-proxy rules read it, never one the client wrote.
    delete headers['velvet-public-host'];
    if (requestTarget.startsWith('/api/v1/problem-reports') && request.hostname) {
      headers['velvet-public-host'] = request.hostname;
    }
    let upstream;
    try {
      // The path is the request target admission classified, byte for byte; the URL above only
      // checked it and names the origin.
      upstream = transport.request({
        protocol: target.protocol,
        hostname: target.hostname.replace(/^\[(.*)\]$/, '$1'),
        port: target.port || undefined,
        path: requestTarget,
        method: request.method,
        headers,
      });
    } catch {
      return fail(400, 'invalid_request', 'Invalid API path.');
    }
    const abort = () => upstream.destroy();
    request.once('aborted', abort);
    response.once('close', abort);
    upstream.setTimeout(timeoutMs, () => {
      fail(504, 'velvet_server_unavailable', 'Velvet Server did not respond in time.');
      upstream.destroy();
    });
    upstream.once('error', () => {
      fail(502, 'velvet_server_unavailable', 'Velvet Server could not be reached.');
    });
    upstream.once('close', () => {
      request.off('aborted', abort);
      response.off('close', abort);
    });
    upstream.once('response', (incoming) => {
      if (invalidateCatalog && invalidatesCatalogReads(request, incoming.statusCode)) {
        Promise.resolve()
          .then(() => invalidateCatalog())
          .catch(() => {});
      }
      const responseHeaders = forwardedHeaders(incoming.headers, true);
      // Never cache bearer device and download links.
      if (DEVICE_LINK_PATH.test(requestTarget) || DEVICE_DOWNLOAD_PATH.test(requestTarget))
        responseHeaders['cache-control'] = 'private, no-store';
      const gzip =
        !isGrant && negotiateGzip(request, requestTarget, incoming.statusCode, responseHeaders);
      response.writeHead(incoming.statusCode, responseHeaders);
      // Destroys all three on a failure at either end, so a cut answer never looks complete.
      if (gzip) return pipeline(incoming, createGzip(GZIP_OPTIONS), response, () => {});
      incoming.once('error', () => response.destroy());
      incoming.pipe(response);
    });
    let receivedBytes = 0;
    const enforceBodyCap = (chunk) => {
      receivedBytes += chunk.length;
      if (receivedBytes <= maxBodyBytes) return;
      request.off('data', enforceBodyCap);
      request.unpipe(upstream);
      upstream.destroy();
      fail(413, 'payload_too_large', 'Request body is too large.');
      request.resume();
    };
    request.on('data', enforceBodyCap);
    request.pipe(upstream);
  }
};
