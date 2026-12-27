// @vitest-environment node
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { VelvetSdkError } from '../../../platform/velvet/velvetSdkError';
import { AccountChangedError, observeOfflineAccount } from '../../user-data/accountState';
import { readUnwatchedScenes } from '../unwatchedScenes';

const state = vi.hoisted(() => ({
  list: vi.fn(),
  status: vi.fn(),
  history: [] as { id: string }[],
  onCore: true,
  hydrate: vi.fn(async () => undefined),
  settled: Promise.resolve() as Promise<unknown>,
}));
vi.mock('../../../platform/velvet/canonicalScenesSdk', () => ({
  listCanonicalScenes: state.list,
}));
vi.mock('../../../platform/velvet/userDataCapability', () => ({
  readUserDataStatus: state.status,
}));
vi.mock('../../user-data/viewingHistory', () => ({
  readViewingHistory: () => state.history,
  hydrateViewingHistory: state.hydrate,
  viewingHistorySettled: () => state.settled,
  viewingHistoryStoredOnCore: () => state.onCore,
}));

const page = { items: [{ id: 'left' }], total: 1, nextCursor: null };
const refused = (code: string, status = 503) =>
  new VelvetSdkError('No.', code, { status, method: 'GET' });
const ids = (prefix: string, count: number) =>
  Array.from({ length: count }, (_, index) => `${prefix}-${index}`);

// The read remembers a refusal for a while, so every test starts later than the last one.
let now = 1_000_000;
const read = (options: object = {}, cursor: string | null = null) =>
  readUnwatchedScenes(
    'library',
    cursor,
    'words',
    new AbortController().signal,
    { sort: 'title', watched: 'hide', ...options },
    200
  );
const sent = () => state.list.mock.calls.map((call) => call[4]);

beforeEach(() => {
  vi.useFakeTimers({ now: (now += 100_000) });
  observeOfflineAccount('alice');
  state.list.mockReset().mockResolvedValue(page);
  state.status.mockReset().mockResolvedValue({ available: true, watchedFilterAvailable: true });
  state.hydrate.mockReset().mockResolvedValue(undefined);
  state.history = ids('seen', 100).map((id) => ({ id }));
  state.onCore = true;
  state.settled = Promise.resolve();
});
afterEach(() => void vi.useRealTimers());

describe('a scene list without watched scenes', () => {
  it('asks the server to leave them all out, and sends no history', async () => {
    expect(await read({ excludeSceneId: ['blocked'] }, 'next')).toBe(page);
    expect(sent()).toEqual([{ sort: 'title', watched: 'hide', excludeSceneId: ['blocked'] }]);
    expect(state.list.mock.calls[0].slice(0, 3)).toEqual(['library', 'next', 'words']);
  });

  it.each([
    ['an older plugin', { available: true, watchedFilterAvailable: false }],
    ['a server before the filter', { available: true }],
    ['no sync', { available: false, watchedFilterAvailable: true }],
    ['no status', null],
  ])('sends the newest history entries with %s', async (_name, status) => {
    state.status.mockResolvedValue(status);
    expect(await read()).toEqual(page);
    expect(sent()).toEqual([{ sort: 'title', excludeSceneId: ids('seen', 100).reverse() }]);
  });

  it('gives the room blocked scenes leave to the scenes watched last', async () => {
    state.status.mockResolvedValue(null);
    await read({ excludeSceneId: ids('blocked', 150) });
    const { excludeSceneId } = sent()[0];
    expect(excludeSceneId).toEqual([
      ...ids('blocked', 150),
      ...ids('seen', 100).slice(50).reverse(),
    ]);
    expect(state.history[0].id).toBe('seen-0');
  });

  it.each(['user_data_unavailable', 'user_data_upgrade_required'])(
    'falls back on %s, and does not ask again for a while',
    async (code) => {
      state.list.mockRejectedValueOnce(refused(code));
      expect(await read()).toEqual(page);
      expect(sent().map((options) => options.watched)).toEqual(['hide', undefined]);
      await read({}, 'second page');
      expect(sent().map((options) => options.watched)).toEqual(['hide', undefined, undefined]);
      vi.setSystemTime(Date.now() + 30_000);
      await read({}, 'third page');
      expect(sent().at(-1).watched).toBe('hide');
    }
  );

  it('passes every other failure on', async () => {
    state.list.mockRejectedValue(refused('internal_error', 500));
    await expect(read()).rejects.toMatchObject({ code: 'internal_error' });
    expect(state.list).toHaveBeenCalledOnce();
  });

  it('says so when neither the marks nor the history can be read', async () => {
    state.history = [];
    state.onCore = false;
    state.hydrate.mockReturnValue(new Promise(() => {}));
    state.list.mockRejectedValueOnce(refused('user_data_unavailable'));
    const result = read();
    await vi.advanceTimersByTimeAsync(1_500);
    expect(await result).toEqual({ ...page, watchedShown: true });
  });

  it('says nothing for someone who has not watched anything', async () => {
    state.history = [];
    state.list.mockRejectedValueOnce(refused('user_data_unavailable'));
    expect(await read()).toEqual(page);
  });

  it.each([
    ['an older plugin', { available: true }, true],
    ['an unknown status', null, true],
    ['no sync, where the empty history is all there is', { available: false }, false],
  ])('names a history it could not read: %s', async (_name, status, noted) => {
    state.history = [];
    state.onCore = false;
    state.status.mockResolvedValue(status);
    expect(await read()).toEqual(noted ? { ...page, watchedShown: true } : page);
  });

  it('waits for a view that is still being saved, but not for ever', async () => {
    let saved = () => {};
    state.settled = new Promise<void>((resolve) => (saved = resolve));
    const first = read();
    await vi.advanceTimersByTimeAsync(100);
    expect(state.list).not.toHaveBeenCalled();
    saved();
    await first;
    expect(state.list).toHaveBeenCalledOnce();

    state.settled = new Promise(() => {});
    const second = read();
    await vi.advanceTimersByTimeAsync(1_500);
    await second;
    expect(state.list).toHaveBeenCalledTimes(2);
  });

  it('drops an answer that arrives after another account signed in', async () => {
    state.list.mockImplementation(async () => {
      observeOfflineAccount('bob');
      return page;
    });
    await expect(read()).rejects.toMatchObject({ name: new AccountChangedError().name });
  });
});
