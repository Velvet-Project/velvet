import { renderHook, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import { useRecommendationExposure } from '../useRecommendationExposure';
import { observeOfflineAccount, retireOfflineAccount } from '../../user-data/accountState';
import { accountSubject } from '../../../platform/query/accountSubject';
import { exposureStorageKey } from '../../user-data/recommendationExposure';

vi.mock('../../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: null }),
}));

afterEach(() => {
  sessionStorage.clear();
  retireOfflineAccount();
  vi.unstubAllGlobals();
});

it('uses the verified tab bucket without a network request and stops on account mismatch', async () => {
  const fetch = vi.fn();
  vi.stubGlobal('fetch', fetch);
  observeOfflineAccount(null);
  const seen = { 'library:scene': Date.now() };
  sessionStorage.setItem(exposureStorageKey(), JSON.stringify(seen));
  const hook = renderHook((revision) => useRecommendationExposure(true, revision), {
    initialProps: 'first',
  });
  await waitFor(() => expect(hook.result.current.seen).toEqual(seen));
  observeOfflineAccount(accountSubject({ id: 'other', name: 'Other', email: '' }));
  hook.rerender('second');
  expect(hook.result.current.seen).toEqual({});
  expect(fetch).not.toHaveBeenCalled();
});
