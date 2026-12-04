// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import {
  fetchSearchResults,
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
      expect.objectContaining({ query: 'scene', kinds: ['scene', 'performer', 'studio', 'tag'] }),
      undefined
    );
  });

  it('maps the card fields of current servers onto suggestions', async () => {
    catalog.searchVelvetCatalog.mockResolvedValueOnce({
      items: [
        {
          id: '1',
          kind: 'scene',
          title: 'Scene One',
          artworkUrl: '/cover',
          previewUrl: '/preview',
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
    });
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

  it('walks canonical cursors for numbered compatibility pages', async () => {
    catalog.searchVelvetCatalog
      .mockResolvedValueOnce({ items: [], counts: { performer: 1 }, nextCursor: 'next' })
      .mockResolvedValueOnce({
        items: [{ id: 'p1', kind: 'performer', title: 'Performer' }],
        counts: { performer: 1 },
        nextCursor: null,
      });

    await expect(
      fetchSearchResults(
        {
          query: 'performer',
          types: ['performers'],
          limit: 20,
          page: 2,
        },
        {}
      )
    ).resolves.toMatchObject({
      performers: [{ id: 'p1', name: 'Performer' }],
    });
    expect(catalog.searchVelvetCatalog).toHaveBeenLastCalledWith(
      'library-1',
      expect.objectContaining({ query: 'performer', kinds: ['performer'], cursor: 'next' }),
      undefined
    );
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
