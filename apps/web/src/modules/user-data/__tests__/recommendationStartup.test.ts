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
