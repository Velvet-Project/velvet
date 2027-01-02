/**
 * Jellyfin/Emby Compatible API Routes
 *
 * Implements a subset of the Jellyfin/Emby API to allow media player apps
 * (Infuse, VLC, Kodi, etc.) to browse Velvet's canonical catalog.
 *
 * Both /jellyfin and /emby paths are supported as they use the same protocol.
 */

import express from 'express';
import logger from '../../../server/logger.js';
import { consumeMountSlash } from '../../../server/mount-paths.js';
import crypto from 'crypto';
import { Readable } from 'node:stream';
import { addressRateLimit } from '../../../server/address-rate-limit.js';
import { clientAddressKey } from '../../../server/client-address.js';
import { serverStorage } from '../../../server/storage-boundary.js';
import {
  DEVELOPMENT_USER_ID,
  createDeviceIdentity,
  parseUsernamePassword,
  readJellyfinIdentityInput,
} from '../../../server/device-identity.js';
import { createVelvetProtocolCatalog } from '../../../server/protocol/velvet-protocol-catalog.js';
import { answerPreparing, createFirstStreams } from '../../../server/protocol/first-stream.js';
import {
  createVelvetPlaybackClient,
  rewritePlaybackManifest,
} from '../../../server/protocol/velvet-playback-client.js';
import { jellyfinCapabilities } from './jellyfin-capabilities.js';
import {
  createProtocolLifecycleTailStore,
  reportProtocolPlaybackProgress,
} from '../../playback/server/protocol-playback.js';
import {
  getServerId,
  getServerInfo,
  secondsToTicks,
  ticksToSeconds,
  stashSceneToJellyfinItem,
  stashPerformerToJellyfinPerson,
  stashStudioToJellyfinStudio,
  stashTagToJellyfinGenre,
  buildLibraryViews,
  buildAuthenticatedUser,
  buildPlaybackInfo,
  localFavoriteToJellyfinItem,
} from './jellyfin-transform.js';

// Create router with case-insensitive routing (Jellyfin clients vary in case usage)
const router = express.Router({ caseSensitive: false });
router.use(consumeMountSlash);

const { keyValueStore, userDataStore, playbackStore } = serverStorage;
let jellyfinLifecycleTailStore = createProtocolLifecycleTailStore(keyValueStore);

// Velvet Server connection and feature flags, set by configureJellyfinUpstream() during gateway
// startup.
let ENABLE_DOWNLOADS = false;
let VELVET_PROTOCOL_SERVICE_TOKEN;
let jellyfinCatalog;
let jellyfinPlayback;
let firstStreams;

// Defaults come from the environment. Throws when the catalog credential is missing, so the
// gateway refuses to start a half-configured Jellyfin plugin.
export const configureJellyfinUpstream = ({
  baseUrl = process.env.VELVET_SERVER_URL || 'http://127.0.0.1:8080',
  catalogToken = process.env.VELVET_SERVER_CATALOG_TOKEN,
  protocolServiceToken = process.env.VELVET_PROTOCOL_SERVICE_TOKEN,
  libraryId = process.env.VELVET_LIBRARY_ID,
  downloadsEnabled = process.env.JELLYFIN_ENABLE_DOWNLOADS === 'true',
} = {}) => {
  VELVET_PROTOCOL_SERVICE_TOKEN = protocolServiceToken;
  ENABLE_DOWNLOADS = downloadsEnabled;
  jellyfinCatalog = createVelvetProtocolCatalog({
    baseUrl,
    token: catalogToken,
    libraryId,
    userDataStore,
    playbackStore,
  });
  jellyfinPlayback = createVelvetPlaybackClient({ baseUrl, token: protocolServiceToken });
  firstStreams = createFirstStreams();
};

// Device Identity is injected by the gateway (server.js) with the auth mode resolved by
// `resolveAuthMode`, so the production refusal for disabled auth cannot be bypassed here. Until
// it is configured every authenticated route fails closed with 503.
let jellyfinIdentity = null;
let jellyfinAuthDisabled = false;
// The gateway's VELVET_WEB_TRUSTED_PROXIES list (client-address.js). The sign-in budget and the
// tracked client address key on that client address, never req.ip or a raw X-Forwarded-For.
let jellyfinTrustedProxies = null;

export const configureJellyfinIdentity = ({
  authMode,
  deviceTokenStore,
  identity,
  trustedProxies = null,
} = {}) => {
  jellyfinTrustedProxies = trustedProxies;
  if (!authMode || authMode.startupError) {
    jellyfinIdentity = null;
    jellyfinAuthDisabled = false;
    return false;
  }
  jellyfinAuthDisabled = authMode.authDisabled === true;
  jellyfinIdentity =
    identity ||
    createDeviceIdentity({
      authDisabled: jellyfinAuthDisabled,
      tokenStore: deviceTokenStore,
    });
  return true;
};

const sendIdentityUnavailable = (res) => {
  // Fail closed without telling the client its credential is bad (it would discard it).
  res.setHeader('Retry-After', '30');
  return res.status(503).json({
    error: 'ServiceUnavailable',
    message: 'Device authentication is temporarily unavailable',
  });
};

const sendIdentityThrottled = (res, retryAfterSeconds) => {
  res.setHeader('Retry-After', String(retryAfterSeconds));
  return res.status(429).json({
    error: 'TooManyRequests',
    message: 'Too many authentication attempts, please try again later',
  });
};

function protocolBase(req) {
  return String(req.baseUrl || '')
    .toLowerCase()
    .includes('emby')
    ? '/emby'
    : '/jellyfin';
}

function signedPlaySessionId(sessionId, userId) {
  const proof = crypto
    .createHmac('sha256', VELVET_PROTOCOL_SERVICE_TOKEN)
    .update(`${userId}\n${sessionId}`)
    .digest('base64url');
  return `${sessionId}.${proof}`;
}

function verifiedSessionId(playSessionId, userId) {
  const value = String(playSessionId || '');
  const splitAt = value.lastIndexOf('.');
  if (splitAt < 1) return null;
  const sessionId = value.slice(0, splitAt);
  const supplied = Buffer.from(value.slice(splitAt + 1));
  const expected = Buffer.from(signedPlaySessionId(sessionId, userId).slice(splitAt + 1));
  return supplied.length === expected.length && crypto.timingSafeEqual(supplied, expected)
    ? sessionId
    : null;
}

const fallbackDeviceProfile = {
  DirectPlayProfiles: [
    { Container: 'mp4,mkv,webm', VideoCodec: 'h264,hevc,vp9,av1', AudioCodec: 'aac,opus,ac3,eac3' },
  ],
  TranscodingProfiles: [
    { Container: 'mp4', VideoCodec: 'h264', AudioCodec: 'aac', Protocol: 'hls' },
  ],
};

// The player's credential headers: Core then runs the call as the credential's owner (the
// owner's client policy and playback sessions) and revalidates the credential on every call.
// Empty for auth-disabled development, where calls run as the protocol service.
const ownerHeaders = (req) => req.jellyfinUser?.coreHeaders || {};

async function createProtocolPlayback(scene, requestBody = {}, userId, req) {
  const renditionId = scene.files?.[0]?.rendition_id || '';
  const capabilities = jellyfinCapabilities({
    DeviceProfile: requestBody.DeviceProfile || fallbackDeviceProfile,
    MaxStreamingBitrate: requestBody.MaxStreamingBitrate,
  });
  const plan = await jellyfinPlayback.createPlan(scene.id, {
    renditionId,
    capabilities,
    headers: ownerHeaders(req),
  });
  const playSessionId = signedPlaySessionId(plan.sessionId, userId);
  const streamUrl = `${protocolBase(req)}/Videos/${encodeURIComponent(scene.id)}/stream.m3u8?playSessionId=${encodeURIComponent(playSessionId)}`;
  return { plan, playSessionId, streamUrl };
}
const createUnavailableUserData = () => ({
  getFavoriteSceneIds: async () => new Set(),
  getFavoriteScenes: async () => [],
  addFavoriteScene: async () => false,
  removeFavoriteScene: async () => false,
  getContinueWatching: () => [],
  getPlaybackProgress: () => null,
  updatePlaybackProgress: () => false,
});
let jellyfinUserData = createUnavailableUserData();

export const configureJellyfinUserData = (userData) => {
  jellyfinUserData = userData || createUnavailableUserData();
};

export const configureJellyfinOperationalStore = (operationalStore) => {
  jellyfinLifecycleTailStore = createProtocolLifecycleTailStore(operationalStore);
};

// Rate limiting for authentication endpoints (6-digit codes are brute-forceable)
const jellyfinAuthRateLimiter = addressRateLimit({
  windowMs: 15 * 60 * 1000, // 15 minutes
  max: 20, // 20 attempts per window
  trustedProxies: () => jellyfinTrustedProxies,
  message: { error: 'Too many authentication attempts, please try again later' },
});

// Accept canonical UUIDs and legacy numeric aliases during the migration window.
function isValidItemId(itemId) {
  const stableId = '(?:\\d+|[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12})';
  return new RegExp(`^(?:${stableId}|(?:performer|studio|tag|playlist)-${stableId})$`, 'i').test(
    itemId
  );
}

// ===========================================
// Client Connection Tracking
// ===========================================

/**
 * In-memory store for tracking connected clients
 * Format: Map<deviceId, { client, device, deviceId, userAgent, ip, lastSeen, firstSeen, requestCount, userId }>
 */
const connectedClients = new Map();

/**
 * Track a client connection/activity
 */
function trackClient(req) {
  const auth = parseJellyfinAuth(req);
  const userAgent = req.headers['user-agent'] || 'Unknown';
  const ip = clientAddressKey(req, jellyfinTrustedProxies);

  // Parse client info from auth header or user agent
  let clientInfo = {
    client: auth?.client || 'Unknown',
    device: auth?.device || 'Unknown',
    deviceId:
      auth?.deviceId ||
      `ua-${crypto
        .createHash('md5')
        .update(userAgent + ip)
        .digest('hex')
        .slice(0, 8)}`,
    version: auth?.version || 'Unknown',
  };

  // Try to parse client from user-agent if not in auth header
  if (clientInfo.client === 'Unknown') {
    if (userAgent.includes('Infuse')) {
      clientInfo.client = 'Infuse';
      const versionMatch = userAgent.match(/Infuse\/(\S+)/);
      if (versionMatch) clientInfo.version = versionMatch[1];
    } else if (userAgent.includes('VidHub')) {
      clientInfo.client = 'VidHub';
    } else if (userAgent.includes('Jellyfin')) {
      clientInfo.client = 'Jellyfin';
      const versionMatch = userAgent.match(/Jellyfin\/(\S+)/);
      if (versionMatch) clientInfo.version = versionMatch[1];
    } else if (userAgent.includes('Emby')) {
      clientInfo.client = 'Emby';
    } else if (userAgent.includes('Kodi')) {
      clientInfo.client = 'Kodi';
    } else if (userAgent.includes('VLC')) {
      clientInfo.client = 'VLC';
    } else if (userAgent.includes('mpv')) {
      clientInfo.client = 'mpv';
    }
  }

  // Parse device from user-agent
  if (clientInfo.device === 'Unknown') {
    if (userAgent.includes('iPhone')) clientInfo.device = 'iPhone';
    else if (userAgent.includes('iPad')) clientInfo.device = 'iPad';
    else if (userAgent.includes('Apple TV') || userAgent.includes('tvOS'))
      clientInfo.device = 'Apple TV';
    else if (userAgent.includes('Android TV') || userAgent.includes('AFT'))
      clientInfo.device = 'Android TV';
    else if (userAgent.includes('Android')) clientInfo.device = 'Android';
    else if (userAgent.includes('Windows')) clientInfo.device = 'Windows';
    else if (userAgent.includes('Mac OS') || userAgent.includes('Macintosh'))
      clientInfo.device = 'Mac';
    else if (userAgent.includes('Linux')) clientInfo.device = 'Linux';
    else if (userAgent.includes('Tizen')) clientInfo.device = 'Samsung TV';
    else if (userAgent.includes('WebOS')) clientInfo.device = 'LG TV';
    else if (userAgent.includes('Roku')) clientInfo.device = 'Roku';
  }

  const now = Date.now();
  const existing = connectedClients.get(clientInfo.deviceId);

  if (existing) {
    existing.lastSeen = now;
    existing.requestCount++;
    existing.lastPath = req.path;
    if (req.jellyfinUser) {
      existing.userId = req.jellyfinUser.userId;
    }
  } else {
    connectedClients.set(clientInfo.deviceId, {
      ...clientInfo,
      userAgent,
      ip,
      firstSeen: now,
      lastSeen: now,
      requestCount: 1,
      lastPath: req.path,
      userId: req.jellyfinUser?.userId || null,
    });
  }
}

