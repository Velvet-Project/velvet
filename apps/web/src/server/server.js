import express, { Router } from 'express';
import compression from 'compression';
import session from 'express-session';
import helmet from 'helmet';
import http from 'node:http';
import https from 'https';
import path from 'path';
import { fileURLToPath } from 'url';
import { createApiRateLimiter } from './api-admission.js';
import { configureHttp3Advertisement } from './http3.js';
// Dynamic import for openid-client compatibility
import redisClient from './redis.js';
import { sessionProtection } from './session-protection.js';
import KeyValueSessionStore from './session-store.js';
import { configureServerStorage, serverStorage } from './storage-boundary.js';
import { createCoreDeviceCredentials } from './core-device-credentials.js';
import {
  applyGatewayTrust,
  clientAddressKey,
  describeGatewayTrust,
  gatewayTrustFromEnv,
  publicPeerWarning,
  retiredTrustProxyWarning,
} from './client-address.js';
import { createDeviceTokenRouter } from './device-token-routes.js';
import logger from './logger.js';
import { logBrowserRequest } from '../modules/webxr/server/deovr-request-logging.js';
import {
  DEVELOPMENT_BROWSER_USER,
  createDeviceIdentity,
  resolveRequestUser,
  resolveRequestUserId,
} from './device-identity.js';
import { sessionUserWithAccountPin } from './account-pin.js';
import { resolveAuthMode } from './auth-mode.js';
import {
  createAdministratorAuth,
  administratorLoginHandler,
  administratorSessionMiddleware,
} from './administrator-auth.js';
import {
  SESSION_COOKIE_NAME,
  SESSION_COOKIE_OPTIONS,
  resolveSessionSecret,
  sessionCookieClearOptions,
} from './browser-session.js';
import { createCorsHeaderSetter, parseAllowedOrigins } from './cors.js';
import { createCrossSiteRequestGuard } from './cross-site-request-guard.js';
import { mountViewportBeacon } from './client-debug.js';
import { createJellyfinRootDispatcher, shouldDispatchToJellyfin } from './jellyfin-root-routing.js';
import { createVelvetApiCache } from './velvet-api-cache.js';
import {
  createDeoVRMediaGrants,
  createDeoVRRouter,
  resolveDeoVRGrantKey,
} from '../modules/webxr/server/deovr-protocol-routes.js';
import { createHereSphereRouter } from '../modules/webxr/server/heresphere-protocol-routes.js';
import {
  createHeadsetApiBodyParser,
  createHeadsetApiRouter,
} from '../modules/webxr/server/headset-api-routes.js';
import { createHeadsetSessionCore } from '../modules/webxr/server/headset-session-core.js';
import { createHeadsetSessionMedia } from '../modules/webxr/server/headset-session-media.js';
import {
  getPluginClientEntryPath,
  loadPluginRuntime,
  registerUserDataPluginRoutes,
} from './plugin-runtime.js';
import {
  getOidcBrowserLoginReturnTo,
  isBrowserEntryRequest,
  sanitizeAuthReturnTo,
} from './auth-redirect.js';
import { consumeOidcLoginState, rememberOidcLoginState } from './oidc-state.js';
import { extractSessionPermissions } from './oidc-permissions.js';
import {
  createOidcDiscovery,
  createOidcSessionRecheckMiddleware,
  createOidcSessionRenewal,
} from './oidc-session-refresh.js';
import { resolveOidcSessionSettings } from './oidc-session-settings.js';
import {
  createBackchannelLogoutHandler,
  createJwksLoader,
  createLogoutReplayGuard,
  createLogoutTokenVerifier,
  isDeviceCredentialRevocationOnLogoutEnabled,
  readIdTokenSessionClaims,
} from './oidc-backchannel-logout.js';
import { createVelvetProtocolCatalog } from './protocol/velvet-protocol-catalog.js';
import { createSessionAccounts } from './session-account.js';
import { createImmersivePlaybackGateway } from '../modules/webxr/server/immersive-playback.js';
import { resolveHttpsServerConfig } from './server-https.js';
import { buildClientAppContentSecurityDirectives, buildHelmetOptions } from './server-security.js';
import { createClientPluginHost } from './client-plugins/client-plugin-host.js';
import {
  createClientAppsListHandler,
  createClientAppsRouter,
} from './client-plugins/client-apps-routes.js';
import { mountCspReports, trustedTypesReportOnly } from './csp-reports.js';
import { addressRateLimit } from './address-rate-limit.js';
import { mountOwnBodyParsers } from './own-body-parsers.js';
import { buildRuntimeConfig } from './runtime-config.js';
import { CUSTOM_LOGO_ROUTE, createCustomLogoRoute, loadCustomLogo } from './custom-logo.js';
import {
  createVelvetServerGateway,
  isVelvetAdministrator,
  noteEmptyJsonBody,
} from './velvet-server-gateway.js';
import { createBrowserGatewayRoutes } from './velvet-gateway-routes.js';
import { createJourneyTimingsBodyParser } from './performance-routes.js';
import {
  createPersonalizationPinBodyParser,
  retiredGatewayPinWarning,
} from './personalization-pin-routes.js';
import { createNativeApiProxy } from './native-api-proxy.js';
import {
  rejectDisabledStashMigrationRoute,
  resolveStashMigrationBoundary,
} from './stash-migration-boundary.js';
import { createStashMigrationApiBridge } from './stash-migration-api-bridge.js';
import {
  createDistStaticHandler,
  createSpaFallbackHandler,
  entryHints,
  startGatewayTiming,
} from './static-cache-policy.js';
import { configureGatewayQueryParsing } from './query-parsing.js';
import { mountRetiredMediaGateway } from './retired-media-gateway.js';
import { listenHost } from './listen-address.js';
import { listenerOptions } from './listener-options.js';

// Feature flags for optional integrations
const VR_ENABLED = process.env.VR_ENABLED === 'true';
const JELLYFIN_ENABLED = process.env.JELLYFIN_ENABLED === 'true';
const stashMigrationBoundary = resolveStashMigrationBoundary();
// Conditionally import routes based on feature flags
let jellyfinRoutes = null;
let configureJellyfinUserData = null;
let configureJellyfinOperationalStore = null;
let configureJellyfinIdentity = null;

if (JELLYFIN_ENABLED) {
  const jellyfinModule = await import('../plugins/bundled/jellyfin/server.js');
  const jellyfinPlugin = jellyfinModule.loadJellyfinBundledPlugin();
  jellyfinPlugin.configureUpstream();
  jellyfinRoutes = jellyfinPlugin.router;
  configureJellyfinIdentity = jellyfinPlugin.configureIdentity;
  configureJellyfinUserData = jellyfinPlugin.configureUserData;
  configureJellyfinOperationalStore = jellyfinPlugin.configureOperationalStore;
}

const __filename = fileURLToPath(import.meta.url);
const __dirname = path.dirname(__filename);
const repoRoot = path.resolve(__dirname, '../..');

const app = configureGatewayQueryParsing(express());
const PORT = process.env.PORT || 3000;
const HOST = listenHost(process.env.HOST);

