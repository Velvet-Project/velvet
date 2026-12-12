import { describe, expect, it } from 'vitest';

import { homepageContinueWatching } from '../homeFeed';
import type { Scene } from '../../../utils/recommendations';
import { DEFAULT_EXCLUDED_ENTITIES } from '../../../platform/settings/entityExclusions';

const scene = (id: string, extra: Partial<Scene> = {}) => ({ id, title: id, ...extra }) as Scene;
const progress = (sceneId: string, updatedAt: number) => ({
  sceneId,
  positionSeconds: 120,
  durationSeconds: 1200,
  completed: false,
  updatedAt,
});

describe('homepageContinueWatching', () => {
  it('resumes a film with the current classification and the original progress', () => {
    const result = homepageContinueWatching({
      pool: [scene('film', { contentType: 'film' })],
      latestHistory: [scene('film')],
      progress: [progress('film', 5)],
      contentCategory: 'all',
      vrFilter: 'all',
    });
    expect(result[0]).toMatchObject({
      contentType: 'film',
      _playbackProgress: { positionSeconds: 120 },
    });
  });
  it('drops blocked scenes, studios, performers and tags from Continue summaries', () => {
    const pool = [
      scene('kept'),
      scene('blocked-scene'),
      scene('blocked-studio', { studio: { id: 'studio-x', name: 'Studio X' } } as Partial<Scene>),
      scene('blocked-performer', {
        performers: [{ id: 'performer-x', name: 'Performer X' }],
      } as Partial<Scene>),
      scene('blocked-tag', { tags: [{ id: 'tag-x', name: 'Tag X' }] } as Partial<Scene>),
    ];
    const result = homepageContinueWatching({
      progress: pool.map((item, index) => progress(item.id, 100 - index)),
      pool,
      latestHistory: [],
      contentCategory: 'all',
      vrFilter: 'all',
      excludedEntities: {
        ...DEFAULT_EXCLUDED_ENTITIES,
        scenes: [{ id: 'blocked-scene', name: 'blocked' }],
        studios: [{ id: 'studio-x', name: 'Studio X' }],
        performers: [{ id: 'performer-x', name: 'Performer X' }],
        tags: [{ id: 'tag-x', name: 'Tag X' }],
      },
    });
    expect(result.map((item) => item.id)).toEqual(['kept']);
  });
});