/**
 * Get list of connected clients (active within last N minutes)
 */
function getConnectedClients(activeWithinMinutes = 30) {
  const cutoff = Date.now() - activeWithinMinutes * 60 * 1000;
  const clients = [];

  for (const [deviceId, client] of connectedClients) {
    if (client.lastSeen >= cutoff) {
      clients.push({
        ...client,
        deviceId,
        activeDuration: Math.round((client.lastSeen - client.firstSeen) / 1000),
        lastSeenAgo: Math.round((Date.now() - client.lastSeen) / 1000),
      });
    }
  }

  // Sort by last seen (most recent first)
  return clients.sort((a, b) => b.lastSeen - a.lastSeen);
}

/**
 * Get connection statistics
 */
function getConnectionStats() {
  const now = Date.now();
  const clients = Array.from(connectedClients.values());

  const activeNow = clients.filter((c) => now - c.lastSeen < 60000).length; // Active in last minute
  const active5m = clients.filter((c) => now - c.lastSeen < 300000).length; // Active in last 5 minutes
  const active30m = clients.filter((c) => now - c.lastSeen < 1800000).length; // Active in last 30 minutes

  // Count by client type
  const byClient = {};
  const byDevice = {};

  for (const client of clients) {
    if (now - client.lastSeen < 1800000) {
      // Only count active clients
      byClient[client.client] = (byClient[client.client] || 0) + 1;
      byDevice[client.device] = (byDevice[client.device] || 0) + 1;
    }
  }

  return {
    activeNow,
    active5m,
    active30m,
    totalTracked: clients.length,
    byClient,
    byDevice,
  };
}

// Clean up old client records periodically (every 5 minutes)
setInterval(
  () => {
    const cutoff = Date.now() - 60 * 60 * 1000; // Remove clients inactive for 1 hour
    for (const [deviceId, client] of connectedClients) {
      if (client.lastSeen < cutoff) {
        connectedClients.delete(deviceId);
      }
    }
  },
  5 * 60 * 1000
);

/**
 * Parse Jellyfin/Emby authorization header
 * Formats:
 * - X-Emby-Token: <token>
 * - X-MediaBrowser-Token: <token>
 * - Authorization: MediaBrowser Token="<token>", Client="...", Device="...", DeviceId="...", Version="..."
 */
function parseJellyfinAuth(req) {
  const input = readJellyfinIdentityInput(req);
  if (!input.rawToken && !input.client) return null;

  return {
    token: input.rawToken,
    client: input.client?.client,
    device: input.client?.device,
    deviceId: input.client?.deviceId,
    version: input.client?.version,
  };
}

/**
 * Middleware to authenticate Jellyfin/Emby requests using device tokens
 */
async function jellyfinAuth(req, res, next) {
  if (!jellyfinIdentity) return sendIdentityUnavailable(res);

  let identity;
  try {
    identity = await jellyfinIdentity.resolveJellyfin(req);
  } catch (error) {
    return next(error);
  }

  if (identity.status === 'unavailable') return sendIdentityUnavailable(res);

  if (identity.status === 'throttled') {
    trackClient(req);
    return sendIdentityThrottled(res, identity.retryAfterSeconds);
  }

  if (identity.status === 'missing') {
    // Still track unauthenticated requests for debugging
    trackClient(req);
    return res.status(401).json({
      error: 'Unauthorized',
      message: 'Missing authentication token',
    });
  }

  if (identity.status === 'invalid') {
    // Track failed auth attempts
    trackClient(req);
    return res.status(401).json({
      error: 'Unauthorized',
      message: 'Invalid or expired token',
    });
  }

  // Attach user info to request
  req.jellyfinUser = {
    userId: identity.actor.userId,
    accountId: identity.actor.accountId,
    coreHeaders: identity.actor.coreHeaders,
    tokenId: identity.actor.tokenId,
    deviceName: identity.actor.deviceName,
    client: identity.actor.client?.client,
    device: identity.actor.client?.device,
    deviceId: identity.actor.client?.deviceId,
  };

  // Track client connection
  trackClient(req);

  next();
}

// ===========================================
// Favorites Helper Functions
// ===========================================

/**
 * Helper to get user's favorited scene IDs from User Data Persistence
 */
async function getUserFavoriteSceneIds(userId) {
  try {
    return await jellyfinUserData.getFavoriteSceneIds(userId);
  } catch (error) {
    console.error('Error getting favorites:', error.message);
    return new Set();
  }
}

/**
 * Helper to get full favorites data (not just IDs)
 */
async function getUserFavorites(userId) {
  try {
    return await jellyfinUserData.getFavoriteScenes(userId);
  } catch (error) {
    console.error('Error getting favorites:', error.message);
    return [];
  }
}

/**
 * Helper to add scene to favorites
 */
async function addSceneToFavorites(userId, sceneId, sceneData = null) {
  try {
    return await jellyfinUserData.addFavoriteScene(userId, sceneId, sceneData);
  } catch (error) {
    console.error('Error adding to favorites:', error.message);
    return false;
  }
}

/**
 * Helper to remove scene from favorites
 */
async function removeSceneFromFavorites(userId, sceneId) {
  try {
    return await jellyfinUserData.removeFavoriteScene(userId, sceneId);
  } catch (error) {
    console.error('Error removing from favorites:', error.message);
    return false;
  }
}

// ===========================================
// Parameter Validation (prevents path traversal/injection)
// ===========================================

// Validate opaque canonical IDs and supported prefixed protocol IDs.
router.param('itemId', (req, res, next, val) => {
  if (!isValidItemId(val)) return res.status(400).json({ error: 'Invalid item ID' });
  next();
});

// ===========================================
// System Endpoints (No Auth Required)
// ===========================================

// Server info - used for discovery (public, no auth required)
router.get('/System/Info/Public', (req, res) => {
  res.json(getServerInfo());
});

// Server info - authenticated version (same response, but requires auth)
router.get('/System/Info', jellyfinAuth, (req, res) => {
  res.json(getServerInfo());
});

// Ping endpoint
router.get('/System/Ping', (req, res) => {
  res.send('Alive');
});
router.post('/System/Ping', (req, res) => {
  res.send('Alive');
});

// Branding (optional)
router.get('/Branding/Configuration', (req, res) => {
  res.json({
    LoginDisclaimer:
      'Use your device token as the password. Generate tokens in the web app Settings.',
    CustomCss: '',
    SplashscreenEnabled: false,
  });
});

// ===========================================
// Authentication Endpoints
// ===========================================

// Public user list - shown on login screen
// We show a single "manual login" option since we use device tokens
router.get('/Users/Public', (req, res) => {
  res.json([
    {
      Name: 'User',
      ServerId: getServerId(),
      Id: 'manual-login',
      HasPassword: true,
      HasConfiguredPassword: true,
      HasConfiguredEasyPassword: false,
      EnableAutoLogin: false,
      PrimaryImageTag: null,
      // This makes the app show password field
      // The "password" is actually the device token
      Policy: {
        IsAdministrator: false,
        IsHidden: false,
        IsDisabled: false,
      },
    },
  ]);
});

// Get quick connect state (official app checks this)
router.get('/QuickConnect/Enabled', (req, res) => {
  res.json(false);
});

// Authenticate by name (username + password/token)
router.post(
  '/Users/AuthenticateByName',
  jellyfinAuthRateLimiter,
  express.json({ limit: '16kb' }),
  async (req, res, next) => {
    const { Username, Pw } = req.body || {};

    if (!Username || !Pw || typeof Username !== 'string' || typeof Pw !== 'string') {
      return res.status(400).json({
        error: 'BadRequest',
        message: 'Username and password are required',
      });
    }

    if (!jellyfinIdentity) return sendIdentityUnavailable(res);

    // Development bypass - accept any credentials
    if (jellyfinAuthDisabled) {
      const authResponse = buildAuthenticatedUser(
        DEVELOPMENT_USER_ID,
        Username || 'User',
        {
          tokenId: 'dev-token',
          accessToken: Pw || 'dev-access-token',
        },
        { downloadsEnabled: ENABLE_DOWNLOADS }
      );
      return res.json(authResponse);
    }

    // Username field + device code as password, or a pasted `username:code` password.
    const credential = parseUsernamePassword(Username, Pw);
    let identity;
    try {
      identity = await jellyfinIdentity.resolveCredential(credential, null, {
        protocol: 'jellyfin',
        req,
      });
    } catch (error) {
      return next(error);
    }

    if (identity.status === 'unavailable') return sendIdentityUnavailable(res);

    if (identity.status === 'throttled') {
      return sendIdentityThrottled(res, identity.retryAfterSeconds);
    }

    if (identity.status !== 'authenticated') {
      return res.status(401).json({
        error: 'Unauthorized',
        message: 'Invalid credentials',
      });
    }

    // The client presents this `username:code` access token on later requests
    // (X-Emby-Token / MediaBrowser Token). It is the device credential itself; revoking the
    // device token in Web settings invalidates it immediately.
    const accessToken = `${credential.username}:${credential.code}`;
    const authResponse = buildAuthenticatedUser(
      identity.actor.userId,
      credential.username,
      {
        tokenId: identity.actor.tokenId,
        accessToken,
      },
      { downloadsEnabled: ENABLE_DOWNLOADS }
    );

    return res.json(authResponse);
  }
);

// Get current user
router.get('/Users/Me', jellyfinAuth, (req, res) => {
  const authResponse = buildAuthenticatedUser(
    req.jellyfinUser.userId,
    'User',
    { tokenId: req.jellyfinUser.tokenId },
    { downloadsEnabled: ENABLE_DOWNLOADS }
  );
  res.json(authResponse.User);
});

// Get user by ID
router.get('/Users/:userId', jellyfinAuth, (req, res) => {
  const authResponse = buildAuthenticatedUser(
    req.jellyfinUser.userId,
    'User',
    { tokenId: req.jellyfinUser.tokenId },
    { downloadsEnabled: ENABLE_DOWNLOADS }
  );
  res.json(authResponse.User);
});

// ===========================================
// Library Endpoints
// ===========================================