// The one trust policy (client-address.js): VELVET_WEB_BEHIND_PROXY (the direct peer is one
// reverse proxy), VELVET_WEB_TRUSTED_PROXIES (listed ranges, CDN hops behind the proxy) and the
// proxy hop value (VELVET_WEB_PROXY_SECRET_FILE, proxy-secret.js: required on every request whose
// forwarded headers count) decide who may speak for a client. It keys every rate limit, the
// player address sent to Velvet Server, and (applyGatewayTrust) req.ip, req.protocol, req.secure
// and req.host. applyGatewayTrust also installs the first middleware, which removes the hop header
// from every request before anything below logs, routes or forwards it.
// req.secure sets the session cookie's Secure flag. The same-origin check accepts PUBLIC_URL's
// origin, or req.protocol with the request's own Host header (never a forwarded host); the OIDC
// callback is built from PUBLIC_URL alone. Empty (the default) trusts no forwarded header at all.
let WEB_TRUST;
try {
  WEB_TRUST = gatewayTrustFromEnv(process.env);
} catch (error) {
  logger.error(error.message);
  process.exit(1);
}
applyGatewayTrust(app, WEB_TRUST);
// First middleware: in behind-proxy mode, a request straight from a public address means Web's
// port is reachable past the proxy (warned once, naming no address or header).
const publicPeer = publicPeerWarning(WEB_TRUST, (message) => logger.error(message));
app.use(publicPeer);
configureHttp3Advertisement(app, process.env);
logger.notice(describeGatewayTrust(WEB_TRUST));
const retiredTrustWarning = retiredTrustProxyWarning(process.env);
if (retiredTrustWarning) logger.error(retiredTrustWarning);

const VELVET_SERVER_URL = process.env.VELVET_SERVER_URL;
const VELVET_SERVER_GATEWAY_TOKEN = process.env.VELVET_SERVER_GATEWAY_TOKEN;
const VELVET_SERVER_CATALOG_TOKEN = process.env.VELVET_SERVER_CATALOG_TOKEN;
const VELVET_LIBRARY_ID = process.env.VELVET_LIBRARY_ID;
const VELVET_PROTOCOL_SERVICE_TOKEN = process.env.VELVET_PROTOCOL_SERVICE_TOKEN;
// A browser session user's Core principal digest, for DeoVR scene opens.
const sessionAccounts = createSessionAccounts({ baseUrl: VELVET_SERVER_URL });

// OIDC configuration is used only for the browser session. Tokens are never forwarded to
// Velvet Server or to the optional Stash migration bridge.
const OIDC_AUTHORITY = process.env.VITE_OIDC_AUTHORITY;
const OIDC_CLIENT_ID = process.env.VITE_OIDC_CLIENT_ID;
const OIDC_CLIENT_SECRET = process.env.OIDC_CLIENT_SECRET;
const authMode = resolveAuthMode(process.env);
if (authMode.startupError) {
  logger.error(authMode.startupError);
  process.exit(1);
}
if (authMode.warning) {
  // Only errors are emitted by the structured logger; this must be impossible to miss.
  logger.error(authMode.warning);
}
// The personalization PIN moved to Velvet Server; a leftover gateway setting is named, not read.
const retiredPinWarning = retiredGatewayPinWarning(process.env);
if (retiredPinWarning) logger.error(retiredPinWarning);
const AUTH_DISABLED = authMode.authDisabled;

// Requested scopes, provider re-check interval and absolute session age (docs/oidc-providers.md).
let oidcSessionSettings;
try {
  oidcSessionSettings = resolveOidcSessionSettings(process.env);
} catch (error) {
  logger.error(`Invalid OIDC session setting: ${error.message}`);
  process.exit(1);
}
const OIDC_SCOPE = oidcSessionSettings.scope;

// Media player credentials (Jellyfin/Emby, DeoVR) live in Velvet Server. The
// adapters verify a player's username and code through Core with the protocol service token and
// then act as its owner; without either setting every player sign-in fails closed with 503.
// VELVET_DEVICE_TOKEN_SECRET now only keys the DeoVR adapter's short-lived media URLs.
const DEVICE_TOKEN_SECRET = process.env.VELVET_DEVICE_TOKEN_SECRET || '';
const deviceTokenStore = createCoreDeviceCredentials({
  baseUrl: VELVET_SERVER_URL,
  serviceToken: VELVET_PROTOCOL_SERVICE_TOKEN,
});
configureServerStorage({ keyValueStore: redisClient });
// Core owns user data and playback. The legacy protocol fallbacks are intentionally
// empty. Only the key-value store is required by this gateway.
const { keyValueStore } = serverStorage;
if (!serverStorage.hasPersistentStore) logger.error('Gateway key-value store is unavailable');
if (deviceTokenStore.unavailableReason) {
  logger.warn('Media player credentials unavailable', {
    reason: deviceTokenStore.unavailableReason,
  });
}
// Players are budgeted (here and in Velvet Server) by the same client address as the PIN limiter:
// the socket peer, or the forwarded client the gateway trust allows (WEB_TRUST).
const deviceIdentity = createDeviceIdentity({
  authDisabled: AUTH_DISABLED,
  tokenStore: deviceTokenStore,
  clientAddress: (req) => clientAddressKey(req, WEB_TRUST),
});
// One Device Identity (and one credential-failure throttle) for every protocol adapter.
configureJellyfinIdentity?.({
  authMode,
  deviceTokenStore,
  identity: deviceIdentity,
  trustedProxies: WEB_TRUST,
});
const webxrCatalog =
  VELVET_SERVER_URL && VELVET_SERVER_CATALOG_TOKEN
    ? createVelvetProtocolCatalog({
        baseUrl: VELVET_SERVER_URL,
        token: VELVET_SERVER_CATALOG_TOKEN,
        libraryId: VELVET_LIBRARY_ID,
      })
    : null;
// The headset grant key (DeoVR, HereSphere and the Hub's API share it). In production the
// adapters need a stable key; without one none of them is mounted.
const headsetGrantKey =
  VR_ENABLED && webxrCatalog
    ? resolveDeoVRGrantKey({
        secret: DEVICE_TOKEN_SECRET,
        production: process.env.NODE_ENV === 'production',
        logger,
      })
    : null;
// Enabled first-party client plugins, read with the catalog credential after Web checks the session.
// The VR Hub is served only where its API mounts and its media can play.
const clientPluginHost =
  VELVET_SERVER_URL && VELVET_SERVER_CATALOG_TOKEN
    ? createClientPluginHost({
        baseUrl: VELVET_SERVER_URL,
        token: VELVET_SERVER_CATALOG_TOKEN,
        logger,
        contractEnabled: (contract) =>
          contract === 'webxr-player-v1' &&
          VR_ENABLED &&
          Boolean(webxrCatalog) &&
          Boolean(headsetGrantKey) &&
          Boolean(VELVET_PROTOCOL_SERVICE_TOKEN),
      })
    : null;

// Session management mode:
// - USE_BACKCHANNEL_LOGOUT=true: Frontend session is independent, OIDC provider calls /auth/backchannel-logout
// - USE_BACKCHANNEL_LOGOUT=false: Logout redirects to OIDC provider's end_session_url (default)
const USE_BACKCHANNEL_LOGOUT = process.env.USE_BACKCHANNEL_LOGOUT === 'true';
const USER_DATA_ENCRYPTION_KEY = process.env.USER_DATA_ENCRYPTION_KEY;

// Session configuration: a stable secret is required whenever authentication is enabled.
const sessionSecret = resolveSessionSecret({ env: process.env, authDisabled: AUTH_DISABLED });
if (sessionSecret.startupError) {
  logger.error(sessionSecret.startupError);
  process.exit(1);
}
const SESSION_SECRET = sessionSecret.secret;

