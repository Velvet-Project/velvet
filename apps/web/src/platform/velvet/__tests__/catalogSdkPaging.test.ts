import { beforeEach, describe, expect, it, vi } from 'vitest';
import {
  listVelvetLibraries,
  listCanonicalScenes,
  type CanonicalSceneListOptions,
} from '../canonicalScenesSdk';

const sdk = vi.hoisted(() => ({ listLibraries: vi.fn(), listCanonicalScenes: vi.fn() }));
vi.mock('../generated', () => sdk);

describe('catalog SDK queries', () => {
  beforeEach(() => vi.resetAllMocks());
  it('follows library cursors without losing the signal or server order', async () => {
    const signal = new AbortController().signal;
    sdk.listLibraries
      .mockResolvedValueOnce({ data: { items: [{ id: 'b' }], nextCursor: 'opaque' } })
      .mockResolvedValueOnce({ data: { items: [{ id: 'a' }], nextCursor: null } });
    expect((await listVelvetLibraries(signal)).map((x) => x.id)).toEqual(['b', 'a']);
    expect(sdk.listLibraries.mock.calls.map(([r]) => r.query)).toEqual([
      { limit: 200 },
      { limit: 200, cursor: 'opaque' },
    ]);
    expect(sdk.listLibraries.mock.calls.every(([r]) => r.signal === signal)).toBe(true);
  });
  it('terminates on a cursor cycle', async () => {
    sdk.listLibraries.mockResolvedValue({ data: { items: [], nextCursor: 'same' } });
    await expect(listVelvetLibraries()).rejects.toThrow('cursor repeated');
    expect(sdk.listLibraries).toHaveBeenCalledTimes(2);
  });
  it('stops before sending the next page on abort', async () => {
    const controller = new AbortController();
    sdk.listLibraries.mockImplementationOnce(async () => {
      controller.abort();
      return { data: { items: [], nextCursor: 'next' } };
    });
    await expect(listVelvetLibraries(controller.signal)).rejects.toMatchObject({
      name: 'AbortError',
    });
    expect(sdk.listLibraries).toHaveBeenCalledTimes(1);
  });
  it('passes generated browse options alongside the cursor', async () => {
    sdk.listCanonicalScenes.mockResolvedValue({ data: { items: [] } });
    const options = {
      anyStudioId: ['one', 'two'],
      review: 'linking',
      sort: 'release_date',
    } satisfies CanonicalSceneListOptions;
    await listCanonicalScenes('library', 'next', 'term', undefined, options);
    expect(sdk.listCanonicalScenes.mock.calls[0][0].query).toEqual({
      ...options,
      q: 'term',
      cursor: 'next',
      limit: 100,
    });
  });
});