// Get virtual folders (library folders) - required by Infuse
// Returns a single "Scenes" library since Stash doesn't have multiple libraries
router.get('/Library/VirtualFolders', jellyfinAuth, (req, res) => {
  res.json([
    {
      Name: 'Scenes',
      Locations: ['/media/scenes'],
      CollectionType: 'movies',
      LibraryOptions: {
        EnablePhotos: false,
        EnableRealtimeMonitor: false,
        EnableChapterImageExtraction: false,
        ExtractChapterImagesDuringLibraryScan: false,
        PathInfos: [{ Path: '/media/scenes' }],
        SaveLocalMetadata: false,
        EnableInternetProviders: false,
        EnableAutomaticSeriesGrouping: false,
        EnableEmbeddedTitles: false,
        EnableEmbeddedEpisodeInfos: false,
        AutomaticRefreshIntervalDays: 0,
        PreferredMetadataLanguage: '',
        MetadataCountryCode: '',
        SeasonZeroDisplayName: 'Specials',
        MetadataSavers: [],
        DisabledLocalMetadataReaders: [],
        LocalMetadataReaderOrder: [],
        DisabledSubtitleFetchers: [],
        SubtitleFetcherOrder: [],
        SkipSubtitlesIfEmbeddedSubtitlesPresent: false,
        SkipSubtitlesIfAudioTrackMatches: false,
        SubtitleDownloadLanguages: [],
        RequirePerfectSubtitleMatch: true,
        SaveSubtitlesWithMedia: true,
        TypeOptions: [],
      },
      ItemId: 'library-scenes',
      PrimaryImageItemId: null,
      RefreshProgress: 0,
      RefreshStatus: 'Idle',
    },
  ]);
});

// Get library views (collections)
router.get('/Users/:userId/Views', jellyfinAuth, (req, res) => {
  const views = buildLibraryViews(req.jellyfinUser.userId);
  res.json(views);
});

// Streamyfin uses short-form URL without userId in path (gets it from token)
router.get('/UserViews', jellyfinAuth, (req, res) => {
  const views = buildLibraryViews(req.jellyfinUser.userId);
  res.json(views);
});

// Get items (main browsing endpoint)
router.get('/Users/:userId/Items', jellyfinAuth, async (req, res) => {
  try {
    const catalogResult = await jellyfinCatalog.getProtocolLibraryItems({
      query: req.query,
      userId: req.jellyfinUser.userId,
    });

    if (catalogResult.kind === 'studios') {
      return res.json({
        Items: catalogResult.studios.map((studio) => ({
          Id: `studio-${studio.id}`,
          ServerId: getServerId(),
          Name: studio.name,
          Type: 'BoxSet',
          CollectionType: 'movies',
          IsFolder: true,
          ChildCount: studio.sceneCount || 0,
          ImageTags: studio.image_path ? { Primary: studio.id } : {},
          PrimaryImageTag: studio.image_path ? studio.id : null,
          SortName: studio.name?.toLowerCase(),
        })),
        TotalRecordCount: catalogResult.total,
        StartIndex: catalogResult.startIndex,
      });
    }

    if (catalogResult.kind === 'tags') {
      return res.json({
        Items: catalogResult.tags.map((tag) => ({
          Id: `tag-${tag.id}`,
          ServerId: getServerId(),
          Name: tag.name,
          Type: 'Genre',
          IsFolder: true,
          ChildCount: tag.sceneCount || 0,
          ImageTags: tag.image_path ? { Primary: tag.id } : {},
          PrimaryImageTag: tag.image_path ? tag.id : null,
          SortName: tag.name?.toLowerCase(),
        })),
        TotalRecordCount: catalogResult.total,
        StartIndex: catalogResult.startIndex,
      });
    }

    if (catalogResult.kind === 'favorites') {
      return res.json({
        Items: catalogResult.favorites.map((favorite) =>
          localFavoriteToJellyfinItem(favorite, { downloadsEnabled: ENABLE_DOWNLOADS })
        ),
        TotalRecordCount: catalogResult.total,
        StartIndex: catalogResult.startIndex,
      });
    }

    res.json({
      Items: catalogResult.scenes.map(({ scene, playbackProgress, isFavorite }) =>
        stashSceneToJellyfinItem(scene, {
          playbackProgress,
          isFavorite,
          downloadsEnabled: ENABLE_DOWNLOADS,
        })
      ),
      TotalRecordCount: catalogResult.total,
      StartIndex: catalogResult.startIndex,
    });
  } catch (error) {
    console.error('Jellyfin Items error:', error.message);
    res.status(500).json({ error: 'Failed to fetch items' });
  }
});

// ===========================================
// Continue Watching / Resume Endpoints
// IMPORTANT: These routes MUST come before /Items/:itemId to prevent
// "Resume" and "Latest" from being captured as itemId parameters
// ===========================================

// Get resume items (Continue Watching)
router.get('/Users/:userId/Items/Resume', jellyfinAuth, async (req, res) => {
  try {
    const { Limit = '12' } = req.query;
    const limit = Math.min(parseInt(Limit, 10) || 50, 50);

    // Get in-progress scenes from SQLite
    const continueWatching = jellyfinUserData.getContinueWatching(req.jellyfinUser.userId, limit);

    if (continueWatching.length === 0) {
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: 0,
      });
    }

    const sceneIds = continueWatching.map((progress) => String(progress.sceneId)).filter(Boolean);

    if (sceneIds.length === 0) {
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: 0,
      });
    }

    const scenes = await jellyfinCatalog.getScenesByIds(sceneIds);

    // Create a map of scenes for ordering
    const sceneMap = new Map(scenes.map((s) => [s.id, s]));
    const favoriteIds = await getUserFavoriteSceneIds(req.jellyfinUser.userId);

    // Transform and order by continue watching order (most recent first)
    const items = continueWatching
      .map((p) => {
        const scene = sceneMap.get(p.sceneId);
        if (!scene) return null;
        const isFavorite = favoriteIds.has(p.sceneId);
        return stashSceneToJellyfinItem(scene, {
          playbackProgress: p,
          isFavorite,
          downloadsEnabled: ENABLE_DOWNLOADS,
        });
      })
      .filter(Boolean);

    res.json({
      Items: items,
      TotalRecordCount: items.length,
      StartIndex: 0,
    });
  } catch (error) {
    console.error('Jellyfin Resume error:', error.message);
    res.status(500).json({ error: 'Failed to fetch resume items' });
  }
});

// Streamyfin uses short-form URL without userId in path
router.get('/UserItems/Resume', jellyfinAuth, async (req, res) => {
  try {
    const { Limit = '12' } = req.query;
    const limit = Math.min(parseInt(Limit, 10) || 50, 50);

    const continueWatching = jellyfinUserData.getContinueWatching(req.jellyfinUser.userId, limit);

    if (continueWatching.length === 0) {
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: 0,
      });
    }

    const sceneIds = continueWatching.map((progress) => String(progress.sceneId)).filter(Boolean);

    if (sceneIds.length === 0) {
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: 0,
      });
    }

    let scenes;
    try {
      scenes = await jellyfinCatalog.getScenesByIds(sceneIds);
    } catch (catalogError) {
      logger.error('Velvet catalog query failed for resume items:', catalogError.message);
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: 0,
      });
    }

    // Map scenes back to continue watching order with progress
    const sceneMap = new Map(scenes.map((s) => [s.id, s]));
    const favoriteIds = await getUserFavoriteSceneIds(req.jellyfinUser.userId);

    const items = continueWatching
      .filter((cw) => sceneMap.has(cw.sceneId))
      .map((cw) => {
        const scene = sceneMap.get(cw.sceneId);
        const isFavorite = favoriteIds.has(cw.sceneId);
        return stashSceneToJellyfinItem(scene, {
          playbackProgress: {
            positionSeconds: cw.positionSeconds,
            durationSeconds: cw.durationSeconds,
            completed: false,
          },
          isFavorite,
          downloadsEnabled: ENABLE_DOWNLOADS,
        });
      });

    res.json({
      Items: items,
      TotalRecordCount: items.length,
      StartIndex: 0,
    });
  } catch (error) {
    console.error('Jellyfin Resume (short-form) error:', error.message);
    res.json({
      Items: [],
      TotalRecordCount: 0,
      StartIndex: 0,
    });
  }
});

// Get latest items
router.get('/Users/:userId/Items/Latest', jellyfinAuth, async (req, res) => {
  try {
    const { Limit = '20' } = req.query;
    const items = await jellyfinCatalog.getProtocolLatestScenes({
      userId: req.jellyfinUser.userId,
      limit: Limit,
    });

    res.json(
      items.map(({ scene, playbackProgress, isFavorite }) =>
        stashSceneToJellyfinItem(scene, {
          playbackProgress,
          isFavorite,
          downloadsEnabled: ENABLE_DOWNLOADS,
        })
      )
    );
  } catch (error) {
    console.error('Jellyfin Latest error:', error.message);
    res.status(500).json({ error: 'Failed to fetch latest items' });
  }
});

// Suggestions endpoint (Streamyfin uses this for recommendations)
router.get('/Items/Suggestions', jellyfinAuth, async (req, res) => {
  try {
    const { Limit = '20' } = req.query;
    const items = await jellyfinCatalog.getProtocolSuggestions({
      userId: req.jellyfinUser.userId,
      limit: Limit,
    });

    res.json({
      Items: items.map(({ scene, playbackProgress, isFavorite }) =>
        stashSceneToJellyfinItem(scene, {
          playbackProgress,
          isFavorite,
          downloadsEnabled: ENABLE_DOWNLOADS,
        })
      ),
      TotalRecordCount: items.length,
      StartIndex: 0,
    });
  } catch (error) {
    console.error('Jellyfin Suggestions error:', error.message);
    res.status(500).json({ error: 'Failed to fetch suggestions' });
  }
});

// Root-level Latest endpoint (some clients use this format)
router.get('/Items/Latest', jellyfinAuth, async (req, res) => {
  try {
    const { Limit = '20' } = req.query;
    const items = await jellyfinCatalog.getProtocolLatestScenes({
      userId: req.jellyfinUser.userId,
      limit: Limit,
    });

    res.json(
      items.map(({ scene, playbackProgress, isFavorite }) =>
        stashSceneToJellyfinItem(scene, {
          playbackProgress,
          isFavorite,
          downloadsEnabled: ENABLE_DOWNLOADS,
        })
      )
    );
  } catch (error) {
    console.error('Jellyfin Items/Latest error:', error.message);
    res.status(500).json({ error: 'Failed to fetch latest items' });
  }
});

