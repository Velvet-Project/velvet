import { createHash } from 'node:crypto';

import { addressRateLimit } from './address-rate-limit.js';
import { parseTrustedProxies } from './pin-client-address.js';
import { gatewayRouteFor } from './velvet-gateway-routes.js';

// Velvet Server API requests take their budget from the gateway route table. The remaining
// patterns are Web's own runtime endpoints, which are not Velvet Server operations.
const PLAYBACK_READ = /^\/api\/(?:config|plugins)$/;
const admissionOf = (request) => {
  const pathname = request.originalUrl.split('?', 1)[0];
  if (pathname.startsWith('/api/v1/')) return gatewayRouteFor(request)?.admission ?? 'browse';
  const { method } = request;
  return (method === 'GET' || method === 'HEAD') && PLAYBACK_READ.test(pathname)
    ? 'playback'
    : 'browse';
};

// Personalization PIN verify attempts per client address. Velvet Server budgets incorrect PINs
// per principal and does not charge its own address budget to the gateway, so this is the
// per-address cap for everything the gateway forwards. Counts every attempt, right or wrong. The
// address is the direct TCP peer, or the forwarded client only behind an explicitly trusted proxy
// (pin-client-address.js), never req.ip.
export const PERSONALIZATION_PIN_ADDRESS_ATTEMPTS = 30;
export const PERSONALIZATION_PIN_ADDRESS_WINDOW_MS = 15 * 60_000;

// QuickConnect approvals (the six-digit code a TV shows) per client address. Velvet Server budgets
// them per account and leaves the per-address budget of gateway requests to this one, as for PINs.
// Matches Core's own per-address budget for direct callers.
export const DEVICE_APPROVAL_ADDRESS_ATTEMPTS = 30;
export const DEVICE_APPROVAL_ADDRESS_WINDOW_MS = 15 * 60_000;

// API request budgets per minute. Each class has a budget per client (one credential or browser
// session at one address) and a ceiling per address. A household or office behind one address
// gets a client budget per device, while the ceiling still caps an address that rotates
// credentials, which Web does not verify (Velvet Server does).
// - browse: catalog, account and admin requests;
// - media: thumbnails, stills and images, which a grid or Home screen asks for by the hundred;
// - playback: playback sessions, resume, history, client policy and library list.
// - details: scene metadata and related records fetched together on each switch.
// - fragments: HLS playlists and segment reads must not starve new plans. Players load minutes ahead
//   in pieces of one or two seconds, and one refused piece stops playback for good, so this only stops a
//   flood: it stays well above a viewer who jumps about without pause (api-admission-burst.test.js).
export const API_BUDGET_WINDOW_MS = 60_000;
export const API_BUDGETS = Object.freeze({
  browse: Object.freeze({ client: 300, address: 600 }),
  media: Object.freeze({ client: 1200, address: 2400 }),
  details: Object.freeze({ client: 240, address: 480 }),
  fragments: Object.freeze({ client: 6000, address: 24000 }),
  playback: Object.freeze({ client: 300, address: 600 }),
});

// The client a request comes from, as an opaque digest: its Authorization header (native apps and
// device tokens), else its signed-in browser session. Empty for anonymous requests, which share the
// address's anonymous bucket. Web only separates buckets with it; it never trusts it.
export const clientCredentialDigest = (request) => {
  const authorization = request.headers?.authorization;
  let credential = '';
  if (typeof authorization === 'string' && authorization.trim()) {
    credential = `authorization\0${authorization.trim()}`;
  } else if (request.session?.user && request.sessionID) {
    credential = `session\0${request.sessionID}`;
  }
  return credential
    ? createHash('sha256').update(credential, 'utf8').digest('hex').slice(0, 32)
    : '';
};

const refuse = (code, message) => (request, response, _next, options) => {
  // Seconds until the refusing bucket refills; express-rate-limit sets it when it sends headers.
  if (!response.getHeader('Retry-After')) {
    const reset = request.rateLimit?.resetTime;
    const seconds = reset
      ? Math.ceil((reset.getTime() - Date.now()) / 1000)
      : options.windowMs / 1000;
    response.setHeader('Retry-After', String(Math.max(1, Math.ceil(seconds))));
  }
  response.setHeader('Cache-Control', 'no-store');
  response.status(options.statusCode).json({
    error: { code, message, requestId: request.requestId || '' },
  });
};

