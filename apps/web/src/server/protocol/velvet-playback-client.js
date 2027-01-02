// Velvet Core's playback API for the gateway's protocol adapters (Jellyfin/Emby, DeoVR): plans, session manifests and resources, originals and catalog resources. Protocol
// shapes stay in each adapter; this client knows only Core.

// Core answers 426 to any other version.
const API_VERSION = 'v1';

// Points a Core HLS manifest's private resources at the adapter's `<protocolBase>/Playback/…`
// route, carrying the adapter's play-session handle.
export function rewritePlaybackManifest(manifest, protocolBase, playSessionId = '') {
  const raw = String(protocolBase || '');
  const base = raw.replace(/\/$/, '');
  // Every protocol serves its own namespace; a missing base must not fall back to any one, and a
  // malformed one (only slashes, or a doubled slash) is refused rather than collapsed.
  if (!base || /^\/+$/.test(raw) || raw.includes('//')) {
    throw new Error(`rewritePlaybackManifest requires a valid protocol base path, not "${raw}"`);
  }
  const suffix = playSessionId ? `?playSessionId=${encodeURIComponent(playSessionId)}` : '';
  return String(manifest || '').replace(
    /\/api\/v1\/playback-sessions\/([^/\s"']+)\/resources\/([^/\s"']+)/g,
    `${base}/Playback/$1/resources/$2${suffix}`
  );
}

export function createVelvetPlaybackClient({ baseUrl, token, fetchImpl = globalThis.fetch } = {}) {
  const normalizedBaseUrl = String(baseUrl || '').replace(/\/$/, '');
  if (!normalizedBaseUrl) throw new Error('Velvet playback client requires a server URL');
  if (!String(token || '').trim()) throw new Error('Velvet playback client requires a credential');
  if (typeof fetchImpl !== 'function') throw new Error('Velvet playback client requires fetch');

  const request = async (path, { method = 'GET', headers = {}, body, signal } = {}) =>
    fetchImpl(new URL(path, `${normalizedBaseUrl}/`), {
      method,
      headers: {
        Accept: 'application/json',
        Authorization: `Bearer ${token}`,
        'Velvet-API-Version': API_VERSION,
        ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
        ...headers,
      },
      body: body === undefined ? undefined : JSON.stringify(body),
      ...(signal ? { signal } : {}),
    });

  const readJSON = async (path, options) => {
    const response = await request(path, options);
    if (!response.ok) {
      const error = new Error(`Velvet playback request failed (${response.status})`);
      error.status = response.status;
      error.retryAfter = response.headers.get('retry-after');
      throw error;
    }
    return response.json();
  };

  // Every call takes optional `headers`. A player's credential headers (coreHeaders from
  // core-device-credentials.js) make the call run as the credential's owner: the owner's client
  // policy and playback sessions, revalidated by Core on each call. Without them the
  // call runs as the protocol service, as for auth-disabled development.
  return {
    createPlan: (
      sceneId,
      {
        editionId = '',
        presentationId = '',
        renditionId = '',
        capabilities,
        headers = {},
        xrMode = '',
        flatEyeMode = '',
        previewOnly = false,
      }
    ) =>
      readJSON(`/api/v1/scenes/${encodeURIComponent(sceneId)}/playback-plans`, {
        method: 'POST',
        headers,
        body: {
          editionId,
          presentationId,
          renditionId,
          capabilities,
          ...(xrMode ? { xrMode } : {}),
          ...(flatEyeMode ? { flatEyeMode } : {}),
          ...(previewOnly ? { previewOnly: true } : {}),
        },
      }),
    getSession: (sessionId, { headers = {}, signal } = {}) =>
      readJSON(`/api/v1/playback-sessions/${encodeURIComponent(sessionId)}`, { headers, signal }),
    // `wait`: Core holds its answer until the playlist is there, at most 10 s (first-stream.js).
    fetchMaster: (sessionId, { wait = false, ...options } = {}) =>
      request(
        `/api/v1/playback-sessions/${encodeURIComponent(sessionId)}/master.m3u8${wait ? '?wait=1' : ''}`,
        options
      ),
    fetchResource: (sessionId, resourceId, options = {}) =>
      request(
        `/api/v1/playback-sessions/${encodeURIComponent(sessionId)}/resources/${encodeURIComponent(resourceId)}`,
        options
      ),
    // A catalog resource (scene artwork, seek assets) by its /api/v1 path. With a player's owner
    // headers Core serves it under the owner's client policy (image rules included).
    fetchPath: (path, options = {}) => {
      if (!String(path || '').startsWith('/api/v1/')) {
        throw new Error('Velvet resource path is not authorized');
      }
      return request(path, { ...options, headers: { Accept: '*/*', ...(options.headers || {}) } });
    },
    fetchOriginal: (sceneId, renditionId, options = {}) =>
      request(
        `/api/v1/scenes/${encodeURIComponent(sceneId)}/renditions/${encodeURIComponent(renditionId)}/original`,
        options
      ),
    revoke: async (sessionId, { headers = {} } = {}) => {
      const response = await request(`/api/v1/playback-sessions/${encodeURIComponent(sessionId)}`, {
        method: 'DELETE',
        headers,
      });
      if (!response.ok && response.status !== 404) {
        throw new Error(`Velvet playback revoke failed (${response.status})`);
      }
    },
  };
}
