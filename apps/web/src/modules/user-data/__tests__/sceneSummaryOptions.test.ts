import { QueryClient } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import { currentAccountKey } from '../../../platform/query/accountQueries';
import { observeOfflineAccount } from '../accountState';
import { sceneSummaryOptions } from '../useHistorySceneSummaries';

const read = vi.hoisted(() => vi.fn());
vi.mock('../../../platform/velvet/canonicalScenesSdk', () => ({ listSceneSummaries: read }));
const ids = Array.from({ length: 251 }, (_, i) => String(i));
const client = new QueryClient();
afterEach(() => {
  client.clear();
  read.mockReset();
  observeOfflineAccount(null);
});

it('bounds requests, keeps order and skips unavailable entries', async () => {
  let active = 0,
    peak = 0;
  read.mockImplementation(async (batch: string[]) => {
    peak = Math.max(peak, ++active);
    await Promise.resolve();
    active--;
    return { items: batch.filter((id) => id !== '51').map((requestedId) => ({ requestedId })) };
  });
  const items = await client.fetchQuery(sceneSummaryOptions(currentAccountKey(), ids));
  expect(peak).toBe(2);
  expect(read.mock.calls.map(([batch]) => batch.length)).toEqual([50, 50, 50, 50, 50, 1]);
  expect(items.map((item) => item.requestedId)).toEqual(ids.filter((id) => id !== '51'));
});

it.each(['cancel', 'switch', 'failure'])('dispatches no more batches after %s', async (reason) => {
  const options = sceneSummaryOptions(currentAccountKey(), ids);
  read.mockImplementation(async () => {
    await Promise.resolve();
    if (reason === 'switch') observeOfflineAccount('another');
    if (reason === 'cancel') await client.cancelQueries({ queryKey: options.queryKey });
    if (reason === 'failure') throw new Error('offline');
    return { items: [] };
  });
  await expect(client.fetchQuery(options)).rejects.toBeDefined();
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(read).toHaveBeenCalledTimes(2);
  expect(client.getQueryData(options.queryKey)).toBeUndefined();
});