// Get single item
router.get('/Items/:itemId', jellyfinAuth, async (req, res) => {
  try {
    const { itemId } = req.params;

    // Check if it's a special/library ID - return library info instead of querying Stash
    const libraryItems = {
      'scenes-library': { Name: 'Scenes', CollectionType: 'movies' },
      'library-scenes': { Name: 'Scenes', CollectionType: 'movies' },
    };

    if (libraryItems[itemId]) {
      const lib = libraryItems[itemId];
      return res.json({
        Id: itemId,
        ServerId: getServerId(),
        Name: lib.Name,
        Type: 'CollectionFolder',
        CollectionType: lib.CollectionType,
        IsFolder: true,
        ImageTags: {},
        SortName: lib.Name.toLowerCase(),
      });
    }

    const entityMatch = /^(performer|studio|tag)-(.+)$/.exec(itemId);
    if (entityMatch) {
      const graph = await jellyfinCatalog.getEntityGraph(entityMatch[2]);
      const entity = {
        ...graph.entity,
        details: graph.entity?.description || '',
        image_path: null,
        sceneCount: graph.sceneCount || 0,
      };
      if (entityMatch[1] === 'performer') {
        return res.json(stashPerformerToJellyfinPerson(entity));
      }
      if (entityMatch[1] === 'studio') {
        return res.json(stashStudioToJellyfinStudio(entity));
      }
      return res.json(stashTagToJellyfinGenre(entity));
    }
    if (itemId.startsWith('playlist-')) {
      return res
        .status(404)
        .json({ error: 'Playlist detail is available through the playlist API.' });
    }

    // Opening an item's details is a scene open for its owner (Core's lookup on open).
    const scene = await jellyfinCatalog.getSceneById(itemId, {
      actingAccount: req.jellyfinUser?.accountId,
    });

    if (!scene) {
      return res.status(404).json({ error: 'Item not found' });
    }

    // Get playback progress
    const progress = jellyfinUserData.getPlaybackProgress(req.jellyfinUser.userId, itemId);

    // Check if favorited
    const favoriteIds = await getUserFavoriteSceneIds(req.jellyfinUser.userId);
    const isFavorite = favoriteIds.has(itemId);

    const item = stashSceneToJellyfinItem(scene, {
      playbackProgress: progress,
      isFavorite,
      downloadsEnabled: ENABLE_DOWNLOADS,
    });
    res.json(item);
  } catch (error) {
    console.error('Jellyfin Item error:', error.message);
    res.status(500).json({ error: 'Failed to fetch item' });
  }
});

// Get single item with user prefix (VidHub uses this format)
router.get('/Users/:userId/Items/:itemId', jellyfinAuth, (req, res, next) => {
  // Forward to /Items/:itemId handler
  req.url = `/Items/${req.params.itemId}`;
  router.handle(req, res, next);
});

/**
 * Shared handler for PlaybackInfo requests (GET and POST)
 * Extracted to avoid recursion issues with router.handle()
 */
async function handlePlaybackInfo(itemId, userId, req, res) {
  try {
    // Asking to play an item is a scene open for its owner (Core's lookup on open).
    const scene = await jellyfinCatalog.getSceneById(itemId, {
      actingAccount: req.jellyfinUser?.accountId,
    });

    if (!scene) {
      return res.status(404).json({ error: 'Item not found' });
    }

    const progress = jellyfinUserData.getPlaybackProgress(userId, itemId);
    const playbackInfo = buildPlaybackInfo(scene, progress);
    const playback = await createProtocolPlayback(scene, req.body || {}, userId, req);
    playbackInfo.PlaySessionId = playback.playSessionId;
    playbackInfo.MediaSources = playbackInfo.MediaSources.map((source) => ({
      ...source,
      Id: playback.plan.rendition.id,
      Path: playback.streamUrl,
      Container: 'hls',
      DirectStreamUrl: playback.streamUrl,
      DirectPlayUrl: playback.streamUrl,
      SupportsDirectPlay: playback.plan.intent === 'direct',
      SupportsDirectStream: true,
      SupportsTranscoding: playback.plan.intent === 'transcode',
      TranscodingUrl: playback.plan.intent === 'transcode' ? playback.streamUrl : null,
      TranscodingContainer: playback.plan.intent === 'transcode' ? 'hls' : null,
      TranscodingSubProtocol: playback.plan.intent === 'transcode' ? 'hls' : null,
    }));

    res.json(playbackInfo);
  } catch (error) {
    // Core found no rendition this device can play within its limits (for
    // example an audio track that cannot fit the bitrate and no AAC to
    // convert it to). Jellyfin answers that with a successful PlaybackInfo
    // carrying no sources and its reason; clients read ErrorCode only from
    // a 200 and treat any other status as a server failure.
    if (error?.status === 409) {
      return res
        .status(200)
        .json({ MediaSources: [], PlaySessionId: null, ErrorCode: 'NoCompatibleStream' });
    }
    console.error('Jellyfin PlaybackInfo error:', error.message);
    res.status(500).json({ error: 'Failed to fetch playback info' });
  }
}

// Get playback info
router.get('/Items/:itemId/PlaybackInfo', jellyfinAuth, async (req, res) => {
  await handlePlaybackInfo(req.params.itemId, req.jellyfinUser.userId, req, res);
});

// POST version for playback info (Jellyfin clients send POST with DeviceProfile in body)
router.post('/Items/:itemId/PlaybackInfo', jellyfinAuth, express.json(), async (req, res) => {
  await handlePlaybackInfo(req.params.itemId, req.jellyfinUser.userId, req, res);
});

// User-prefixed PlaybackInfo routes (VidHub uses this format)
router.get('/Users/:userId/Items/:itemId/PlaybackInfo', jellyfinAuth, async (req, res) => {
  await handlePlaybackInfo(req.params.itemId, req.jellyfinUser.userId, req, res);
});

router.post(
  '/Users/:userId/Items/:itemId/PlaybackInfo',
  jellyfinAuth,
  express.json(),
  async (req, res) => {
    await handlePlaybackInfo(req.params.itemId, req.jellyfinUser.userId, req, res);
  }
);

// ===========================================
// Similar Items & Intros Endpoints
// ===========================================

/**
 * Get similar items (recommendations based on shared performers/studios/tags)
 * Returns scenes that share content characteristics with the given item
 */
router.get('/Items/:itemId/Similar', jellyfinAuth, async (req, res) => {
  try {
    const { itemId } = req.params;
    const limit = Math.min(parseInt(req.query.Limit, 10) || 12, 50);
    const sourceScene = await jellyfinCatalog.getSceneById(itemId);
    const relatedEntityIds = [
      ...(sourceScene.performers || []).map((performer) => performer.id),
      ...(sourceScene.studio ? [sourceScene.studio.id] : []),
      ...(sourceScene.tags || []).map((tag) => tag.id),
    ];
    const candidates = (
      await Promise.all(
        relatedEntityIds
          .slice(0, 12)
          .map((entityId) => jellyfinCatalog.getEntityGraph(entityId).catch(() => ({ scenes: [] })))
      )
    ).flatMap((graph) => graph.scenes || []);
    const candidateIds = [...new Set(candidates.map((scene) => scene.id))]
      .filter((sceneId) => sceneId !== itemId)
      .slice(0, limit);
    const similarScenes = await jellyfinCatalog.getScenesByIds(candidateIds);

    // Get favorites for the user
    const favoriteIds = await getUserFavoriteSceneIds(req.jellyfinUser.userId);

    const items = similarScenes.map((scene) => {
      const isFavorite = favoriteIds.has(scene.id);
      return stashSceneToJellyfinItem(scene, { isFavorite, downloadsEnabled: ENABLE_DOWNLOADS });
    });

    res.json({
      Items: items,
      TotalRecordCount: items.length,
      StartIndex: 0,
    });
  } catch (error) {
    console.error('Jellyfin Similar Items error:', error.message);
    res.status(500).json({ error: 'Failed to fetch similar items' });
  }
});

// User-prefixed Similar route
router.get('/Users/:userId/Items/:itemId/Similar', jellyfinAuth, (req, res, next) => {
  req.url = `/Items/${req.params.itemId}/Similar?${new URL(req.url, 'http://x').search.slice(1)}`;
  router.handle(req, res, next);
});

/**
 * Get intro videos (pre-roll) for an item
 * Returns empty array since we don't have pre-roll videos in Stash
 */
router.get('/Items/:itemId/Intros', jellyfinAuth, (req, res) => {
  // Stash doesn't have intro/pre-roll videos, return empty
  res.json({
    Items: [],
    TotalRecordCount: 0,
    StartIndex: 0,
  });
});

// User-prefixed Intros route
router.get('/Users/:userId/Items/:itemId/Intros', jellyfinAuth, (req, res) => {
  res.json({
    Items: [],
    TotalRecordCount: 0,
    StartIndex: 0,
  });
});

// ===========================================
// Media Streaming Endpoints
// ===========================================

async function proxyPlaybackResponse(upstream, req, res, playSessionId) {
  res.status(upstream.status);
  for (const header of VELVET_MEDIA_RESPONSE_HEADERS) {
    const value = upstream.headers.get(header);
    if (value) res.setHeader(header, value);
  }
  const contentType = upstream.headers.get('content-type') || '';
  if (req.method === 'HEAD' || !upstream.body) return res.end();
  if (contentType.includes('mpegurl')) {
    const declaredLength = Number(upstream.headers.get('content-length') || 0);
    if (declaredLength > 8 * 1024 * 1024) {
      return res.status(502).json({ error: 'Playback manifest exceeded its supported size' });
    }
    const manifest = await upstream.text();
    if (Buffer.byteLength(manifest) > 8 * 1024 * 1024) {
      return res.status(502).json({ error: 'Playback manifest exceeded its supported size' });
    }
    const rewritten = rewritePlaybackManifest(manifest, protocolBase(req), playSessionId);
    res.removeHeader('content-length');
    return res.send(rewritten);
  }
  await new Promise((resolve, reject) => {
    const stream = Readable.fromWeb(upstream.body);
    stream.once('error', reject);
    res.once('close', () => stream.destroy());
    res.once('finish', resolve);
    stream.pipe(res);
  });
}

async function proxyVideoStream(itemId, req, res) {
  try {
    let playSessionId = String(req.query.playSessionId || '');
    let sessionId = verifiedSessionId(playSessionId, req.jellyfinUser.userId);
    const { userId, tokenId, deviceId } = req.jellyfinUser;
    const login = JSON.stringify([userId, tokenId || '']);
    const head = req.method === 'HEAD';
    const ask = (id, waiting) =>
      jellyfinPlayback.fetchMaster(id, {
        method: head ? 'HEAD' : 'GET',
        headers: {
          ...(req.headers['if-none-match']
            ? { 'if-none-match': req.headers['if-none-match'] }
            : {}),
          ...ownerHeaders(req),
        },
        ...waiting,
      });
    let upstream;
    if (sessionId) {
      upstream = await firstStreams.ready({ login, sessionId, ask, response: res });
    } else {
      ({ sessionId, upstream } = await firstStreams.open({
        login,
        // Two devices can use one code, so an app that names no device shares with nobody.
        delivery: [itemId, deviceId || crypto.randomUUID()],
        start: async () => {
          const scene = await jellyfinCatalog.getSceneById(itemId);
          return (await createProtocolPlayback(scene, {}, userId, req)).plan.sessionId;
        },
        ask,
        end: (id) => jellyfinPlayback.revoke(id, { headers: ownerHeaders(req) }),
        response: res,
        head,
      }));
      playSessionId = signedPlaySessionId(sessionId, userId);
    }
    if (!upstream) return undefined;
    if (upstream.preparing) return answerPreparing(res);
    await proxyPlaybackResponse(upstream, req, res, playSessionId);
  } catch (error) {
    if (error?.status === 409 && !res.headersSent) {
      // No rendition this device can play within its limits.
      return res
        .status(409)
        .json({ error: 'No compatible stream', ErrorCode: 'NoCompatibleStream' });
    }
    console.error('Video proxy error:', error.message);
    if (!res.headersSent) {
      res.status(500).json({ error: 'Failed to stream video' });
    }
  }
}

// Every protocol playback response is an authenticated Velvet HLS master manifest.
//
// Express answers HEAD with the first matching GET route unless a HEAD route matched before it,
// so every HEAD route in this file is registered ahead of its GET twin.
router.head('/Videos/:itemId/stream', jellyfinAuth, async (req, res) => {
  await proxyVideoStream(req.params.itemId, req, res);
});
router.get('/Videos/:itemId/stream', jellyfinAuth, async (req, res) => {
  await proxyVideoStream(req.params.itemId, req, res);
});

