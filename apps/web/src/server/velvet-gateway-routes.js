import express from 'express';

// The Web gateway's one route table. Every entry is a published Velvet Server operation
// (method + OpenAPI path; see velvet-gateway-routes.test.js). The browser gateway forwards,
// mounts, caches, invalidates, times out, streams, and admits each request from the entry it
// matches; nothing else in Web restates these paths.
//
// Fields (defaults in normalizeRoute):
// - tier: 'read' (any signed-in reader), 'admin' (administrator session), or 'native' (published
//   but never forwarded for browsers; native clients reach it through the native API proxy).
// - params: per-parameter patterns; unlisted parameters are opaque `[A-Za-z0-9-]+` identifiers.
// - query: whether a query string may follow the path, or the only parameter names it may carry.
// - cacheable: a shared catalog read the gateway may serve from the catalog cache.
// - uncachedWith: query parameters that make a cacheable read uncached when present.
// - invalidates: a successful call changes shared catalog reads (defaults to true for writes).
// - admission: 'playback' requests use the independent playback rate budget; 'media' the image and
//   thumbnail budget; 'personalizationPin' the per-address personalization PIN verify budget; 'deviceApproval' the
//   per-address QuickConnect approval budget.
// - media: 'stream' forwards range headers and streams a bounded body; 'original' streams an
//   unbounded original whose timeout only covers establishing the response.
// - timeout: 'transfer' (archive bodies stream both ways), 'stashPreview', 'stashApply'.
// - responseLimit: 'entityDirectory' raises the buffered response ceiling.
// - revalidate: forwards If-None-Match to Core and passes Core's ETag, Cache-Control and 304 back;
//   such a read is never held in the gateway's catalog cache.
// - noStore: responses are marked Cache-Control: no-store.
// - body: 'journeyTimings' or 'personalizationPin' parses the body with that bounded parser.
// - publicHost: forwards the host the person reached Web at (req.hostname, which already applies
//   the trusted-proxy rules) as Velvet-Public-Host, so Core can redact its own public name.

const OPAQUE_ID = '[A-Za-z0-9][A-Za-z0-9._-]{0,159}';
const EXTENSION_NAME = '[a-z][a-z0-9.-]*';
// Its legacy ID stays reachable for clients from before the move; Core maps it.
const USER_DATA_EXTENSION = 'app\\.velvet(?:project)?\\.user-data';
const RELATIONSHIP_KIND = 'performer|studio|tag|group';
const ARTWORK_TARGET = 'scene|image|gallery|marker|performer|studio';
const ARTWORK_ROLE = 'cover|thumbnail|marker|portrait|logo|mark';
const TIMED_ACTION_AXIS = 'stroke|surge|sway|twist|roll|pitch|vibrate|valve|suction|lubricate';
const EXTENSION_PARAMS = {
  extensionId: EXTENSION_NAME,
  task: EXTENSION_NAME,
  route: EXTENSION_NAME,
  resource: EXTENSION_NAME,
};
const opaque = (...names) => Object.fromEntries(names.map((name) => [name, OPAQUE_ID]));
const UUID = '[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}';
const PROBLEM_REPORT_PART = 'device|logs|errors|playback|screenshot';
const PROBLEM_REPORT_PARAMS = {
  reportId: UUID,
  part: PROBLEM_REPORT_PART,
  referenceCode: '[A-Za-z0-9 -]{8,16}',
};

const route = (method, path, options) => ({ method, path, ...options });

