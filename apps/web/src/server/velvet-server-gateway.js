import { hasVelvetAdministratorClaim } from '../platform/admin/adminAccessClaims.js';
import { Readable, Transform } from 'node:stream';
import { pipeline } from 'node:stream/promises';
import { parseRetryAfter } from '../platform/http/retryAfter.js';
import {
  createVelvetApiCache,
  invalidatesCatalogReads,
  isCacheableCatalogRead,
} from './velvet-api-cache.js';
import { gatewayRouteFor } from './velvet-gateway-routes.js';
import { fetchWithSessionRenewal } from './session-renewal.js';

const ALLOWED_METHODS = new Set(['GET', 'HEAD', 'POST', 'PUT', 'PATCH', 'DELETE']);
const DEFAULT_GATEWAY_TIMEOUT_MS = 30_000;
const DEFAULT_STASH_IMPORT_TIMEOUT_MS = 130_000;
const DEFAULT_STASH_IMPORT_APPLY_TIMEOUT_MS = 30 * 60_000;
const DEFAULT_TRANSFER_TIMEOUT_MS = 30 * 60_000;
const DEFAULT_MAX_RESPONSE_BYTES = 8 << 20;
const ENTITY_DIRECTORY_MAX_RESPONSE_BYTES = 32 << 20;
const DEFAULT_MAX_MEDIA_RESPONSE_BYTES = 512 << 20;
const SAFE_MEDIA_REQUEST_HEADERS = ['range', 'if-none-match', 'if-modified-since', 'if-range'];
const CLIENT_DEVICE_CLASSES = new Set([
  'web',
  'ios',
  'android',
  'macos',
  'tv',
  'xr',
  'protocol',
  'unknown',
]);
// Response headers a buffered API answer passes through to the browser. Core reports, on every
// user-data answer, the account's clear generations and the account the answer was made for;
// clients adopt the first and check the second.
// velvet-diagnostic-id: Core's own id for the request, the one problem reports name.
const SAFE_API_RESPONSE_HEADERS = [
  'velvet-clear-generations',
  'velvet-account',
  'velvet-diagnostic-id',
];
const SAFE_MEDIA_RESPONSE_HEADERS = [
  'velvet-playback-vod',
  'velvet-playback-init',
  'velvet-playback-segment',
  'accept-ranges',
  'cache-control',
  'content-disposition',
  'content-length',
  'content-range',
  'content-type',
  'etag',
  'last-modified',
];
export const isVelvetAdministrator = hasVelvetAdministratorClaim;

// forwardedRoute is the table entry the browser gateway forwards for a request, or null.
const forwardedRoute = (request) => {
  if (!ALLOWED_METHODS.has(request.method)) return null;
  const route = gatewayRouteFor(request);
  return route && route.tier !== 'native' ? route : null;
};
const isTransfer = (route) => route.timeout === 'transfer';

// The parser reads an empty JSON body as {}; its raw length tells that from a {} that was sent.
const emptyJsonBodies = new WeakSet();
export const noteEmptyJsonBody = (request, _response, raw) => {
  if (raw.length === 0) emptyJsonBodies.add(request);
};

const forwardsBody = (request) =>
  request.method === 'POST' ||
  request.method === 'PUT' ||
  request.method === 'PATCH' ||
  (request.method === 'DELETE' && request.originalUrl.endsWith('/bulk'));

// The parser leaves the body undefined when the client left before it was read, or when it is not
// JSON. Core would take a made-up {} as real values, so such a write must not be forwarded.
const isBodyMissing = (request) =>
  emptyJsonBodies.has(request) ||
  (request.body === undefined &&
    (request.headers?.['transfer-encoding'] !== undefined ||
      Number(request.headers?.['content-length']) > 0));