// Alternate stream path with format (e.g., /Videos/123/stream.mp4). Express 4 matched this
// against the encoded path with a dot-free format, so `stream.mp4.extra` fell through to the
// 501 fallback while `stream.mp4%2Eextra` matched; Express 5's string syntax would match both.
const VIDEO_STREAM_WITH_FORMAT = /^\/Videos\/(?<itemId>[^/]+?)\/stream\.(?<format>[^/.]+?)\/?$/i;
router.head(VIDEO_STREAM_WITH_FORMAT, jellyfinAuth, async (req, res) => {
  await proxyVideoStream(req.params.itemId, req, res);
});
router.get(VIDEO_STREAM_WITH_FORMAT, jellyfinAuth, async (req, res) => {
  await proxyVideoStream(req.params.itemId, req, res);
});

// HEAD first: registered after the GET route, it never ran, and HEAD got the GET handler's
// upstream GET and JSON 404.
router.head('/Playback/:sessionId/resources/:resourceId', jellyfinAuth, async (req, res) => {
  const playSessionId = String(req.query.playSessionId || '');
  const sessionId = verifiedSessionId(playSessionId, req.jellyfinUser.userId);
  if (!sessionId || sessionId !== req.params.sessionId) {
    return res.status(404).end();
  }
  const upstream = await jellyfinPlayback.fetchResource(sessionId, req.params.resourceId, {
    method: 'HEAD',
    headers: { ...(req.headers.range ? { range: req.headers.range } : {}), ...ownerHeaders(req) },
  });
  await proxyPlaybackResponse(upstream, req, res, playSessionId);
});

router.get('/Playback/:sessionId/resources/:resourceId', jellyfinAuth, async (req, res) => {
  const playSessionId = String(req.query.playSessionId || '');
  const sessionId = verifiedSessionId(playSessionId, req.jellyfinUser.userId);
  if (!sessionId || sessionId !== req.params.sessionId) {
    return res.status(404).json({ error: 'Playback resource not found' });
  }
  const headers = {};
  for (const name of ['range', 'if-none-match', 'if-modified-since']) {
    if (req.headers[name]) headers[name] = req.headers[name];
  }
  const upstream = await jellyfinPlayback.fetchResource(sessionId, req.params.resourceId, {
    method: 'GET',
    headers: { ...headers, ...ownerHeaders(req) },
  });
  await proxyPlaybackResponse(upstream, req, res, playSessionId);
});

// ===========================================
// Image Endpoints
// ===========================================

const VELVET_MEDIA_RESPONSE_HEADERS = [
  'accept-ranges',
  'cache-control',
  'content-length',
  'content-range',
  'content-disposition',
  'content-type',
  'etag',
  'last-modified',
];

async function proxyVelvetResource(resourcePath, req, res) {
  const requestHeaders = {};
  for (const header of ['range', 'if-none-match', 'if-modified-since']) {
    if (req.headers[header]) requestHeaders[header] = req.headers[header];
  }
  // A player's artwork goes to Core as its owner, so the owner's image policy applies.
  const owner = ownerHeaders(req);
  const upstream = Object.keys(owner).length
    ? await jellyfinPlayback.fetchPath(resourcePath, {
        method: req.method === 'HEAD' ? 'HEAD' : 'GET',
        headers: { ...requestHeaders, ...owner },
      })
    : await jellyfinCatalog.fetchResource(resourcePath, {
        method: req.method === 'HEAD' ? 'HEAD' : 'GET',
        headers: requestHeaders,
      });
  res.status(upstream.status);
  for (const header of VELVET_MEDIA_RESPONSE_HEADERS) {
    const value = upstream.headers.get(header);
    if (value) res.setHeader(header, value);
  }
  if (req.method === 'HEAD' || !upstream.body) return res.end();
  await new Promise((resolve, reject) => {
    const stream = Readable.fromWeb(upstream.body);
    stream.once('error', reject);
    res.once('close', () => stream.destroy());
    res.once('finish', resolve);
    stream.pipe(res);
  });
}

// Scene artwork is fetched with the plugin's server-only catalog credential after Jellyfin auth.
// Entity artwork is intentionally unavailable until the canonical entity artwork seam exists.
router.get('/Items/:itemId/Images/:imageType', jellyfinAuth, async (req, res) => {
  try {
    const { itemId } = req.params;
    if (/^(?:performer|studio|tag)-/.test(itemId)) {
      return res.status(404).json({ error: 'No canonical entity artwork is available' });
    }
    const scene = await jellyfinCatalog.getSceneById(itemId);
    const resourcePath = scene.paths?.screenshot;
    if (!resourcePath) return res.status(404).json({ error: 'No image available' });
    await proxyVelvetResource(resourcePath, req, res);
  } catch (error) {
    console.error('Jellyfin image error:', error.message);
    res.status(500).json({ error: 'Failed to fetch image' });
  }
});

// Additional image endpoint with index (some clients use this format)
router.get('/Items/:itemId/Images/:imageType/:imageIndex', jellyfinAuth, (req, res, next) => {
  // Redirect to base image endpoint
  const { itemId, imageType } = req.params;
  req.url = `/Items/${itemId}/Images/${imageType}`;
  router.handle(req, res, next);
});

// ===========================================
// Download Endpoints
// ===========================================

// Middleware to check if downloads are enabled
function checkDownloadsEnabled(req, res, next) {
  if (!ENABLE_DOWNLOADS) {
    return res.status(403).json({
      error: 'Downloads disabled',
      message:
        'Downloads are disabled on this server. Set JELLYFIN_ENABLE_DOWNLOADS=true to enable.',
    });
  }
  // Originals need Velvet Server's download authority and the owner's download policy, which a
  // player credential does not carry; the adapter's own service token must not stand in for them.
  // Players are refused until Core has a download flow authorized for the owner.
  if (req.jellyfinUser?.coreHeaders) {
    return res.status(403).json({
      error: 'Downloads disabled',
      message: 'Downloading originals is not available to media players signed in with a code.',
    });
  }
  next();
}

// Download item (direct file download)
router.get('/Items/:itemId/Download', jellyfinAuth, checkDownloadsEnabled, async (req, res) => {
  try {
    const { itemId } = req.params;
    const scene = await jellyfinCatalog.getSceneById(itemId);
    const rendition = scene.files?.[0];
    if (!rendition?.rendition_id) return res.status(404).json({ error: 'File not found' });
    const headers = {};
    for (const name of ['range', 'if-none-match', 'if-modified-since']) {
      if (req.headers[name]) headers[name] = req.headers[name];
    }
    const upstream = await jellyfinPlayback.fetchOriginal(scene.id, rendition.rendition_id, {
      method: 'GET',
      headers,
    });
    await proxyPlaybackResponse(upstream, req, res, '');
  } catch (error) {
    console.error('Jellyfin download error:', error.message);
    if (!res.headersSent) {
      res.status(500).json({ error: 'Download failed' });
    } else {
      res.end();
    }
  }
});

// Sync endpoints for offline downloads (Jellyfin mobile apps)
router.get('/Sync/Jobs', jellyfinAuth, checkDownloadsEnabled, (req, res) => {
  // Return empty sync jobs list - we don't track downloads server-side
  res.json([]);
});

router.post('/Sync/Jobs', jellyfinAuth, checkDownloadsEnabled, express.json(), (req, res) => {
  // Accept sync job creation but don't actually track it
  // The download URL will be provided and the client handles the rest
  const { ItemIds, Name, Quality } = req.body || {};

  res.json({
    Id: crypto.randomUUID(),
    TargetId: req.jellyfinUser.userId,
    Name: Name || 'Download',
    Quality: Quality || 'Original',
    Status: 'Queued',
    Progress: 0,
    ItemCount: ItemIds?.length || 0,
    DateCreated: new Date().toISOString(),
  });
});

// Sync job item info - used to get download URLs
router.get('/Sync/JobItems', jellyfinAuth, checkDownloadsEnabled, async (req, res) => {
  const { JobId, ItemIds } = req.query;

  if (!ItemIds) {
    return res.json({ Items: [], TotalRecordCount: 0, StartIndex: 0 });
  }

  const itemIdList = ItemIds.split(',');
  const items = itemIdList.map((itemId) => ({
    Id: crypto.randomUUID(),
    JobId: JobId || crypto.randomUUID(),
    ItemId: itemId,
    Status: 'ReadyToTransfer',
    Progress: 100,
    AdditionalFiles: [],
    MediaSource: {
      Id: itemId,
      Path: `/jellyfin/Items/${itemId}/Download`,
      Protocol: 'Http',
      SupportsDirectPlay: true,
      SupportsDirectStream: true,
    },
  }));

  res.json({
    Items: items,
    TotalRecordCount: items.length,
    StartIndex: 0,
  });
});

// Delete sync job
router.delete('/Sync/Jobs/:jobId', jellyfinAuth, checkDownloadsEnabled, (req, res) => {
  res.status(204).send();
});

// Get sync options (what quality/profiles are available)
router.get('/Sync/Options', jellyfinAuth, checkDownloadsEnabled, (req, res) => {
  res.json({
    DeviceOptions: [],
    QualityOptions: [
      {
        Name: 'Original',
        Id: 'Original',
        Description: 'Original quality',
        IsOriginalQuality: true,
      },
    ],
    ProfileOptions: [],
  });
});

// ===========================================
// Session Management Endpoints
// ===========================================

// Report client capabilities (Streamyfin uses this)
router.post('/Sessions/Capabilities/Full', jellyfinAuth, express.json(), (req, res) => {
  // This endpoint is used by clients to report their playback capabilities
  // We accept it but don't need to do anything with the data since we're not transcoding
  res.status(204).send();
});

// ===========================================
// Playback Reporting Endpoints
// ===========================================

// Report playback start
router.post('/Sessions/Playing', jellyfinAuth, express.json(), async (req, res) => {
  try {
    const { ItemId, PositionTicks = 0 } = req.body || {};

    if (ItemId) {
      const positionSeconds = ticksToSeconds(PositionTicks);
      // We'll update progress with 0 duration initially, full duration comes with Progress reports
      // Jellyfin does not include duration in Playing. The first Progress
      // message starts the normalized lifecycle once its timeline is known.
      jellyfinUserData.updatePlaybackProgress(req.jellyfinUser.userId, ItemId, positionSeconds, 0);
    }

    res.status(204).send();
  } catch (error) {
    console.error('Jellyfin Playing error:', error.message);
    res.status(204).send();
  }
});

// Report playback progress
router.post('/Sessions/Playing/Progress', jellyfinAuth, express.json(), async (req, res) => {
  try {
    const { ItemId, PositionTicks = 0, RunTimeTicks } = req.body || {};

    if (ItemId) {
      const positionSeconds = ticksToSeconds(PositionTicks);
      const durationSeconds = ticksToSeconds(RunTimeTicks || 0);
      await reportProtocolPlaybackProgress(
        jellyfinUserData,
        req.jellyfinUser.userId,
        ItemId,
        positionSeconds,
        durationSeconds,
        { kind: 'progress', lifecycleTailStore: jellyfinLifecycleTailStore }
      );
    }

    res.status(204).send();
  } catch (error) {
    console.error('Jellyfin Progress error:', error.message);
    res.status(204).send();
  }
});

