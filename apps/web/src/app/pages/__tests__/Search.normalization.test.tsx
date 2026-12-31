import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { useLocation, useRouter } from '@tanstack/react-router';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { queryKeys } from '../../../platform/query/keys';
import Search from '../Search';

const searchVelvetCatalog = vi.fn();
const getVelvetCatalogStatistics = vi.fn();
const listVelvetLibraries = vi.fn();
const viewer = vi.hoisted(() => ({ roles: ['user'] }));
const savedSearches = vi.hoisted(() => ({ available: false, searchPage: false }));
const saveSearch = vi.hoisted(() => vi.fn());
const settings = vi.hoisted(() => ({
  contentCategory: 'all' as string,
  vrFilter: 'all',
  excludedEntities: {
    scenes: [] as { id: string; name: string }[],
    performers: [] as { id: string; name: string }[],
    studios: [] as { id: string; name: string }[],
    tags: [] as { id: string; name: string }[],
  },
}));

vi.mock('../../../platform/velvet/catalogDiscoverySdk', () => ({
  searchVelvetCatalog: (...args: unknown[]) => searchVelvetCatalog(...args),
  getVelvetCatalogStatistics: (...args: unknown[]) => getVelvetCatalogStatistics(...args),
}));
vi.mock('../../../platform/velvet/canonicalScenesSdk', () => ({
  listVelvetLibraries: (...args: unknown[]) => listVelvetLibraries(...args),
}));
vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: viewer }),
}));
vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({
    ...settings,
    setContentCategory: vi.fn(),
    setVRFilter: vi.fn(),
    setWatchedSceneVisibility: vi.fn(),
  }),
}));
vi.mock('../../../modules/search/useLocalSavedViewImport', () => ({
  useLocalSavedViewImport: () => ({
    available: savedSearches.available,
    query: {
      data: savedSearches.available
        ? [
            {
              id: 'saved-1',
              name: 'Noir nights',
              page: 'scenes',
              query: 'noir',
              filters: {},
              createdAt: '2026-12-01T00:00:00Z',
              updatedAt: '2026-12-01T00:00:00Z',
            },
          ]
        : undefined,
    },
  }),
}));
vi.mock('../../../platform/query/savedSearchQueryOptions', () => ({
  useSavedSearchesAvailable: () => savedSearches.available,
  useSearchSavedSearchesAvailable: () => savedSearches.searchPage,
  useSaveSearch: () => ({
    mutate: saveSearch,
    reset: vi.fn(),
    isPending: false,
    isSuccess: false,
    isError: false,
    error: null,
  }),
}));

const hit = (kind: string, id: string, title: string, extra: Record<string, unknown> = {}) => ({
  kind,
  id,
  title,
  subtitle: '',
  createdAt: '2026-08-12T00:00:00Z',
  updatedAt: '2026-08-12T00:00:00Z',
  target: { type: 'detail', entityKind: kind, entityId: id },
  ...extra,
});

const page = (items: unknown[], nextCursor: string | null = null) => ({
  items,
  counts: { scene: items.length, performer: 0, studio: 0, tag: 0 },
  nextCursor,
});

let router: ReturnType<typeof useRouter> | null = null;
const LocationProbe = () => {
  router = useRouter();
  const location = useLocation();
  return <output data-testid="location">{location.searchStr}</output>;
};

