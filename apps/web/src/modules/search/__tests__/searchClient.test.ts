// @vitest-environment node
import { beforeEach, describe, expect, it, vi } from 'vitest';

import {
  fetchSearchSuggestions,
  fetchTrendingSearchTags,
  normalizeSearchSuggestions,
} from '../searchClient';

const catalog = vi.hoisted(() => ({
  searchVelvetCatalog: vi.fn(),
}));

vi.mock('../../../platform/velvet/catalogDiscoverySdk', () => catalog);
vi.mock('../../../platform/velvet/catalogViewModels', () => ({
  getDefaultVelvetLibraryId: vi.fn().mockResolvedValue('library-1'),
}));

describe('searchClient', () => {
  beforeEach(() => catalog.searchVelvetCatalog.mockReset());

  it('normalizes suggestion payloads from the shared Search Experience shape', () => {
    expect(
      normalizeSearchSuggestions({
        performers: [{ id: 'p1', name: 'Performer' }],
        studios: [{ id: 's1', name: 'Studio' }],
        tags: [{ id: 't1', name: 'Tag' }],
        results: [{ id: '1', title: 'Scene One' }],
      })
    ).toEqual({
      performers: [{ id: 'p1', name: 'Performer' }],
      studios: [{ id: 's1', name: 'Studio' }],
      tags: [{ id: 't1', name: 'Tag' }],
      scenes: [{ id: '1', title: 'Scene One' }],
    });
  });

  it('fetches suggestions through the canonical catalog SDK', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [
        { id: '1', kind: 'scene', title: 'Scene One' },
        { id: 'p1', kind: 'performer', title: 'Performer' },
      ],
      counts: { scene: 1, performer: 1 },
      nextCursor: null,
    });

    await expect(fetchSearchSuggestions('scene')).resolves.toMatchObject({
      scenes: [{ id: '1', title: 'Scene One' }],
    });
    expect(catalog.searchVelvetCatalog).toHaveBeenCalledWith(
      'library-1',
      {
        query: 'scene',
        kinds: ['scene', 'performer', 'studio', 'tag'],
        sort: 'relevance',
        perKindLimit: 6,
        limit: 24,
      },
      undefined
    );
  });

  it('sends the viewer scope so blocked content never shows', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({ items: [], counts: {}, nextCursor: null });
    const signal = new AbortController().signal;

    await fetchSearchSuggestions('noir', {
      signal,
      scope: { category: 'gay', excludePerformerId: ['p9'], excludeTagId: ['t9'] },
    });
    expect(catalog.searchVelvetCatalog).toHaveBeenCalledWith(
      'library-1',
      expect.objectContaining({
        query: 'noir',
        category: 'gay',
        excludePerformerId: ['p9'],
        excludeTagId: ['t9'],
      }),
      signal
    );
  });

  it('takes the top result from the first hit, whatever its kind', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [
        { id: 's1', kind: 'studio', title: 'Noir Studio', artworkUrl: '/logo' },
        { id: 'p1', kind: 'performer', title: 'Alex Noir' },
        { id: '1', kind: 'scene', title: 'A noir night' },
      ],
      counts: { scene: 1, performer: 1, studio: 1 },
      nextCursor: null,
    });

    const suggestions = await fetchSearchSuggestions('noir');
    expect(suggestions.top).toEqual({
      kind: 'studio',
      id: 's1',
      name: 'Noir Studio',
      image_path: '/logo',
      artworkResolved: true,
    });
  });

  it('asks nothing for queries under two characters', async () => {
    await expect(fetchSearchSuggestions(' a ')).resolves.toEqual({
      scenes: [],
      performers: [],
      studios: [],
      tags: [],
    });
    expect(catalog.searchVelvetCatalog).not.toHaveBeenCalled();
  });

  it('drops preview links outside the active library for both search surfaces', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [
        {
          id: '1',
          kind: 'scene',
          title: 'Scene One',
          previewUrl: '/api/v1/libraries/library-2/generated-assets/file/content',
        },
      ],
      counts: { scene: 1 },
      nextCursor: null,
    });
    const result = await fetchSearchSuggestions('one');
    expect(result.top).not.toHaveProperty('previewUrl');
    expect(result.scenes[0]).not.toHaveProperty('previewUrl');
  });

  it('maps the card fields of current servers onto suggestions', async () => {
    const previewUrl = '/api/v1/libraries/library-1/generated-assets/preview-1/content';
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [
        {
          id: '1',
          kind: 'scene',
          title: 'Scene One',
          artworkUrl: '/cover',
          previewUrl,
          studioName: 'Studio',
          releaseDate: '2024-05-06',
        },
        { id: 'p1', kind: 'performer', title: 'Performer', gender: 'FEMALE', sceneCount: 0 },
        { id: 's1', kind: 'studio', title: 'Studio', artworkUrl: '/logo' },
        { id: 't1', kind: 'tag', title: 'Tag' },
      ],
      counts: { scene: 1, performer: 1, studio: 1, tag: 1 },
      nextCursor: null,
    });

    await expect(fetchSearchSuggestions('one')).resolves.toEqual({
      scenes: [
        {
          id: '1',
          title: 'Scene One',
          screenshot: '/cover',
          previewUrl,
          studio_name: 'Studio',
          date: '2024-05-06',
          artworkResolved: true,
        },
      ],
      performers: [
        { id: 'p1', name: 'Performer', gender: 'FEMALE', sceneCount: 0, artworkResolved: true },
      ],
      studios: [{ id: 's1', name: 'Studio', image_path: '/logo', artworkResolved: true }],
      tags: [{ id: 't1', name: 'Tag', artworkResolved: true }],
      top: {
        kind: 'scene',
        id: '1',
        name: 'Scene One',
        image_path: '/cover',
        previewUrl,
        artworkResolved: true,
      },
    });
  });

  it('asks for no artwork one by one when a slow server left out all but the type', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [
        { id: '1', kind: 'scene', title: 'Scene One', contentType: 'film' },
        { id: 'p1', kind: 'performer', title: 'Performer' },
      ],
      counts: { scene: 1, performer: 1 },
      nextCursor: null,
    });

    const suggestions = await fetchSearchSuggestions('one');
    expect(suggestions.scenes[0]).toMatchObject({ contentType: 'film', artworkResolved: true });
    expect(suggestions.performers[0]).toMatchObject({ artworkResolved: true });
  });

  it('leaves artwork unresolved for hits from servers without cards', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [{ id: 'p1', kind: 'performer', title: 'Performer' }],
      counts: { performer: 1 },
      nextCursor: null,
    });

    const suggestions = await fetchSearchSuggestions('performer');
    expect(suggestions.performers).toEqual([{ id: 'p1', name: 'Performer' }]);
  });

  it('uses recently updated canonical tags for the quiet discovery prompt', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [{ id: 'tag-1', kind: 'tag', title: 'Recent tag' }],
      counts: { tag: 1 },
      nextCursor: null,
    });
    await expect(fetchTrendingSearchTags()).resolves.toEqual([{ id: 'tag-1', name: 'Recent tag' }]);
  });
});
