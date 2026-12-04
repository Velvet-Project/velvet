// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import { createFakeOwnerCore } from './headset-owner-core.fixture.js';
import { createOwnerUserData, historySceneDetails } from './headset-user-data.js';

const sceneId = '22222222-2222-4222-8222-222222222222';
const owner = { 'Velvet-Device-Protocol': 'heresphere' };
const client = (request) => createOwnerUserData({ request, coreHeaders: owner, libraryId: 'lib' });
const sent = (request) =>
  request.mock.calls.map(([, path, options]) => `${options?.method || 'GET'} ${path}`);

describe('createOwnerUserData', () => {
  it('writes favorites, resume points and history with each category’s clear generation', async () => {
    const core = createFakeOwnerCore({ favorites: [sceneId] });
    core.state.generations.history = 4;
    const userData = client(core.request);

    expect(await userData.setFavorite(sceneId, false)).toBe('saved');
    expect(await userData.putResume(sceneId, 30_000, 60_000)).toBe('saved');
    expect(await userData.recordHistory(sceneId, { plays: 1, watchedSeconds: 0 })).toBe('saved');

    // The generations are read once for the client.
    expect(sent(core.request)).toEqual([
      'GET /api/v1/user-data',
      `DELETE /api/v1/libraries/lib/scenes/${sceneId}/favorite?clearGeneration=0`,
      `PUT /api/v1/libraries/lib/scenes/${sceneId}/resume?clearGeneration=0`,
      `PUT /api/v1/history/${sceneId}?clearGeneration=4`,
    ]);
    expect(core.state.favorites.has(sceneId)).toBe(false);
    expect(core.state.resume.get(sceneId)).toEqual({ positionMs: 30_000, durationMs: 60_000 });
    expect(core.state.history).toEqual([{ sceneId, plays: 1, watchedSeconds: 0 }]);
    expect(core.request.mock.calls.every(([headers]) => headers === owner)).toBe(true);
  });

  it('retries a favorite once with the generation a clear reports, as the edit came after it', async () => {
    const core = createFakeOwnerCore();
    let cleared = false;
    const request = vi.fn(async (headers, path, options) => {
      const answer = await core.request(headers, path, options);
      if (path === '/api/v1/user-data' && !cleared) {
        cleared = true;
        core.clear('scene_favorites');
      }
      return answer;
    });
    expect(await client(request).setFavorite(sceneId, true)).toBe('saved');
    expect(sent(request)).toEqual([
      'GET /api/v1/user-data',
      `PUT /api/v1/libraries/lib/scenes/${sceneId}/favorite?clearGeneration=0`,
      `PUT /api/v1/libraries/lib/scenes/${sceneId}/favorite?clearGeneration=1`,
    ]);
    expect(core.state.favorites.has(sceneId)).toBe(true);
  });

  it('drops a favorite that clears refuse twice', async () => {
    const core = createFakeOwnerCore();
    const request = vi.fn(async (headers, path, options) => {
      if (options?.method === 'PUT') core.clear('scene_favorites');
      return core.request(headers, path, options);
    });
    expect(await client(request).setFavorite(sceneId, true)).toBe('dropped');
    expect(core.state.favorites.size).toBe(0);
    expect(sent(request).filter((line) => line.startsWith('PUT'))).toHaveLength(2);
  });

  it('drops a resume or history write refused by a clear, with no retry', async () => {
    const core = createFakeOwnerCore();
    const request = vi.fn(async (headers, path, options) => {
      const answer = await core.request(headers, path, options);
      // A clear lands right after the generations are read.
      if (path === '/api/v1/user-data') {
        core.clear('resume');
        core.clear('history');
      }
      return answer;
    });
    const writer = client(request);
    expect(await writer.putResume(sceneId, 30_000, 60_000)).toBe('dropped');
    expect(await writer.recordHistory(sceneId, { plays: 0, watchedSeconds: 5 })).toBe('dropped');
    expect(core.state.resume.size).toBe(0);
    expect(core.state.history).toHaveLength(0);
    expect(sent(request).filter((line) => line.startsWith('PUT'))).toHaveLength(2);
    expect(sent(request).filter((line) => line === 'GET /api/v1/user-data')).toHaveLength(1);
  });

  it('reads the generation again after a 428 and retries once', async () => {
    const core = createFakeOwnerCore();
    let stripped = false;
    const request = vi.fn(async (headers, path, options) => {
      if (options?.method === 'PUT' && !stripped) {
        stripped = true;
        return core.request(headers, path.split('?')[0], options);
      }
      return core.request(headers, path, options);
    });
    expect(await client(request).recordHistory(sceneId, { plays: 0, watchedSeconds: 5 })).toBe(
      'saved'
    );
    expect(sent(request).filter((line) => line === 'GET /api/v1/user-data')).toHaveLength(2);
    expect(core.state.history).toHaveLength(1);
  });

  it('reports user data that is unavailable or failing, and never runs without the owner', async () => {
    const core = createFakeOwnerCore();
    core.state.refuseWrites = 503;
    expect(await client(core.request).setFavorite(sceneId, true)).toBe('unavailable');
    core.state.refuseWrites = 500;
    expect(await client(core.request).setFavorite(sceneId, true)).toBe('failed');
    const down = vi.fn(async () => ({
      status: 503,
      headers: new Headers(),
      json: { error: { code: 'user_data_unavailable' } },
    }));
    expect(await client(down).putResume(sceneId, 1, 2)).toBe('unavailable');
    expect(down).toHaveBeenCalledTimes(1);
    const none = vi.fn(async () => null);
    expect(await client(none).setFavorite(sceneId, true)).toBe('unavailable');
  });

  it('logs one warning, without credentials, when a request rejects', async () => {
    const logger = { warn: vi.fn() };
    const unreachable = vi.fn(async () => {
      throw new Error('fetch failed');
    });
    const userData = createOwnerUserData({
      request: unreachable,
      coreHeaders: owner,
      libraryId: 'lib',
      logger,
    });
    await expect(userData.setFavorite(sceneId, true)).resolves.toBe('unavailable');
    expect(logger.warn).toHaveBeenCalledTimes(1);
    expect(logger.warn).toHaveBeenCalledWith('Headset owner request failed:', 'fetch failed');
  });

  it('reports unavailable, and never rejects, when Core cannot be reached', async () => {
    const core = createFakeOwnerCore();
    const unreachable = vi.fn(async () => {
      throw new Error('fetch failed');
    });
    const userData = client(unreachable);
    await expect(userData.setFavorite(sceneId, true)).resolves.toBe('unavailable');
    await expect(userData.putResume(sceneId, 1, 2)).resolves.toBe('unavailable');
    await expect(userData.recordHistory(sceneId, { plays: 1 })).resolves.toBe('unavailable');

    // The generation read works, the write itself fails.
    const writeFails = vi.fn(async (headers, path, options) => {
      if (options?.method) throw new Error('fetch failed');
      return core.request(headers, path, options);
    });
    await expect(client(writeFails).putResume(sceneId, 1, 2)).resolves.toBe('unavailable');
    expect(core.state.resume.size).toBe(0);

    // The write fails on the retry after a 428.
    let calls = 0;
    const retryFails = vi.fn(async (headers, path, options) => {
      if (options?.method) {
        calls += 1;
        if (calls === 1) return core.request(headers, path.split('?')[0], options);
        throw new Error('fetch failed');
      }
      return core.request(headers, path, options);
    });
    await expect(client(retryFails).setFavorite(sceneId, true)).resolves.toBe('unavailable');
  });

  it('sets and clears the owner’s rating with the ratings clear generation', async () => {
    const core = createFakeOwnerCore();
    core.state.generations.ratings = 3;
    const userData = client(core.request);
    expect(await userData.setRating(sceneId, 4.5)).toBe('saved');
    expect(core.state.ratings.get(sceneId)).toBe(4.5);
    expect(await userData.setRating(sceneId, null)).toBe('saved');
    expect(core.state.ratings.has(sceneId)).toBe(false);
    expect(sent(core.request)).toEqual([
      'GET /api/v1/user-data',
      `PUT /api/v1/libraries/lib/scenes/${sceneId}/rating?clearGeneration=3`,
      `DELETE /api/v1/libraries/lib/scenes/${sceneId}/rating?clearGeneration=3`,
    ]);
    expect(core.request.mock.calls[1][2]).toEqual({ method: 'PUT', body: { rating: 4.5 } });
  });

  it('reports ratings unavailable when user data has no ratings', async () => {
    const core = createFakeOwnerCore({ ratingsServed: false });
    expect(await client(core.request).setRating(sceneId, 4)).toBe('unavailable');
    expect(core.writes()).toEqual([]);
  });
});