if (!AUTH_DISABLED && (!USER_DATA_ENCRYPTION_KEY || USER_DATA_ENCRYPTION_KEY === 'unset')) {
  logger.error(
    'USER_DATA_ENCRYPTION_KEY must be set to a valid non-placeholder base64 secret when authentication is enabled'
  );
  process.exit(1);
}

let stashMigrationApiBridge = null;

if (stashMigrationBoundary.enabled) {
  const migrationCatalog = createVelvetProtocolCatalog({
    baseUrl: stashMigrationBoundary.serverOrigin,
    token: stashMigrationBoundary.serviceToken,
    libraryId: process.env.VELVET_LIBRARY_ID,
  });
  const allowedCommandPath = (requestPath, method) =>
    (method === 'POST' && /^\/api\/v1\/scenes\/[A-Za-z0-9-]+\/playback-plans$/.test(requestPath)) ||
    (method === 'GET' &&
      /^\/api\/v1\/libraries\/[A-Za-z0-9-]+\/jobs(?:\?limit=20|\/[A-Za-z0-9-]+)$/.test(
        requestPath
      )) ||
    (method === 'DELETE' &&
      /^\/api\/v1\/libraries\/[A-Za-z0-9-]+\/jobs\/[A-Za-z0-9-]+$/.test(requestPath));
  const command = async (requestPath, { method = 'GET', body } = {}) => {
    if (!allowedCommandPath(requestPath, method)) {
      throw new Error('Unsupported Velvet migration command');
    }
    const upstream = await fetch(new URL(requestPath, `${stashMigrationBoundary.serverOrigin}/`), {
      method,
      headers: {
        Accept: 'application/json',
        Authorization: `Bearer ${stashMigrationBoundary.serviceToken}`,
        'Velvet-API-Version': 'v1',
        ...(body ? { 'Content-Type': 'application/json' } : {}),
      },
      ...(body ? { body: JSON.stringify(body) } : {}),
    });
    if (!upstream.ok) throw new Error(`Velvet migration command failed (${upstream.status})`);
    return upstream.json();
  };
  stashMigrationApiBridge = createStashMigrationApiBridge({ catalog: migrationCatalog, command });
}

// CORS allowed origins (comma-separated in env, defaults to same-origin only)
const ALLOWED_ORIGINS = parseAllowedOrigins(process.env.ALLOWED_ORIGINS);

// (sanitization helpers removed — logging now handled via structured logger.js which includes sanitization)

// Initialize Valkey connection (Redis-compatible)
redisClient.connect().catch((err) => {
  logger.error('Valkey connection failed, running without cache:', err.message);
});

// Initialize OIDC client
let oidcClient = null;
let sessionMiddleware = null;

const initializeOIDC = async () => {
  if (AUTH_DISABLED || !OIDC_AUTHORITY || !OIDC_CLIENT_ID || !OIDC_CLIENT_SECRET) {
    return;
  }

  try {
    // Dynamic import for openid-client v6 - completely new API
    const openidClient = await import('openid-client');

    const { createIssuerFetch } = await import('./issuer-fetch.js');
    const issuerFetch = createIssuerFetch();

    // Store openid-client functions for later use
    oidcClient = {
      discovery: createOidcDiscovery(() =>
        openidClient.discovery(
          new URL(OIDC_AUTHORITY),
          OIDC_CLIENT_ID,
          OIDC_CLIENT_SECRET,
          undefined,
          {
            [openidClient.customFetch]: issuerFetch,
          }
        )
      ),
      buildAuthorizationUrl: openidClient.buildAuthorizationUrl,
      authorizationCodeGrant: openidClient.authorizationCodeGrant,
      refreshTokenGrant: openidClient.refreshTokenGrant,
      fetchUserInfo: openidClient.fetchUserInfo,
      randomState: openidClient.randomState,
      randomNonce: openidClient.randomNonce,
      buildEndSessionUrl: openidClient.buildEndSessionUrl,
      redirectUri: `${process.env.PUBLIC_URL || 'http://localhost:3000'}/auth/callback`,
    };

    // Test discovery to make sure it works
    await oidcClient.discovery();
  } catch (error) {
    oidcClient = null;
    logger.error('Failed to initialize OIDC:', error.message);
  }
};

const administratorAuth = createAdministratorAuth({ baseUrl: VELVET_SERVER_URL });
let administratorAvailable = false;
if (!AUTH_DISABLED) {
  try {
    const authentication = await administratorAuth.configured();
    administratorAvailable = authentication?.administratorConfigured === true;
    if (authentication?.oidcConfigured) await initializeOIDC();
    if (!administratorAvailable && !oidcClient)
      throw new Error('Configure administrator credentials or OIDC in Core and Web.');
  } catch (error) {
    logger.error(`Authentication startup failed: ${error.message}`);
    process.exit(1);
  }
  // Browser sessions always use the fenced adapter. Never fall back to Express MemoryStore,
  // whose unconditional response-end save can resurrect a session after logout.
  const protection = sessionProtection(USER_DATA_ENCRYPTION_KEY);
  const sessionStore = new KeyValueSessionStore({
    store: keyValueStore,
    prefix: protection.prefix,
    protection,
    ttl: 24 * 60 * 60, // 24 hours
  });

  if (sessionStore) {
    // Store reference for backchannel logout to destroy sessions by user ID
    app.set('sessionStore', sessionStore);
  }

  // Configure session middleware
  sessionMiddleware = session({
    store: sessionStore,
    secret: SESSION_SECRET,
    resave: false,
    saveUninitialized: false,
    cookie: {
      ...SESSION_COOKIE_OPTIONS,
      secure: 'auto', // auto-detect based on connection
      maxAge: 24 * 60 * 60 * 1000, // 24 hours
    },
    name: SESSION_COOKIE_NAME,
    // No proxy option: express-session then follows req.secure, which the trust policy sets.
    // Its proxy override read the leftmost X-Forwarded-Proto from any peer.
  });
}

// Independently bounded playback dependencies and ordinary API traffic.
// The PIN budget trusts X-Forwarded-For only from explicitly listed proxies (empty by default).
const apiRateLimiter = createApiRateLimiter({ trustedProxies: WEB_TRUST });

// Versioned native API requests use their own Server credentials, never a Web session.
// Velvet Server is the auth boundary for them; Web adds only admission, a body cap and catalog
// cache invalidation (see native-api-proxy.js).
const nativeCatalogCache = createVelvetApiCache({
  store: redisClient,
  logger,
  ttlSeconds: Number(process.env.VELVET_API_CACHE_TTL_SECONDS || 15),
});
app.use(
  createNativeApiProxy({
    origin: VELVET_SERVER_URL,
    mediaLan: Boolean(process.env.VELVET_MEDIA_LAN_IPV4),
    admission: apiRateLimiter,
    invalidateCatalog: () => nativeCatalogCache.invalidate(),
  })
);

const distPath = path.join(repoRoot, 'dist');
const hints = entryHints(distPath);

// Apply Web session middleware globally (skip only for static assets).
app.use((req, res, next) => {
  // Only skip session for static assets — all API/media routes need auth checks
  if (
    req.path.startsWith('/assets/') ||
    (req.method === 'GET' && req.path === '/velvet-entry.js')
  ) {
    return next();
  }

  // Include session renewal in the gateway timing, independent of upstream redirects.
  const entry = isBrowserEntryRequest(req);
  if (
    entry ||
    req.path.startsWith('/api/v1/') ||
    req.path === '/auth/user' ||
    req.path === '/api/version'
  )
    startGatewayTiming(req, res);
  if (entry) {
    if (hints && req.headers['sec-fetch-dest'] === 'document' && req.headers.cookie)
      res.writeEarlyHints?.(hints);
  }

  // Apply session middleware for all other routes
  if (sessionMiddleware) {
    return sessionMiddleware(req, res, next);
  }

  next();
});