// Report playback stopped
router.post('/Sessions/Playing/Stopped', jellyfinAuth, express.json(), async (req, res) => {
  try {
    const { ItemId, PositionTicks = 0, RunTimeTicks, PlaySessionId } = req.body || {};

    if (ItemId) {
      const positionSeconds = ticksToSeconds(PositionTicks);
      const durationSeconds = ticksToSeconds(RunTimeTicks || 0);
      await reportProtocolPlaybackProgress(
        jellyfinUserData,
        req.jellyfinUser.userId,
        ItemId,
        positionSeconds,
        durationSeconds,
        { kind: 'stopped', lifecycleTailStore: jellyfinLifecycleTailStore }
      );
    }

    const sessionId = verifiedSessionId(PlaySessionId, req.jellyfinUser.userId);
    if (sessionId) {
      await jellyfinPlayback.revoke(sessionId, { headers: ownerHeaders(req) });
    }

    res.status(204).send();
  } catch (error) {
    console.error('Jellyfin Stopped error:', error.message);
    res.status(204).send();
  }
});

// Mark item as played
router.post('/Users/:userId/PlayedItems/:itemId', jellyfinAuth, async (req, res) => {
  try {
    const { itemId } = req.params;

    const scene = await jellyfinCatalog.getSceneById(itemId);
    const duration = scene.files?.[0]?.duration || 0;

    // Mark as fully watched
    await reportProtocolPlaybackProgress(
      jellyfinUserData,
      req.jellyfinUser.userId,
      itemId,
      duration,
      duration,
      { kind: 'stopped', lifecycleTailStore: jellyfinLifecycleTailStore }
    );

    res.json({ Played: true });
  } catch (error) {
    console.error('Jellyfin MarkPlayed error:', error.message);
    res.status(500).json({ error: 'Failed to mark as played' });
  }
});

// Mark item as unplayed
router.delete('/Users/:userId/PlayedItems/:itemId', jellyfinAuth, async (req, res) => {
  try {
    const { itemId } = req.params;

    // Reset progress to 0
    await reportProtocolPlaybackProgress(jellyfinUserData, req.jellyfinUser.userId, itemId, 0, 0, {
      kind: 'stopped',
      lifecycleTailStore: jellyfinLifecycleTailStore,
    });

    res.json({ Played: false });
  } catch (error) {
    console.error('Jellyfin MarkUnplayed error:', error.message);
    res.status(500).json({ error: 'Failed to mark as unplayed' });
  }
});

// ===========================================
// Favorites Endpoints
// ===========================================

// Get user's favorite items (from local SQLite only, not Stash)
router.get('/Users/:userId/FavoriteItems', jellyfinAuth, async (req, res) => {
  try {
    const { StartIndex = '0', Limit = '50' } = req.query;
    const startIndex = parseInt(StartIndex, 10) || 0;
    const limit = Math.min(parseInt(Limit, 10) || 100, 100);

    // Get favorites from SQLite (full data, not just IDs)
    const favorites = await getUserFavorites(req.jellyfinUser.userId);

    if (favorites.length === 0) {
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: startIndex,
      });
    }

    // Paginate locally
    const paginatedFavorites = favorites.slice(startIndex, startIndex + limit);

    // Transform to Jellyfin items using local data only
    const items = paginatedFavorites.map((favorite) =>
      localFavoriteToJellyfinItem(favorite, { downloadsEnabled: ENABLE_DOWNLOADS })
    );

    res.json({
      Items: items,
      TotalRecordCount: favorites.length,
      StartIndex: startIndex,
    });
  } catch (error) {
    console.error('Jellyfin FavoriteItems error:', error.message);
    res.status(500).json({ error: 'Failed to fetch favorites' });
  }
});

// Add item to favorites
router.post('/Users/:userId/FavoriteItems/:itemId', jellyfinAuth, async (req, res) => {
  try {
    const { itemId } = req.params;

    let scene = null;
    try {
      scene = await jellyfinCatalog.getSceneById(itemId);
    } catch (catalogError) {
      logger.error('Could not fetch Velvet scene metadata for favorite:', catalogError.message);
    }

    await addSceneToFavorites(req.jellyfinUser.userId, itemId, scene);

    res.json({
      IsFavorite: true,
      Key: itemId,
    });
  } catch (error) {
    console.error('Jellyfin AddFavorite error:', error.message);
    res.status(500).json({ error: 'Failed to add favorite' });
  }
});

// Remove item from favorites
router.delete('/Users/:userId/FavoriteItems/:itemId', jellyfinAuth, async (req, res) => {
  try {
    const { itemId } = req.params;

    await removeSceneFromFavorites(req.jellyfinUser.userId, itemId);

    res.json({
      IsFavorite: false,
      Key: itemId,
    });
  } catch (error) {
    console.error('Jellyfin RemoveFavorite error:', error.message);
    res.status(500).json({ error: 'Failed to remove favorite' });
  }
});

// ===========================================
// Search Endpoints
// ===========================================

router.get('/Search/Hints', jellyfinAuth, async (req, res) => {
  try {
    const { SearchTerm, searchTerm, Limit = '20' } = req.query;
    const result = await jellyfinCatalog.getProtocolSearchHints({
      searchTerm: SearchTerm || searchTerm,
      limit: Limit,
    });

    const hints = result.scenes.map((scene) => ({
      Id: scene.id,
      ItemId: scene.id,
      ServerId: getServerId(),
      Name: scene.title || 'Untitled',
      Type: 'Movie',
      MediaType: 'Video',
      RunTimeTicks: secondsToTicks(scene.files?.[0]?.duration || 0),
      ProductionYear: scene.date ? new Date(scene.date).getFullYear() : null,
      PrimaryImageTag: scene.paths?.screenshot ? scene.id : null,
      ThumbImageTag: null,
      BackdropImageTag: scene.paths?.screenshot ? scene.id : null,
      // Include studio as Album for display
      Album: scene.studio?.name || null,
      AlbumId: scene.studio?.id ? `studio-${scene.studio.id}` : null,
      // Include performers as Artists
      Artists: scene.performers?.map((p) => p.name) || [],
      ArtistItems: scene.performers?.map((p) => ({ Name: p.name, Id: `performer-${p.id}` })) || [],
    }));

    res.json({
      SearchHints: hints,
      TotalRecordCount: result.total,
    });
  } catch (error) {
    console.error('Jellyfin Search error:', error.message);
    res.status(500).json({ error: 'Search failed' });
  }
});

// TV Shows - NextUp (we don't have TV shows, return empty)
router.get('/Shows/NextUp', jellyfinAuth, (req, res) => {
  res.json({
    Items: [],
    TotalRecordCount: 0,
    StartIndex: 0,
  });
});

// TV Shows - Upcoming (we don't have TV shows, return empty)
router.get('/Shows/Upcoming', jellyfinAuth, (req, res) => {
  res.json({
    Items: [],
    TotalRecordCount: 0,
    StartIndex: 0,
  });
});

// ===========================================
// Display Preferences
// ===========================================

// Get display preferences
router.get('/DisplayPreferences/:displayPrefsId', jellyfinAuth, async (req, res) => {
  const { displayPrefsId } = req.params;
  // Validate displayPrefsId — allow alphanumeric, hyphens, underscores only
  if (!/^[a-zA-Z0-9_-]+$/.test(displayPrefsId)) {
    return res.status(400).json({ error: 'Invalid display preferences ID' });
  }
  const userId = req.jellyfinUser.userId;
  const key = `displayprefs:${userId}:${displayPrefsId}`;

  // Try to get stored preferences
  const stored = (await keyValueStore?.get?.(key)) || null;

  const defaults = {
    Id: displayPrefsId,
    ViewType: 'Poster',
    SortBy: 'DateCreated',
    SortOrder: 'Descending',
    RememberIndexing: false,
    PrimaryImageHeight: 250,
    PrimaryImageWidth: 167,
    CustomPrefs: {},
    ScrollDirection: 'Horizontal',
    ShowBackdrop: true,
    RememberSorting: true,
    ShowSidebar: true,
    Client: 'emby',
  };

  res.json(stored ? { ...defaults, ...stored, Id: displayPrefsId } : defaults);
});

// Update display preferences - persist when a storage adapter is available
router.post(
  '/DisplayPreferences/:displayPrefsId',
  jellyfinAuth,
  express.json(),
  async (req, res) => {
    const { displayPrefsId } = req.params;
    // Validate displayPrefsId — allow alphanumeric, hyphens, underscores only
    if (!/^[a-zA-Z0-9_-]+$/.test(displayPrefsId)) {
      return res.status(400).json({ error: 'Invalid display preferences ID' });
    }
    const userId = req.jellyfinUser.userId;
    const key = `displayprefs:${userId}:${displayPrefsId}`;

    // display prefs update - no log

    // Store the preferences (no expiry)
    await keyValueStore?.set?.(key, req.body);

    res.status(204).send();
  }
);

// ===========================================
// User Preferences / Grouping Options
// ===========================================

// Grouping options - used by Infuse and other clients to determine content grouping
router.get('/Users/:userId/GroupingOptions', jellyfinAuth, (req, res) => {
  // Return empty array - we don't support content grouping (e.g., merging movie versions)
  res.json([]);
});

// User configuration - some clients fetch this after login
router.get('/Users/:userId/Configuration', jellyfinAuth, (req, res) => {
  res.json({
    PlayDefaultAudioTrack: true,
    SubtitleLanguagePreference: '',
    DisplayMissingEpisodes: false,
    GroupedFolders: [],
    SubtitleMode: 'Default',
    DisplayCollectionsView: false,
    EnableLocalPassword: false,
    OrderedViews: [],
    LatestItemsExcludes: [],
    MyMediaExcludes: [],
    HidePlayedInLatest: true,
    RememberAudioSelections: true,
    RememberSubtitleSelections: true,
    EnableNextEpisodeAutoPlay: true,
  });
});

// ===========================================
// Root Endpoint (Server Discovery)
// ===========================================

// A RegExp keeps Express 4's matching: Express 5 would also send `//` here, and the root
// dispatcher calls this router without a mount, so `//` must stay unmatched.
router.get(/^\/?$/, (req, res) => {
  // Check User-Agent to detect Jellyfin app WebView
  const userAgent = req.headers['user-agent'] || '';
  const acceptHeader = req.headers.accept || '';

  // Jellyfin mobile apps use WebViews that send text/html accept headers
  // Real API clients send application/json
  const isWebView =
    acceptHeader.includes('text/html') && !acceptHeader.includes('application/json');
  const isJellyfinApp =
    userAgent.includes('Jellyfin') ||
    userAgent.includes('Dalvik') ||
    userAgent.includes('CFNetwork');

  if (isWebView || isJellyfinApp) {
    // Redirect to our native mobile login page
    return res.redirect('/jellyfin-login');
  }

  res.json(getServerInfo());
});

// Web UI redirect - some clients look for /web/
router.get('/web', (req, res) => {
  res.redirect('/jellyfin-login');
});
router.get('/web/{*splat}', (req, res) => {
  res.redirect('/jellyfin-login');
});

// ===========================================
// Activity Log (required by some clients)
// ===========================================

router.get('/System/ActivityLog/Entries', jellyfinAuth, (req, res) => {
  res.json({
    Items: [],
    TotalRecordCount: 0,
    StartIndex: 0,
  });
});

// ===========================================
// Plugins (required by official app)
// ===========================================

router.get('/Plugins', jellyfinAuth, (req, res) => {
  res.json([]);
});

