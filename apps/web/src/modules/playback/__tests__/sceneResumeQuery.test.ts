import { QueryClient, QueryObserver } from '@tanstack/react-query';
import { beforeEach, afterEach, expect, it, vi } from 'vitest';
import {
  captureAccount,
  observeOfflineAccount,
  retireOfflineAccount,
} from '../../user-data/accountState';
import { primeSceneResume } from '../primeSceneResume';
import { sceneResumeQuery } from '../scenePlayback';

const getSceneResume = vi.hoisted(() => vi.fn());
vi.mock('../../../platform/query/sessionAuthQueryOptions', () => ({
  isSessionAuthenticated: async () => true,
}));
vi.mock('../../../platform/velvet/accountStateSdk', () => ({
  getSceneResume,
  listAccountContinue: vi.fn(),
}));

let client: QueryClient;
beforeEach(() => {
  vi.useFakeTimers();
  client = new QueryClient();
  observeOfflineAccount('first');
  getSceneResume.mockReset().mockResolvedValue({ positionMs: 23000 });
});
afterEach(() => {
  retireOfflineAccount();
  client.clear();
  vi.useRealTimers();
});

it('hands off the click read once and removes it when the player leaves', async () => {
  const account = captureAccount();
  primeSceneResume(client, account, 'library', 'scene');
  primeSceneResume(client, account, 'library', 'scene');
  await vi.advanceTimersByTimeAsync(100);
  const options = sceneResumeQuery(account, 'library', 'scene');
  const player = new QueryObserver(client, options);
  const stop = player.subscribe(() => {});
  expect(player.getCurrentResult().data).toMatchObject({ seconds: 23 });
  expect(getSceneResume).toHaveBeenCalledOnce();
  expect(client.getQueryCache().find(options)?.getObserversCount()).toBe(1);
  stop();
  await vi.advanceTimersByTimeAsync(1);
  expect(client.getQueryState(options.queryKey)).toBeUndefined();
});

it.each(['timeout', 'account change'])('cancels an abandoned click on %s', async (reason) => {
  getSceneResume.mockReturnValue(new Promise(() => {}));
  const account = captureAccount();
  primeSceneResume(client, account, 'library', 'scene');
  await vi.advanceTimersByTimeAsync(0);
  const signal = getSceneResume.mock.calls[0][2];
  expect(signal.aborted).toBe(false);
  if (reason === 'timeout') await vi.advanceTimersByTimeAsync(3000);
  else observeOfflineAccount('second');
  expect(signal.aborted).toBe(true);
  await vi.advanceTimersByTimeAsync(1);
  expect(client.getQueryCache().getAll()).toHaveLength(0);
  if (reason === 'account change') {
    primeSceneResume(client, account, 'library', 'scene');
    expect(getSceneResume).toHaveBeenCalledOnce();
  }
});

it('lets a mounted player keep a slow request across the click timeout', async () => {
  getSceneResume.mockReturnValue(new Promise(() => {}));
  const account = captureAccount();
  primeSceneResume(client, account, 'library', 'scene');
  const player = new QueryObserver(client, sceneResumeQuery(account, 'library', 'scene'));
  const stop = player.subscribe(() => {});
  await vi.advanceTimersByTimeAsync(3500);
  await vi.advanceTimersByTimeAsync(0);
  const signal = getSceneResume.mock.calls[0][2];
  expect(signal.aborted).toBe(false);
  expect(getSceneResume).toHaveBeenCalledOnce();
  stop();
  expect(signal.aborted).toBe(true);
});