// Cross-site request protection for every cookie-authenticated mutation registered below
// (Velvet gateway routes, user-data plugin routes, device-token management, /api/graphql,
// /api/cache/clear, POST /auth/logout). Same-origin, PUBLIC_URL and ALLOWED_ORIGINS
// are trusted; see cross-site-request-guard.js. With authentication disabled every caller is
// the administrator, so the check applies even without a session cookie.
// Exempt, because they never act on the browser session's authority:
// - /auth/backchannel-logout: called server-to-server by the OIDC provider with a signed token.
// - /jellyfin, /emby and root-level Jellyfin dispatch: their own device credentials only.
// - /deovr: DeoVR's own login form and device credentials; its POSTs are reads.
// - /heresphere: HereSphere's own sign-in (body or auth-token) or an event grant; its writes need a
//   player credential and are refused with authentication off (heresphere-protocol-routes.js).
// - Requests with an Authorization header (device tokens).
// The native API proxy above never sees a Web session and runs before this guard.
app.use(
  createCrossSiteRequestGuard({
    cookieName: SESSION_COOKIE_NAME,
    allowedOrigins: ALLOWED_ORIGINS,
    publicUrl: process.env.PUBLIC_URL || '',
    requireSessionCookie: !AUTH_DISABLED,
    isExempt: (req) =>
      req.path === '/auth/backchannel-logout' ||
      /^\/(?:jellyfin|emby|deovr|heresphere)(?:\/|$)/.test(req.path) ||
      (JELLYFIN_ENABLED && shouldDispatchToJellyfin(req)),
  })
);

// Browser OIDC sessions: access-token refresh after a Velvet Server 401 and the periodic provider
// re-check share one single-flight renewal per session. Sessions holding a refresh token are
// re-checked every VELVET_OIDC_RECHECK_MINUTES; sessions without one end
// VELVET_SESSION_MAX_AGE_HOURS after sign-in (docs/oidc-providers.md).
const oidcSessionRenewal = createOidcSessionRenewal({
  getOidcClient: () => oidcClient,
  settings: oidcSessionSettings,
  logger,
});
if (!AUTH_DISABLED) {
  app.use(administratorSessionMiddleware({ core: administratorAuth }));
  app.use(createOidcSessionRecheckMiddleware({ renewal: oidcSessionRenewal, logger }));
  app.use((_req, res, next) => {
    if (res.locals.entryStarted !== undefined) {
      res.locals.entrySessionMs = performance.now() - res.locals.entryStarted;
    }
    next();
  });
}

// Authentication middleware
// IMPORTANT: This checks the FRONTEND SESSION COOKIE (req.session.user), NOT the OIDC provider
// After successful OIDC login, the session is managed entirely by the frontend
// The OIDC provider is only contacted during initial login and (optionally) during logout
const requireAuth = async (req, res, next) => {
  let identity;
  try {
    identity = await deviceIdentity.resolveBrowser(req);
  } catch (error) {
    return next(error);
  }

  if (identity.status === 'unavailable') {
    res.setHeader('Retry-After', '30');
    return res.status(503).json({
      error: 'Device authentication is temporarily unavailable',
      code: 'device_tokens_unavailable',
    });
  }

  if (identity.status === 'throttled') {
    res.setHeader('Retry-After', String(identity.retryAfterSeconds));
    return res.status(429).json({
      error: 'Too many authentication attempts, please try again later',
      code: 'device_auth_throttled',
    });
  }

  if (identity.status === 'authenticated') {
    const { actor } = identity;

    if (actor.kind === 'development') {
      // When auth is disabled, create a mock user session for API endpoints.
      // This allows all user-specific features to work without OIDC. Device Identity uses
      // the same development user for DeoVR and Jellyfin/Emby requests.
      if (!req.session) {
        req.session = {};
      }
      if (!req.session.user) {
        req.session.user = {
          id: actor.userId,
          email: actor.email,
          name: actor.name,
        };
      }
      return next();
    }

    if (actor.kind === 'device') {
      // Stateless device-token clients should not create persistent sessions.
      req.user = {
        id: actor.userId,
        name: actor.name,
        tokenId: actor.tokenId,
        deviceName: actor.deviceName,
        expiresAt: actor.expiresAt ?? null,
        // Core calls made for this request run as the credential's owner.
        coreHeaders: actor.coreHeaders,
        // The owner's Core principal digest, so gateway reads count as the owner's opens.
        accountId: actor.accountId,
      };
      return next();
    }

    return next();
  }

  return res.status(401).json({
    error: 'Authentication required',
    redirectTo: '/auth/login',
  });
};

// Unified auth user accessor — works for both session-based and device-token auth
// Device token auth sets req.user (stateless), OIDC sets req.session.user (session-based)
const getAuthUserId = resolveRequestUserId;
const getAuthUser = resolveRequestUser;
const requireAdmin = (req, res, next) => {
  if (AUTH_DISABLED || isVelvetAdministrator(getAuthUser(req))) return next();

  return res.status(403).json({
    error: {
      code: 'forbidden',
      message: 'Administrator access is required.',
      requestId: req.requestId || '',
    },
  });
};
const browserOnlyDataTypes = (process.env.USER_DATA_BROWSER_ONLY_TYPES || '')
  .split(',')
  .map((dataType) => dataType.trim())
  .filter(Boolean);
const pluginRuntime = await loadPluginRuntime();
const userDataPersistence = await registerUserDataPluginRoutes(pluginRuntime, {
  app,
  requireAuth,
  getAuthUserId,
  authDisabled: AUTH_DISABLED,
  cacheStore: redisClient,
  sqliteOptions: {
    dbPath: path.join(
      process.env.VELVET_PLUGIN_DATA_DIR || '/app/data/plugins',
      pluginRuntime.userData?.pluginId || 'user-data',
      'user-data.db'
    ),
  },
  browserOnlyDataTypes,
  playbackProgressBackend: process.env.PLAYBACK_PROGRESS_BACKEND,
  logger,
});
configureJellyfinUserData?.(userDataPersistence);
configureJellyfinOperationalStore?.(redisClient);
logger.info('User data persistence mode', {
  enabled: Boolean(userDataPersistence?.isEnabled),
  source: userDataPersistence ? 'plugin' : 'unavailable',
});

// Rate limits key on the client address (address-rate-limit.js): the socket peer, or the
// forwarded client the gateway trust allows (WEB_TRUST), never a raw X-Forwarded-For.
// Strict on auth endpoints.
const authRateLimiter = addressRateLimit({
  windowMs: 15 * 60 * 1000, // 15 minutes
  max: 20, // 20 attempts per window
  trustedProxies: WEB_TRUST,
  message: { error: 'Too many authentication attempts, please try again later' },
});

// Rate limiting: strict on cache management (admin operations)
const adminRateLimiter = addressRateLimit({
  windowMs: 1 * 60 * 1000,
  max: 10,
  trustedProxies: WEB_TRUST,
  message: { error: 'Too many requests' },
});

