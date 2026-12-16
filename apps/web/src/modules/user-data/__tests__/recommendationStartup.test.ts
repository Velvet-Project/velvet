import { afterEach, expect, it, vi } from 'vitest';
import { queryClient } from '../../../platform/query/client';
import {
  captureAccount,
  observeOfflineAccount,
  retireOfflineAccount,
  AccountChangedError,
} from '../accountState';
import { readRecommendationFeedback } from '../recommendationFeedback';

const pin = 'a'.repeat(64);
afterEach(() => {
  retireOfflineAccount();
  queryClient.clear();
  vi.unstubAllGlobals();
});

function start(answer: string | null, session = 'viewer', onRead = () => {}) {
  observeOfflineAccount('oidc\0\0viewer', pin);
  const calls: string[] = [];
  vi.stubGlobal('fetch', async (input: Request | string) => {
    const path = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
    calls.push(path);
    if (path === '/auth/user')
      return Response.json({ authenticated: true, user: { id: session, accountPin: pin } });
    if (path === '/api/v1/system/info')
      return Response.json({ userData: { available: true, enabled: true } });
    onRead();
    return Response.json({ items: [] }, { headers: answer ? { 'Velvet-Account': answer } : {} });
  });
  return { calls, result: readRecommendationFeedback(captureAccount()) };
}

it('starts pinned feedback before the single live session check', async () => {
  const { calls, result } = start(pin);
  expect(await result).toEqual([]);
  expect(calls.filter((path) => path !== '/api/v1/system/info')).toEqual([
    '/api/v1/account/recommendation-feedback',
    '/auth/user',
  ]);
});
it.each([null, 'b'.repeat(64)])(
  'rejects missing or mismatched response ownership (%s)',
  async (answer) => {
    await expect(start(answer).result).rejects.toBeInstanceOf(AccountChangedError);
  }
);
it('rejects a silent cookie switch before publishing', async () => {
  await expect(start(pin, 'other').result).rejects.toBeInstanceOf(AccountChangedError);
});
it('rejects retirement during the read', async () => {
  await expect(start(pin, 'viewer', () => retireOfflineAccount()).result).rejects.toBeInstanceOf(
    AccountChangedError
  );
});

it('verifies staggered concurrent reads once, after both answers arrive', async () => {
  const second = Promise.withResolvers<void>();
  const { calls, result } = start(pin);
  const { readRecommendationHome } = await import('../userDataHome');
  const picks = readRecommendationHome(
    captureAccount(),
    async () => {
      await second.promise;
      return { data: 42, response: new Response(null, { headers: { 'Velvet-Account': pin } }) };
    },
    () => 0
  );
  await vi.waitFor(() => expect(calls).toContain('/api/v1/account/recommendation-feedback'));
  expect(calls).not.toContain('/auth/user');
  second.resolve();
  expect(await Promise.all([result, picks])).toEqual([[], 42]);
  expect(calls.filter((path) => path === '/auth/user')).toHaveLength(1);
});

it.each(['scene', 'entity'])(
  'rejects a different account on a %s favorites response',
  async (kind) => {
    const { listAccountFavorites } = await import('../../../platform/velvet/accountStateSdk');
    const { listEntityFavorites } = await import('../../../platform/velvet/accountCollectionsSdk');
    const { accountBoundRequest } = await import('../clearGenerations');
    observeOfflineAccount('oidc\0\0viewer', pin);
    const bound = accountBoundRequest(captureAccount());
    vi.stubGlobal('fetch', async (input: Request | string) => {
      const path = new URL(typeof input === 'string' ? input : input.url, location.origin).pathname;
      if (path === '/api/v1/system/info')
        return Response.json({ userData: { available: true, enabled: true } });
      return Response.json({ items: [] }, { headers: { 'Velvet-Account': 'b'.repeat(64) } });
    });
    await expect(
      kind === 'scene'
        ? listAccountFavorites(undefined, bound)
        : listEntityFavorites('performer', bound)
    ).rejects.toBeInstanceOf(AccountChangedError);
  }
);
