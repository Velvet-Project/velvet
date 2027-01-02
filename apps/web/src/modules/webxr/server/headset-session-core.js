// Core as a browser session, for /api/headset/v1: the session's own access token, renewed once
// on a 401 (session-renewal.js). Tokens stay on req.session; nothing here returns or logs them.
import { fetchWithSessionRenewal } from '../../../server/session-renewal.js';
import { createVelvetProtocolCatalog } from '../../../server/protocol/velvet-protocol-catalog.js';

export class HeadsetSignedOutError extends Error {}
export class HeadsetRenewalUnavailableError extends Error {}
// Passed where coreHeaders is expected: the owner is the request's session. It holds no token.
export const SESSION_OWNER = Object.freeze({ session: true });
const API_VERSION = 'v1';
const CORE_API = '/api/v1/';

/** Core calls as one request's session, each renewed once; the caller's Authorization never survives. */
export const createSessionFetch =
  ({ fetchImpl = globalThis.fetch, refreshSessionAccessToken, expireSession, logger }) =>
  (req, res) =>
  async (url, init = {}) => {
    const out = await fetchWithSessionRenewal({
      request: req,
      response: res,
      logger,
      refreshSessionAccessToken,
      expireSession,
      send: () =>
        fetchImpl(url, {
          ...init,
          headers: {
            ...(init.headers || {}),
            Authorization: `Bearer ${String(req.session?.tokens?.access_token || '')}`,
            'Velvet-API-Version': API_VERSION,
          },
        }),
    });
    if (out.kind === 'renewal_unavailable') {
      throw new HeadsetRenewalUnavailableError('session renewal unavailable');
    }
    // Any final 401 is signed out, also when a parallel call already ended the session.
    if (out.expired || out.upstream.status === 401) {
      await out.upstream.body?.cancel();
      throw new HeadsetSignedOutError('signed out');
    }
    return out.upstream;
  };

export function createHeadsetSessionCore({
  baseUrl,
  serviceCatalog,
  sessionAccounts,
  authDisabled = false,
  fetchImpl = globalThis.fetch,
  refreshSessionAccessToken,
  expireSession,
  logger = console,
}) {
  const root = String(baseUrl || '').replace(/\/$/, '');
  const sessionFetchOf = createSessionFetch({
    fetchImpl,
    refreshSessionAccessToken,
    expireSession,
    logger,
  });
  const accountIdOf = async (session) => {
    try {
      return (await sessionAccounts?.accountIdFor(session)) || '';
    } catch {
      return '';
    }
  };
  return {
    async forRequest(req, res) {
      if (authDisabled) {
        return { catalog: serviceCatalog, owner: null, ownerRequest: null, accountId: '' };
      }
      const token = () => String(req.session?.tokens?.access_token || '');
      const sessionFetch = sessionFetchOf(req, res);
      const [libraryId, accountId] = await Promise.all([
        serviceCatalog.getLibraryId(),
        accountIdOf(req.session),
      ]);
      const catalog = createVelvetProtocolCatalog({
        baseUrl: root,
        token,
        libraryId,
        fetchImpl: sessionFetch,
      });
      // Shaped as playback.ownerRequest: { status, headers, json }. Only Core API paths.
      const ownerRequest = async (_owner, path, { method = 'GET', body } = {}) => {
        if (!String(path || '').startsWith(CORE_API)) {
          throw new Error('Velvet owner path is not authorized');
        }
        const upstream = await sessionFetch(new URL(path, `${root}/`), {
          method,
          headers: {
            Accept: 'application/json',
            ...(body === undefined ? {} : { 'Content-Type': 'application/json' }),
          },
          ...(body === undefined ? {} : { body: JSON.stringify(body) }),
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
      const owner = {
        async json(path) {
          const answer = await ownerRequest(SESSION_OWNER, path);
          if (answer.status < 200 || answer.status >= 300) {
            const error = new Error(`Velvet owner request failed (${answer.status})`);
            error.status = answer.status;
            throw error;
          }
          return answer.json;
        },
      };
      return { catalog, owner, ownerRequest, accountId };
    },
  };
}