app.get('/auth/methods', authRateLimiter, (_req, res) => {
  res
    .set('Cache-Control', 'no-store')
    .json({ administrator: administratorAvailable, oidc: Boolean(oidcClient) });
});
app.post(
  '/auth/administrator',
  authRateLimiter,
  createCrossSiteRequestGuard({
    requireSessionCookie: false,
    publicUrl: process.env.PUBLIC_URL || '',
  }),
  express.json({ limit: '8kb' }),
  (req, res, next) =>
    administratorAvailable
      ? next()
      : res.status(503).json({ error: 'Administrator sign-in is not configured.' }),
  administratorLoginHandler({ core: administratorAuth })
);

// OIDC Auth Routes
app.get('/auth/login', authRateLimiter, async (req, res) => {
  if (AUTH_DISABLED) {
    return res.redirect('/');
  }

  if (administratorAvailable && req.query.method !== 'oidc') {
    return res.redirect(
      `/login?returnTo=${encodeURIComponent(sanitizeAuthReturnTo(req.query.returnTo))}`
    );
  }

  if (!oidcClient) {
    return res.status(500).json({ error: 'OIDC not configured' });
  }

  try {
    const state = oidcClient.randomState();
    const nonce = oidcClient.randomNonce();

    // Store state and nonce in session. Keep a bounded pending list so repeated login starts
    // from the same browser do not invalidate an earlier in-flight callback.
    rememberOidcLoginState(req.session, {
      state,
      nonce,
      returnTo: sanitizeAuthReturnTo(req.query.returnTo),
    });

    // Get the configuration for building auth URL
    const config = await oidcClient.discovery();

    const authUrl = oidcClient.buildAuthorizationUrl(config, {
      redirect_uri: oidcClient.redirectUri,
      scope: OIDC_SCOPE,
      state,
      nonce,
    });

    // Explicitly save session before redirect to ensure state/nonce are persisted
    req.session.save((err) => {
      if (err) {
        logger.error('❌ Session save error:', err);
        return res.status(500).json({ error: 'Session save failed' });
      }
      // Safari would send this site's origin to the provider.
      res.set('Referrer-Policy', 'no-referrer');
      res.redirect(authUrl.href);
    });
  } catch (error) {
    logger.error('❌ Login error:', error.message);
    res.status(500).json({ error: 'Login failed' });
  }
});

app.get('/auth/callback', authRateLimiter, async (req, res) => {
  if (AUTH_DISABLED) {
    return res.redirect('/');
  }

  if (!oidcClient) {
    return res.status(500).json({ error: 'OIDC not configured' });
  }

  try {
    // Use the PUBLIC_URL for the callback URL to match what we sent to the OIDC provider
    const baseUrl = process.env.PUBLIC_URL || `${req.protocol}://${req.get('host')}`;
    const currentUrl = new URL(`${baseUrl}${req.originalUrl}`);
    const loginState = consumeOidcLoginState(req.session, currentUrl.searchParams.get('state'));

    if (!loginState) {
      throw new Error('Invalid state parameter');
    }

    const { state, nonce, returnTo } = loginState;

    // Get the configuration for token exchange
    const config = await oidcClient.discovery();

    // Exchange code for tokens using v6 API
    const responseUrl = new URL(currentUrl.href);

    const tokens = await oidcClient.authorizationCodeGrant(config, responseUrl, {
      expectedNonce: nonce,
      expectedState: state,
      redirectUri: oidcClient.redirectUri,
    });

    // Get user info and pass expected subject when available
    let userinfo;
    // `sid` indexes this browser session for sid-only back-channel logout.
    const { sub: expectedSubject, sid: oidcSid } = readIdTokenSessionClaims(tokens.id_token);

    if (expectedSubject) {
      userinfo = await oidcClient.fetchUserInfo(config, tokens.access_token, expectedSubject);
    } else {
      userinfo = await oidcClient.fetchUserInfo(config, tokens.access_token);
    }

    // Regenerate session to prevent session fixation attacks
    await new Promise((resolve, reject) => {
      req.session.regenerate((err) => {
        if (err) reject(err);
        else resolve();
      });
    });

    // Store user in new session. OIDC subjects are unique only per issuer, so the issuer is
    // kept beside the subject to name the account (browser account buckets qualify by it).
    // openid-client has checked the ID token's `iss` against this discovered issuer.
    req.session.user = {
      id: userinfo.sub,
      issuer: config.serverMetadata().issuer,
      email: userinfo.email,
      name: userinfo.name || userinfo.preferred_username || userinfo.email,
      profile: userinfo,
      permissions: extractSessionPermissions(tokens),
    };
    if (oidcSid) req.session.oidcSid = oidcSid;

    req.session.tokens = {
      access_token: tokens.access_token,
      refresh_token: tokens.refresh_token,
    };
    // Records the sign-in time: provider re-checks with a refresh token, absolute age without.
    oidcSessionRenewal.beginSession(req.session, tokens);

    res.redirect(sanitizeAuthReturnTo(returnTo));
  } catch (error) {
    logger.error('Callback error:', error.message);

    // Log details server-side only (never expose to client)
    if (error.error) {
      logger.error('OAuth error:', error.error, error.error_description);
    }

    // Return generic error to client — no internal details
    res.status(500).json({
      error: 'Authentication failed',
      redirectTo: '/login',
    });
  }
});

// Sign-out is a POST (a form submission from the app) so the cross-site request guard checks it;
// a GET would let any page sign the user out with a link or image.
app.post('/auth/logout', authRateLimiter, async (req, res) => {
  if (AUTH_DISABLED) {
    return res.redirect(303, '/');
  }

  try {
    let endSessionUrl = null;

    // Automatic expiry has already removed the local user. Do not turn that
    // into provider-wide logout; retain provider logout for explicit sign-out.
    if (
      req.session?.user &&
      !req.session.administratorSession &&
      !USE_BACKCHANNEL_LOGOUT &&
      oidcClient
    ) {
      try {
        const config = await oidcClient.discovery();
        endSessionUrl = oidcClient.buildEndSessionUrl(config, {
          post_logout_redirect_uri: `${process.env.PUBLIC_URL || `${req.protocol}://${req.get('host')}`}/`,
        });
      } catch (error) {
        logger.error('Failed to build end session URL:', error.message);
      }
    }

    if (req.session?.administratorSession) {
      try {
        await administratorAuth.revoke(req.session.tokens.access_token);
      } catch {
        return res
          .status(503)
          .type('text/plain')
          .send('Sign-out is temporarily unavailable. Try again.');
      }
    }

    // Clear frontend session. If the store cannot delete it, say so instead of claiming the
    // sign-out worked: the server-side session would otherwise stay valid until it expires.
    req.session.destroy((err) => {
      if (err) {
        logger.error('Session destroy error:', err.message);
        res.clearCookie(SESSION_COOKIE_NAME, sessionCookieClearOptions(req));
        return res
          .status(503)
          .type('text/plain')
          .send(
            'Sign-out could not be completed because session storage is unavailable. Try again.'
          );
      }

      if (endSessionUrl) {
        // Safari would send this site's origin to the provider.
        res.set('Referrer-Policy', 'no-referrer');
        res.redirect(303, endSessionUrl.href);
      } else {
        res.redirect(303, '/');
      }
    });
  } catch (error) {
    logger.error('❌ Logout error:', error.message);
    res.redirect(303, '/');
  }
});

