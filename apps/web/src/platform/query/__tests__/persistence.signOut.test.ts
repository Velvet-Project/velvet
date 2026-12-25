import { afterEach, describe, expect, it, vi } from 'vitest';

const idb = vi.hoisted(() => ({
  createStore: vi.fn(() => 'store'),
  del: vi.fn(async () => undefined),
  get: vi.fn(async () => undefined),
  set: vi.fn(async () => undefined),
}));
vi.mock('idb-keyval', () => idb);

import { finishOfflineAccountRetirement } from '../../../modules/user-data/accountState';
import '../persistence';

describe('the saved queries at sign-out', () => {
  afterEach(() => {
    vi.useRealTimers();
    vi.unstubAllGlobals();
    vi.clearAllMocks();
  });

  it('deletes the saved queries and the grant that covers them', async () => {
    vi.stubGlobal('indexedDB', {});
    await finishOfflineAccountRetirement();
    expect(idb.del).toHaveBeenCalledWith('velvet:tanstack-query-cache', 'store');
    expect(idb.del).toHaveBeenCalledWith('velvet:tanstack-query-cache-policy', 'store');
  });

  it.each([
    ['never answers', () => new Promise<undefined>(() => undefined)],
    ['fails', () => Promise.reject(new Error('storage'))],
  ])('does not hold the sign-out when storage %s', async (_, reply) => {
    vi.useFakeTimers();
    vi.stubGlobal('indexedDB', {});
    idb.del.mockImplementation(reply);
    const done = vi.fn();
    void finishOfflineAccountRetirement().then(done);
    await vi.advanceTimersByTimeAsync(1_000);
    expect(done).toHaveBeenCalledTimes(1);
  });
});