describe('historySceneDetails', () => {
  const ref = (n) => ({ id: `p${n}`, name: `Name ${n}` });
  it('maps a summary to history details within Core limits', () => {
    const details = historySceneDetails({
      title: 'T'.repeat(400),
      artworkState: 'ready',
      artworkUrl: '/api/v1/libraries/lib/generated-assets/art/content',
      performers: Array.from({ length: 25 }, (_, n) => ref(n)),
      studios: [
        { id: 's1', name: 'Studio' },
        { id: 's2', name: 'Other' },
      ],
      tags: [{ id: '-bad', name: 'x' }, ...Array.from({ length: 35 }, (_, n) => ref(n))],
    });
    expect(details.title).toHaveLength(300);
    expect(details.thumbnailUrl).toBe('/api/v1/libraries/lib/generated-assets/art/content');
    expect(details.studio).toEqual({ id: 's1', name: 'Studio' });
    expect(details.performers).toHaveLength(20);
    expect(details.tags).toHaveLength(30);
    expect(details.tags.every((tag) => tag.id !== '-bad')).toBe(true);
  });
  it('keeps a 64-character id and drops a 65-character one', () => {
    const details = historySceneDetails({
      performers: [
        { id: 'a'.repeat(64), name: 'Keep' },
        { id: 'a'.repeat(65), name: 'Drop' },
      ],
    });
    expect(details.performers).toEqual([{ id: 'a'.repeat(64), name: 'Keep' }]);
  });
  it('leaves out artwork that is not ready, empty lists and bad names', () => {
    expect(
      historySceneDetails({
        title: '',
        artworkState: 'pending',
        artworkUrl: '/x',
        performers: [],
        studios: [{ id: 's1', name: '' }],
        tags: [{ id: 't1', name: 'N'.repeat(200) }],
      })
    ).toEqual({ tags: [{ id: 't1', name: 'N'.repeat(120) }] });
    expect(historySceneDetails(null)).toEqual({});
  });
});

