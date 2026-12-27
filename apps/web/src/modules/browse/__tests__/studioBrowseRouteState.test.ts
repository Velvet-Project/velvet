import { afterEach, describe, expect, it, vi } from 'vitest';

describe('Studios browse route state', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.resetModules();
  });

  it('maps route search params into the shared studio query contract', async () => {
    const studioQueryOptions = await import('../../../platform/query/studioQueryOptions');
    const studioBrowseInfiniteQueryOptions = vi
      .spyOn(studioQueryOptions, 'studioBrowseInfiniteQueryOptions')
      .mockReturnValue({
        queryKey: ['studios'],
        initialPageParam: 1,
        queryFn: vi.fn(),
      });

    const { createStudioRouteQueryOptions, parseStudioRouteSearch } =
      await import('../studioBrowseRouteState');

    const search = parseStudioRouteSearch({
      q: '  vivid  ',
      sort: 'scene_count',
      dir: 'sideways',
      letter: 'v',
      parent: 'subsidiary',
      favorites: 'true',
    });

    expect(search).toEqual({
      query: 'vivid',
      sort: 'scene_count',
      dir: 'ASC',
      letter: 'V',
      parentMode: 'subsidiary',
      favoritesOnly: true,
    });

    createStudioRouteQueryOptions(search);

    expect(studioBrowseInfiniteQueryOptions).toHaveBeenCalledWith({
      perPage: 25,
      sortBy: 'scene_count',
      direction: 'ASC',
      studioFilter: {
        name: { value: 'vivid', modifier: 'INCLUDES' },
        parents: { value: [], modifier: 'NOT_NULL' },
      },
    });
  });

  it('keeps letter browse intent distinct from query search intent', async () => {
    const { buildStudioBrowseFilter, createStudioRouteSearchParams, parseStudioRouteSearch } =
      await import('../studioBrowseRouteState');

    const letterSearch = parseStudioRouteSearch({ letter: '#', q: '' });
    expect(buildStudioBrowseFilter(letterSearch)).toEqual({
      name: { value: '^[0-9]', modifier: 'MATCHES_REGEX' },
    });

    const querySearch = parseStudioRouteSearch({ letter: '#', q: 'vivid' });
    expect(buildStudioBrowseFilter(querySearch)).toEqual({
      name: { value: 'vivid', modifier: 'INCLUDES' },
    });

    const next = createStudioRouteSearchParams(new URLSearchParams('q=vivid&letter=A'), {
      q: '',
      letter: 'B',
    });

    expect(next.get('q')).toBeNull();
    expect(next.get('letter')).toBe('B');
  });
});