// ===========================================
// Genres Endpoints
// ===========================================

// Get all genres (canonical Velvet tags)
router.get('/Genres', jellyfinAuth, async (req, res) => {
  try {
    const { StartIndex = '0', Limit = '100', SortOrder = 'Ascending' } = req.query;
    const startIndex = parseInt(StartIndex, 10) || 0;
    const limit = Math.min(parseInt(Limit, 10) || 100, 200);
    const page = await jellyfinCatalog.getTagsLibraryPage({ startIndex, limit });
    const tags = SortOrder === 'Descending' ? [...page.tags].reverse() : page.tags;
    const items = tags.map((tag) => ({
      Id: `tag-${tag.id}`,
      ServerId: getServerId(),
      Name: tag.name,
      Type: 'Genre',
      MovieCount: tag.sceneCount || 0,
      ImageTags: {},
      SortName: tag.name?.toLowerCase(),
    }));

    res.json({
      Items: items,
      TotalRecordCount: page.total,
      StartIndex: startIndex,
    });
  } catch (error) {
    console.error('Jellyfin Genres error:', error.message);
    res.status(500).json({ error: 'Failed to fetch genres' });
  }
});

// Get single genre
router.get('/Genres/:genreName', jellyfinAuth, async (req, res) => {
  try {
    const { genreName } = req.params;

    const page = await jellyfinCatalog.getTagsLibraryPage({ startIndex: 0, limit: 200 });
    const requestedName = decodeURIComponent(genreName).toLocaleLowerCase();
    const tag = page.tags.find((item) => item.name?.toLocaleLowerCase() === requestedName);

    if (!tag) {
      return res.status(404).json({ error: 'Genre not found' });
    }

    res.json({
      Id: `tag-${tag.id}`,
      ServerId: getServerId(),
      Name: tag.name,
      Type: 'Genre',
      MovieCount: tag.sceneCount || 0,
      ImageTags: {},
      SortName: tag.name?.toLowerCase(),
    });
  } catch (error) {
    console.error('Jellyfin Genre error:', error.message);
    res.status(500).json({ error: 'Failed to fetch genre' });
  }
});

// ===========================================
// Studios Endpoints (Jellyfin-style)
// ===========================================

// Get all studios
router.get('/Studios', jellyfinAuth, async (req, res) => {
  try {
    const { StartIndex = '0', Limit = '100', SortOrder = 'Ascending' } = req.query;
    const startIndex = parseInt(StartIndex, 10) || 0;
    const limit = Math.min(parseInt(Limit, 10) || 100, 200);
    const page = await jellyfinCatalog.getStudiosLibraryPage({
      startIndex,
      limit,
      ...(req.query.video === 'vr' || req.query.video === 'flat' ? { video: req.query.video } : {}),
    });
    const studios = SortOrder === 'Descending' ? [...page.studios].reverse() : page.studios;
    const items = studios.map((studio) => ({
      Id: `studio-${studio.id}`,
      ServerId: getServerId(),
      Name: studio.name,
      Type: 'Studio',
      MovieCount: studio.sceneCount || 0,
      PrimaryImageTag: studio.image_path ? studio.id : null,
      ImageTags: studio.image_path ? { Primary: studio.id } : {},
      SortName: studio.name?.toLowerCase(),
    }));

    res.json({
      Items: items,
      TotalRecordCount: page.total,
      StartIndex: startIndex,
    });
  } catch (error) {
    console.error('Jellyfin Studios error:', error.message);
    res.status(500).json({ error: 'Failed to fetch studios' });
  }
});

// Get single studio
router.get('/Studios/:studioName', jellyfinAuth, async (req, res) => {
  try {
    const { studioName } = req.params;

    const page = await jellyfinCatalog.getStudiosLibraryPage({ startIndex: 0, limit: 200 });
    const requestedName = decodeURIComponent(studioName).toLocaleLowerCase();
    const studio = page.studios.find((item) => item.name?.toLocaleLowerCase() === requestedName);

    if (!studio) {
      return res.status(404).json({ error: 'Studio not found' });
    }

    res.json({
      Id: `studio-${studio.id}`,
      ServerId: getServerId(),
      Name: studio.name,
      Type: 'Studio',
      MovieCount: studio.sceneCount || 0,
      PrimaryImageTag: studio.image_path ? studio.id : null,
      ImageTags: studio.image_path ? { Primary: studio.id } : {},
      SortName: studio.name?.toLowerCase(),
    });
  } catch (error) {
    console.error('Jellyfin Studio error:', error.message);
    res.status(500).json({ error: 'Failed to fetch studio' });
  }
});

// ===========================================
// Persons/Actors Endpoints
// ===========================================

// Get all persons (performers)
router.get('/Persons', jellyfinAuth, async (req, res) => {
  try {
    const { StartIndex = '0', Limit = '100', SortOrder = 'Ascending' } = req.query;
    const startIndex = parseInt(StartIndex, 10) || 0;
    const limit = Math.min(parseInt(Limit, 10) || 100, 200);
    const page = await jellyfinCatalog.getPerformersLibraryPage({ startIndex, limit });
    const performers =
      SortOrder === 'Descending' ? [...page.performers].reverse() : page.performers;
    const items = performers.map((performer) => ({
      Id: `performer-${performer.id}`,
      ServerId: getServerId(),
      Name: performer.name,
      Type: 'Person',
      MovieCount: performer.sceneCount || 0,
      PrimaryImageTag: performer.image_path ? performer.id : null,
      ImageTags: performer.image_path ? { Primary: performer.id } : {},
      SortName: performer.name?.toLowerCase(),
    }));

    res.json({
      Items: items,
      TotalRecordCount: page.total,
      StartIndex: startIndex,
    });
  } catch (error) {
    console.error('Jellyfin Persons error:', error.message);
    res.status(500).json({ error: 'Failed to fetch persons' });
  }
});

// Get items by filter (genre, studio, person filtering)
// This endpoint is used by some clients (Streamyfin) for library browsing, search, and favorites
router.get('/Items', jellyfinAuth, async (req, res) => {
  try {
    const { StartIndex = '0' } = req.query;
    const startIndex = parseInt(StartIndex, 10) || 0;
    const catalogPage = await jellyfinCatalog.getProtocolLibraryItems({
      query: req.query,
      userId: req.jellyfinUser.userId,
    });
    if (catalogPage.kind !== 'scenes') {
      return res.json({ Items: [], TotalRecordCount: 0, StartIndex: startIndex });
    }
    const items = catalogPage.scenes.map(({ scene, playbackProgress, isFavorite }) => {
      return stashSceneToJellyfinItem(scene, {
        playbackProgress,
        isFavorite,
        downloadsEnabled: ENABLE_DOWNLOADS,
      });
    });

    res.json({
      Items: items,
      TotalRecordCount: catalogPage.total,
      StartIndex: startIndex,
    });
  } catch (error) {
    console.error('Jellyfin Items filter error:', error.message);
    res.status(500).json({ error: 'Failed to fetch items' });
  }
});

// ===========================================
// Playlist Endpoints
// ===========================================

// Get all playlists for a user
router.get('/Users/:userId/Playlists', jellyfinAuth, async (req, res) => {
  try {
    const {
      StartIndex = '0',
      Limit = '50',
      SortBy = 'DateCreated',
      SortOrder = 'Descending',
    } = req.query;
    const startIndex = parseInt(StartIndex, 10) || 0;
    const limit = Math.min(parseInt(Limit, 10) || 100, 100);

    const playlists = userDataStore?.getPlaylists?.(req.jellyfinUser.userId) || [];

    if (!playlists || playlists.length === 0) {
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: startIndex,
      });
    }

    // Sort playlists
    let sortedPlaylists = [...playlists];
    if (SortBy === 'SortName' || SortBy === 'Name') {
      sortedPlaylists.sort((a, b) => {
        const comparison = a.name.localeCompare(b.name);
        return SortOrder === 'Descending' ? -comparison : comparison;
      });
    } else {
      // Default: sort by creation date
      sortedPlaylists.sort((a, b) => {
        const comparison = (b.createdAt || 0) - (a.createdAt || 0);
        return SortOrder === 'Ascending' ? -comparison : comparison;
      });
    }

    // Paginate
    const paginatedPlaylists = sortedPlaylists.slice(startIndex, startIndex + limit);

    // Get first scene ID for each playlist to use as thumbnail
    const items = await Promise.all(
      paginatedPlaylists.map(async (playlist) => {
        const firstSceneId = userDataStore?.getPlaylistFirstScene?.(playlist.id);

        return {
          Id: `playlist-${playlist.id}`,
          ServerId: getServerId(),
          Name: playlist.name,
          Overview: playlist.description || '',
          Type: 'Playlist',
          MediaType: 'Video',
          ChildCount: playlist.itemCount || 0,
          DateCreated: new Date(playlist.createdAt).toISOString(),
          DateLastMediaAdded: new Date(playlist.updatedAt).toISOString(),
          ImageTags: firstSceneId ? { Primary: firstSceneId } : {},
          PrimaryImageTag: firstSceneId || null,
          SortName: playlist.name?.toLowerCase(),
        };
      })
    );

    res.json({
      Items: items,
      TotalRecordCount: playlists.length,
      StartIndex: startIndex,
    });
  } catch (error) {
    console.error('Jellyfin Playlists error:', error.message);
    res.status(500).json({ error: 'Failed to fetch playlists' });
  }
});

// Get playlist items (scenes in a playlist)
router.get('/Users/:userId/Playlists/:playlistId/Items', jellyfinAuth, async (req, res) => {
  try {
    const { playlistId } = req.params;
    const { StartIndex = '0', Limit = '50' } = req.query;
    const startIndex = parseInt(StartIndex, 10) || 0;
    const limit = Math.min(parseInt(Limit, 10) || 100, 100);

    // Remove 'playlist-' prefix if present
    const cleanPlaylistId = playlistId.replace('playlist-', '');

    const playlist = userDataStore?.getPlaylist?.(cleanPlaylistId, req.jellyfinUser.userId);

    if (!playlist) {
      return res.status(404).json({ error: 'Playlist not found' });
    }

    if (!playlist.items || playlist.items.length === 0) {
      return res.json({
        Items: [],
        TotalRecordCount: 0,
        StartIndex: startIndex,
      });
    }

    // Paginate playlist items
    const paginatedItems = playlist.items.slice(startIndex, startIndex + limit);
    const sceneIds = paginatedItems.map((item) => item.sceneId);

    const scenes = await jellyfinCatalog.getScenesByIds(sceneIds);

    const sceneMap = new Map(scenes.map((s) => [s.id, s]));

    // Get playback progress and favorites for enrichment
    const progressMap =
      playbackStore?.getAllPlaybackProgress?.(req.jellyfinUser.userId) || new Map();
    const favoriteIds = await getUserFavoriteSceneIds(req.jellyfinUser.userId);

    // Transform scenes to Jellyfin items, preserving playlist order
    const items = paginatedItems.map((playlistItem) => {
      const scene = sceneMap.get(playlistItem.sceneId);
      if (!scene) {
        // Preserve playlist order while explicitly representing a deleted/unavailable item.
        return {
          Id: playlistItem.sceneId,
          ServerId: getServerId(),
          Name: 'Scene not found',
          Type: 'Movie',
          MediaType: 'Video',
          ImageTags: {},
          PlaylistItemId: playlistItem.id,
        };
      }

      const progress = progressMap.get(scene.id);
      const isFavorite = favoriteIds.has(scene.id);
      const jellyfinItem = stashSceneToJellyfinItem(scene, {
        playbackProgress: progress,
        isFavorite,
        downloadsEnabled: ENABLE_DOWNLOADS,
      });

      // Add playlist-specific field
      jellyfinItem.PlaylistItemId = playlistItem.id;

      return jellyfinItem;
    });

    res.json({
      Items: items,
      TotalRecordCount: playlist.items.length,
      StartIndex: startIndex,
    });
  } catch (error) {
    console.error('Jellyfin Playlist Items error:', error.message);
    res.status(500).json({ error: 'Failed to fetch playlist items' });
  }
});