// Older clients and bookmarks may still navigate here; they must not sign anyone out.
app.get('/auth/logout', (req, res) => {
  res.set('Allow', 'POST').status(405).type('text/plain').send('Sign out from the app menu.');
});

// Backchannel logout endpoint - called by OIDC provider to invalidate sessions
// Requires a signed, fresh, never-replayed logout_token JWT per OIDC Back-Channel Logout spec.
// Media player credentials are Velvet Server's to revoke. With
// VELVET_REVOKE_DEVICE_TOKENS_ON_LOGOUT=true a verified logout naming a user also asks Velvet Server
// to revoke that account's player credentials (see oidc-backchannel-logout.js).
const REVOKE_DEVICE_CREDENTIALS_ON_LOGOUT = isDeviceCredentialRevocationOnLogoutEnabled(
  process.env
);
app.post(
  '/auth/backchannel-logout',
  authRateLimiter,
  express.json({ limit: '16kb' }),
  express.urlencoded({ extended: false, limit: '16kb' }),
  createBackchannelLogoutHandler({
    authDisabled: AUTH_DISABLED,
    expectedIssuer: process.env.VITE_OIDC_AUTHORITY,
    expectedAudience: process.env.VITE_OIDC_CLIENT_ID,
    getSessionStore: () => app.get('sessionStore'),
    revokeDeviceCredentialsOnLogout: REVOKE_DEVICE_CREDENTIALS_ON_LOGOUT,
    relayLogoutToken: deviceTokenStore.revokeOnLogout,
    verifyLogoutToken: createLogoutTokenVerifier({
      clientSecret: OIDC_CLIENT_SECRET,
      loadJwks: createJwksLoader({
        getJwksUri: async () => {
          if (!oidcClient) return null;
          const configuration = await oidcClient.discovery();
          return configuration.serverMetadata().jwks_uri;
        },
      }),
    }),
    replayGuard: createLogoutReplayGuard({ store: redisClient }),
    logger,
  })
);

// Get current user from FRONTEND SESSION (not from OIDC provider)
// This endpoint checks the local session cookie, not the OIDC provider's session
app.get('/auth/user', (req, res) => {
  if (AUTH_DISABLED) {
    // The shared development user from Device Identity (also used for DeoVR and Jellyfin).
    return res.json({
      authenticated: true,
      user: { ...DEVELOPMENT_BROWSER_USER },
    });
  }

  // Check for authenticated user (session or device token)
  const authUser = getAuthUser(req);
  if (!authUser) {
    return res.json({ authenticated: false, user: null });
  }

  // The account pin names the account Core sees for this session's access token; the browser
  // sends it with every settings request.
  res.json({
    authenticated: true,
    user: sessionUserWithAccountPin(authUser, req.session),
  });
});

// Unauthenticated CSP reports. Mounted before the global JSON parser so every path
// alias Express routes here (any case, trailing slash) reads its body with the route's own 8 KiB
// parser; budgeted per client address like the PIN limiter.
mountCspReports(app, { trustedProxies: WEB_TRUST });
// Unauthenticated entry beacon: rate limited per client address, 2 KiB body cap, numeric fields
// and an allowlisted source only. Mounted before the global parser for the same reason.
mountViewportBeacon(app, { trustedProxies: WEB_TRUST });

// Journey timings (16 KiB) and personalization PIN verify (1 KiB) read their bodies with their
// own small parsers, for every case, trailing slash and method Express routes to them, so the
// global parser below never reads those bodies. Canonical requests keep the gateway chain
// (requireAuth, admission and the PIN verify budget, then the gateway); an alias matches no
// gateway table entry and never reaches Velvet Server.
mountOwnBodyParsers(app);
// The Hub's API reads at most 16 KiB, with its own JSON error, for every case Express routes there.
if (headsetGrantKey) {
  app.use('/api/headset/v1', ...createHeadsetApiBodyParser());
}

// Parse JSON bodies for caching middleware. Every route with a smaller cap is mounted above, so
// none of them depends on an exemption from this parser.
app.use(express.json({ limit: '10mb', verify: noteEmptyJsonBody }));

// Enable gzip/brotli compression for responses
app.use(
  compression({
    filter(req, res) {
      if (res.getHeader('Content-Type') === 'application/vnd.apple.mpegurl') {
        return (
          req.method === 'GET' &&
          res.statusCode === 200 &&
          !req.headers.range &&
          !res.hasHeader('Content-Range')
        );
      }
      return compression.filter(req, res);
    },
  })
);

// Security headers via helmet
app.use(helmet(buildHelmetOptions({ oidcAuthority: OIDC_AUTHORITY })));
// Trusted Types, report-only until a clean report period.
app.use(trustedTypesReportOnly);

// CORS: only explicitly configured origins are reflected, in every auth mode.
const setCorsHeaders = createCorsHeaderSetter({ allowedOrigins: ALLOWED_ORIGINS });

// Add structured logging middleware
app.use(logger.middleware);

app.use((req, res, next) => {
  if (!isBrowserEntryRequest(req)) {
    return next();
  }

  res.setHeader(
    'Accept-CH',
    'Sec-CH-UA, Sec-CH-UA-Platform, Sec-CH-UA-Mobile, Viewport-Width, DPR'
  );
  logBrowserRequest(req, { source: 'app-entry' });
  next();
});

app.get('/callback', authRateLimiter, (req, res) => {
  const queryIndex = req.originalUrl.indexOf('?');
  const query = queryIndex === -1 ? '' : req.originalUrl.slice(queryIndex);

  res.redirect(302, `/auth/callback${query}`);
});

// Operator logo (VELVET_CUSTOM_LOGO): validated once at startup and served from memory at one
// fixed route. It is public and registered before the browser login redirect so the login page
// can show it. An invalid file is logged and the route answers 404.
const customLogo = loadCustomLogo(process.env.VELVET_CUSTOM_LOGO, {
  logError: (message) => logger.error(message),
});
app.get(CUSTOM_LOGO_ROUTE, apiRateLimiter, createCustomLogoRoute(customLogo));

app.use((req, res, next) => {
  if (
    AUTH_DISABLED ||
    (!oidcClient && !administratorAvailable) ||
    !isBrowserEntryRequest(req) ||
    getAuthUser(req)
  ) {
    return next();
  }
  if (administratorAvailable && /^\/login\/?$/i.test(req.path)) return next();
  // Root-level Jellyfin/Emby API requests answer with protocol errors, not a login redirect.
  if (JELLYFIN_ENABLED && shouldDispatchToJellyfin(req)) {
    return next();
  }

  const returnTo = getOidcBrowserLoginReturnTo(req, sanitizeAuthReturnTo);
  res.redirect(302, `/auth/login?returnTo=${encodeURIComponent(returnTo)}`);
});

// Test routes removed — were unauthenticated endpoints leaking info

// Removed incorrect scene redirects that were breaking React routing
// The /scene/:id routes are React pages, not media endpoints

// The SPA and standalone clients receive the same public installation settings.
const publicConfig = buildRuntimeConfig(process.env, { customLogo });
app.get('/api/config', apiRateLimiter, (req, res) => {
  res.json(publicConfig);
});

app.get('/api/plugins', apiRateLimiter, (req, res) => {
  res.json(pluginRuntime.availability);
});

app.get('/api/plugins/:pluginId/client.js', apiRateLimiter, (req, res) => {
  const clientEntryPath = getPluginClientEntryPath(pluginRuntime, req.params.pluginId);
  if (!clientEntryPath) return res.sendStatus(404);

  res.setHeader('Cache-Control', 'no-cache');
  return res.type('text/javascript').sendFile(clientEntryPath, (error) => {
    if (error && !res.headersSent) res.sendStatus(404);
  });
});