const renderSearch = (
  initialEntry = '/search',
  queryClient = new QueryClient({ defaultOptions: { queries: { retry: false } } })
) => {
  return render(
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider initialEntries={[initialEntry]}>
        <Search />
        <LocationProbe />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
};

const lastRequest = () => searchVelvetCatalog.mock.calls.at(-1)?.[1] as Record<string, unknown>;
const searchValue = (value: string): unknown => {
  try {
    return JSON.parse(value);
  } catch {
    return value;
  }
};
const locationSearch = () =>
  Object.fromEntries(
    [...new URLSearchParams(screen.getByTestId('location').textContent ?? '')].map(
      ([key, value]) => [key, searchValue(value)]
    )
  );

type ObserverCallback = (entries: Array<{ isIntersecting: boolean }>) => void;
const observers: ObserverCallback[] = [];

describe('canonical catalog search', () => {
  beforeEach(() => {
    localStorage.clear();
    router = null;
    observers.length = 0;
    viewer.roles = ['user'];
    getVelvetCatalogStatistics.mockReset();
    savedSearches.available = false;
    savedSearches.searchPage = false;
    saveSearch.mockReset();
    settings.contentCategory = 'all';
    settings.excludedEntities = { scenes: [], performers: [], studios: [], tags: [] };
    searchVelvetCatalog.mockReset();
    listVelvetLibraries.mockResolvedValue([{ id: 'library-1', name: 'Library' }]);
    getVelvetCatalogStatistics.mockResolvedValue({});
    searchVelvetCatalog.mockResolvedValue(page([hit('scene', 'scene-1', 'Scene One')]));
    vi.stubGlobal(
      'IntersectionObserver',
      class {
        constructor(callback: ObserverCallback) {
          observers.push(callback);
        }
        observe() {}
        unobserve() {}
        disconnect() {}
      }
    );
  });

  afterEach(() => vi.unstubAllGlobals());

  it('renders generated-contract results and keeps physical kinds hidden from users', async () => {
    renderSearch('/search?q=Scene');

    await screen.findByText('Scene One', {}, { timeout: 5000 });
    expect(screen.queryByText('Searching catalog…')).not.toBeInTheDocument();
    expect(screen.getByRole('link', { name: /Scene One/ })).toHaveAttribute(
      'href',
      '/scene/scene-1'
    );
    expect(screen.getByRole('button', { name: /Scenes/ })).toBeTruthy();
    expect(screen.queryByRole('button', { name: /Files/ })).toBeNull();
    expect(searchVelvetCatalog).toHaveBeenCalledWith(
      'library-1',
      expect.objectContaining({ query: 'Scene', sort: 'relevance' }),
      expect.any(AbortSignal)
    );
    expect(lastRequest()).not.toHaveProperty('direction');
  });

  describe('library picker', () => {
    const two = [
      { id: 'library-1', name: 'Main Library' },
      { id: 'library-2', name: 'Archive' },
    ];
    const picker = () => screen.queryByRole('combobox', { name: 'Library' });
    const searched = async () => {
      await screen.findByText('Scene One');
      return searchVelvetCatalog.mock.calls.map(([library]) => library as string);
    };

    it('is absent with one library, also when the address names it', async () => {
      renderSearch('/search?q=Scene&library=library-1');
      expect(new Set(await searched())).toEqual(new Set(['library-1']));
      expect(picker()).toBeNull();
    });

    it('offers two libraries and follows the address and the choice', async () => {
      listVelvetLibraries.mockResolvedValue(two);
      renderSearch('/search?q=Scene&library=library-2');
      expect(new Set(await searched())).toEqual(new Set(['library-2']));
      expect(picker()).toHaveValue('library-2');
      fireEvent.change(picker()!, { target: { value: 'library-1' } });
      await waitFor(() => expect(locationSearch()).toMatchObject({ library: 'library-1' }));
      await waitFor(() => expect(searchVelvetCatalog.mock.calls.at(-1)?.[0]).toBe('library-1'));
      expect(picker()).toHaveValue('library-1');
    });

    it.each([
      ['one library', two.slice(0, 1)],
      ['two libraries', two],
    ])('searches an existing library when the address names a gone one (%s)', async (_n, list) => {
      listVelvetLibraries.mockResolvedValue(list);
      searchVelvetCatalog.mockImplementation(async (library: string) => {
        if (library === 'gone') throw new Error('not found');
        return page([hit('scene', 'scene-1', 'Scene One')]);
      });
      renderSearch('/search?q=Scene&library=gone');
      expect((await searched()).at(-1)).toBe('library-1');
      expect(screen.queryByRole('alert')).toBeNull();
      if (list.length > 1) expect(picker()).toHaveValue('library-1');
      else expect(picker()).toBeNull();
      // The next search writes the library it really used.
      fireEvent.click(screen.getByRole('button', { name: /Scenes/ }));
      await waitFor(() => expect(locationSearch()).toMatchObject({ library: 'library-1' }));
    });

    it.each([
      ['stale', 0],
      ['saved a moment ago', Date.now()],
    ])('keeps a library that is newer than the saved list (%s)', async (_age, updatedAt) => {
      const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
      client.setQueryData(queryKeys.libraries(), two.slice(0, 1), { updatedAt });
      listVelvetLibraries.mockResolvedValue(two);
      renderSearch('/search?q=Scene&library=library-2', client);
      expect(screen.queryByText('Scene One')).toBeNull();
      expect(new Set(await searched())).toEqual(new Set(['library-2']));
      expect(picker()).toHaveValue('library-2');
    });

    it('claims nothing about several libraries while the list loads', async () => {
      let resolve!: (value: unknown) => void;
      listVelvetLibraries.mockReturnValue(new Promise((done) => (resolve = done)));
      renderSearch('/search?q=Scene&library=library-1');
      expect(await screen.findByText('Loading library…')).toBeTruthy();
      expect(picker()).toBeNull();
      await act(async () => resolve(two.slice(0, 1)));
      await screen.findByText('Scene One');
      expect(picker()).toBeNull();
    });

    it('says the library could not be loaded', async () => {
      listVelvetLibraries.mockRejectedValue(new Error('offline'));
      renderSearch('/search?q=Scene');
      expect(await screen.findByRole('alert')).toHaveTextContent(
        'The library could not be loaded. Check your connection and try again.'
      );
      expect(picker()).toBeNull();
    });
  });

  it('waits for explicit browse intent on an empty search and withholds pending counts', async () => {
    let resolve!: (value: unknown) => void;
    searchVelvetCatalog.mockImplementationOnce(
      () =>
        new Promise((done) => {
          resolve = done;
        })
    );
    renderSearch();
    const all = await screen.findByRole('button', { name: 'All' });
    expect(searchVelvetCatalog).not.toHaveBeenCalled();
    expect(screen.queryByText('No catalog items match this view.')).toBeNull();
    fireEvent.click(all);
    await screen.findByText('Searching catalog…');
    const region = screen.getByRole('region', { name: 'Search results' });
    expect(region).toHaveAttribute('aria-busy', 'true');
    expect(all.textContent).toBe('All');
    expect(all).not.toHaveAccessibleDescription();
    await act(async () => resolve(page([hit('scene', 'scene-1', 'Scene One')])));
    expect(await screen.findByRole('link', { name: /Scene One/ })).toBeTruthy();
    expect(region).toHaveAttribute('aria-busy', 'false');
    expect(all).toHaveAccessibleDescription('1');
    expect(screen.getByRole('button', { name: 'Tags' })).toHaveAccessibleDescription('0');
  });

  it('keeps admin tools separate from result types and loads statistics only on request', async () => {
    viewer.roles = ['admin'];
    let finish!: (value: unknown) => void;
    getVelvetCatalogStatistics.mockReturnValue(
      new Promise((resolve) => {
        finish = resolve;
      })
    );
    const totals = {
      scenes: 17,
      editions: 18,
      renditions: 19,
      blobs: 20,
      availableLocations: 21,
    };
    renderSearch('/search?q=noir');
    const types = await screen.findByRole('navigation', { name: 'Result type' });
    expect(types).toContainElement(screen.getByRole('button', { name: 'Folders' }));
    expect(types).not.toContainElement(screen.getByRole('link', { name: 'Search films' }));
    expect(screen.queryByRole('button', { name: 'Catalog statistics' })).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
    const stats = await screen.findByRole('button', { name: 'Catalog statistics' });
    expect(stats).toHaveAttribute('aria-expanded', 'false');
    expect(getVelvetCatalogStatistics).not.toHaveBeenCalled();
    fireEvent.click(stats);
    await waitFor(() => expect(getVelvetCatalogStatistics).toHaveBeenCalledTimes(1));
    expect(screen.getByText('Loading…')).toHaveAttribute('role', 'status');
    await act(async () => finish(totals));
    expect(await screen.findByText(/17 scenes/)).toBeInTheDocument();
    expect(stats).toHaveAttribute('aria-expanded', 'true');
    fireEvent.click(stats);
    expect(screen.queryByText(/17 scenes/)).toBeNull();
    fireEvent.click(stats);
    expect(await screen.findByText(/17 scenes/)).toBeInTheDocument();
    expect(getVelvetCatalogStatistics).toHaveBeenCalledTimes(1);
  });

  it('shows browse results before independent counts arrive and keeps them on count failure', async () => {
    let reject!: (reason: Error) => void;
    searchVelvetCatalog.mockImplementation((_library, request) =>
      (request as { resultMode: string }).resultMode === 'counts'
        ? new Promise((_, fail) => {
            reject = fail;
          })
        : Promise.resolve({ ...page([hit('scene', 'scene-1', 'Scene One')]), counts: {} })
    );
    renderSearch('/search?tab=all');
    expect(await screen.findByRole('link', { name: /Scene One/ })).toBeTruthy();
    expect(searchVelvetCatalog.mock.calls.map(([, input]) => input.resultMode).sort()).toEqual([
      'counts',
      'items',
    ]);
    await act(async () => reject(new Error('Count unavailable')));
    expect(screen.getByRole('link', { name: /Scene One/ })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'All' }).textContent).not.toContain('0');
  });

  it('announces an empty page even if the separate count request fails', async () => {
    searchVelvetCatalog.mockImplementation((_library, request) =>
      request.resultMode === 'counts'
        ? Promise.reject(new Error('Count unavailable'))
        : Promise.resolve(page([]))
    );
    renderSearch('/search?tab=scene');
    const empty = await screen.findByText('No catalog items match this view.');
    expect(empty).toHaveAttribute('role', 'status');
    expect(screen.getByRole('button', { name: 'Scenes' })).not.toHaveAccessibleDescription();
    expect(screen.queryByRole('alert')).toBeNull();
  });

  it('lets a narrow screen browse one type without scrolling a tab strip', async () => {
    renderSearch();
    const selector = await screen.findByRole('combobox', { name: 'Result type' });
    expect(selector).toHaveValue('');
    fireEvent.change(selector, { target: { value: 'scene' } });
    await waitFor(() => expect(lastRequest()).toMatchObject({ kinds: ['scene'] }));
    expect(selector).toHaveValue('scene');
  });

  it('promises only the fields search matches', async () => {
    renderSearch();
    expect(
      await screen.findByPlaceholderText(
        'Search titles, performers, studios, tags, codes and file names'
      )
    ).toBeTruthy();
  });

  it('shows card artwork and details the search answers', async () => {
    searchVelvetCatalog.mockResolvedValue(
      page([
        hit('scene', 'scene-1', 'Scene One', {
          artworkUrl: '/cover.jpg',
          studioName: 'Night Studio',
          contentType: 'film',
          releaseDate: '2024-05-06',
        }),
        hit('performer', 'performer-1', 'Alex', {
          gender: 'FEMALE',
          sceneCount: 3,
          matchedAlias: 'Lexi',
        }),
      ])
    );
    renderSearch('/search?q=night');

    const scene = await screen.findByRole('link', { name: /Scene One/ });
    expect(scene.querySelector('img')).toHaveAttribute('src', '/cover.jpg');
    expect(scene).toHaveTextContent('Night Studio');
    expect(scene).toHaveTextContent('Film');
    expect(screen.getByRole('link', { name: 'Search films' }).getAttribute('href')).toContain(
      'q=night'
    );
    const performer = screen.getByRole('link', { name: /Alex/ });
    expect(performer).toHaveAttribute('href', '/performer/performer-1');
    expect(performer).toHaveTextContent('AKA Lexi');
    expect(performer).toHaveTextContent('3 scenes');
  });

  it('sends the category and blocked content the browse lists send', async () => {
    settings.contentCategory = 'trans';
    settings.excludedEntities = {
      scenes: [{ id: 'scene-x', name: 'X' }],
      performers: [{ id: 'performer-x', name: 'X' }],
      studios: [{ id: 'studio-x', name: 'X' }],
      tags: [{ id: 'tag-x', name: 'X' }],
    };
    renderSearch('/search?q=noir');

    await screen.findByRole('link', { name: /Scene One/ });
    expect(lastRequest()).toMatchObject({
      category: 'trans',
      excludeSceneId: ['scene-x'],
      excludePerformerId: ['performer-x'],
      excludeStudioId: ['studio-x'],
      excludeTagId: ['tag-x'],
    });
  });

  it('searches as the person types and keeps the query in the URL', async () => {
    renderSearch('/search?q=Scene&tab=performer');

    const input = await screen.findByRole('searchbox', { name: 'Search catalog' });
    expect(input).toHaveValue('Scene');
    await waitFor(() =>
      expect(lastRequest()).toMatchObject({ query: 'Scene', kinds: ['performer'] })
    );

    fireEvent.change(input, { target: { value: 'noir' } });
    // Nothing is sent while the person is still typing.
    expect(lastRequest()).toMatchObject({ query: 'Scene' });
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'noir', tab: 'performer' }));
    await waitFor(() =>
      expect(lastRequest()).toMatchObject({ query: 'noir', kinds: ['performer'] })
    );

    // A tab adds a history entry, so back returns to the typed search.
    fireEvent.click(screen.getByRole('button', { name: /^Studios/ }));
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'noir', tab: 'studio' }));
    act(() => router!.history.back());
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'noir', tab: 'performer' }));
    expect(input).toHaveValue('noir');
  });

  it('fills the box from the URL when history changes the query', async () => {
    renderSearch('/search?q=first');
    const input = await screen.findByRole('searchbox', { name: 'Search catalog' });

    fireEvent.change(input, { target: { value: 'second' } });
    fireEvent.submit(input.closest('form')!);
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'second' }));

    act(() => router!.history.back());
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'first' }));
    await waitFor(() => expect(input).toHaveValue('first'));
    // The restored text is not sent back as a new search.
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(locationSearch()).toMatchObject({ q: 'first' });
  });

  it('does not send the typed text again when back changes the query and the tab', async () => {
    renderSearch('/search?q=noir&tab=performer');
    const input = await screen.findByRole('searchbox', { name: 'Search catalog' });
    fireEvent.click(screen.getByRole('button', { name: /^Studios/ }));
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'noir', tab: 'studio' }));
    fireEvent.change(input, { target: { value: 'noirx' } });
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'noirx', tab: 'studio' }));

    const requests = searchVelvetCatalog.mock.calls.length;
    act(() => router!.history.back());
    await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'noir', tab: 'performer' }));
    await waitFor(() => expect(input).toHaveValue('noir'));
    await new Promise((resolve) => setTimeout(resolve, 400));
    expect(locationSearch()).toMatchObject({ q: 'noir', tab: 'performer' });
    expect(
      searchVelvetCatalog.mock.calls
        .slice(requests)
        .some(([, request]) => request.query === 'noirx')
    ).toBe(false);
  });

  describe('with a single letter in the box', () => {
    const type = (value: string) =>
      fireEvent.change(screen.getByRole('searchbox', { name: 'Search catalog' }), {
        target: { value },
      });
    const enter = () =>
      fireEvent.submit(screen.getByRole('searchbox', { name: 'Search catalog' }).closest('form')!);
    const settle = () => act(() => new Promise((resolve) => setTimeout(resolve, 400)));
    // What was asked for: the text ('' lists a whole type), and whether only its counts.
    const requests = () =>
      searchVelvetCatalog.mock.calls.map(
        ([, request]) => `${request.query ?? ''}${request.resultMode === 'counts' ? '#' : ''}`
      );
    const results = () => screen.queryByRole('region', { name: 'Search results' });

    it('waits for a second letter', async () => {
      renderSearch();
      await screen.findByRole('searchbox', { name: 'Search catalog' });
      type('n');
      await settle();
      expect(requests()).toEqual([]);
      expect(locationSearch()).not.toHaveProperty('q');
      expect(screen.getByText(/^Enter a search or choose/)).toBeInTheDocument();

      type('no');
      expect(await screen.findByRole('link', { name: /Scene One/ })).toBeInTheDocument();
      expect(requests()).toEqual(['no']);
    });

    it('sends it on Enter, before and after the pause', async () => {
      renderSearch();
      await screen.findByRole('searchbox', { name: 'Search catalog' });
      type('n');
      enter();
      await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'n' }));
      await settle();
      expect(locationSearch()).toMatchObject({ q: 'n' });
      expect(await screen.findByRole('link', { name: /Scene One/ })).toBeInTheDocument();

      type('x');
      await settle();
      expect(results()).toBeNull();
      enter();
      expect(await screen.findByRole('link', { name: /Scene One/ })).toBeInTheDocument();
      expect(requests()).toEqual(['n', 'x']);
    });

    it('sends a character that is a word', async () => {
      renderSearch();
      await screen.findByRole('searchbox', { name: 'Search catalog' });
      type('海');
      await waitFor(() => expect(requests()).toEqual(['海']));
    });

    it('opens an address with one letter, and goes back to it', async () => {
      renderSearch('/search?q=n');
      expect(await screen.findByRole('link', { name: /Scene One/ })).toBeInTheDocument();
      type('noir');
      enter();
      await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'noir' }));
      act(() => router!.history.back());
      await waitFor(() =>
        expect(screen.getByRole('searchbox', { name: 'Search catalog' })).toHaveValue('n')
      );
      await settle();
      expect(locationSearch()).toMatchObject({ q: 'n' });
      expect(results()).toBeInTheDocument();
    });

    it('is an empty box after deleting back to it', async () => {
      renderSearch('/search?q=noir');
      expect(await screen.findByRole('link', { name: /Scene One/ })).toBeInTheDocument();
      type('n');
      await settle();
      expect(results()).toBeNull();
      expect(locationSearch()).not.toHaveProperty('q');
      expect(screen.getByRole('searchbox', { name: 'Search catalog' })).toHaveValue('n');
      expect(requests()).toEqual(['noir']);
    });

    it('lists the chosen type, once, until the next letter or an empty box', async () => {
      renderSearch('/search?q=noir&tab=performer');
      expect(await screen.findByRole('link', { name: /Scene One/ })).toBeInTheDocument();
      type('n');
      await settle();
      expect(locationSearch()).toEqual({ library: 'library-1', tab: 'performer' });
      expect(requests()).toEqual(['noir', '', '#']);

      type('');
      await settle();
      expect(results()).toBeInTheDocument();
      expect(requests()).toEqual(['noir', '', '#']);

      type('n');
      await settle();
      type('no');
      await waitFor(() => expect(locationSearch()).toMatchObject({ q: 'no', tab: 'performer' }));
      await settle();
      expect(requests()).toEqual(['noir', '', '#', 'no']);
    });

    it('keeps the letter when the person chooses a type, and lists that type', async () => {
      renderSearch();
      await screen.findByRole('searchbox', { name: 'Search catalog' });
      type('n');
      await settle();
      fireEvent.click(screen.getByRole('button', { name: /^Studios/ }));
      await waitFor(() => expect(locationSearch()).toMatchObject({ tab: 'studio' }));
      await settle();
      expect(locationSearch()).not.toHaveProperty('q');
      expect(screen.getByRole('searchbox', { name: 'Search catalog' })).toHaveValue('n');
      expect(requests()).toEqual(['', '#']);
      expect(lastRequest()).toMatchObject({ kinds: ['studio'] });
    });
  });

  it('keeps the last results up while a new query loads', async () => {
    renderSearch('/search?q=first');
    await screen.findByRole('link', { name: /Scene One/ });

    let resolveNext: (value: unknown) => void = () => {};
    searchVelvetCatalog.mockImplementationOnce(
      () => new Promise((resolve) => (resolveNext = resolve))
    );
    fireEvent.change(screen.getByRole('searchbox', { name: 'Search catalog' }), {
      target: { value: 'second' },
    });
    await waitFor(() => expect(lastRequest()).toMatchObject({ query: 'second' }));
    expect(screen.getByRole('link', { name: /Scene One/ })).toBeTruthy();

    await act(async () => resolveNext(page([hit('scene', 'scene-2', 'Scene Two')])));
    expect(await screen.findByRole('link', { name: /Scene Two/ })).toBeTruthy();
    expect(screen.queryByRole('link', { name: /Scene One/ })).toBeNull();
  });

  describe('after a failed search', () => {
    const unavailable = () => Object.assign(new Error('search_timeout'), { status: 503 });
    const later = () => {
      let resolve!: (value: unknown) => void;
      let reject!: (error: Error) => void;
      const promise = new Promise((done, fail) => {
        resolve = done;
        reject = fail;
      });
      return { promise, resolve, reject };
    };
    const failed = () => screen.findByRole('button', { name: 'Try again' });

    it('repeats it once from the button, shows that it runs, and moves the focus to the results', async () => {
      const answer = later();
      searchVelvetCatalog.mockRejectedValueOnce(unavailable()).mockReturnValueOnce(answer.promise);
      renderSearch('/search?q=Scene');

      const button = await failed();
      expect(screen.getByRole('alert')).toHaveTextContent('Search failed');
      const request = lastRequest();
      button.focus();
      act(() => {
        button.click();
        button.click();
      });

      await waitFor(() => expect(button).toHaveTextContent('Searching catalog…'));
      expect(button).toHaveAttribute('aria-disabled', 'true');
      expect(button).toHaveFocus();
      expect(screen.getByRole('alert')).toBeEmptyDOMElement();
      expect(screen.getByText('Searching catalog…', { selector: '[role="status"]' })).toBeTruthy();
      fireEvent.click(button);
      expect(searchVelvetCatalog).toHaveBeenCalledTimes(2);
      expect(lastRequest()).toEqual(request);

      await act(async () => answer.resolve(page([hit('scene', 'scene-1', 'Scene One')])));
      const results = screen.getByRole('region', { name: 'Search results' });
      await waitFor(() => expect(button).not.toBeInTheDocument());
      expect(results).toHaveFocus();
      expect(results).toContainElement(await screen.findByRole('link', { name: /Scene One/ }));
      expect(screen.queryByRole('alert')).toBeNull();
      expect(searchVelvetCatalog).toHaveBeenCalledTimes(2);
    });

    it('says so again when the repeat fails, and keeps the button and its focus', async () => {
      const answer = later();
      searchVelvetCatalog.mockRejectedValueOnce(unavailable()).mockReturnValueOnce(answer.promise);
      renderSearch('/search?q=Scene');

      const button = await failed();
      button.focus();
      fireEvent.click(button);
      await waitFor(() => expect(screen.getByRole('alert')).toBeEmptyDOMElement());
      await act(async () => answer.reject(unavailable()));

      await waitFor(() => expect(screen.getByRole('alert')).toHaveTextContent('Search failed'));
      expect(button).toHaveTextContent('Try again');
      expect(button).toHaveAttribute('aria-disabled', 'false');
      expect(button).toHaveFocus();

      fireEvent.click(button);
      expect(await screen.findByRole('link', { name: /Scene One/ })).toBeTruthy();
      expect(screen.queryByRole('alert')).toBeNull();
    });

    it('leaves the focus where the person moved it meanwhile', async () => {
      const answer = later();
      searchVelvetCatalog.mockRejectedValueOnce(unavailable()).mockReturnValueOnce(answer.promise);
      renderSearch('/search?q=Scene');

      const button = await failed();
      button.focus();
      fireEvent.click(button);
      const box = screen.getByRole('searchbox');
      box.focus();
      await act(async () => answer.resolve(page([hit('scene', 'scene-1', 'Scene One')])));
      await waitFor(() => expect(button).not.toBeInTheDocument());
      expect(box).toHaveFocus();
    });

    it('repeats the counts too when they failed with the results', async () => {
      searchVelvetCatalog.mockRejectedValue(unavailable());
      renderSearch('/search?tab=scene');

      const button = await failed();
      await waitFor(() => expect(searchVelvetCatalog).toHaveBeenCalledTimes(2));
      await act(async () => {});
      searchVelvetCatalog.mockClear();
      searchVelvetCatalog.mockResolvedValue(page([hit('scene', 'scene-1', 'Scene One')]));
      fireEvent.click(button);

      await screen.findByRole('link', { name: /Scene One/ });
      expect(searchVelvetCatalog.mock.calls.map(([, input]) => input.resultMode).sort()).toEqual([
        'counts',
        'items',
      ]);
      await waitFor(() =>
        expect(screen.getByRole('button', { name: /Scenes/ })).toHaveTextContent('1')
      );
    });

    it('leaves a failed later page to Load more', async () => {
      searchVelvetCatalog
        .mockResolvedValueOnce(page([hit('scene', 'scene-1', 'Scene One')], 'next'))
        .mockRejectedValueOnce(unavailable())
        .mockResolvedValueOnce(page([hit('scene', 'scene-2', 'Scene Two')]));
      renderSearch('/search?q=Scene');

      fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
      expect(await screen.findByRole('alert')).toHaveTextContent('We couldn’t finish the search.');
      expect(screen.getByRole('link', { name: /Scene One/ })).toBeTruthy();
      expect(screen.queryByRole('button', { name: 'Try again' })).toBeNull();

      fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
      expect(await screen.findByRole('link', { name: /Scene Two/ })).toBeTruthy();
      expect(lastRequest()).toMatchObject({ cursor: 'next' });
      expect(screen.queryByRole('alert')).toBeNull();
    });
  });

  it('loads more on scroll and keeps a Load more button', async () => {
    searchVelvetCatalog
      .mockResolvedValueOnce(page([hit('scene', 'scene-1', 'Scene One')], 'cursor-2'))
      .mockResolvedValueOnce(page([hit('scene', 'scene-2', 'Scene Two')], 'cursor-3'))
      .mockResolvedValueOnce(page([hit('scene', 'scene-3', 'Scene Three')]));
    renderSearch('/search?q=scene');

    await screen.findByRole('link', { name: /Scene One/ });
    expect(await screen.findByRole('button', { name: 'Load more' })).toBeTruthy();

    await waitFor(() => expect(observers.length).toBeGreaterThan(0));
    await act(async () => observers.at(-1)!([{ isIntersecting: true }]));
    expect(await screen.findByRole('link', { name: /Scene Two/ })).toBeTruthy();
    expect(lastRequest()).toMatchObject({ cursor: 'cursor-2' });

    fireEvent.click(screen.getByRole('button', { name: 'Load more' }));
    expect(await screen.findByRole('link', { name: /Scene Three/ })).toBeTruthy();
    expect(lastRequest()).toMatchObject({ cursor: 'cursor-3' });
    expect(screen.queryByRole('button', { name: 'Load more' })).toBeNull();
  });

  it('opens the filters on request and sends the chosen order', async () => {
    renderSearch('/search?q=noir');
    await screen.findByRole('link', { name: /Scene One/ });
    expect(screen.queryByLabelText('Sort')).toBeNull();
    fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
    fireEvent.change(await screen.findByLabelText('Sort'), { target: { value: 'name' } });
    await waitFor(() => expect(lastRequest()).toMatchObject({ sort: 'name' }));
    expect(screen.getByRole('button', { name: 'Filters' }).getAttribute('aria-expanded')).toBe(
      'true'
    );
  });

  it('collapses active filters without losing settings or repeating the search', async () => {
    renderSearch('/search?q=noir&qMode=prefix&description=missing');
    await screen.findByRole('link', { name: /Scene One/ });
    const toggle = screen.getByRole('button', { name: 'Filters' });
    expect(toggle).toHaveAccessibleDescription('2');
    expect(screen.queryByRole('button', { name: 'Catalog statistics' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Files' })).toBeNull();
    fireEvent.click(toggle);
    expect(toggle).toHaveAttribute('aria-expanded', 'false');
    expect(screen.queryByLabelText('Match')).toBeNull();
    expect(locationSearch()).toMatchObject({ qMode: 'prefix', description: 'missing' });
    fireEvent.click(toggle);
    expect(await screen.findByLabelText('Match')).toHaveValue('prefix');
    expect(screen.getByLabelText('Description')).toHaveValue('missing');
    expect(searchVelvetCatalog).toHaveBeenCalledTimes(1);
  });

  it('hides saved searches when the server does not store them', async () => {
    renderSearch('/search?q=noir');
    await screen.findByRole('link', { name: /Scene One/ });
    expect(screen.queryByRole('button', { name: 'Save search' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Save locally' })).toBeNull();
  });

  it('keeps its filters in the URL and reads them back', async () => {
    renderSearch('/search?q=noir&sort=created_at&direction=desc&qMode=prefix&description=present');
    await waitFor(() =>
      expect(lastRequest()).toMatchObject({
        query: 'noir',
        sort: 'created_at',
        direction: 'desc',
        queryMode: 'prefix',
        description: 'present',
      })
    );
    // The filters are open because they differ from the defaults.
    fireEvent.change(await screen.findByLabelText('Sort'), { target: { value: 'relevance' } });
    await waitFor(() => expect(locationSearch()).not.toHaveProperty('sort'));
    expect(locationSearch()).toMatchObject({ qMode: 'prefix', description: 'present' });
    fireEvent.change(screen.getByLabelText('Match'), { target: { value: 'contains' } });
    await waitFor(() => expect(locationSearch()).not.toHaveProperty('qMode'));
  });

  const saveCurrentSearch = async () => {
    fireEvent.click(await screen.findByRole('button', { name: 'Save search' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Save' }));
    await waitFor(() => expect(saveSearch).toHaveBeenCalledTimes(1));
    return saveSearch.mock.calls[0][0] as { name: string; captured: Record<string, unknown> };
  };

  it('saves the search page itself when the server stores it', async () => {
    savedSearches.available = true;
    savedSearches.searchPage = true;
    settings.contentCategory = 'gay';
    renderSearch('/search?q=noir&tab=scene&sort=name&direction=desc&qMode=prefix');
    await screen.findByRole('link', { name: /Scene One/ });
    const { captured } = await saveCurrentSearch();
    expect(captured).toEqual({
      page: 'search',
      query: 'noir',
      filters: {
        contentCategory: 'gay',
        direction: 'desc',
        kind: ['scene'],
        library: 'library-1',
        qMode: 'prefix',
        sort: 'name',
      },
    });
  });

  it('saves a Scenes search when the server has no search page', async () => {
    savedSearches.available = true;
    renderSearch('/search?q=noir&sort=name');
    await screen.findByRole('link', { name: /Scene One/ });
    const { captured } = await saveCurrentSearch();
    expect(captured).toMatchObject({ page: 'scenes', query: 'noir' });
  });

  it('offers server saved searches instead of local views', async () => {
    savedSearches.available = true;
    renderSearch('/search?q=noir');
    expect(await screen.findByRole('button', { name: 'Save search' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Noir nights' })).toBeTruthy();
    expect(screen.queryByLabelText('View name')).toBeNull();
  });
});
