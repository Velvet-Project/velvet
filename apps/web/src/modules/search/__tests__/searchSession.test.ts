import { describe, expect, it } from 'vitest';
import {
  createSearchUiState,
  createSearchSuggestionSession,
  getSearchSessionNavigationIntent,
  getSearchSelectionIntent,
  reduceSearchUiState,
} from '../searchSession';
import type { SearchSuggestionsResponse } from '../searchClient';

const suggestions: SearchSuggestionsResponse = {
  scenes: [
    {
      id: 'scene-1',
      title: 'Aurora',
      screenshot: '/scene.jpg',
      studio_name: 'Night Studio',
    },
  ],
  performers: [
    { id: 'performer-1', name: 'Alex', image_path: '/alex.jpg' },
    { id: 'performer-2', name: 'Blake' },
  ],
  studios: [{ id: 'studio-1', name: 'Night Studio' }],
  tags: [{ id: 'tag-1', name: 'VR' }],
  top: { kind: 'performer', id: 'performer-1', name: 'Alex', image_path: '/alex.jpg' },
};

describe('searchSession', () => {
  it('builds one keyboard navigation model for top result, suggestions, and search-all intent', () => {
    const session = createSearchSuggestionSession({
      query: 'space opera',
      suggestions,
      includeScenes: true,
      includeTopResult: true,
      includeSearchAll: true,
    });

    expect(session.topResult).toMatchObject({
      type: 'performer',
      id: 'performer-1',
      name: 'Alex',
    });
    expect(session.items.map(({ type, id, index }) => ({ type, id, index }))).toEqual([
      { type: 'topResult', id: 'top-performer-1', index: 0 },
      { type: 'scene', id: 'scene-scene-1', index: 1 },
      { type: 'performer', id: 'performer-performer-2', index: 2 },
      { type: 'studio', id: 'studio-studio-1', index: 3 },
      { type: 'tag', id: 'tag-tag-1', index: 4 },
      { type: 'searchAll', id: 'search-all', index: 5 },
    ]);
    expect(session.hasResults).toBe(true);
    expect(session.sectionIndexes).toEqual({
      sceneBaseIndex: 1,
      performerBaseIndex: 2,
      studioBaseIndex: 3,
    });

    expect(getSearchSessionNavigationIntent(session.items[0])).toMatchObject({
      to: '/performer/$id',
      params: { id: 'performer-1' },
    });
    expect(getSearchSessionNavigationIntent(session.items[1])).toMatchObject({
      to: '/scene/$id',
      params: { id: 'scene-1' },
    });
    expect(getSearchSessionNavigationIntent(session.items[4])).toMatchObject({
      to: '/scenes',
      search: { tags: 'tag-1' },
    });
    expect(getSearchSessionNavigationIntent(session.items[5])).toMatchObject({
      to: '/search',
      search: { q: 'space opera' },
    });
  });

  it('shows the best match of any kind on top, listed once', () => {
    const session = createSearchSuggestionSession({
      query: 'aurora',
      suggestions: { ...suggestions, top: { kind: 'scene', id: 'scene-1', name: 'Aurora' } },
    });

    expect(session.topResult).toMatchObject({ type: 'scene', id: 'scene-1', name: 'Aurora' });
    expect(session.sections?.scenes).toEqual([]);
    expect(session.sections?.performers.map((performer) => performer.id)).toEqual([
      'performer-1',
      'performer-2',
    ]);
    expect(session.items.map(({ type, id }) => `${type}:${id}`)).toEqual([
      'topResult:top-scene-1',
      'performer:performer-performer-1',
      'performer:performer-performer-2',
      'studio:studio-studio-1',
      'tag:tag-tag-1',
      'searchAll:search-all',
    ]);
    expect(getSearchSessionNavigationIntent(session.items[0])).toMatchObject({
      to: '/scene/$id',
      params: { id: 'scene-1' },
    });
  });

  it('preserves film routes for keyboard selections of both ranked and ordinary results', () => {
    const session = createSearchSuggestionSession({
      query: 'aurora',
      suggestions: {
        ...suggestions,
        top: { kind: 'scene', contentType: 'film', id: 'film-1', name: 'Aurora' },
        scenes: [{ id: 'film-2', contentType: 'film', title: 'Aurora II' }, ...suggestions.scenes],
      },
    });
    expect(getSearchSessionNavigationIntent(session.items[0])).toMatchObject({
      to: '/film/$id',
      params: { id: 'film-1' },
    });
    expect(getSearchSessionNavigationIntent(session.items[1])).toMatchObject({
      to: '/film/$id',
      params: { id: 'film-2' },
    });
    expect(getSearchSessionNavigationIntent(session.items[2])).toMatchObject({
      to: '/scene/$id',
      params: { id: 'scene-1' },
    });
  });

  it('has no top result without a ranked hit', () => {
    const session = createSearchSuggestionSession({
      query: 'aurora',
      suggestions: { ...suggestions, top: undefined },
    });
    expect(session.topResult).toBeNull();
    expect(session.items[0]).toMatchObject({ type: 'scene', index: 0 });
  });

  it('keeps compact autocomplete on the same keyboard and navigation rules without scenes', () => {
    const session = createSearchSuggestionSession({
      query: 'space opera',
      suggestions,
      includeScenes: false,
      includeTopResult: false,
      includeSearchAll: true,
    });

    expect(session.items.map(({ type, index }) => ({ type, index }))).toEqual([
      { type: 'performer', index: 0 },
      { type: 'performer', index: 1 },
      { type: 'studio', index: 2 },
      { type: 'tag', index: 3 },
      { type: 'searchAll', index: 4 },
    ]);
    expect(getSearchSessionNavigationIntent(session.items[2])).toMatchObject({
      to: '/studio/$id',
      params: { id: 'studio-1' },
    });
  });

  it('owns keyboard selection intents for all search surfaces', () => {
    expect(getSearchSelectionIntent({ key: 'ArrowDown', selectedIndex: -1, itemCount: 3 })).toEqual(
      {
        type: 'select',
        selectedIndex: 0,
      }
    );
    expect(getSearchSelectionIntent({ key: 'ArrowUp', selectedIndex: 0, itemCount: 3 })).toEqual({
      type: 'select',
      selectedIndex: -1,
    });
    expect(getSearchSelectionIntent({ key: 'Enter', selectedIndex: 1, itemCount: 3 })).toEqual({
      type: 'choose',
      selectedIndex: 1,
    });
    expect(getSearchSelectionIntent({ key: 'Enter', selectedIndex: -1, itemCount: 3 })).toEqual({
      type: 'search-all',
    });
    expect(getSearchSelectionIntent({ key: 'Escape', selectedIndex: 1, itemCount: 3 })).toEqual({
      type: 'close',
    });
    expect(getSearchSelectionIntent({ key: 'Tab', selectedIndex: 1, itemCount: 3 })).toEqual({
      type: 'none',
    });
  });

  it('owns overlay open/close/query state transitions for search adapters', () => {
    let state = createSearchUiState();
    expect(state).toEqual({ query: '', isOpen: false, selectedIndex: -1 });

    state = reduceSearchUiState(state, { type: 'open' });
    expect(state.isOpen).toBe(true);

    state = reduceSearchUiState(state, { type: 'set-query', query: 'aurora' });
    expect(state).toMatchObject({ query: 'aurora', selectedIndex: -1 });

    state = reduceSearchUiState(state, { type: 'set-selected-index', selectedIndex: 2 });
    expect(state.selectedIndex).toBe(2);

    state = reduceSearchUiState(state, { type: 'close' });
    expect(state).toEqual({ query: '', isOpen: false, selectedIndex: -1 });
  });
});
