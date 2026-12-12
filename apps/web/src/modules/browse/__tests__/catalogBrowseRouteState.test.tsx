import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { useLocation } from '@tanstack/react-router';
import { fireEvent, render, screen } from '@testing-library/react';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import {
  parseCatalogSearchRouteSearch,
  parseEntityDirectoryRouteSearch,
  parseGalleriesRouteSearch,
  parseImagesRouteSearch,
  updateCatalogRouteSearch,
  useCatalogBrowseRoute,
} from '../catalogBrowseRouteState';

const listVelvetLibraries = vi.fn();

vi.mock('../../../platform/velvet/canonicalScenesSdk', () => ({
  listVelvetLibraries: (...args: unknown[]) => listVelvetLibraries(...args),
}));

const libraries = [
  { id: 'library-1', name: 'Main' },
  { id: 'library-2', name: 'Archive' },
];

beforeEach(() => {
  vi.clearAllMocks();
  listVelvetLibraries.mockResolvedValue(libraries);
});

describe('catalog browse route search', () => {
  it('reads the existing library param and each surface’s browse intent', () => {
    expect(parseImagesRouteSearch({ library: ' library-2 ', image: 'image-1' })).toEqual({
      library: 'library-2',
      image: 'image-1',
    });
    expect(
      parseGalleriesRouteSearch({
        gallery: 'g1',
        entityId: ['p1', 'p2'],
        performer: ' p1 ',
        source: 'babepedia:gallery',
      })
    ).toEqual({
      library: '',
      gallery: 'g1',
      edit: '',
      entityId: 'p1',
      performer: 'p1',
      source: 'babepedia:gallery',
    });
    expect(parseEntityDirectoryRouteSearch({ q: ' alex ', letter: 'b' })).toEqual({
      library: '',
      query: 'alex',
      letter: 'B',
      organization: '',
      sort: 'name',
      direction: 'asc',
      gender: [],
      country: [],
      ethnicity: [],
      eyeColor: [],
      hairColor: [],
      activeOnly: false,
      parentMode: 'all',
    });
    expect(
      parseEntityDirectoryRouteSearch({
        gender: 'FEMALE,male',
        active: 'true',
        parent: 'subsidiary',
      })
    ).toMatchObject({
      gender: ['FEMALE', 'male'],
      activeOnly: true,
      parentMode: 'subsidiary',
    });
    expect(parseEntityDirectoryRouteSearch({ letter: 'ab' }).letter).toBe('');
    expect(parseEntityDirectoryRouteSearch({ organization: 'unorganized' }).organization).toBe(
      'unorganized'
    );
    expect(parseEntityDirectoryRouteSearch({ organization: 'everything' }).organization).toBe('');
    expect(
      parseCatalogSearchRouteSearch({ q: 'room', library: 'library-1', sort: 'name' })
    ).toEqual({
      library: 'library-1',
      query: 'room',
      tab: 'all',
      targetId: '',
      sort: 'name',
      direction: 'asc',
      qMode: 'contains',
      description: 'any',
    });
  });

  it('updates named params, removes emptied ones, and keeps the rest', () => {
    expect(
      updateCatalogRouteSearch(
        { library: 'library-1', gallery: 'g1', entityId: 'p1' },
        { library: 'library-2', gallery: undefined }
      )
    ).toEqual({ library: 'library-2', entityId: 'p1' });
  });
});

const LibraryProbe: React.FC = () => {
  const route = useCatalogBrowseRoute(parseGalleriesRouteSearch);
  const search = useLocation({ select: (location) => location.searchStr });
  return (
    <div>
      <p data-testid="library">{route.libraryId}</p>
      <p data-testid="url">{search}</p>
      <button onClick={() => route.selectLibrary('library-2', { gallery: undefined })}>
        Switch
      </button>
    </div>
  );
};

const renderProbe = (entry: string) =>
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <TanStackRouterTestProvider initialEntries={[entry]}>
        <LibraryProbe />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );

describe('useCatalogBrowseRoute', () => {
  it('uses the library named in the URL', async () => {
    renderProbe('/galleries?library=library-2');
    expect(
      await screen.findByText('library-2', { selector: '[data-testid="library"]' })
    ).toBeTruthy();
  });

  it('defaults to the first library and writes a picked library to the URL', async () => {
    renderProbe('/galleries?gallery=g1&entityId=p1');
    expect(
      await screen.findByText('library-1', { selector: '[data-testid="library"]' })
    ).toBeTruthy();

    fireEvent.click(screen.getByRole('button', { name: 'Switch' }));

    expect(
      await screen.findByText('library-2', { selector: '[data-testid="library"]' })
    ).toBeTruthy();
    const url = screen.getByTestId('url').textContent ?? '';
    expect(url).toContain('library');
    expect(url).toContain('entityId');
    expect(url).not.toContain('gallery');
  });
});