describe('createOwnerUserData owner hub writes', () => {
  it('hides a scene from Continue Watching and follows a studio with its name', async () => {
    const core = createFakeOwnerCore();
    core.state.resume.set(sceneId, { positionMs: 1, durationMs: 2 });
    const userData = client(core.request);

    expect(await userData.hideContinue(sceneId)).toBe('saved');
    expect(await userData.setEntityFavorite('studios', 'studio-1', true, { name: 'Studio' })).toBe(
      'saved'
    );
    expect(await userData.setEntityFavorite('studios', 'studio-1', false)).toBe('saved');

    expect(sent(core.request)).toEqual([
      'GET /api/v1/user-data',
      `DELETE /api/v1/libraries/lib/continue/${sceneId}?clearGeneration=0`,
      'PUT /api/v1/favorites/studios/studio-1?clearGeneration=0',
      'DELETE /api/v1/favorites/studios/studio-1?clearGeneration=0',
    ]);
    expect(core.request.mock.calls[2][2].body).toEqual({ name: 'Studio' });
    // Hidden, with its resume point kept.
    expect(core.state.hidden.has(sceneId)).toBe(true);
    expect(core.state.resume.has(sceneId)).toBe(true);
    expect(core.state.entityFavorites.studios.size).toBe(0);
  });

  it('fails a follow without a name, as Core does', async () => {
    const core = createFakeOwnerCore();
    expect(await client(core.request).setEntityFavorite('tags', 't1', true)).toBe('failed');
  });

  it('clears history without a generation', async () => {
    const core = createFakeOwnerCore();
    core.state.history.push({ sceneId });
    expect(await client(core.request).clearHistory('acct')).toBe('saved');
    expect(sent(core.request)).toEqual(['DELETE /api/v1/history?expectedAccount=acct']);
    expect(core.state.history).toEqual([]);
  });

  it('clears history without expectedAccount when the account is unknown', async () => {
    const core = createFakeOwnerCore();
    expect(await client(core.request).clearHistory('')).toBe('saved');
    expect(sent(core.request)).toEqual(['DELETE /api/v1/history']);
  });

  it('reports a refused clear as failed', async () => {
    const core = createFakeOwnerCore();
    core.state.refuseWrites = 500;
    expect(await client(core.request).clearHistory('acct')).toBe('failed');
  });
});