// Client apps: a signed-in session only, and their own CSP (WebAssembly allowed) on /apps.
const clientAppLimiter = addressRateLimit({
  windowMs: 60_000,
  max: 600,
  trustedProxies: WEB_TRUST,
  message: { error: 'Too many requests, please try again later' },
});
app.get(
  '/api/client-apps',
  apiRateLimiter,
  createClientAppsListHandler({ host: clientPluginHost, authDisabled: AUTH_DISABLED, logger })
);
const clientApps = Router();
clientApps.use(
  clientAppLimiter,
  helmet.contentSecurityPolicy({
    directives: buildClientAppContentSecurityDirectives({
      oidcAuthority: OIDC_AUTHORITY,
    }),
  }),
  createClientAppsRouter({ host: clientPluginHost, authDisabled: AUTH_DISABLED, logger })
);
// Express matches mounts case-insensitively; only the exact lowercase /apps gets the router and CSP.
app.use('/apps', (req, res, next) =>
  req.originalUrl.startsWith('/apps') ? clientApps(req, res, next) : next()
);

// Ends a browser session whose sign-in Core no longer accepts (gateway and headset API).
const endBrowserSession = (request) =>
  new Promise((resolve, reject) => {
    if (typeof request.session?.destroy !== 'function') {
      resolve();
      return;
    }
    request.session.destroy((error) => {
      if (error) reject(error);
      else resolve();
    });
  });
const velvetServerGateway = createVelvetServerGateway({
  origin: VELVET_SERVER_URL,
  serviceToken: AUTH_DISABLED ? VELVET_SERVER_GATEWAY_TOKEN : '',
  logger,
  cacheStore: redisClient,
  cacheTtlSeconds: Number(process.env.VELVET_API_CACHE_TTL_SECONDS || 15),
  refreshSessionAccessToken: oidcSessionRenewal.refreshAccessToken,
  expireSession: endBrowserSession,
});
// Every browser Velvet Server API request is tiered, admitted, and forwarded from the gateway
// route table: readers for catalog and playback reads, administrators for everything else, and
// the bounded journey-timings body parser for numbers-only uploads (never cached).
app.use(
  createBrowserGatewayRoutes({
    requireAuth,
    requireAdmin,
    admission: apiRateLimiter,
    gateway: velvetServerGateway,
    bodyParsers: {
      journeyTimings: createJourneyTimingsBodyParser(),
      personalizationPin: createPersonalizationPinBodyParser(),
    },
  })
);

// Version info endpoint
app.get('/api/version', apiRateLimiter, async (req, res) => {
  try {
    // Read version from package.json using ES modules
    const fs = await import('fs');
    const packagePath = path.join(repoRoot, 'package.json');
    const packageJson = JSON.parse(fs.readFileSync(packagePath, 'utf8'));

    res.json({
      version: process.env.VELVET_APP_VERSION || 'dev',
      name: packageJson.name,
      buildTime: new Date().toISOString(),
    });
  } catch (error) {
    logger.error('Error reading version:', error);
    res.status(500).json({ error: 'Unable to read version' });
  }
});

// Test VTT page removed — was unauthenticated and served raw filesystem files

// Serve static files from the dist directory with far-future caching for hashed assets

// Skip static file serving for API routes - let them pass through to API handlers
const serveDistFile = createDistStaticHandler(distPath);
const staticFileMiddleware = (req, res, next) => {
  // The root document always uses the SPA fallback (static indexes are disabled).
  if (req.path === '/') return next();
  // Skip static file serving for API, auth, and media routes
  if (
    req.path.startsWith('/api/') ||
    req.path.startsWith('/auth/') ||
    req.path.startsWith('/media/')
  ) {
    return next();
  }

  // Skip jellyfin/emby routes if enabled
  if (JELLYFIN_ENABLED && (req.path.startsWith('/jellyfin/') || req.path.startsWith('/emby/'))) {
    return next();
  }

  // Skip deovr routes if enabled
  if (VR_ENABLED && req.path.startsWith('/deovr/')) {
    return next();
  }

  // Skip heresphere routes if enabled
  if (VR_ENABLED && req.path.startsWith('/heresphere/')) {
    return next();
  }

  // Far-future caching for hashed assets
  serveDistFile(req, res, next);
};

app.use(staticFileMiddleware);

// Dead code removed: graphqlCacheMiddleware and mediaCacheMiddleware were defined
// but never applied to any route. Caching is handled inline in the route handlers.

// Legacy /media/* paths fail closed (retired-media-gateway.js).
mountRetiredMediaGateway(app);

// CORS preflight for GraphQL
app.options('/api/graphql', (req, res) => {
  if (!stashMigrationBoundary.enabled) return rejectDisabledStashMigrationRoute(res);
  setCorsHeaders(req, res);
  res.sendStatus(204);
});

// Pinned, migration-only Stash GraphQL subset implemented over Velvet commands.
app.post('/api/graphql', requireAuth, apiRateLimiter, async (req, res) => {
  if (!stashMigrationApiBridge) return rejectDisabledStashMigrationRoute(res);
  if ('apikey' in req.query || 'apiKey' in req.query) {
    return res.status(400).json({
      errors: [
        {
          message: 'Query-string API keys are not supported.',
          extensions: { code: 'UNSUPPORTED_STASH_OPERATION' },
        },
      ],
    });
  }
  const startTime = Date.now();
  const migrationOperation = stashMigrationApiBridge.identify(req.body || {});

  try {
    const result = await stashMigrationApiBridge.execute(req.body || {}, {
      actor: getAuthUser(req),
    });

    setCorsHeaders(req, res);
    res.status(result.errors ? 400 : 200).json(result);

    const duration = Date.now() - startTime;
    logger.request('POST', '/api/graphql', result.errors ? 400 : 200, duration, {
      request_id: req.requestId,
      migration_bridge: true,
      operation: migrationOperation || 'unsupported',
      accepted: !result.errors,
    });
  } catch (error) {
    const duration = Date.now() - startTime;
    logger.error('Stash migration bridge error', {
      request_id: req.requestId,
      duration_ms: duration,
      error: error.message,
    });

    res.status(502).json({
      errors: [{ message: 'The mapped Velvet command could not be completed.' }],
    });
  }
});

// Cache management API endpoints
// Protected: requires an administrator + rate limited. Valkey also holds sessions and device
// tokens, so "all" clears only cache namespaces and never FLUSHALLs the database.
const CACHE_PATTERNS = ['velvet-api:v1:catalog*', 'graphql:*', 'media:*'];
app.post('/api/cache/clear', requireAuth, requireAdmin, adminRateLimiter, async (req, res) => {
  try {
    const { type = 'all' } = req.body || {};

    let cleared = 0;

    switch (type) {
      case 'graphql':
        cleared = await redisClient.flushPattern('graphql:*');
        break;
      case 'media':
        cleared = await redisClient.flushPattern('media:*');
        break;
      case 'scenes':
        cleared = await redisClient.flushPattern('velvet-api:v1:catalog*');
        break;
      case 'performers':
        cleared = await redisClient.flushPattern('velvet-api:v1:catalog*');
        break;
      case 'studios':
        cleared = await redisClient.flushPattern('velvet-api:v1:catalog*');
        break;
      case 'catalog':
        cleared = await redisClient.flushPattern('velvet-api:v1:catalog*');
        break;
      case 'all':
      default:
        for (const pattern of CACHE_PATTERNS) {
          cleared += await redisClient.flushPattern(pattern);
        }
        break;
    }

    res.json({
      success: true,
      message: `Cache cleared for: ${type}`,
      cleared,
    });
  } catch (error) {
    res.status(500).json({ error: 'Failed to clear cache' });
  }
});