export const getVelvetServerOrigin = (value) => {
  if (typeof value !== 'string' || value.trim() === '') return null;

  const origin = new URL(value);
  if (!['http:', 'https:'].includes(origin.protocol)) {
    throw new Error('VELVET_SERVER_URL must use http or https');
  }
  if (origin.username || origin.password || origin.search || origin.hash) {
    throw new Error('VELVET_SERVER_URL must not contain credentials, a query, or a fragment');
  }
  if (origin.pathname !== '/' && origin.pathname !== '') {
    throw new Error('VELVET_SERVER_URL must be an origin without a path');
  }

  return origin.origin;
};

export const createVelvetServerGatewayRequest = (
  request,
  originValue,
  serverAuthorization = ''
) => {
  const origin = getVelvetServerOrigin(originValue);
  if (!origin) throw new Error('VELVET_SERVER_URL is not configured');
  const route = forwardedRoute(request);
  if (!route) throw new Error('Unsupported Velvet Server gateway request');
  const transfer = isTransfer(route);
  const headers = new Headers({ Accept: request.headers?.accept || 'application/json' });
  headers.set('Velvet-API-Version', 'v1');
  const deviceClass = request.headers?.['velvet-device-class'];
  if (typeof deviceClass === 'string' && CLIENT_DEVICE_CLASSES.has(deviceClass)) {
    headers.set('Velvet-Device-Class', deviceClass);
  }
  if (request.headers?.accept) headers.set('Accept', request.headers.accept);
  if (route.media) {
    for (const name of SAFE_MEDIA_REQUEST_HEADERS) {
      const value = request.headers?.[name];
      if (typeof value === 'string' && value.trim()) headers.set(name, value);
    }
  }
  if (route.revalidate) {
    const value = request.headers?.['if-none-match'];
    if (typeof value === 'string' && value.trim()) headers.set('If-None-Match', value);
  }
  if (request.requestId) headers.set('X-Request-ID', request.requestId);
  // Core redacts its own public name from problem reports; req.hostname already
  // applies the trusted-proxy rules, and Core only ever adds the name to what it redacts.
  if (route.publicHost && typeof request.hostname === 'string' && request.hostname) {
    headers.set('Velvet-Public-Host', request.hostname);
  }
  if (serverAuthorization) headers.set('Authorization', serverAuthorization);

  const hasBody = forwardsBody(request) && (transfer || request.body !== undefined);
  if (hasBody) {
    headers.set(
      'Content-Type',
      transfer ? request.headers?.['content-type'] || 'application/zip' : 'application/json'
    );
  }
  const body = hasBody ? (transfer ? request : JSON.stringify(request.body)) : undefined;

  return new Request(new URL(request.originalUrl, origin), {
    method: request.method,
    headers,
    ...(body === undefined ? {} : { body }),
    ...(transfer && hasBody ? { duplex: 'half' } : {}),
  });
};

const sendGatewayError = (response, status, code, message, requestId = '') =>
  response.status(status).json({ error: { code, message, requestId } });

const readBoundedResponse = async (upstream, limit) => {
  const declaredLength = Number(upstream.headers.get('content-length'));
  if (Number.isFinite(declaredLength) && declaredLength > limit) {
    await upstream.body?.cancel();
    throw new Error('Velvet Server response exceeds the gateway limit');
  }
  if (!upstream.body) return Buffer.alloc(0);

  const reader = upstream.body.getReader();
  const chunks = [];
  let size = 0;
  while (true) {
    const { done, value } = await reader.read();
    if (done) break;
    size += value.byteLength;
    if (size > limit) {
      await reader.cancel();
      throw new Error('Velvet Server response exceeds the gateway limit');
    }
    chunks.push(Buffer.from(value));
  }
  return Buffer.concat(chunks, size);
};

