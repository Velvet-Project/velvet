import { describe, expect, it } from 'vitest';

import {
  getSearchBrowseNavigationIntent,
  getSearchNavigationIntent,
  getSearchResultLabel,
  normalizeSearchResult,
} from '../searchContracts';

describe('searchContracts', () => {
  it('normalizes scene, performer, studio, tag, and search-all results into one result contract', () => {
    expect(normalizeSearchResult({ kind: 'scene', id: '1', title: 'Scene One' })).toMatchObject({
      kind: 'scene',
      id: '1',
      label: 'Scene One',
    });
    expect(
      normalizeSearchResult({ kind: 'performer', id: '2', name: 'Performer One' })
    ).toMatchObject({
      kind: 'performer',
      id: '2',
      label: 'Performer One',
    });
    expect(normalizeSearchResult({ kind: 'studio', id: '3', name: 'Studio One' })).toMatchObject({
      kind: 'studio',
      id: '3',
      label: 'Studio One',
    });
    expect(normalizeSearchResult({ kind: 'tag', id: '4', name: 'Tag One' })).toMatchObject({
      kind: 'tag',
      id: '4',
      label: 'Tag One',
    });
    expect(normalizeSearchResult({ kind: 'search-all', id: 'all', query: 'space' })).toMatchObject({
      kind: 'search-all',
      id: 'all',
      label: 'Search all for space',
    });
  });

  it('resolves one navigation intent for each result type', () => {
    expect(
      getSearchNavigationIntent(normalizeSearchResult({ kind: 'scene', id: '1', title: 'S' }))
    ).toEqual({
      type: 'route',
      to: '/scene/$id',
      params: { id: '1' },
    });
    expect(
      getSearchNavigationIntent(normalizeSearchResult({ kind: 'performer', id: '2', name: 'P' }))
    ).toEqual({ type: 'route', to: '/performer/$id', params: { id: '2' } });
    expect(
      getSearchNavigationIntent(normalizeSearchResult({ kind: 'studio', id: '3', name: 'S' }))
    ).toEqual({
      type: 'route',
      to: '/studio/$id',
      params: { id: '3' },
    });
    expect(
      getSearchNavigationIntent(normalizeSearchResult({ kind: 'tag', id: '4', name: 'T' }))
    ).toEqual({
      type: 'route',
      to: '/scenes',
      search: { tags: '4' },
    });
    expect(
      getSearchNavigationIntent(
        normalizeSearchResult({ kind: 'search-all', id: 'all', query: 'space' })
      )
    ).toEqual({ type: 'route', to: '/search', search: { q: 'space' } });
  });

  it('keeps every surface on the same search navigation contract as desktop search', () => {
    const result = normalizeSearchResult({ kind: 'scene', id: '99', title: 'Big Scene' });

    expect(getSearchNavigationIntent(result)).toEqual({
      type: 'route',
      to: '/scene/$id',
      params: { id: '99' },
    });
  });

  it('keeps XR search result shapes compatible with Hub catalog rendering', () => {
    const result = normalizeSearchResult({
      kind: 'scene',
      id: 'xr-1',
      title: 'XR Scene',
      thumbnailUrl: '/media/scene/xr-1/screenshot',
    });

    expect(getSearchResultLabel(result)).toBe('XR Scene');
    expect(result.thumbnailUrl).toBe('/media/scene/xr-1/screenshot');
  });

  it('resolves browse-list destinations for search view-all actions', () => {
    expect(getSearchBrowseNavigationIntent('scenes', 'space opera')).toEqual({
      type: 'route',
      to: '/scenes',
      search: { q: 'space opera' },
    });
    expect(getSearchBrowseNavigationIntent('performers', 'space opera')).toEqual({
      type: 'route',
      to: '/performers',
      search: { q: 'space opera' },
    });
    expect(getSearchBrowseNavigationIntent('studios', 'space opera')).toEqual({
      type: 'route',
      to: '/studios',
      search: { q: 'space opera' },
    });
    expect(getSearchBrowseNavigationIntent('tags', 'space opera')).toEqual({
      type: 'route',
      to: '/categories',
      search: { q: 'space opera' },
    });
  });
});
