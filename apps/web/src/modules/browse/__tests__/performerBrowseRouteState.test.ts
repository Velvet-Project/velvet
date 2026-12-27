import { afterEach, describe, expect, it, vi } from 'vitest';

describe('Performers browse route state', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.resetModules();
  });

  it('maps route search params into the shared performer query contract', async () => {
    const performerQueryOptions = await import('../../../platform/query/performerQueryOptions');
    const performerBrowseInfiniteQueryOptions = vi
      .spyOn(performerQueryOptions, 'performerBrowseInfiniteQueryOptions')
      .mockReturnValue({
        queryKey: ['performers'],
        initialPageParam: 1,
        queryFn: vi.fn(),
      });

    const { createPerformerRouteQueryOptions, parsePerformerRouteSearch } =
      await import('../performerBrowseRouteState');

    const search = parsePerformerRouteSearch({
      q: '  alex  ',
      sort: 'scene_count',
      dir: 'sideways',
      letter: 'A',
      gender: 'FEMALE,NON_BINARY',
      country: ['United States', 'United Kingdom'],
      ethnicity: 'Latina',
      eye_color: 'Blue',
      hair_color: 'Black,Brown',
      active: 'true',
      favorites: 'true',
    });

    expect(search).toEqual({
      query: 'alex',
      sort: 'scene_count',
      dir: 'DESC',
      letter: 'A',
      gender: ['FEMALE', 'NON_BINARY'],
      country: ['United States', 'United Kingdom'],
      ethnicity: ['Latina'],
      eyeColor: ['Blue'],
      hairColor: ['Black', 'Brown'],
      activeOnly: true,
      favoritesOnly: true,
    });

    createPerformerRouteQueryOptions(search, 'lib-1');

    expect(performerBrowseInfiniteQueryOptions).toHaveBeenCalledWith({
      libraryId: 'lib-1',
      perPage: 25,
      sortBy: 'scene_count',
      direction: 'DESC',
      performerFilter: {
        name: { value: 'alex', modifier: 'INCLUDES' },
        country: { value: 'United States|United Kingdom', modifier: 'MATCHES_REGEX' },
        ethnicity: { value: 'Latina', modifier: 'EQUALS' },
        eye_color: { value: 'Blue', modifier: 'EQUALS' },
        hair_color: { value: 'Black|Brown', modifier: 'MATCHES_REGEX' },
        death_year: { value: 0, modifier: 'IS_NULL' },
      },
    });
  });

  it('keeps letter browse intent distinct from query search intent', async () => {
    const {
      buildPerformerBrowseFilter,
      createPerformerRouteSearchParams,
      parsePerformerRouteSearch,
    } = await import('../performerBrowseRouteState');

    const letterSearch = parsePerformerRouteSearch({ letter: '#', q: '' });
    expect(buildPerformerBrowseFilter(letterSearch)).toEqual({
      name: { value: '^[0-9]', modifier: 'MATCHES_REGEX' },
    });

    const querySearch = parsePerformerRouteSearch({ letter: '#', q: 'alex' });
    expect(buildPerformerBrowseFilter(querySearch)).toEqual({
      name: { value: 'alex', modifier: 'INCLUDES' },
    });

    const next = createPerformerRouteSearchParams(new URLSearchParams('q=alex&letter=A'), {
      q: '',
      letter: 'B',
    });

    expect(next.get('q')).toBeNull();
    expect(next.get('letter')).toBe('B');
  });
});