const streamBoundedMediaResponse = async (upstream, response, limit) => {
  const declaredLength = Number(upstream.headers.get('content-length'));
  if (Number.isFinite(declaredLength) && declaredLength > limit) {
    await upstream.body?.cancel();
    throw new Error('Velvet Server media response exceeds the gateway limit');
  }
  for (const name of SAFE_MEDIA_RESPONSE_HEADERS) {
    const value = upstream.headers.get(name);
    if (value) response.setHeader(name, value);
  }
  response.status(upstream.status);
  if (!upstream.body) {
    response.end();
    return;
  }
  let size = 0;
  const limiter = new Transform({
    transform(chunk, _encoding, callback) {
      size += chunk.length;
      if (size > limit)
        callback(new Error('Velvet Server media response exceeds the gateway limit'));
      else callback(null, chunk);
    },
  });
  await pipeline(Readable.fromWeb(upstream.body), limiter, response);
};

const streamOriginalResponse = async (upstream, response) => {
  for (const name of SAFE_MEDIA_RESPONSE_HEADERS) {
    const value = upstream.headers.get(name);
    if (value) response.setHeader(name, value);
  }
  response.status(upstream.status);
  if (!upstream.body) {
    response.end();
    return;
  }
  await pipeline(Readable.fromWeb(upstream.body), response);
};