export const GATEWAY_ROUTES = Object.freeze(
  [
    // Catalog recommendations and optional personal feedback never use shared response caches.
    route('GET', '/api/v1/libraries/{libraryId}/account-recommendations', {
      tier: 'read',
      noStore: true,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/recommendations', { tier: 'read', noStore: true }),
    route('GET', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/recommendations', {
      tier: 'read',
      noStore: true,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/entities/{entityId}/recommendations', {
      tier: 'read',
      noStore: true,
    }),
    route('GET', '/api/v1/account/recommendation-feedback', { tier: 'read', noStore: true }),
    route('PUT', '/api/v1/account/recommendation-feedback', {
      tier: 'read',
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/admin/recommendations/diagnostics', { tier: 'admin', noStore: true }),
    // System, health, audit.
    route('GET', '/api/v1/system/info', { tier: 'read' }),
    route('GET', '/api/v1/system/media-capabilities', { tier: 'admin' }),
    route('GET', '/api/v1/system/media-devices', { tier: 'admin' }),
    route('POST', '/api/v1/system/media-devices/probes', { tier: 'admin', invalidates: false }),
    route('GET', '/api/v1/system/source-directories', { tier: 'admin' }),
    route('GET', '/api/v1/health', { tier: 'admin' }),
    route('GET', '/api/v1/audit/events', { tier: 'admin' }),

    // Client policy.
    route('GET', '/api/v1/client-policy', { tier: 'read', admission: 'playback' }),
    route('GET', '/api/v1/client-policy/scopes', { tier: 'admin' }),
    route('PUT', '/api/v1/client-policy/scopes/{scopeKind}/{scopeId}', {
      tier: 'admin',
      params: { scopeKind: '[A-Za-z_]+', scopeId: '[A-Za-z0-9._-]{1,191}' },
    }),
    route('POST', '/api/v1/client-policy/preview', { tier: 'admin', invalidates: false }),

    // Plugin sources and catalog.
    route('GET', '/api/v1/plugin-sources', { tier: 'admin' }),
    route('POST', '/api/v1/plugin-sources', { tier: 'admin', invalidates: false }),
    route('PATCH', '/api/v1/plugin-sources/{sourceId}', { tier: 'admin', invalidates: false }),
    route('DELETE', '/api/v1/plugin-sources/{sourceId}', { tier: 'admin', invalidates: false }),
    route('GET', '/api/v1/plugins', { tier: 'admin' }),
    route('POST', '/api/v1/plugins/install', { tier: 'admin', invalidates: false }),
    route('GET', '/api/v1/plugins/setup', { tier: 'admin', noStore: true }),
    route('POST', '/api/v1/plugins/setup/skip', { tier: 'admin', invalidates: false }),
    route('POST', '/api/v1/plugins/setup/confirm', { tier: 'admin', invalidates: false }),

    // Extensions. The user-data plugin's legacy per-person state document stays a reader
    // operation for its migration import, export, and erasure tools; the web reads and writes
    // user data only through Core's typed operations above. It never changes shared catalog reads.
    route('GET', '/api/v1/extensions/{extensionId}/resources/{resource}', {
      tier: 'read',
      params: { extensionId: USER_DATA_EXTENSION, resource: 'state' },
      admission: 'playback',
    }),
    route('PUT', '/api/v1/extensions/{extensionId}/resources/{resource}', {
      tier: 'read',
      params: { extensionId: USER_DATA_EXTENSION, resource: 'state' },
      admission: 'playback',
      invalidates: false,
    }),
    route('PUT', '/api/v1/extensions/{extensionId}/resources/{resource}', {
      tier: 'admin',
      params: { ...EXTENSION_PARAMS, extensionId: USER_DATA_EXTENSION },
      invalidates: false,
    }),
    route('POST', '/api/v1/extensions/{extensionId}/routes/{route}', {
      tier: 'admin',
      params: { ...EXTENSION_PARAMS, extensionId: USER_DATA_EXTENSION },
      invalidates: false,
    }),
    // The admin plugin screen lists enabled client apps; file bytes stay native-only.
    route('GET', '/api/v1/client-plugins', { tier: 'admin' }),
    route('GET', '/api/v1/client-plugins/{extensionId}/files/{sha256}', { tier: 'native' }),
    route('GET', '/api/v1/extensions', { tier: 'admin' }),
    route('POST', '/api/v1/extensions', { tier: 'admin' }),
    route('PUT', '/api/v1/extensions/{extensionId}', { tier: 'admin', params: EXTENSION_PARAMS }),
    route('DELETE', '/api/v1/extensions/{extensionId}', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    ...['activate', 'enable', 'disable'].map((action) =>
      route('POST', `/api/v1/extensions/{extensionId}/${action}`, {
        tier: 'admin',
        params: EXTENSION_PARAMS,
      })
    ),
    route('POST', '/api/v1/extensions/{extensionId}/invocation/abort', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    route('POST', '/api/v1/extensions/{extensionId}/events/gap/resolve', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    route('GET', '/api/v1/extensions/{extensionId}/export', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
      timeout: 'transfer',
    }),
    route('POST', '/api/v1/extensions/{extensionId}/restore', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
      timeout: 'transfer',
    }),
    route('POST', '/api/v1/extensions/{extensionId}/tasks/{task}', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    route('GET', '/api/v1/extensions/{extensionId}/routes/{route}', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    route('POST', '/api/v1/extensions/{extensionId}/routes/{route}', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    route('GET', '/api/v1/extensions/{extensionId}/resources/{resource}', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    route('PUT', '/api/v1/extensions/{extensionId}/resources/{resource}', {
      tier: 'admin',
      params: EXTENSION_PARAMS,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/extension-relationship-proposals', {
      tier: 'admin',
      params: opaque('libraryId'),
    }),
    route(
      'POST',
      '/api/v1/libraries/{libraryId}/extension-relationship-proposals/{proposalId}/review',
      { tier: 'admin', params: opaque('libraryId', 'proposalId') }
    ),
    route('GET', '/api/v1/libraries/{libraryId}/provider-portrait-candidates', {
      tier: 'admin',
      params: opaque('libraryId'),
    }),

    // External players: launch and revoke for readers; grants authenticate natively.
    route('GET', '/api/v1/offline-authorization', {
      tier: 'read',
      noStore: true,
      admission: 'playback',
    }),
    route('POST', '/api/v1/scenes/{sceneId}/renditions/{renditionId}/offline-authorization', {
      tier: 'read',
      noStore: true,
      admission: 'playback',
      invalidates: false,
    }),
    // Native protocol plugins use their own device credentials and short-lived grants.
    route('GET', '/api/v1/protocol-prefixes', { tier: 'native' }),
    route('GET', '/api/v1/protocol-resources/{grant}', { tier: 'native' }),
    route('HEAD', '/api/v1/protocol-resources/{grant}', { tier: 'native' }),

    // Offline playback grants: native downloads only (Web is streaming-only).
    route('POST', '/api/v1/offline-playback-grants', { tier: 'native' }),
    route('POST', '/api/v1/offline-playback-grants/status', { tier: 'native' }),
    route('POST', '/api/v1/offline-playback-grants/revoke', { tier: 'native' }),
    // Device downloads: converted copies for native downloads; the link bypasses browser authentication.
    route('POST', '/api/v1/scenes/{sceneId}/renditions/{renditionId}/device-downloads', {
      tier: 'native',
    }),
    route('GET', '/api/v1/device-downloads/{downloadId}', { tier: 'native' }),
    route('DELETE', '/api/v1/device-downloads/{downloadId}', { tier: 'native' }),
    route('GET', '/api/v1/device-download-files/{token}/{file}', { tier: 'native' }),
    route('HEAD', '/api/v1/device-download-files/{token}/{file}', { tier: 'native' }),
    route('POST', '/api/v1/admin/offline-playback-grants/revoke', {
      tier: 'admin',
      noStore: true,
      invalidates: false,
    }),
    // Media player credentials: the signed-in account manages its own; Core refuses
    // device principals. The current-credential check is for the protocol adapters, which call
    // Core directly with the protocol service token, never through the browser gateway.
    route('GET', '/api/v1/account/device-credentials', {
      tier: 'read',
      query: false,
      noStore: true,
    }),
    route('POST', '/api/v1/account/device-credentials', {
      tier: 'read',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/account/device-credentials/current', { tier: 'native' }),
    // The gateway's own back-channel logout relay calls this with the protocol service token.
    route('POST', '/api/v1/device-credentials/logout-revocations', { tier: 'native' }),
    route('POST', '/api/v1/admin/device-credentials/revoke', {
      tier: 'admin',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('DELETE', '/api/v1/account/device-credentials/{credentialId}', {
      tier: 'read',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('POST', '/api/v1/account/device-credentials/revoke-all', {
      tier: 'read',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    // Pairing a player: a one-time code, or approving the code a TV shows. Core
    // budgets approvals per account and leaves the per-address budget of gateway requests here.
    route('POST', '/api/v1/account/device-pairings', {
      tier: 'read',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('POST', '/api/v1/account/device-pairings/quick-connect/approve', {
      tier: 'read',
      query: false,
      noStore: true,
      invalidates: false,
      admission: 'deviceApproval',
    }),
    route('GET', '/api/v1/admin/device-credentials', {
      tier: 'admin',
      query: false,
      noStore: true,
    }),
    route('DELETE', '/api/v1/admin/device-credentials/{credentialId}', {
      tier: 'admin',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/playback-targets', { tier: 'read', query: false }),
    route('GET', '/api/v1/external-playback', { tier: 'read', query: false }),
    route('POST', '/api/v1/scenes/{sceneId}/external-playback', { tier: 'read', query: false }),
    route('DELETE', '/api/v1/external-playback/{grantId}', {
      tier: 'read',
      query: false,
      invalidates: false,
    }),
    route('GET', '/api/v1/playback-grants/{grant}/video.json', { tier: 'native' }),
    route('HEAD', '/api/v1/playback-grants/{grant}/video.json', { tier: 'native' }),
    route('GET', '/api/v1/playback-grants/{grant}/media.mp4', { tier: 'native' }),
    route('HEAD', '/api/v1/playback-grants/{grant}/media.mp4', { tier: 'native' }),

    // Playback.
    route('POST', '/api/v1/scenes/{sceneId}/playback-plans', {
      tier: 'read',
      admission: 'playback',
      invalidates: false,
    }),
    route('GET', '/api/v1/playback-sessions/{sessionId}', { tier: 'read', admission: 'playback' }),
    route('DELETE', '/api/v1/playback-sessions/{sessionId}', {
      tier: 'read',
      admission: 'playback',
      invalidates: false,
    }),
    route('POST', '/api/v1/playback-sessions/{sessionId}/activity', {
      tier: 'read',
      admission: 'playback',
      invalidates: false,
    }),
    route('POST', '/api/v1/playback-sessions/{sessionId}/resources/{resourceId}/device-link', {
      tier: 'read',
      admission: 'playback',
      invalidates: false,
      noStore: true,
    }),
    // Device links bypass browser authentication.
    route('GET', '/api/v1/timed-action-links/{token}/{file}', { tier: 'native' }),
    route('HEAD', '/api/v1/timed-action-links/{token}/{file}', { tier: 'native' }),
    ...['GET', 'HEAD'].flatMap((method) => [
      route(method, '/api/v1/playback-sessions/{sessionId}/master.m3u8', {
        tier: 'read',
        admission: 'fragments',
        media: 'stream',
      }),
      route(method, '/api/v1/playback-sessions/{sessionId}/resources/{resourceId}', {
        tier: 'read',
        admission: 'fragments',
        media: 'stream',
      }),
      route(method, '/api/v1/scenes/{sceneId}/renditions/{renditionId}/original', {
        tier: 'read',
        admission: 'playback',
        media: 'original',
      }),
      // Direct original playback for VR players; the DeoVR adapter calls Core itself.
      route(method, '/api/v1/scenes/{sceneId}/renditions/{renditionId}/media', { tier: 'native' }),
    ]),
    // A scene's stable number back to the scene, for players keyed by numbers (DeoVR).
    route('GET', '/api/v1/scene-numbers/{numericId}', { tier: 'native' }),
    // A player's on-demand seek video request; the DeoVR adapter calls Core itself.
    route('POST', '/api/v1/scenes/{sceneId}/renditions/{renditionId}/seek-video', {
      tier: 'native',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/renditions/{renditionId}/timed-actions', {
      tier: 'read',
      admission: 'playback',
    }),
    route('PUT', '/api/v1/libraries/{libraryId}/renditions/{renditionId}/timed-actions', {
      tier: 'admin',
    }),
    route('DELETE', '/api/v1/libraries/{libraryId}/renditions/{renditionId}/timed-actions/{axis}', {
      tier: 'admin',
      params: { axis: TIMED_ACTION_AXIS },
    }),
    route('GET', '/api/v1/libraries/{libraryId}/timed-action-candidates', { tier: 'admin' }),

    // Per-person home rails and resume, owned by the user-data plugin.
    route('GET', '/api/v1/continue', { tier: 'read' }),
    route('GET', '/api/v1/favorites', { tier: 'read' }),
    route('GET', '/api/v1/libraries/{libraryId}/continue', { tier: 'native' }),
    route('DELETE', '/api/v1/libraries/{libraryId}/continue/{sceneId}', {
      tier: 'read',
      params: opaque('libraryId', 'sceneId'),
      admission: 'playback',
      invalidates: false,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/favorites', { tier: 'native' }),
    route('GET', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/resume', {
      tier: 'read',
      params: opaque('libraryId', 'sceneId'),
      admission: 'playback',
    }),
    ...['PUT', 'DELETE'].flatMap((method) => [
      route(method, '/api/v1/libraries/{libraryId}/scenes/{sceneId}/resume', {
        tier: 'read',
        params: opaque('libraryId', 'sceneId'),
        admission: 'playback',
        invalidates: false,
      }),
      route(method, '/api/v1/libraries/{libraryId}/scenes/{sceneId}/favorite', {
        tier: 'read',
        params: opaque('libraryId', 'sceneId'),
        invalidates: false,
      }),
    ]),
    // A person's own scene ratings, owned by the user-data plugin.
    route('GET', '/api/v1/libraries/{libraryId}/ratings', { tier: 'native' }),
    route('GET', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/rating', {
      tier: 'read',
      params: opaque('libraryId', 'sceneId'),
    }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/libraries/{libraryId}/scenes/{sceneId}/rating', {
        tier: 'read',
        params: opaque('libraryId', 'sceneId'),
        invalidates: false,
      })
    ),

    // Per-person account collections and erasure, owned by the user-data plugin.
    ...['read', 'apply'].map((operation) =>
      route('POST', `/api/v1/account-sync/${operation}`, {
        tier: 'read',
        noStore: true,
        invalidates: false,
      })
    ),
    route('GET', '/api/v1/favorites/{kind}', { tier: 'read' }),
    route('DELETE', '/api/v1/favorites/{kind}', { tier: 'read', invalidates: false }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/favorites/{kind}/{entityId}', { tier: 'read', invalidates: false })
    ),
    route('GET', '/api/v1/user-settings/{document}', { tier: 'read' }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/user-settings/{document}', { tier: 'read', invalidates: false })
    ),
    route('GET', '/api/v1/playlists', { tier: 'read' }),
    route('GET', '/api/v1/playlists/{playlistId}', { tier: 'read' }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/playlists/{playlistId}', { tier: 'read', invalidates: false })
    ),
    // Saved searches, checked writes like playlists.
    route('GET', '/api/v1/saved-searches', { tier: 'read' }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/saved-searches/{savedSearchId}', { tier: 'read', invalidates: false })
    ),
    // Saved clips, checked writes like saved searches.
    route('GET', '/api/v1/clips', { tier: 'read' }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/clips/{clipId}', { tier: 'read', invalidates: false })
    ),
    route('GET', '/api/v1/timed-action-choices/{sceneId}', {
      tier: 'read',
      params: opaque('sceneId'),
    }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/timed-action-choices/{sceneId}/{axis}', {
        tier: 'read',
        params: { ...opaque('sceneId'), axis: TIMED_ACTION_AXIS },
        invalidates: false,
      })
    ),
    route('GET', '/api/v1/history', { tier: 'read' }),
    route('DELETE', '/api/v1/history', { tier: 'read', invalidates: false }),
    route('GET', '/api/v1/history/{sceneId}/watched', {
      tier: 'read',
      params: opaque('sceneId'),
      noStore: true,
    }),
    route('PUT', '/api/v1/history/{sceneId}', {
      tier: 'read',
      params: opaque('sceneId'),
      admission: 'playback',
      invalidates: false,
    }),
    route('DELETE', '/api/v1/history/{sceneId}', {
      tier: 'read',
      params: opaque('sceneId'),
      invalidates: false,
    }),
    route('GET', '/api/v1/user-data/consent', { tier: 'read', noStore: true }),
    route('PUT', '/api/v1/user-data/consent', { tier: 'read', noStore: true, invalidates: false }),
    route('GET', '/api/v1/user-data', { tier: 'read', noStore: true }),
    route('DELETE', '/api/v1/user-data', { tier: 'read', invalidates: false }),

    // Libraries and their sources, scans, processing, and files.
    route('GET', '/api/v1/libraries', { tier: 'read', cacheable: true, admission: 'playback' }),
    route('POST', '/api/v1/libraries', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}', {
      tier: 'read',
      cacheable: true,
      admission: 'playback',
    }),
    route('PATCH', '/api/v1/libraries/{libraryId}', { tier: 'admin' }),
    route('DELETE', '/api/v1/libraries/{libraryId}', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/catalog-visibility', { tier: 'read' }),
    route('GET', '/api/v1/libraries/{libraryId}/provisional-titles', {
      tier: 'read',
      noStore: true,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/provisional-titles/{titleId}', {
      tier: 'read',
      params: opaque('titleId'),
      noStore: true,
      query: false,
    }),
    route('POST', '/api/v1/libraries/{libraryId}/provisional-titles/{titleId}/play', {
      tier: 'read',
      params: opaque('titleId'),
      noStore: true,
      query: false,
      invalidates: false,
    }),
    // Without the caller's watched scenes the answer is theirs alone, so it is never stored.
    route('GET', '/api/v1/libraries/{libraryId}/scenes', {
      tier: 'read',
      cacheable: true,
      uncachedWith: ['watched'],
    }),
    // Scene cards ask for their pending scrubbers first. It only reorders queued work,
    // so no catalog read changes until a scrubber is ready, which the catalog cache's TTL picks up.
    route('POST', '/api/v1/libraries/{libraryId}/scrubber-priority', {
      tier: 'read',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/search', { tier: 'read', cacheable: true }),
    route('GET', '/api/v1/libraries/{libraryId}/statistics', { tier: 'read', cacheable: true }),
    // Rule v2's counts: administrators only, and they move while the refresh drains.
    route('GET', '/api/v1/libraries/{libraryId}/content-categories', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/source-classifications', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/source-classifications', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/source-classifications/resolve', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/sources', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/sources', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/sources/{sourceId}', { tier: 'admin' }),
    route('PATCH', '/api/v1/libraries/{libraryId}/sources/{sourceId}', { tier: 'admin' }),
    route('DELETE', '/api/v1/libraries/{libraryId}/sources/{sourceId}', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/scans', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/scans', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/scans/{scanId}', { tier: 'admin' }),
    route('DELETE', '/api/v1/libraries/{libraryId}/scans/{scanId}', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/local-metadata', {
      tier: 'admin',
      noStore: true,
    }),
    route('GET', '/api/v1/processing', { tier: 'admin', noStore: true }),
    route('PUT', '/api/v1/processing', { tier: 'admin', noStore: true }),
    route('PATCH', '/api/v1/processing', { tier: 'admin', noStore: true }),
    route('GET', '/api/v1/libraries/{libraryId}/processing', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/processing/inspections/{blobId}/retry', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/fingerprints', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/fingerprints/queue-missing', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/fingerprints/retry-failed', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/files', { tier: 'admin' }),
    ...['move', 'trash', 'recover', 'remove-metadata', 'delete-physical'].map((action) =>
      route('POST', `/api/v1/libraries/{libraryId}/files/{locationId}/${action}`, {
        tier: 'admin',
      })
    ),
    route('GET', '/api/v1/library-sources', { tier: 'admin' }),
    route('POST', '/api/v1/library-sources', { tier: 'admin' }),
    route('GET', '/api/v1/library-sources/{id}', { tier: 'admin' }),
    route('PATCH', '/api/v1/library-sources/{id}', { tier: 'admin' }),
    route('DELETE', '/api/v1/library-sources/{id}', { tier: 'admin' }),

    route('GET', '/api/v1/account/release-following', { tier: 'read', noStore: true }),
    route('PUT', '/api/v1/account/release-following', {
      tier: 'read',
      invalidates: false,
      noStore: true,
    }),
    // The deployment-wide personalization PIN. Core budgets incorrect attempts per principal; the
    // gateway budgets verify attempts per browser address (Core does not charge its own address
    // budget to the gateway peer) and bounds the body with its own parser.
    route('GET', '/api/v1/account/personalization-pin', { tier: 'read', noStore: true }),
    route('POST', '/api/v1/account/personalization-pin/verify', {
      tier: 'read',
      invalidates: false,
      noStore: true,
      admission: 'personalizationPin',
      body: 'personalizationPin',
    }),
    route('GET', '/api/v1/release-sources/javdb/performers/{actorId}', {
      tier: 'read',
      params: { actorId: '[A-Za-z0-9]{1,64}' },
      noStore: true,
    }),

    // Local subtitle reads follow scene access; only administrators attach or remove.
    route('GET', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles', {
      tier: 'read',
      noStore: true,
    }),
    route('POST', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles', {
      tier: 'admin',
      noStore: true,
    }),
    route('DELETE', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles/{subtitleId}', {
      tier: 'admin',
      noStore: true,
    }),
    ...['GET', 'HEAD'].map((method) =>
      route(
        method,
        '/api/v1/libraries/{libraryId}/scenes/{sceneId}/subtitles/{subtitleId}/content',
        { tier: 'read', media: 'stream', noStore: true }
      )
    ),

    // Scenes, relationships, markers, and groups.
    route('GET', '/api/v1/scenes/summaries', { tier: 'read' }),
    route('GET', '/api/v1/scenes/resolve', {
      tier: 'read',
      cacheable: true,
      admission: 'details',
    }),
    route('GET', '/api/v1/scenes/{sceneId}', {
      tier: 'read',
      cacheable: true,
      admission: 'details',
    }),
    route('PATCH', '/api/v1/scenes/{sceneId}', { tier: 'admin' }),
    route('GET', '/api/v1/scenes/{sceneId}/files', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/scenes/{sceneId}/rescan', { tier: 'admin' }),
    route('GET', '/api/v1/scenes/{sceneId}/relationships/{kind}', {
      tier: 'read',
      params: { kind: RELATIONSHIP_KIND },
      cacheable: true,
      admission: 'details',
    }),
    route('PUT', '/api/v1/scenes/{sceneId}/relationships/{kind}', {
      tier: 'admin',
      params: { kind: RELATIONSHIP_KIND },
    }),
    route('GET', '/api/v1/scenes/{sceneId}/markers', {
      tier: 'read',
      cacheable: true,
      admission: 'details',
    }),
    route('POST', '/api/v1/scenes/{sceneId}/markers', { tier: 'admin' }),
    route('POST', '/api/v1/scenes/{sceneId}/markers/bulk', { tier: 'admin' }),
    route('PATCH', '/api/v1/scenes/{sceneId}/markers/bulk', { tier: 'admin' }),
    route('DELETE', '/api/v1/scenes/{sceneId}/markers/bulk', { tier: 'admin' }),
    route('PATCH', '/api/v1/scenes/{sceneId}/markers/{markerId}', { tier: 'admin' }),
    route('DELETE', '/api/v1/scenes/{sceneId}/markers/{markerId}', { tier: 'admin' }),
    route('PUT', '/api/v1/groups/{groupId}/scenes', { tier: 'admin' }),

    // Catalog entities and their metadata.
    route('GET', '/api/v1/entities/{entityId}', { tier: 'read', cacheable: true }),
    route('GET', '/api/v1/libraries/{libraryId}/entities', { tier: 'read', cacheable: true }),
    route('POST', '/api/v1/libraries/{libraryId}/entities', { tier: 'admin' }),
    // The entity directory: Core caches every read against its catalog change
    // generation and answers If-None-Match with 304, so the gateway forwards the validators and
    // keeps no copy. Its own cache would follow only the writes that pass through it (not scans,
    // jobs or native clients) and would drop the ETag.
    route('GET', '/api/v1/libraries/{libraryId}/entity-directory', {
      tier: 'read',
      revalidate: true,
      responseLimit: 'entityDirectory',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/entity-directory/summary', {
      tier: 'read',
      revalidate: true,
      responseLimit: 'entityDirectory',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/entity-directory/letters', {
      tier: 'read',
      revalidate: true,
    }),
    // Categories page: the featured read is shared catalog data; a curation save is a
    // write, so it clears the cached featured reads.
    route('GET', '/api/v1/libraries/{libraryId}/featured-categories', {
      tier: 'read',
      cacheable: true,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/featured-categories/curation', {
      tier: 'admin',
      noStore: true,
    }),
    route('PUT', '/api/v1/libraries/{libraryId}/featured-categories/curation', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/featured-categories/status', {
      tier: 'admin',
      noStore: true,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/entities/resolve', {
      tier: 'read',
      cacheable: true,
    }),
    route('POST', '/api/v1/libraries/{libraryId}/entities/bulk', { tier: 'admin' }),
    route('PATCH', '/api/v1/libraries/{libraryId}/entities/bulk', { tier: 'admin' }),
    route('DELETE', '/api/v1/libraries/{libraryId}/entities/bulk', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/entities/{entityId}', {
      tier: 'read',
      cacheable: true,
    }),
    route('PATCH', '/api/v1/libraries/{libraryId}/entities/{entityId}', { tier: 'admin' }),
    route('DELETE', '/api/v1/libraries/{libraryId}/entities/{entityId}', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/entities/{entityId}/merge', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/entities/{entityId}/merges', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/entities/{entityId}/unmerge', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/entities/{entityId}/splits', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/performer-proposals', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/performer-proposals/count', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/performer-proposals/{proposalId}/decision', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/performer-proposals/{proposalId}/seen', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/entities/{entityId}/splits/{splitId}/unsplit', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/entities/{entityId}/metadata', {
      tier: 'admin',
    }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/libraries/{libraryId}/entities/{entityId}/metadata/override/{field}', {
        tier: 'admin',
        params: { field: '[A-Za-z0-9._-]+' },
      })
    ),

    // Metadata providers, refreshes, matching, and fingerprints.
    route('GET', '/api/v1/libraries/{libraryId}/metadata/providers', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/metadata/provider-backlog', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/metadata/providers', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/metadata/providers/setup', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/metadata/providers/setup/test', {
      tier: 'admin',
    }),
    route(
      'POST',
      '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/credential/reveal',
      { tier: 'admin' }
    ),
    route('PATCH', '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/policy', {
      tier: 'admin',
    }),
    route('PUT', '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/host-approvals', {
      tier: 'admin',
    }),
    route('DELETE', '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/hold', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/discoveries', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/events', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/runs', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/matches', {
      tier: 'admin',
    }),
    route(
      'POST',
      '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/matches/{candidateId}/review',
      { tier: 'admin' }
    ),
    route(
      'GET',
      '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/matches/{candidateId}/image',
      { tier: 'admin' }
    ),
    route(
      'GET',
      '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/scenes/{sceneId}/markers',
      { tier: 'admin' }
    ),
    route(
      'POST',
      '/api/v1/libraries/{libraryId}/metadata/providers/{providerId}/scenes/{sceneId}/markers/review',
      { tier: 'admin' }
    ),
    route('POST', '/api/v1/libraries/{libraryId}/metadata/refreshes', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/studios/{studioId}/metadata/refreshes', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/studios/{studioId}/fingerprints', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/performers/{performerId}/metadata/refreshes', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/performers/{performerId}/fingerprints', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/metadata/scenes/{sceneId}/match-evidence', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/metadata/scenes/{sceneId}/fingerprint', {
      tier: 'admin',
    }),

    // Dedupe and assisted curation.
    route('POST', '/api/v1/libraries/{libraryId}/dedupe/discover', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/dedupe/candidates', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/dedupe/candidates/{candidateId}', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/dedupe/candidates/{candidateId}/review', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/dedupe/candidates/{candidateId}/decisions', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/assisted/filename-previews', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/assisted/auto-tag-previews', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/assisted/previews/{previewId}', {
      tier: 'admin',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/assisted/previews/{previewId}/apply', {
      tier: 'admin',
    }),

    // Durable jobs and the automation webhook.
    route('GET', '/api/v1/libraries/{libraryId}/jobs', {
      tier: 'admin',
      params: opaque('libraryId'),
    }),
    route('POST', '/api/v1/libraries/{libraryId}/jobs/synthetic-media', {
      tier: 'admin',
      params: opaque('libraryId'),
    }),
    route('GET', '/api/v1/libraries/{libraryId}/jobs/{jobId}', {
      tier: 'admin',
      params: opaque('libraryId', 'jobId'),
    }),
    route('DELETE', '/api/v1/libraries/{libraryId}/jobs/{jobId}', {
      tier: 'admin',
      params: opaque('libraryId', 'jobId'),
    }),
    route('GET', '/api/v1/libraries/{libraryId}/jobs/{jobId}/events', {
      tier: 'admin',
      params: opaque('libraryId', 'jobId'),
    }),
    route('POST', '/api/v1/libraries/{libraryId}/jobs/{jobId}/retry', {
      tier: 'admin',
      params: opaque('libraryId', 'jobId'),
    }),
    route('POST', '/api/v1/libraries/{libraryId}/webhooks/library-change', { tier: 'native' }),
    // Deprecated alias of library-change for *arr senders.
    route('POST', '/api/v1/libraries/{libraryId}/webhooks/whisparr', { tier: 'native' }),

    // VR detection, administrator only in Core. A presentation's projection read
    // carries the revision a correction must name, and run status changes as a run proceeds,
    // so neither is ever cached. Correcting or resetting a projection changes catalog reads;
    // starting or canceling a reclassification run does not (an apply changes them later,
    // through its job).
    route('GET', '/api/v1/libraries/{libraryId}/presentations/{presentationId}/projection', {
      tier: 'admin',
      params: opaque('libraryId', 'presentationId'),
      query: false,
      noStore: true,
    }),
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/libraries/{libraryId}/presentations/{presentationId}/projection', {
        tier: 'admin',
        params: opaque('libraryId', 'presentationId'),
        query: false,
        noStore: true,
      })
    ),
    route('GET', '/api/v1/libraries/{libraryId}/vr-reclassifications', {
      tier: 'admin',
      params: opaque('libraryId'),
      query: false,
      noStore: true,
    }),
    route('POST', '/api/v1/libraries/{libraryId}/vr-reclassifications', {
      tier: 'admin',
      params: opaque('libraryId'),
      query: false,
      noStore: true,
      invalidates: false,
    }),
    // The cross-provider performer identity backfill: its merges happen in the job.
    route('POST', '/api/v1/libraries/{libraryId}/performer-identity-backfills', {
      tier: 'admin',
      params: opaque('libraryId'),
      query: false,
      noStore: true,
      invalidates: false,
    }),
    // What a run did, or a dry run would do, in order.
    route('GET', '/api/v1/libraries/{libraryId}/performer-identity-backfills/{jobId}/actions', {
      tier: 'admin',
      params: opaque('libraryId', 'jobId'),
      noStore: true,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}', {
      tier: 'admin',
      params: opaque('libraryId', 'runId'),
      query: false,
      noStore: true,
    }),
    route('DELETE', '/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}', {
      tier: 'admin',
      params: opaque('libraryId', 'runId'),
      query: false,
      noStore: true,
      invalidates: false,
    }),
    // Proposals page with ?rule=&cursor=&limit=; the CSV export filters by ?rule=.
    route('GET', '/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}/proposals', {
      tier: 'admin',
      params: opaque('libraryId', 'runId'),
      noStore: true,
    }),
    route('GET', '/api/v1/libraries/{libraryId}/vr-reclassifications/{runId}/proposals.csv', {
      tier: 'admin',
      params: opaque('libraryId', 'runId'),
      noStore: true,
    }),

    // Artwork and generated assets.
    ...['GET', 'POST', 'PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}', {
        tier: 'admin',
        // Visible film cards read artwork candidates independently of catalog pages.
        admission: method === 'GET' ? 'media' : 'browse',
        params: { targetKind: ARTWORK_TARGET, role: ARTWORK_ROLE },
      })
    ),
    route('POST', '/api/v1/libraries/{libraryId}/artwork/{targetKind}/{targetId}/{role}/upload', {
      tier: 'admin',
      params: { targetKind: ARTWORK_TARGET, role: ARTWORK_ROLE },
    }),
    // Rejecting, and undoing the rejection of, a studio's cut emblem.
    ...['PUT', 'DELETE'].map((method) =>
      route(method, '/api/v1/libraries/{libraryId}/artwork/studio/{studioId}/mark/crop-rejection', {
        tier: 'admin',
      })
    ),
    route('GET', '/api/v1/libraries/{libraryId}/generated-assets', { tier: 'admin' }),
    ...['thumbnails', 'clips', 'seek'].map((kind) =>
      route('POST', `/api/v1/libraries/{libraryId}/generated-assets/${kind}`, { tier: 'admin' })
    ),
    route('GET', '/api/v1/libraries/{libraryId}/generated-assets/{assetId}', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/generated-assets/{assetId}/regenerate', {
      tier: 'admin',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/generated-assets/{assetId}/content', {
      tier: 'read',
      media: 'stream',
      admission: 'media',
    }),
    // The backup still shown while a scene's cover is held.
    route('GET', '/api/v1/libraries/{libraryId}/generated-assets/{assetId}/backup-still', {
      tier: 'read',
      media: 'stream',
      admission: 'media',
    }),
    // The frame at a saved clip's start, made on demand: by scene and moment only.
    route('GET', '/api/v1/scenes/{sceneId}/clip-thumbnails/{startMs}', {
      tier: 'read',
      media: 'stream',
      admission: 'media',
      query: false,
      params: { startMs: '0|[1-9][0-9]{0,15}' },
    }),
    route('POST', '/api/v1/libraries/{libraryId}/renditions/{renditionId}/transcodes', {
      tier: 'admin',
    }),

    // Images and galleries.
    route('GET', '/api/v1/libraries/{libraryId}/images', { tier: 'read', cacheable: true }),
    route('POST', '/api/v1/libraries/{libraryId}/images', { tier: 'admin' }),
    route('PATCH', '/api/v1/libraries/{libraryId}/images/bulk', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/images/{imageId}', {
      tier: 'read',
      cacheable: true,
    }),
    route('PATCH', '/api/v1/libraries/{libraryId}/images/{imageId}', { tier: 'admin' }),
    route('DELETE', '/api/v1/libraries/{libraryId}/images/{imageId}', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/images/{imageId}/original', {
      tier: 'read',
      media: 'stream',
      admission: 'media',
    }),
    route('GET', '/api/v1/libraries/{libraryId}/galleries', { tier: 'read', cacheable: true }),
    route('POST', '/api/v1/libraries/{libraryId}/galleries', { tier: 'admin' }),
    route('PATCH', '/api/v1/libraries/{libraryId}/galleries/bulk', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/galleries/{galleryId}', {
      tier: 'read',
      cacheable: true,
    }),
    route('PATCH', '/api/v1/libraries/{libraryId}/galleries/{galleryId}', { tier: 'admin' }),
    route('DELETE', '/api/v1/libraries/{libraryId}/galleries/{galleryId}', { tier: 'admin' }),
    route('GET', '/api/v1/libraries/{libraryId}/image-gallery-export', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/image-gallery-import', { tier: 'admin' }),

    // Portable catalog and Stash migration.
    route('GET', '/api/v1/libraries/{libraryId}/catalog-export', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/catalog-import', { tier: 'admin' }),
    route('POST', '/api/v1/libraries/{libraryId}/stash-imports', {
      tier: 'admin',
      params: opaque('libraryId'),
    }),
    route('POST', '/api/v1/libraries/{libraryId}/stash-imports/plan', {
      tier: 'admin',
      params: opaque('libraryId'),
    }),
    route('POST', '/api/v1/libraries/{libraryId}/stash-imports/connection/test', {
      tier: 'admin',
      params: opaque('libraryId'),
    }),
    route('POST', '/api/v1/libraries/{libraryId}/stash-imports/connection/plan', {
      tier: 'admin',
      params: opaque('libraryId'),
      timeout: 'stashPreview',
    }),
    route('POST', '/api/v1/libraries/{libraryId}/stash-imports/connection/apply', {
      tier: 'admin',
      params: opaque('libraryId'),
      timeout: 'stashApply',
    }),

    // Numbers-only performance telemetry: any reader uploads a bounded batch; summaries are
    // administrative. Never cached.
    route('POST', '/api/v1/performance/journey-timings', {
      tier: 'read',
      body: 'journeyTimings',
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/performance/journey-timings/summary', { tier: 'admin', noStore: true }),
    route('GET', '/api/v1/performance/playback-startup', { tier: 'admin', noStore: true }),
    // Direct play first: the delivery share, and clearing remembered direct-play and
    // hardware-encoder failures (?scope=all|clients|encoders). Administrative, never cached.
    route('GET', '/api/v1/performance/playback-delivery', { tier: 'admin', noStore: true }),
    route('DELETE', '/api/v1/admin/playback/direct-play-failures', {
      tier: 'admin',
      noStore: true,
      invalidates: false,
    }),

    // Opt-in problem reports: a reader sends one to this server and keeps a list of
    // their own; only administrators read them. Never cached, never catalog changes. A part chunk
    // streams through untouched (octet-stream, at most 768 KiB, Core enforces it). Every send
    // names its account (expectedAccount: in the create body, in the query otherwise), and the
    // create and finish carry the public host Core redacts.
    route('GET', '/api/v1/problem-reports/status', { tier: 'read', query: false, noStore: true }),
    route('GET', '/api/v1/problem-reports', { tier: 'read', query: false, noStore: true }),
    route('POST', '/api/v1/problem-reports', {
      tier: 'read',
      query: false,
      noStore: true,
      invalidates: false,
      publicHost: true,
    }),
    route('PUT', '/api/v1/problem-reports/{reportId}/parts/{part}', {
      tier: 'read',
      params: PROBLEM_REPORT_PARAMS,
      query: ['offset', 'expectedAccount'],
      timeout: 'transfer',
      noStore: true,
      invalidates: false,
    }),
    route('POST', '/api/v1/problem-reports/{reportId}/finish', {
      tier: 'read',
      params: PROBLEM_REPORT_PARAMS,
      query: ['expectedAccount'],
      noStore: true,
      invalidates: false,
      publicHost: true,
    }),
    route('DELETE', '/api/v1/problem-reports/{referenceCode}', {
      tier: 'read',
      params: PROBLEM_REPORT_PARAMS,
      query: ['expectedAccount'],
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/admin/problem-reports', {
      tier: 'admin',
      query: ['cursor', 'limit'],
      noStore: true,
    }),
    route('DELETE', '/api/v1/admin/problem-reports', {
      tier: 'admin',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/admin/problem-reports/settings', {
      tier: 'admin',
      query: false,
      noStore: true,
    }),
    route('PUT', '/api/v1/admin/problem-reports/settings', {
      tier: 'admin',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/admin/server-identity', { tier: 'admin', query: false, noStore: true }),
    route('PUT', '/api/v1/admin/server-identity', {
      tier: 'admin',
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/admin/problem-reports/{reportId}', {
      tier: 'admin',
      params: PROBLEM_REPORT_PARAMS,
      query: false,
      noStore: true,
    }),
    route('DELETE', '/api/v1/admin/problem-reports/{reportId}', {
      tier: 'admin',
      params: PROBLEM_REPORT_PARAMS,
      query: false,
      noStore: true,
      invalidates: false,
    }),
    route('GET', '/api/v1/admin/problem-reports/{reportId}/parts/{part}', {
      tier: 'admin',
      params: PROBLEM_REPORT_PARAMS,
      query: false,
      media: 'stream',
      noStore: true,
    }),
    route('GET', '/api/v1/admin/problem-reports/{reportId}/download', {
      tier: 'admin',
      params: PROBLEM_REPORT_PARAMS,
      query: ['sections'],
      timeout: 'transfer',
      noStore: true,
    }),

    // GPU quarantine list: files a GPU stalled on, kept off every GPU until an
    // administrator decides. It names scenes and files, so administrative and never cached; a
    // decision changes no catalog read.
    route('GET', '/api/v1/admin/gpu-quarantine', { tier: 'admin', noStore: true }),
    route('POST', '/api/v1/admin/gpu-quarantine/decisions', {
      tier: 'admin',
      query: false,
      noStore: true,
      invalidates: false,
    }),
  ].map((entry) => Object.freeze(normalizeRoute(entry)))
);

// The query a route accepts: anything (true), nothing (false), or only the named parameters.
function querySource(query) {
  if (query === true) return '(?:\\?.*)?';
  if (!Array.isArray(query) || query.length === 0) return '';
  const pair = `(?:${query.map((name) => name.replace(/[^A-Za-z0-9]/g, '')).join('|')})=[^&#]*`;
  return `(?:\\?${pair}(?:&${pair})*)?`;
}

function normalizeRoute(entry) {
  const mutation = entry.method !== 'GET' && entry.method !== 'HEAD';
  const normalized = {
    method: entry.method,
    path: entry.path,
    tier: entry.tier,
    // Shared parameter sets name more placeholders than one path uses; keep only this path's.
    params: Object.fromEntries(
      Object.entries(entry.params ?? {}).filter(([name]) => entry.path.includes(`{${name}}`))
    ),
    query: Array.isArray(entry.query) ? Object.freeze([...entry.query]) : (entry.query ?? true),
    cacheable: entry.cacheable ?? false,
    uncachedWith: Object.freeze([...(entry.uncachedWith ?? [])]),
    invalidates: entry.invalidates ?? mutation,
    admission: entry.admission ?? 'browse',
    media: entry.media ?? null,
    timeout: entry.timeout ?? 'default',
    responseLimit: entry.responseLimit ?? 'default',
    revalidate: entry.revalidate ?? false,
    noStore: entry.noStore ?? false,
    body: entry.body ?? null,
    publicHost: entry.publicHost ?? false,
  };
  if (normalized.revalidate && normalized.cacheable) {
    // A gateway copy would serve its own body for Core's ETag.
    throw new Error(`${entry.method} ${entry.path} cannot both revalidate with Core and be cached`);
  }
  const source = normalized.path
    .split(/(\{\w+\})/)
    .map((part) => {
      const name = part.match(/^\{(\w+)\}$/)?.[1];
      if (name) return `(?:${normalized.params[name] ?? '[A-Za-z0-9-]+'})`;
      return part.replace(/[.*+?^${}()|[\]\\]/g, '\\$&');
    })
    .join('');
  normalized.pattern = new RegExp(`^${source}${querySource(normalized.query)}$`);
  return normalized;
}

const findRoute = (method, originalUrl) =>
  GATEWAY_ROUTES.find((entry) => entry.method === method && entry.pattern.test(originalUrl)) ??
  null;

// matchGatewayRoute returns the table entry for a request line, or null. HEAD is answered by the
// GET operation when the contract publishes no separate HEAD operation, as Velvet Server does.
export const matchGatewayRoute = (method, originalUrl = '') =>
  findRoute(method, originalUrl) ?? (method === 'HEAD' ? findRoute('GET', originalUrl) : null);

export const gatewayRouteFor = (request) =>
  matchGatewayRoute(request.method, request.originalUrl ?? request.url);

// Browser API requests that match no forwarded entry still pass a tier before the gateway answers
// them as unsupported: the administrator tier under these scopes, the reader tier elsewhere. No
// /api/v1 request falls through to the single-page application.
export const ADMIN_SCOPES = Object.freeze([
  '/api/v1/client-policy/scopes',
  '/api/v1/library-sources',
  '/api/v1/libraries',
  '/api/v1/scenes',
  '/api/v1/groups',
  '/api/v1/extensions',
  '/api/v1/plugin-sources',
  '/api/v1/plugins',
  '/api/v1/admin/problem-reports',
]);

const pathOf = (request) => (request.originalUrl ?? request.url ?? '').split('?', 1)[0];
const within = (path, scope) => path === scope || path.startsWith(`${scope}/`);

// browserGatewayTier names the middleware tier that answers a browser request, or null when the
// request is not a Velvet Server API request.
export const browserGatewayTier = (request) => {
  const entry = gatewayRouteFor(request);
  if (entry && entry.tier !== 'native') return entry.tier;
  const path = pathOf(request).toLowerCase();
  if (ADMIN_SCOPES.some((scope) => within(path, scope))) return 'admin';
  return within(path, '/api/v1') ? 'read' : null;
};

// createBrowserGatewayRoutes mounts the browser gateway from the table: a reader tier
// (requireAuth, admission, gateway) and an administrator tier that adds requireAdmin. Entries
// with a body parser run it after admission.
export const createBrowserGatewayRoutes = ({
  requireAuth,
  requireAdmin,
  admission,
  gateway,
  bodyParsers = {},
}) => {
  const chain = (...handlers) => {
    const router = express.Router();
    router.use(...handlers);
    return router;
  };
  const tiers = {
    read: chain(requireAuth, admission, gateway),
    admin: chain(requireAuth, requireAdmin, admission, gateway),
  };
  const bodyTiers = Object.fromEntries(
    Object.entries(bodyParsers).map(([name, parsers]) => [
      name,
      chain(requireAuth, admission, ...parsers, gateway),
    ])
  );
  return (request, response, next) => {
    const tier = browserGatewayTier(request);
    if (!tier) return next();
    const body = tier === 'read' ? gatewayRouteFor(request)?.body : null;
    return (bodyTiers[body] ?? tiers[tier])(request, response, next);
  };
};