// `browseMax`, `mediaMax` and `playbackMax` set one class's client budget and address ceiling to
// the same number (tests and small deployments); `budgets` sets them separately.
const withShorthands = (budgets, shorthands) =>
  Object.fromEntries(
    Object.entries(budgets).map(([name, budget]) => {
      const max = shorthands[name];
      return [name, max === undefined ? budget : { client: max, address: max }];
    })
  );

export const createApiRateLimiter = ({
  budgets: givenBudgets = API_BUDGETS,
  browseMax,
  mediaMax,
  playbackMax,
  windowMs = API_BUDGET_WINDOW_MS,
  personalizationPinMax = PERSONALIZATION_PIN_ADDRESS_ATTEMPTS,
  personalizationPinWindowMs = PERSONALIZATION_PIN_ADDRESS_WINDOW_MS,
  deviceApprovalMax = DEVICE_APPROVAL_ADDRESS_ATTEMPTS,
  deviceApprovalWindowMs = DEVICE_APPROVAL_ADDRESS_WINDOW_MS,
  // The gateway's parsed VELVET_WEB_TRUSTED_PROXIES list, or the setting's text.
  trustedProxies = '',
} = {}) => {
  const pinTrustedProxies =
    typeof trustedProxies === 'string' ? parseTrustedProxies(trustedProxies) : trustedProxies;
  const budgets = withShorthands(
    Object.fromEntries(
      Object.entries(API_BUDGETS).map(([name, budget]) => [
        name,
        { ...budget, ...givenBudgets[name] },
      ])
    ),
    {
      browse: browseMax,
      media: mediaMax,
      playback: playbackMax,
      details: playbackMax,
      fragments: playbackMax,
    }
  );
  const rateLimited = refuse('rate_limited', 'Too many requests. Please wait before trying again.');
  // An address already at its ceiling is refused before its client is looked at: rotated
  // credentials then add no client buckets, and a refusal there costs no client its budget. Below
  // the ceiling the client budget is checked first, so a request it refuses does not count against
  // the ceiling: one busy client cannot use up the budget its neighbors share. RateLimit headers
  // describe the client's own budget.
  const budget = ({ client, address }) => {
    const perClient = addressRateLimit({
      windowMs,
      max: client,
      trustedProxies: pinTrustedProxies,
      partition: (request) => `client:${clientCredentialDigest(request)}`,
      handler: rateLimited,
    });
    const perAddress = addressRateLimit({
      windowMs,
      max: address,
      trustedProxies: pinTrustedProxies,
      standardHeaders: false,
      handler: rateLimited,
    });
    const middleware = async (request, response, next) => {
      let spent;
      try {
        spent = (await perAddress.hitsFor(request)) >= address;
      } catch (error) {
        return next(error);
      }
      if (spent) return perAddress(request, response, next);
      return perClient(request, response, (error) =>
        error ? next(error) : perAddress(request, response, next)
      );
    };
    middleware.perClient = perClient;
    middleware.perAddress = perAddress;
    return middleware;
  };
  const classes = {
    browse: budget(budgets.browse),
    media: budget(budgets.media),
    details: budget(budgets.details),
    fragments: budget(budgets.fragments),
    playback: budget(budgets.playback),
  };
  const personalizationPin = addressRateLimit({
    windowMs: personalizationPinWindowMs,
    max: personalizationPinMax,
    trustedProxies: pinTrustedProxies,
    handler: refuse('personalization_pin_rate_limited', 'Too many PIN attempts; retry later.'),
  });
  const deviceApproval = addressRateLimit({
    windowMs: deviceApprovalWindowMs,
    max: deviceApprovalMax,
    trustedProxies: pinTrustedProxies,
    handler: refuse('quick_connect_rate_limited', 'Too many codes were entered; retry later.'),
  });
  // Route semantics select an independent budget, never grant authorization.
  // Keep upstream policy/ownership checks and the caller's auth middleware intact.
  const admit = (request, response, next) => {
    const admission = admissionOf(request);
    // The PIN verify and QuickConnect budgets apply on top of the browse budget.
    const extra =
      admission === 'personalizationPin'
        ? personalizationPin
        : admission === 'deviceApproval'
          ? deviceApproval
          : null;
    if (extra) {
      return classes.browse(request, response, (error) =>
        error ? next(error) : extra(request, response, next)
      );
    }
    return (classes[admission] ?? classes.browse)(request, response, next);
  };
  // The class budgets, for tests that look at what they hold.
  admit.classes = classes;
  return admit;
};