export const createVelvetServerGateway = ({
  origin: originValue,
  serviceToken = '',
  fetchImpl = fetch,
  logger,
  timeoutMs = DEFAULT_GATEWAY_TIMEOUT_MS,
  stashImportTimeoutMs = DEFAULT_STASH_IMPORT_TIMEOUT_MS,
  stashImportApplyTimeoutMs = DEFAULT_STASH_IMPORT_APPLY_TIMEOUT_MS,
  transferTimeoutMs = DEFAULT_TRANSFER_TIMEOUT_MS,
  maxResponseBytes = DEFAULT_MAX_RESPONSE_BYTES,
  maxMediaResponseBytes = DEFAULT_MAX_MEDIA_RESPONSE_BYTES,
  cacheStore,
  cacheTtlSeconds = 15,
  refreshSessionAccessToken,
  expireSession,
}) => {
  let origin = null;
  let configurationError = null;
  try {
    origin = getVelvetServerOrigin(originValue);
  } catch (error) {
    configurationError = error;
  }
  const catalogCache = createVelvetApiCache({
    store: cacheStore,
    logger,
    ttlSeconds: cacheTtlSeconds,
  });

  return async (request, response) => {
    if (configurationError) {
      logger?.error('Velvet Server gateway configuration is invalid', {
        error: configurationError.message,
      });
      return sendGatewayError(
        response,
        503,
        'velvet_server_unavailable',
        'Velvet Server is not configured correctly.',
        request.requestId
      );
    }
    if (!origin) {
      return sendGatewayError(
        response,
        503,
        'velvet_server_unavailable',
        'Velvet Server is not configured.',
        request.requestId
      );
    }

    let upstreamRequest;
    const createUpstreamRequest = () => {
      const accessToken = request.session?.tokens?.access_token;
      const authorization =
        typeof accessToken === 'string' && accessToken.trim()
          ? `Bearer ${accessToken.trim()}`
          : typeof serviceToken === 'string' && serviceToken.trim()
            ? `Bearer ${serviceToken.trim()}`
            : '';
      return createVelvetServerGatewayRequest(request, origin, authorization);
    };
    try {
      upstreamRequest = createUpstreamRequest();
    } catch {
      return sendGatewayError(
        response,
        405,
        'method_not_allowed',
        'That administration operation is not supported.',
        request.requestId
      );
    }

    // createUpstreamRequest succeeded, so the request matched a forwarded table entry.
    const route = forwardedRoute(request);
    const transfer = isTransfer(route);
    if (!transfer && forwardsBody(request) && isBodyMissing(request)) {
      return sendGatewayError(
        response,
        400,
        'request_body_missing',
        'The request body is missing or is not JSON. Nothing was changed.',
        request.requestId
      );
    }
    const controller = new AbortController();
    let timedOut = false;
    let disconnected = false;
    const abortForDisconnect = () => {
      disconnected = true;
      controller.abort(new Error('Browser request disconnected'));
    };
    request.once?.('aborted', abortForDisconnect);
    response.once?.('close', abortForDisconnect);
    const timeout = setTimeout(
      () => {
        timedOut = true;
        controller.abort(new Error('Velvet Server gateway timed out'));
      },
      {
        transfer: transferTimeoutMs,
        stashApply: stashImportApplyTimeoutMs,
        stashPreview: stashImportTimeoutMs,
      }[route.timeout] ?? timeoutMs
    );

    try {
      const createUpstreamHeaders = () => {
        const headers = Object.fromEntries(upstreamRequest.headers.entries());
        if (route.media) {
          for (const name of SAFE_MEDIA_REQUEST_HEADERS) {
            const value = request.headers?.[name];
            if (typeof value === 'string' && value.trim()) headers[name] = value;
          }
        }
        return headers;
      };
      const fetchUpstream = async (signal) => {
        let sent = false;
        const send = async () => {
          if (sent) upstreamRequest = createUpstreamRequest();
          sent = true;
          const started = performance.now();
          try {
            return await fetchImpl(upstreamRequest, { signal, headers: createUpstreamHeaders() });
          } finally {
            if (response.locals?.entryStarted !== undefined)
              response.locals.upstreamMs =
                (response.locals.upstreamMs ?? 0) + performance.now() - started;
          }
        };
        const outcome = await fetchWithSessionRenewal({
          request,
          response,
          send,
          refreshSessionAccessToken,
          expireSession,
          logger,
          canReplay: !transfer || request.method === 'GET',
        });
        if (outcome.kind === 'renewal_unavailable') {
          return Response.json(
            {
              error: {
                code: 'session_renewal_unavailable',
                message: 'Sign-in could not be renewed right now. Please try again.',
              },
            },
            { status: 503, headers: { 'Retry-After': '5', 'Cache-Control': 'no-store' } }
          );
        }
        return outcome.upstream;
      };
      const responseLimit =
        route.responseLimit === 'entityDirectory'
          ? ENTITY_DIRECTORY_MAX_RESPONSE_BYTES
          : maxResponseBytes;
      if (isCacheableCatalogRead(request)) {
        const envelope = await catalogCache.getOrLoad(
          {
            request,
            authorization: upstreamRequest.headers.get('authorization') || '',
          },
          async () => {
            const sharedController = new AbortController();
            const sharedTimeout = setTimeout(() => {
              const timeoutError = new Error('Velvet Server gateway timed out');
              timeoutError.code = 'VELVET_UPSTREAM_TIMEOUT';
              sharedController.abort(timeoutError);
            }, timeoutMs);
            try {
              const upstream = await fetchUpstream(sharedController.signal);
              const body = await readBoundedResponse(upstream, responseLimit);
              const retryAfter =
                upstream.status >= 400
                  ? parseRetryAfter(upstream.headers.get('retry-after'))
                  : null;
              return {
                status: upstream.status,
                contentType: upstream.headers.get('content-type') || 'application/octet-stream',
                retryAfter: retryAfter?.value,
                upstreamRequestId: upstream.headers.get('x-request-id'),
                diagnosticId: upstream.headers.get('velvet-diagnostic-id'),
                body,
              };
            } catch (error) {
              if (sharedController.signal.reason?.code === 'VELVET_UPSTREAM_TIMEOUT') {
                const timeoutError = new Error('Velvet Server gateway timed out', {
                  cause: error,
                });
                timeoutError.code = 'VELVET_UPSTREAM_TIMEOUT';
                throw timeoutError;
              }
              throw error;
            } finally {
              clearTimeout(sharedTimeout);
            }
          }
        );
        if (envelope.contentType) response.setHeader('Content-Type', envelope.contentType);
        if (envelope.retryAfter) response.setHeader('Retry-After', envelope.retryAfter);
        if (envelope.upstreamRequestId) {
          response.setHeader('X-Request-ID', envelope.upstreamRequestId);
        }
        if (envelope.diagnosticId)
          response.setHeader('Velvet-Diagnostic-ID', envelope.diagnosticId);
        return response.status(envelope.status).send(envelope.body);
      }

      const upstream = await fetchUpstream(controller.signal);
      if (route.noStore) response.setHeader('Cache-Control', 'no-store');
      if (upstream.status >= 400) {
        const retryAfter = parseRetryAfter(upstream.headers.get('retry-after'));
        if (retryAfter) response.setHeader('Retry-After', retryAfter.value);
      }
      if (transfer && request.method === 'GET' && upstream.body) {
        const contentType = upstream.headers.get('content-type');
        const disposition = upstream.headers.get('content-disposition');
        if (contentType) response.setHeader('Content-Type', contentType);
        if (disposition) response.setHeader('Content-Disposition', disposition);
        response.status(upstream.status);
        await pipeline(Readable.fromWeb(upstream.body), response, { signal: controller.signal });
        return;
      }
      if (route.media === 'original') clearTimeout(timeout);
      if (route.media) {
        if (request.method === 'HEAD') {
          for (const name of SAFE_MEDIA_RESPONSE_HEADERS) {
            const value = upstream.headers.get(name);
            if (value) response.setHeader(name, value);
          }
          response.status(upstream.status).end();
          await upstream.body?.cancel();
          return;
        }
        if (route.media === 'original') {
          await streamOriginalResponse(upstream, response);
          return;
        }
        await streamBoundedMediaResponse(upstream, response, maxMediaResponseBytes);
        return;
      }
      const body = await readBoundedResponse(upstream, responseLimit);
      const contentType = upstream.headers.get('content-type');
      const upstreamRequestId = upstream.headers.get('x-request-id');
      if (contentType) response.setHeader('Content-Type', contentType);
      if (upstreamRequestId) response.setHeader('X-Request-ID', upstreamRequestId);
      for (const name of SAFE_API_RESPONSE_HEADERS) {
        const value = upstream.headers.get(name);
        if (value) response.setHeader(name, value);
      }
      if (route.revalidate) {
        // Core's validator, not Express's: a 304 is Core's answer for the body it would send.
        for (const name of ['etag', 'cache-control']) {
          const value = upstream.headers.get(name);
          if (value) response.setHeader(name, value);
        }
      }

      if (invalidatesCatalogReads(request, upstream.status)) await catalogCache.invalidate();

      // A rolling upgrade can briefly put a new gateway in front of old
      // Core. Public availability alone must never activate account sync.
      if (route.path === '/api/v1/system/info' && upstream.status === 200) {
        const info = JSON.parse(body.toString('utf8'));
        if (info?.userData && info.userData.consentRequired !== true) {
          info.userData = { enabled: info.userData.enabled === true, available: false };
          return response.status(200).send(Buffer.from(JSON.stringify(info)));
        }
      }
      return response.status(upstream.status).send(body);
    } catch (error) {
      if (disconnected && (!transfer || response.destroyed)) return;
      logger?.error('Velvet Server gateway request failed', {
        request_id: request.requestId,
        error: error?.message || String(error),
      });
      if (response.headersSent || response.writableEnded || (transfer && response.statusCode)) {
        if (!response.writableEnded && !response.destroyed) response.destroy?.(error);
        return;
      }
      const upstreamTimedOut = timedOut || error?.code === 'VELVET_UPSTREAM_TIMEOUT';
      return sendGatewayError(
        response,
        upstreamTimedOut ? 504 : 502,
        'velvet_server_unavailable',
        upstreamTimedOut
          ? 'Velvet Server did not respond in time.'
          : 'Velvet Server could not be reached.',
        request.requestId
      );
    } finally {
      clearTimeout(timeout);
      request.off?.('aborted', abortForDisconnect);
      response.off?.('close', abortForDisconnect);
    }
  };
};
