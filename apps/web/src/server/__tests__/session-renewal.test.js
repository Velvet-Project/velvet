// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';
import { fetchWithSessionRenewal } from '../session-renewal.js';

const res401 = () => new Response('{}', { status: 401 });
const ok = () => new Response('{"ok":true}', { status: 200 });
const session = (refresh = 'r1') => ({ tokens: { access_token: 'a1', refresh_token: refresh } });
const response = () => ({ setHeader: vi.fn() });

describe('fetchWithSessionRenewal', () => {
  it('refreshes once and replays with the new token', async () => {
    const request = { session: session() };
    const send = vi.fn().mockResolvedValueOnce(res401()).mockResolvedValueOnce(ok());
    const refreshSessionAccessToken = vi.fn(async (req) => {
      req.session.tokens.access_token = 'a2';
      return 'a2';
    });
    const out = await fetchWithSessionRenewal({
      request,
      response: response(),
      send,
      refreshSessionAccessToken,
    });
    expect(out.kind).toBe('response');
    expect(out.upstream.status).toBe(200);
    expect(out.expired).toBe(false);
    expect(send).toHaveBeenCalledTimes(2);
  });

  it('reports renewal unavailable when the refresh fails retryably', async () => {
    const out = await fetchWithSessionRenewal({
      request: { session: session() },
      response: response(),
      send: async () => res401(),
      refreshSessionAccessToken: async () => {
        throw Object.assign(new Error('down'), { error: 'temporarily_unavailable' });
      },
      logger: { warn: vi.fn() },
    });
    expect(out).toEqual({ kind: 'renewal_unavailable' });
  });

  it('expires the session after a rejected refresh grant', async () => {
    const res = response();
    const expireSession = vi.fn(async () => {});
    const out = await fetchWithSessionRenewal({
      request: { session: session() },
      response: res,
      send: async () => res401(),
      refreshSessionAccessToken: async () => {
        throw Object.assign(new Error('no'), { error: 'invalid_grant' });
      },
      expireSession,
      logger: { warn: vi.fn() },
    });
    expect(out.kind).toBe('response');
    expect(out.expired).toBe(true);
    expect(res.setHeader).toHaveBeenCalledWith('X-Velvet-Session-Expired', 'true');
    expect(expireSession).toHaveBeenCalledOnce();
  });

  it('never replays when canReplay is false', async () => {
    const send = vi.fn(async () => res401());
    await fetchWithSessionRenewal({
      request: { session: session() },
      response: response(),
      send,
      refreshSessionAccessToken: vi.fn(),
      canReplay: false,
    });
    expect(send).toHaveBeenCalledOnce();
  });
});
