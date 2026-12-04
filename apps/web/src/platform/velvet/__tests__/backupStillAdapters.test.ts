import { describe, expect, it } from 'vitest';

import { toCanonicalScene } from '../../../components/sceneCardScene';
import { toRecommendationScene } from '../../../modules/homepage/homeFeed';
import { toCanonicalSceneView, toSceneView } from '../catalogViewModels';
import type { CanonicalScene, CanonicalSceneListItem } from '../canonicalScenesSdk';

const backupUrl = '/api/v1/libraries/library-1/generated-assets/sprite-1/backup-still?v=abc123';

const listItem = {
  id: 'scene-1',
  libraryId: 'library-1',
  title: 'Scene',
  description: '',
  releaseDate: '2024-03-01',
  projections: ['equirectangular_360'],
  performers: [],
  studios: [],
  tags: [],
  durationMs: 60_000,
  width: 1920,
  height: 1080,
  isVr: true,
  cardRendition: { id: 'rendition-1', qualityClass: '2K', projection: 'equirectangular_360' },
  interactive: false,
  organized: false,
  createdAt: '2026-11-18T00:00:00Z',
  updatedAt: '2026-11-18T00:00:00Z',
  artworkState: 'missing',
  artworkUrl: '',
  artworkWaiting: { backupUrl },
  previewState: 'missing',
  previewUrl: '',
  scrubberState: 'missing',
  scrubberUrl: '',
} as unknown as CanonicalSceneListItem;

// Every adapter carries the backup
// still to the card, and none puts it where a cover belongs (artworkUrl, a
// favorite's or continue watching's screenshot).
describe('backup still adapters', () => {
  it('Home keeps the backup still beside an empty screenshot', () => {
    const scene = toRecommendationScene(listItem);
    expect(scene.artworkWaiting).toEqual({ backupUrl });
    expect(scene.paths?.screenshot).toBe('');
  });

  it('the Home adapter passes the backup still and scene metadata to the shared card', () => {
    const card = toCanonicalScene(toRecommendationScene(listItem));
    expect(card).toMatchObject({
      artworkWaiting: { backupUrl },
      artworkUrl: '',
      isVr: true,
      projections: ['equirectangular_360'],
      cardRendition: { id: 'rendition-1', qualityClass: '2K', projection: 'equirectangular_360' },
      releaseDate: '2024-03-01',
      width: 1920,
      height: 1080,
    });
  });

  it('the library scene views carry the backup still', () => {
    const view = toSceneView(listItem);
    expect(view.artworkWaiting).toEqual({ backupUrl });
    expect(view.artworkUrl).toBe('');
  });

  it('a single scene view carries the backup still', () => {
    const scene = {
      ...listItem,
      library: { id: 'library-1', name: 'Main' },
      editions: [],
      externalAliases: [],
      urls: [],
      customFields: {},
      metadataOverrides: [],
    } as unknown as CanonicalScene;
    const view = toCanonicalSceneView(scene, [], [], []);
    expect(view.artworkWaiting).toEqual({ backupUrl });
    expect(view.artworkUrl).toBe('');
  });
});
