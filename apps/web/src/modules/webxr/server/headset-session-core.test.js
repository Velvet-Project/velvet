// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';
import {
  HeadsetRenewalUnavailableError,
  HeadsetSignedOutError,
  SESSION_OWNER,
  createHeadsetSessionCore,
} from './headset-session-core.js';

const BASE = 'http://core.test';
const json = (status, body) =>
  new Response(JSON.stringify(body), { status, headers: { 'Content-Type': 'application/json' } });

// Records each call's path and Authorization header; `answer` picks the response per call.
const coreStub = (answer) => {
  const calls = [];
  const fetchImpl = vi.fn(async (url, init = {}) => {
    const { pathname, search } = new URL(url);
    calls.push({
      path: `${pathname}${search}`,
      method: init.method || 'GET',
      authorization: init.headers?.Authorization,
      body: init.body,
    });
    return answer(pathname, calls.length);
  });
  return { calls, fetchImpl };
};
const directory = (path) =>
  path.includes('/entity-directory/') ? json(200, { items: [], total: 0 }) : json(404, {});

const serviceCatalog = { getLibraryId: vi.fn(async () => 'lib-1') };
const request = () => ({
  requestId: 'req-1',
  session: { tokens: { access_token: 'a1', refresh_token: 'r1' } },
});
const response = () => ({ setHeader: vi.fn() });
const quietLogger = () => ({ warn: vi.fn(), error: vi.fn(), info: vi.fn() });

const core = (fetchImpl, options = {}) =>
  createHeadsetSessionCore({
    baseUrl: `${BASE}/`,
    serviceCatalog,
    fetchImpl,
    logger: quietLogger(),
    ...options,
  });

