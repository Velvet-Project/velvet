import { afterEach, describe, expect, it, vi } from 'vitest';

describe('Tags browse route state', () => {
  afterEach(() => {
    vi.restoreAllMocks();
    vi.resetModules();
  });

  it('maps route search params into the shared tag query contract', async () => {
    const tagQueryOptions = await import('../../../platform/query/tagQueryOptions');
    const tagBrowseInfiniteQueryOptions = vi
      .spyOn(tagQueryOptions, 'tagBrowseInfiniteQueryOptions')
      .mockReturnValue({
        queryKey: ['tags'],
        initialPageParam: 1,
        queryFn: vi.fn(),
      });

    const { createTagRouteQueryOptions, parseTagRouteSearch } =
      await import('../tagBrowseRouteState');

    const search = parseTagRouteSearch({
      q: '  latex  ',
      sort: 'performer_count',
      dir: 'sideways',
      letter: 'l',
    });

    expect(search).toEqual({
      query: 'latex',
      sort: 'performer_count',
      dir: 'ASC',
      letter: 'L',
    });

    createTagRouteQueryOptions(search);

    expect(tagBrowseInfiniteQueryOptions).toHaveBeenCalledWith({
      perPage: 100,
      sortBy: 'performer_count',
      direction: 'ASC',
      tagFilter: {
        name: { value: 'latex', modifier: 'INCLUDES' },
      },
    });
  });

  it('keeps letter browse intent distinct from query search intent', async () => {
    const { buildTagBrowseFilter, createTagRouteSearchParams, parseTagRouteSearch } =
      await import('../tagBrowseRouteState');

    const letterSearch = parseTagRouteSearch({ letter: '#', q: '' });
    expect(buildTagBrowseFilter(letterSearch)).toEqual({
      name: { value: '^[^A-Za-z]', modifier: 'MATCHES_REGEX' },
    });

    const querySearch = parseTagRouteSearch({ letter: '#', q: 'latex' });
    expect(buildTagBrowseFilter(querySearch)).toEqual({
      name: { value: 'latex', modifier: 'INCLUDES' },
    });

    const next = createTagRouteSearchParams(new URLSearchParams('q=latex&letter=A'), {
      q: '',
      letter: 'B',
    });

    expect(next.get('q')).toBeNull();
    expect(next.get('letter')).toBe('B');
  });
});
