import { createElement } from 'react';
import { QueryClientProvider } from '@tanstack/react-query';
import { act, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { queryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import { useSessionHistory } from '../../../hooks/useSessionHistory';
import { calculateRecommendationScore, type Scene } from '../../../utils/recommendations';
import { observeOfflineAccount } from '../../user-data/accountState';
import { viewingHistoryCollection } from '../../user-data/localUserDataCollections';
import { useHistorySceneSummaries } from '../../user-data/useHistorySceneSummaries';
import { clearViewingHistory } from '../../user-data/viewingHistory';
import {
  reportPlaybackStarted,
  reportPlaybackStopped,
  savePlaybackProgress,
} from '../playbackProgressReporting';

const watchedScene: Scene = {
  id: 'scene-watched',
  title: 'Watched Scene',
  performers: [{ id: 'performer-1', name: 'Performer One' }],
  tags: [{ id: 'tag-1', name: 'Tag One' }],
  studio: { id: 'studio-1', name: 'Studio One' },
};

const similarScene: Scene = {
  id: 'scene-similar',
  title: 'Similar Scene',
  performers: [{ id: 'performer-1', name: 'Performer One' }],
  tags: [{ id: 'tag-1', name: 'Tag One' }],
  studio: { id: 'studio-1', name: 'Studio One' },
};

const cacheCanonicalScene = (scene: Scene) => {
  queryClient.setQueryData(queryKeys.canonicalScene(scene.id), {
    id: scene.id,
    title: scene.title,
    artworkUrl: '/artwork.jpg',
  });
  queryClient.setQueryData(
    queryKeys.canonicalSceneRelationships(scene.id, 'performer'),
    scene.performers
  );
  queryClient.setQueryData(queryKeys.canonicalSceneRelationships(scene.id, 'tag'), scene.tags);
  queryClient.setQueryData(queryKeys.canonicalSceneRelationships(scene.id, 'studio'), [
    scene.studio,
  ]);
};

describe('playback feeds viewing history to recommendations', () => {
  beforeEach(() => {
    global.fetch = vi.fn(async () => new Response('{}', { status: 200 }));
    localStorage.clear();
    observeOfflineAccount(null);
    localStorage.setItem('sessionMode', 'local');
  });

  afterEach(() => {
    clearViewingHistory();
    queryClient.clear();
    localStorage.clear();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('shows a scene to recommendations after playback progress is saved', async () => {
    cacheCanonicalScene(watchedScene);
    const { result } = renderHook(() => useSessionHistory());
    expect(result.current.history).toEqual([]);

    await act(async () => {
      await savePlaybackProgress(watchedScene.id, 40, 100);
    });

    expect(result.current.history).toEqual([
      expect.objectContaining({
        id: watchedScene.id,
        title: 'Watched Scene',
        watchDuration: 40,
        totalDuration: 100,
        tags: watchedScene.tags,
        performers: watchedScene.performers,
        studio: watchedScene.studio,
      }),
    ]);
    // A watched scene is not recommended again, and its metadata drives similar picks.
    expect(calculateRecommendationScore(watchedScene, result.current.history)).toBe(0);
    expect(calculateRecommendationScore(similarScene, result.current.history)).toBeGreaterThan(0);
  });

  it('fetches history summaries once for a new scene and never for routine progress', async () => {
    const batches: string[][] = [];
    vi.stubGlobal('fetch', async (request: Request) => {
      const url = new URL(request.url);
      if (url.pathname !== '/api/v1/scenes/summaries') return Response.json({});
      const ids = url.searchParams.get('ids')?.split(',') ?? [];
      batches.push(ids);
      return Response.json({
        items: ids.map((id) => ({ requestedId: id, scene: { id, title: id } })),
      });
    });
    await reportPlaybackStarted('scene-first', 0, 100);
    const { result } = renderHook(() => useHistorySceneSummaries(useSessionHistory().history), {
      wrapper: ({ children }) =>
        createElement(QueryClientProvider, { client: queryClient }, children),
    });
    await waitFor(() => expect(result.current.summaries?.has('scene-first')).toBe(true));

    await act(() => reportPlaybackStarted('scene-new', 0, 100));
    await waitFor(() => expect(result.current.summaries?.has('scene-new')).toBe(true));
    expect(batches).toEqual([['scene-first'], ['scene-first', 'scene-new']]);

    batches.length = 0;
    for (const position of [15, 30, 45]) {
      await act(() => savePlaybackProgress('scene-new', position, 100));
    }
    expect(batches).toEqual([]);
  });

  it('records playback start once per scene and keeps the 50-item cap', async () => {
    for (let index = 0; index < 52; index += 1) {
      await reportPlaybackStarted(`scene-${index}`, 0, 100);
    }
    await reportPlaybackStarted('scene-51', 5, 100);

    const { result } = renderHook(() => useSessionHistory());
    expect(result.current.history).toHaveLength(50);
    expect(result.current.history.map((item) => item.id)).not.toContain('scene-0');
    expect(result.current.history.at(-1)).toMatchObject({ id: 'scene-51', rewatched: true });
  });

  it('saves no length while only that of the stream is known', async () => {
    const context = { lengthUnknown: true };
    await reportPlaybackStarted(watchedScene.id, 0, 12, context);
    await savePlaybackProgress(watchedScene.id, 5, 12, context);
    await reportPlaybackStopped(watchedScene.id, 6, 12, context);
    const { result } = renderHook(() => useSessionHistory());
    expect(result.current.history).toMatchObject([{ id: watchedScene.id, watchDuration: 6 }]);
    expect(result.current.history[0].totalDuration).toBeUndefined();
    await savePlaybackProgress(watchedScene.id, 7, 3600);
    expect(viewingHistoryCollection.toArray[0].duration).toBe(3600);
  });

  it('does not write viewing history from playback in ghost mode', async () => {
    localStorage.setItem('sessionMode', 'ghost');

    await reportPlaybackStarted(watchedScene.id, 0, 100);
    await savePlaybackProgress(watchedScene.id, 40, 100);

    expect(viewingHistoryCollection.toArray).toEqual([]);
  });
});