describe('createHeadsetSessionCore', () => {
  it('reads the catalog with the session access token, never the service token', async () => {
    const { calls, fetchImpl } = coreStub(directory);
    const { catalog } = await core(fetchImpl).forRequest(request(), response());
    await catalog.getVRTags();
    await catalog.fetchResource('/api/v1/scenes/s1/artwork');
    await catalog.requestSeekVideo('s1', 'r1');
    expect(calls.map((call) => call.path)).toEqual([
      expect.stringMatching(/^\/api\/v1\/libraries\/lib-1\/entity-directory\/summary\?/),
      '/api/v1/scenes/s1/artwork',
      '/api/v1/scenes/s1/renditions/r1/seek-video',
    ]);
    for (const call of calls) expect(call.authorization).toBe('Bearer a1');
  });

  it('retries a 401 once with the refreshed token', async () => {
    const { calls, fetchImpl } = coreStub((path, n) => (n === 1 ? json(401, {}) : directory(path)));
    const refreshSessionAccessToken = vi.fn(async (req) => {
      req.session.tokens.access_token = 'a2';
      return 'a2';
    });
    const { catalog } = await core(fetchImpl, { refreshSessionAccessToken }).forRequest(
      request(),
      response()
    );
    await catalog.getVRTags();
    expect(refreshSessionAccessToken).toHaveBeenCalledTimes(1);
    expect(calls.map((call) => call.authorization)).toEqual(['Bearer a1', 'Bearer a2']);
  });

  it('signs out on a final 401 and marks the session expired', async () => {
    const { fetchImpl } = coreStub(() => json(401, {}));
    const res = response();
    const expireSession = vi.fn(async () => {});
    const { catalog } = await core(fetchImpl, {
      refreshSessionAccessToken: async (req) => {
        req.session.tokens.access_token = 'a2';
        return 'a2';
      },
      expireSession,
    }).forRequest(request(), res);
    await expect(catalog.getVRTags()).rejects.toBeInstanceOf(HeadsetSignedOutError);
    expect(res.setHeader).toHaveBeenCalledWith('X-Velvet-Session-Expired', 'true');
    expect(expireSession).toHaveBeenCalledTimes(1);
  });

  it('signs out on a final 401 even when the session is already gone', async () => {
    const { fetchImpl } = coreStub(() => json(401, {}));
    const req = { session: {} };
    const { ownerRequest } = await core(fetchImpl).forRequest(req, response());
    await expect(ownerRequest(SESSION_OWNER, '/api/v1/history')).rejects.toBeInstanceOf(
      HeadsetSignedOutError
    );
  });

  it('reports renewal unavailable when the refresh fails retryably', async () => {
    const { fetchImpl } = coreStub(() => json(401, {}));
    const { catalog } = await core(fetchImpl, {
      refreshSessionAccessToken: async () => {
        throw Object.assign(new Error('provider down'), { error: 'temporarily_unavailable' });
      },
    }).forRequest(request(), response());
    await expect(catalog.getVRTags()).rejects.toBeInstanceOf(HeadsetRenewalUnavailableError);
  });

  it('keeps other catalog failures as their status', async () => {
    const { fetchImpl } = coreStub(() => json(503, {}));
    const { catalog } = await core(fetchImpl).forRequest(request(), response());
    await expect(catalog.getVRTags()).rejects.toMatchObject({ status: 503 });
  });

  it('answers owner requests as playback.ownerRequest does', async () => {
    const history = { items: [{ sceneId: 's1' }] };
    const { calls, fetchImpl } = coreStub((path) =>
      path === '/api/v1/history' ? json(200, history) : json(404, { error: 'missing' })
    );
    const { owner, ownerRequest } = await core(fetchImpl).forRequest(request(), response());
    const answer = await ownerRequest(SESSION_OWNER, '/api/v1/history');
    expect(answer).toMatchObject({ status: 200, json: history });
    expect(answer.headers.get('content-type')).toBe('application/json');
    expect(await owner.json('/api/v1/history')).toEqual(history);
    expect((await ownerRequest(SESSION_OWNER, '/api/v1/user-data')).status).toBe(404);
    await expect(owner.json('/api/v1/user-data')).rejects.toMatchObject({ status: 404 });
    expect(calls.every((call) => call.authorization === 'Bearer a1')).toBe(true);
  });

  it('sends owner writes as JSON', async () => {
    const { calls, fetchImpl } = coreStub(() => new Response(null, { status: 204 }));
    const { ownerRequest } = await core(fetchImpl).forRequest(request(), response());
    const answer = await ownerRequest(SESSION_OWNER, '/api/v1/history/s1', {
      method: 'PUT',
      body: { positionMs: 5 },
    });
    expect(answer).toMatchObject({ status: 204, json: null });
    expect(calls[0]).toMatchObject({ method: 'PUT', body: '{"positionMs":5}' });
  });

  it('refuses owner paths outside the Core API', async () => {
    const { fetchImpl } = coreStub(() => json(200, {}));
    const { ownerRequest } = await core(fetchImpl).forRequest(request(), response());
    await expect(
      ownerRequest(SESSION_OWNER, 'http://elsewhere.test/api/v1/history')
    ).rejects.toThrow();
    expect(fetchImpl).not.toHaveBeenCalled();
  });

  it('names the account from the session accounts', async () => {
    const { fetchImpl } = coreStub(directory);
    const sessionAccounts = { accountIdFor: vi.fn(async () => 'f'.repeat(64)) };
    const req = request();
    const { accountId } = await core(fetchImpl, { sessionAccounts }).forRequest(req, response());
    expect(accountId).toBe('f'.repeat(64));
    expect(sessionAccounts.accountIdFor).toHaveBeenCalledWith(req.session);
    const failing = { accountIdFor: async () => Promise.reject(new Error('down')) };
    const second = await core(fetchImpl, { sessionAccounts: failing }).forRequest(
      request(),
      response()
    );
    expect(second.accountId).toBe('');
  });

  it('never exposes or logs a token', async () => {
    expect(JSON.stringify(SESSION_OWNER)).toBe('{"session":true}');
    expect(Object.isFrozen(SESSION_OWNER)).toBe(true);
    const logger = quietLogger();
    const { fetchImpl } = coreStub(() => json(401, {}));
    const failures = [];
    const scenarios = [
      {
        refreshSessionAccessToken: async () => {
          throw Object.assign(new Error('refresh failed'), { error: 'temporarily_unavailable' });
        },
      },
      {
        refreshSessionAccessToken: async () => {
          throw Object.assign(new Error('refresh rejected'), { error: 'invalid_grant' });
        },
        expireSession: async () => {
          throw new Error('store down');
        },
      },
    ];
    for (const options of scenarios) {
      const sessionCore = core(fetchImpl, { logger, ...options });
      const { catalog, ownerRequest } = await sessionCore.forRequest(request(), response());
      failures.push(await catalog.getVRTags().catch((error) => error));
      failures.push(await ownerRequest(SESSION_OWNER, '/api/v1/history').catch((error) => error));
    }
    expect(logger.warn).toHaveBeenCalled();
    const said = JSON.stringify([
      logger.warn.mock.calls,
      logger.error.mock.calls,
      failures.map((error) => [error.name, error.message, { ...error }]),
    ]);
    expect(said).not.toContain('a1');
    expect(said).not.toContain('r1');
  });

  it('uses the service catalog and no owner with authentication off', async () => {
    const fetchImpl = vi.fn();
    const sessionCore = createHeadsetSessionCore({
      baseUrl: BASE,
      serviceCatalog,
      authDisabled: true,
      fetchImpl,
    });
    const out = await sessionCore.forRequest(request(), response());
    expect(out).toEqual({
      catalog: serviceCatalog,
      owner: null,
      ownerRequest: null,
      accountId: '',
    });
    expect(fetchImpl).not.toHaveBeenCalled();
  });
});