app.get('/api/cache/stats', requireAuth, requireAdmin, adminRateLimiter, async (req, res) => {
  try {
    if (!redisClient.client || !redisClient.isConnected) {
      return res.json({
        connected: false,
        message: 'Redis not connected',
      });
    }

    const info = await redisClient.client.info('memory');
    const dbSize = await redisClient.client.dbSize();

    // Parse memory info
    const memoryInfo = {};
    info.split('\r\n').forEach((line) => {
      if (line.includes(':')) {
        const [key, value] = line.split(':');
        memoryInfo[key] = value;
      }
    });

    res.json({
      connected: true,
      keys: dbSize,
      memory: {
        used: memoryInfo.used_memory_human,
        peak: memoryInfo.used_memory_peak_human,
        rss: memoryInfo.used_memory_rss_human,
      },
    });
  } catch (error) {
    res.status(500).json({ error: 'Failed to get cache stats' });
  }
});

// Process health is independent of optional migration providers. Catalog component
// health is exposed by Velvet Server through the authenticated operations endpoint.
app.get('/healthz', (req, res) => {
  res.json({ status: 'READY', catalog: 'velvet' });
});

// Cache warming endpoint removed — SSRF vulnerability (allowed unauthenticated
// internal requests that could bypass localhost-only auth checks)

// Server-persisted user-data endpoints are registered by the active user-data plugin.

// ===========================================
// Device Token Management Endpoints
// ===========================================

// Retired: media player credentials are managed through Velvet Server
// (/api/v1/account/device-credentials). The old routes answer 410 with a "pair again" message.
app.use(createDeviceTokenRouter());

// Server-persisted playback and playlist endpoints are registered by the active user-data plugin.

// ===========================================
// DeoVR and HereSphere APIs for VR Headsets
// ===========================================
// Velvet-backed DeoVR and HereSphere JSON, and the VR Hub's /api/headset/v1. Media for all three
// are DeoVR's grant-sealed /deovr/m/... routes, so they share one grant key. Query-token auth is
// accepted only by DeoVR; the Hub's API takes only the browser session.
if (VR_ENABLED && webxrCatalog) {
  // A browser session's headset media go to Core with that session's own token.
  const headsetSessionMedia = AUTH_DISABLED
    ? null
    : createHeadsetSessionMedia({
        baseUrl: VELVET_SERVER_URL,
        refreshSessionAccessToken: oidcSessionRenewal.refreshAccessToken,
        expireSession: endBrowserSession,
        logger,
      });
  const deovrPlayback = VELVET_PROTOCOL_SERVICE_TOKEN
    ? createImmersivePlaybackGateway({
        baseUrl: VELVET_SERVER_URL,
        token: VELVET_PROTOCOL_SERVICE_TOKEN,
        protocolBase: (req) => `/deovr/m/${req.deovrMediaGrant}`,
        sessionMedia: headsetSessionMedia,
        authDisabled: AUTH_DISABLED,
      })
    : null;
  if (headsetGrantKey) {
    const headsetGrants = createDeoVRMediaGrants({ secret: headsetGrantKey });
    app.use(
      '/deovr',
      createDeoVRRouter({
        catalog: webxrCatalog,
        playback: deovrPlayback,
        identity: deviceIdentity,
        grants: headsetGrants,
        publicUrl: process.env.PUBLIC_URL || '',
        logger,
        sessionAccounts,
        sessionMedia: headsetSessionMedia,
        trustedProxies: WEB_TRUST,
      })
    );
    app.use(
      '/heresphere',
      createHereSphereRouter({
        catalog: webxrCatalog,
        playback: deovrPlayback,
        identity: deviceIdentity,
        grants: headsetGrants,
        publicUrl: process.env.PUBLIC_URL || '',
        logger,
        trustedProxies: WEB_TRUST,
      })
    );
    app.use(
      '/api/headset/v1',
      apiRateLimiter,
      createHeadsetApiRouter({
        sessionCore: createHeadsetSessionCore({
          baseUrl: VELVET_SERVER_URL,
          serviceCatalog: webxrCatalog,
          sessionAccounts,
          authDisabled: AUTH_DISABLED,
          refreshSessionAccessToken: oidcSessionRenewal.refreshAccessToken,
          expireSession: endBrowserSession,
          logger,
        }),
        clientPluginHost,
        grants: headsetGrants,
        identity: deviceIdentity,
        logger,
      })
    );
  }
} else if (VR_ENABLED) {
  logger.error(
    'VR_ENABLED is set but DeoVR and HereSphere routes need VELVET_SERVER_CATALOG_TOKEN'
  );
}
// Headset API paths v1 does not answer, and every one when it is not mounted, get JSON, never
// the app's index.html.
app.use('/api/headset', (_req, res) =>
  res.status(404).json({ error: headsetGrantKey ? 'not_found' : 'vr_disabled' })
);

// ===========================================
// Jellyfin/Emby API Compatibility
// ===========================================
// Mount Jellyfin-compatible API endpoints for media player apps
// Both /jellyfin and /emby paths are supported (same protocol)
if (!JELLYFIN_ENABLED) {
  app.get('/jellyfin/_stats', (_req, res) =>
    res.status(404).json({ code: 'integration_disabled' })
  );
}

if (JELLYFIN_ENABLED) {
  app.use('/jellyfin', jellyfinRoutes);
  app.use('/emby', jellyfinRoutes);

  // Root-level Jellyfin API routes - allows adding server as http://ip:3000 without /jellyfin
  // prefix. Only the Jellyfin API surface is dispatched; /api, /auth, protocol adapters,
  // assets and SPA routes are never shadowed (see jellyfin-root-routing.js).
  app.use(createJellyfinRootDispatcher({ enabled: JELLYFIN_ENABLED, router: jellyfinRoutes }));
}

// Handle client-side routing - serve index.html for all non-API routes
// If the request looks like a static asset (has a file extension) but wasn't found
// by the static file middleware, return 404 to avoid serving index.html with the
// wrong MIME type (which causes ERR_CONTENT_TYPE_MISMATCH for JS/CSS modules).
app.get('/{*splat}', createSpaFallbackHandler(distPath, publicConfig));

// Prevent crashes from stream errors (e.g. client disconnect during media proxy)
process.on('uncaughtException', (err) => {
  // Client disconnects mid-stream are expected; anything else is fatal.
  if (err.code === 'ERR_STREAM_WRITE_AFTER_END' || err.code === 'ECONNRESET') return;
  logger.error('Uncaught exception:', err);
  process.exit(1);
});

const listening = listenerOptions(WEB_TRUST);
http.createServer(listening, app).listen(PORT, HOST);

const httpsConfig = resolveHttpsServerConfig({ cwd: __dirname });
if (httpsConfig.enabled) {
  https.createServer({ ...httpsConfig.options, ...listening }, app).listen(httpsConfig.port);
} else if (process.env.HTTPS_PORT) {
  logger.error(`⚠️  HTTPS server disabled: ${httpsConfig.reason}`);
}

export default app;