// Get playlist image (uses first scene's screenshot)
router.get('/Items/playlist-:playlistId/Images/:imageType', jellyfinAuth, async (req, res) => {
  try {
    const { playlistId } = req.params;

    // Get first scene ID from playlist
    const firstSceneId = userDataStore?.getPlaylistFirstScene?.(playlistId);

    if (!firstSceneId) {
      return res.status(404).json({ error: 'No image available' });
    }

    const scene = await jellyfinCatalog.getSceneById(firstSceneId);
    if (!scene.paths?.screenshot) {
      return res.status(404).json({ error: 'No image available' });
    }
    await proxyVelvetResource(scene.paths.screenshot, req, res);
  } catch (error) {
    console.error('Jellyfin Playlist Image error:', error.message);
    res.status(500).json({ error: 'Failed to fetch playlist image' });
  }
});

// ===========================================
// Streamyfin Plugin API Endpoints
// ===========================================

/**
 * Default Streamyfin configuration
 * This provides sensible defaults for the Streamyfin app
 */
const DEFAULT_STREAMYFIN_CONFIG = `# Streamyfin Configuration
# This configuration is synced across all your devices

# Home screen layout
home:
  # Sections to show on home screen (in order)
  sections:
    - type: continueWatching
      title: Continue Watching
      enabled: true
    - type: latestAdded
      title: Recently Added
      enabled: true
    - type: favorites
      title: My Favorites
      enabled: true
    - type: random
      title: You Might Like
      enabled: true

# Playback settings
playback:
  # Auto-play next item
  autoPlayNext: false
  # Default quality (auto, original, 1080p, 720p, 480p)
  defaultQuality: original
  # Skip intro automatically (if available)
  skipIntro: false

# Original-download settings (disabled by default)
downloads:
  enabled: false
  quality: original
  wifiOnly: true

# Notification preferences
notifications:
  newContent: true
  playbackStarted: false
  sessionStarted: false
`;

/**
 * JSON Schema for Streamyfin configuration
 * Describes the structure of the configuration object
 */
const STREAMYFIN_CONFIG_SCHEMA = {
  $schema: 'http://json-schema.org/draft-07/schema#',
  title: 'Streamyfin Configuration',
  type: 'object',
  properties: {
    home: {
      type: 'object',
      properties: {
        sections: {
          type: 'array',
          items: {
            type: 'object',
            properties: {
              type: {
                type: 'string',
                enum: [
                  'continueWatching',
                  'latestAdded',
                  'favorites',
                  'random',
                  'genre',
                  'studio',
                  'performer',
                ],
              },
              title: { type: 'string' },
              enabled: { type: 'boolean' },
              filterId: { type: 'string', description: 'ID for genre/studio/performer sections' },
            },
            required: ['type', 'enabled'],
          },
        },
      },
    },
    playback: {
      type: 'object',
      properties: {
        autoPlayNext: { type: 'boolean' },
        defaultQuality: { type: 'string', enum: ['auto', 'original', '1080p', '720p', '480p'] },
        skipIntro: { type: 'boolean' },
      },
    },
    downloads: {
      type: 'object',
      properties: {
        enabled: { type: 'boolean' },
        quality: { type: 'string' },
        wifiOnly: { type: 'boolean' },
      },
    },
    notifications: {
      type: 'object',
      properties: {
        newContent: { type: 'boolean' },
        playbackStarted: { type: 'boolean' },
        sessionStarted: { type: 'boolean' },
      },
    },
  },
};

/**
 * GET /streamyfin/config - Get current configuration as JSON
 * Streamyfin app fetches this to sync settings across devices
 */
router.get('/streamyfin/config', jellyfinAuth, (req, res) => {
  try {
    const configYaml = userDataStore?.getStreamyfinConfig?.();

    if (!configYaml) {
      // Return empty config if none set
      res.json({});
      return;
    }

    // Parse YAML to JSON for the response
    // Note: We're storing as YAML but returning as JSON per Streamyfin API spec
    try {
      // Simple YAML to JSON conversion (basic implementation)
      // For full YAML support, would need js-yaml library
      const config = parseSimpleYaml(configYaml);
      res.json(config);
    } catch (parseError) {
      console.error('Failed to parse Streamyfin config YAML:', parseError.message);
      res.json({});
    }
  } catch (error) {
    console.error('Streamyfin config GET error:', error.message);
    res.status(500).json({ error: 'Failed to get configuration' });
  }
});

/**
 * GET /streamyfin/config/yaml - Get user's saved configuration as YAML
 * Returns empty string if no config saved (app uses its own defaults)
 */
router.get('/streamyfin/config/yaml', jellyfinAuth, (req, res) => {
  try {
    const configYaml = userDataStore?.getStreamyfinConfig?.() || '';
    res.type('text/yaml').send(configYaml);
  } catch (error) {
    console.error('Streamyfin config YAML GET error:', error.message);
    res.status(500).json({ error: 'Failed to get configuration' });
  }
});

/**
 * POST /streamyfin/config/yaml - Update configuration from YAML
 * Requires admin/elevated authorization in real Jellyfin, we accept any authenticated user
 */
router.post('/streamyfin/config/yaml', jellyfinAuth, express.text({ type: '*/*' }), (req, res) => {
  try {
    const configYaml = req.body;

    if (!configYaml || typeof configYaml !== 'string') {
      return res.status(400).json({ error: 'Configuration YAML is required' });
    }

    // Validate it's parseable (basic check)
    try {
      parseSimpleYaml(configYaml);
    } catch (parseError) {
      return res.status(400).json({ error: 'Invalid YAML format', details: parseError.message });
    }

    const success = userDataStore?.setStreamyfinConfig?.(configYaml);

    if (success) {
      res.json({ success: true, message: 'Configuration updated' });
    } else {
      res.status(500).json({ error: 'Failed to save configuration' });
    }
  } catch (error) {
    console.error('Streamyfin config POST error:', error.message);
    res.status(500).json({ error: 'Failed to update configuration' });
  }
});

/**
 * GET /streamyfin/config/schema - Get configuration JSON schema
 * No authorization required (for app to validate config)
 */
router.get('/streamyfin/config/schema', (req, res) => {
  res.json(STREAMYFIN_CONFIG_SCHEMA);
});

/**
 * GET /streamyfin/config/default - Get default configuration as YAML
 */
router.get('/streamyfin/config/default', jellyfinAuth, (req, res) => {
  res.type('text/yaml').send(DEFAULT_STREAMYFIN_CONFIG);
});

/**
 * Simple YAML parser for basic config structures
 * Handles nested objects and arrays in a basic format
 * For production use, consider using js-yaml library
 */
function parseSimpleYaml(yaml) {
  const result = {};
  const lines = yaml.split('\n');
  const stack = [{ obj: result, indent: -2, key: null }];

  for (let line of lines) {
    // Skip comments and empty lines
    if (line.trim().startsWith('#') || line.trim() === '') continue;

    const indent = line.search(/\S/);
    const content = line.trim();

    // Pop stack until we find the right parent based on indentation
    while (stack.length > 1 && indent <= stack[stack.length - 1].indent) {
      stack.pop();
    }

    const current = stack[stack.length - 1];
    const parent = current.obj;

    // Array item
    if (content.startsWith('- ')) {
      const itemContent = content.substring(2).trim();

      // Convert parent object to array if this is the first array item at this level
      if (current.key && !Array.isArray(parent[current.key])) {
        // Find the grandparent and convert the object to an array
        if (stack.length >= 2) {
          const grandparent = stack[stack.length - 2].obj;
          if (grandparent && current.key) {
            grandparent[current.key] = [];
            current.obj = grandparent[current.key];
          }
        }
      }

      const targetArray = Array.isArray(current.obj)
        ? current.obj
        : current.key && Array.isArray(parent[current.key])
          ? parent[current.key]
          : null;

      if (targetArray) {
        // Check if it's a simple value or object start
        if (itemContent.includes(':')) {
          // Object in array
          const obj = {};
          const colonIdx = itemContent.indexOf(':');
          const key = itemContent.substring(0, colonIdx).trim();
          const value = itemContent.substring(colonIdx + 1).trim();
          if (value) {
            obj[key] = parseValue(value);
          }
          targetArray.push(obj);
          stack.push({ obj, indent, key: null });
        } else if (itemContent === '') {
          // Start of object in array (properties follow on next lines)
          const obj = {};
          targetArray.push(obj);
          stack.push({ obj, indent, key: null });
        } else {
          // Simple value in array
          targetArray.push(parseValue(itemContent));
        }
      }
    } else if (content.includes(':')) {
      // Key-value pair
      const colonIndex = content.indexOf(':');
      const key = content.substring(0, colonIndex).trim();
      const value = content.substring(colonIndex + 1).trim();

      if (value === '') {
        // Nested object or array coming - create placeholder object
        parent[key] = {};
        stack.push({ obj: parent[key], indent, key });
      } else {
        parent[key] = parseValue(value);
      }
    }
  }

  return result;
}

/**
 * Parse a YAML value to appropriate JS type
 */
function parseValue(value) {
  if (value === 'true') return true;
  if (value === 'false') return false;
  if (value === 'null' || value === '~') return null;
  if (/^-?\d+$/.test(value)) return parseInt(value, 10);
  if (/^-?\d+\.\d+$/.test(value)) return parseFloat(value);
  // Remove quotes if present
  if (
    (value.startsWith('"') && value.endsWith('"')) ||
    (value.startsWith("'") && value.endsWith("'"))
  ) {
    return value.slice(1, -1);
  }
  return value;
}

// ===========================================
// Stats/Debug Endpoints (Hidden)
// ===========================================

/**
 * Get connected clients stats - requires auth to prevent IP/user data leakage
 * Hidden endpoint: /_stats or /jellyfin/_stats
 */
router.get('/_stats', jellyfinAuth, (req, res) => {
  const stats = getConnectionStats();
  const clients = getConnectedClients(30); // Last 30 minutes

  res.json({
    serverTime: new Date().toISOString(),
    uptime: process.uptime(),
    stats,
    clients: clients.map((c) => ({
      client: c.client,
      device: c.device,
      version: c.version,
      requestCount: c.requestCount,
      firstSeen: new Date(c.firstSeen).toISOString(),
      lastSeen: new Date(c.lastSeen).toISOString(),
      lastSeenAgo: `${c.lastSeenAgo}s ago`,
      activeDuration: `${c.activeDuration}s`,
    })),
  });
});

/**
 * Export functions for use by the stats API endpoint in server.js
 */
export { getConnectedClients, getConnectionStats };

// ===========================================
// Catch-all for unimplemented endpoints
// ===========================================

router.all('/{*splat}', (req, res) => {
  // unimplemented - no log
  res.status(501).json({
    error: 'Not Implemented',
    message: `Endpoint ${req.method} ${req.path} is not implemented`,
  });
});

export default router;
