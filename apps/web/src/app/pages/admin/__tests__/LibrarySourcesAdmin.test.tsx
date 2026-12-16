import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import ReviewInboxAdmin from '../ReviewInboxAdmin';
import LibrarySourcesAdmin from '../LibrarySourcesAdmin';
import { queryKeys } from '../../../../platform/query/keys';

const renderPage = (page = <LibrarySourcesAdmin />) => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });

  return render(<QueryClientProvider client={queryClient}>{page}</QueryClientProvider>);
};

describe('LibrarySourcesAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('scans one enabled filesystem location and shows its scoped status', async () => {
    const timestamps = { createdAt: '2026-09-21T01:00:00Z', updatedAt: '2026-09-21T01:00:00Z' };
    const library = { id: 'library-1', name: 'MAIN', ...timestamps };
    const source = {
      id: 'source-1',
      libraryId: library.id,
      name: 'Scenes VR',
      kind: 'filesystem',
      locator: '/media/vr',
      enabled: true,
      ...timestamps,
    };
    const sources = [
      source,
      { ...source, id: 'source-2', name: 'Offline', enabled: false },
      { ...source, id: 'source-3', name: 'Object store', kind: 'object_store' },
    ];
    const job = {
      id: 'scan-1',
      libraryId: library.id,
      sourceId: source.id,
      status: 'queued',
      phase: 'queued',
      observedFiles: 0,
      hashedFiles: 0,
      unchangedFiles: 0,
      missingFiles: 0,
      failedFiles: 0,
      bytesHashed: 0,
      sourceErrors: [],
      startedAt: null,
      completedAt: null,
      ...timestamps,
    };
    let started = false;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (path.endsWith('/scans') && request.method === 'POST') {
          expect(await request.json()).toEqual({ sourceId: source.id });
          started = true;
          return new Response(JSON.stringify(job), { status: 202 });
        }
        const items = path.endsWith('/libraries')
          ? [library]
          : path.endsWith('/sources')
            ? sources
            : path.endsWith('/scans') && started
              ? [job]
              : [];
        return new Response(JSON.stringify({ items, nextCursor: null }));
      })
    );
    renderPage();
    const scan = await screen.findByRole('button', { name: 'Scan Scenes VR' });
    await waitFor(() => expect(scan).toBeEnabled());
    expect(screen.queryByText('How location scanning works')).toBeNull();
    expect(screen.queryByText('Review conflicting types')).toBeNull();
    expect(screen.queryByText('3 locations')).toBeNull();
    expect(
      screen
        .getAllByRole('button', { name: /^Scan (Object store|Offline|Scenes VR)$/ })
        .map((button) => button.getAttribute('aria-label'))
    ).toEqual(['Scan Object store', 'Scan Offline', 'Scan Scenes VR']);
    expect(screen.getByRole('button', { name: 'Scan Offline' })).toBeDisabled();
    expect(screen.getByRole('button', { name: 'Scan Object store' })).toBeDisabled();
    fireEvent.click(scan);
    expect(await screen.findByText('Scenes VR scan queued')).toBeTruthy();
    expect(screen.getByText('Queued').closest('li')).toContainElement(scan);
    expect(screen.getByRole('link', { name: 'View scan' })).toHaveAttribute(
      'href',
      '#library-scan'
    );
    expect(scan).toBeDisabled();
  });

  it('shows first-library creation directly but keeps additional libraries advanced', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(JSON.stringify({ items: [], nextCursor: null })))
    );

    renderPage();

    expect(await screen.findByLabelText('New library name')).toHaveClass(
      'focus-visible:ring-2',
      'focus-visible:ring-crimson-400'
    );
    expect(screen.queryByRole('button', { name: 'Add separate library' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Cancel' })).toBeNull();
  });

  it('creates a source and then allows it to be disabled', async () => {
    const library = {
      id: 'library-1',
      name: 'Main Collection',
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    const created = {
      id: 'source-1',
      libraryId: library.id,
      name: 'Main library',
      kind: 'filesystem',
      locator: '/media/main',
      enabled: true,
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(String(input), init);
      const url = new URL(request.url).pathname + new URL(request.url).search;
      if (request.method === 'POST') return new Response(JSON.stringify(created), { status: 201 });
      if (request.method === 'PATCH') {
        return new Response(JSON.stringify({ ...created, enabled: false }), { status: 200 });
      }
      if (url.startsWith('/api/v1/libraries?')) {
        return new Response(JSON.stringify({ items: [library], nextCursor: null }));
      }
      return new Response(JSON.stringify({ items: [], nextCursor: null }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();

    const locations = await screen.findByRole('region', { name: 'Locations in Main Collection' });
    expect(screen.queryByRole('region', { name: 'Media processing' })).toBeNull();
    const addLocation = screen.getByRole('region', { name: 'Add a location' });
    expect(locations).not.toContainElement(screen.getByLabelText('Source name'));
    expect(
      locations.compareDocumentPosition(addLocation) & Node.DOCUMENT_POSITION_FOLLOWING
    ).toBeTruthy();
    expect(screen.queryByText('Main Collection')).toBeNull();
    expect(screen.queryByRole('heading', { name: 'Library scan' })).toBeNull();
    expect(screen.queryByText(/Inventory every enabled location/)).toBeNull();
    expect(screen.getByRole('heading', { name: 'Add a location' })).toBeTruthy();
    expect(screen.queryByRole('button', { name: 'Scan library' })).toBeNull();
    expect(await screen.findByText('No locations in this library yet.')).toBeTruthy();
    expect(screen.getByRole('form', { name: 'Add a location', hidden: true })).not.toBeVisible();
    fireEvent.click(screen.getByText('Add a location', { selector: 'h2' }));
    expect(screen.getByRole('form', { name: 'Add a location' })).toBeVisible();
    expect(addLocation).toContainElement(screen.getByRole('button', { name: 'Add source' }));
    expect(screen.getByLabelText('Source name')).toHaveClass('focus-visible:ring-2');
    expect(screen.getByLabelText('Location')).toHaveClass('focus-visible:ring-2');
    fireEvent.change(screen.getByLabelText('Source name'), {
      target: { value: 'Main library' },
    });
    fireEvent.change(screen.getByLabelText('Location'), { target: { value: '/media/main' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add source' }));

    expect(await screen.findByText('Main library')).toBeTruthy();
    fireEvent.click(screen.getByRole('switch', { name: 'Disable Main library' }));

    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(
          ([request]) => request instanceof Request && request.method === 'PATCH'
        )
      ).toBe(true)
    );
  });

  it('follows folder defaults until the administrator overrides each setting', async () => {
    const writes: unknown[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        if (request.method === 'POST') {
          const input = await request.json();
          writes.push(input);
          return Response.json({ ...input, id: 'saved', libraryId: 'main' }, { status: 201 });
        }
        return Response.json({
          items: new URL(request.url).pathname.endsWith('/libraries')
            ? [{ id: 'main', name: 'Main' }]
            : [],
          nextCursor: null,
        });
      })
    );
    renderPage();
    fireEvent.click(await screen.findByText('Add a location', { selector: 'h2' }));
    const path = screen.getByLabelText('Location');
    const type = screen.getByLabelText('Content type');
    const vr = screen.getByLabelText('VR detection');
    const choose = (value: string) => fireEvent.change(path, { target: { value } });
    fireEvent.change(screen.getByLabelText('Source name'), { target: { value: 'Archive' } });
    choose('/media/movies/softcore');
    expect(type).toHaveValue('film');
    expect(vr).not.toBeChecked();
    choose('/media/vr/scenes-v2');
    expect(type).toHaveValue('scene');
    expect(vr).toBeChecked();
    fireEvent.click(vr);
    choose('/media/vr/scenes');
    expect(vr).not.toBeChecked();
    fireEvent.change(type, { target: { value: 'mixed' } });
    choose('/media/scenes/4k');
    expect(type).toHaveValue('mixed');
    fireEvent.click(screen.getByRole('button', { name: 'Use folder defaults' }));
    expect(type).toHaveValue('scene');
    choose('/media/vr/scenes');
    expect(vr).toBeChecked();
    fireEvent.click(vr);
    fireEvent.change(type, { target: { value: 'film' } });
    choose('/media/vr/archive');
    fireEvent.click(screen.getByRole('button', { name: 'Add source' }));
    await waitFor(() =>
      expect(writes).toEqual([
        expect.objectContaining({
          locator: '/media/vr/archive',
          contentType: 'film',
          vrLibrary: false,
        }),
      ])
    );
    await waitFor(() => expect(type).toHaveValue('mixed'));
  });

  it('renames a location without changing its mounted path', async () => {
    const library = {
      id: 'library-1',
      name: 'Main Library',
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    const source = {
      id: 'source-1',
      libraryId: library.id,
      name: 'Scenes 4K',
      kind: 'filesystem',
      locator: '/media/scenes/4k',
      enabled: true,
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(String(input), init);
      const url = new URL(request.url).pathname + new URL(request.url).search;
      if (request.method === 'PATCH') {
        const body = await request.clone().json();
        expect(body).toEqual({ name: '4K Movies' });
        return new Response(JSON.stringify({ ...source, name: body.name }), { status: 200 });
      }
      if (url.startsWith('/api/v1/libraries?')) {
        return new Response(JSON.stringify({ items: [library], nextCursor: null }));
      }
      if (url === `/api/v1/libraries/${library.id}/sources`) {
        return new Response(JSON.stringify({ items: [source], nextCursor: null }));
      }
      return new Response(JSON.stringify({ items: [], nextCursor: null }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();

    expect(await screen.findByText('Scenes 4K')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Rename Scenes 4K' }));
    const nameInput = screen.getByLabelText('Location name');
    expect(nameInput).toHaveValue('Scenes 4K');
    fireEvent.change(nameInput, { target: { value: '4K Movies' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save name' }));

    expect(await screen.findByText('4K Movies')).toBeTruthy();
    expect(screen.getByText('/media/scenes/4k')).toBeTruthy();
  });

  it('shows a recoverable error when the server cannot be reached', async () => {
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new TypeError('Failed to fetch')));

    renderPage();

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Library sources could not be loaded.'
    );
    expect(screen.getByRole('button', { name: 'Try again' })).toBeTruthy();
  });

  it('puts a created library in the list browse pages read', async () => {
    const created = {
      id: '00000000-0000-4000-8000-000000000002',
      name: 'Archive',
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    let libraries: (typeof created)[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(String(input), init);
        const pathname = new URL(request.url).pathname;
        if (request.method === 'POST' && pathname === '/api/v1/libraries') {
          libraries = [created];
          return new Response(JSON.stringify(created), { status: 201 });
        }
        if (pathname === '/api/v1/libraries') {
          return new Response(JSON.stringify({ items: libraries, nextCursor: null }));
        }
        return new Response(JSON.stringify({ items: [], nextCursor: null }));
      })
    );
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <LibrarySourcesAdmin />
      </QueryClientProvider>
    );

    fireEvent.change(await screen.findByLabelText('New library name'), {
      target: { value: 'Archive' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create library' }));

    await waitFor(() =>
      expect(queryClient.getQueryData(queryKeys.libraries())).toEqual([
        expect.objectContaining({ id: created.id }),
      ])
    );
  });

  it('keeps the main library and can delete another catalog', async () => {
    const mainLibrary = {
      id: '00000000-0000-4000-8000-000000000001',
      name: 'Main Library',
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    const archiveLibrary = {
      ...mainLibrary,
      id: 'library-archive',
      name: 'Release Candidate',
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(String(input), init);
      const url = new URL(request.url).pathname + new URL(request.url).search;
      if (url.startsWith('/api/v1/libraries?')) {
        return new Response(
          JSON.stringify({ items: [archiveLibrary, mainLibrary], nextCursor: null })
        );
      }
      return new Response(JSON.stringify({ items: [], nextCursor: null }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();
    await screen.findByRole('region', { name: 'Locations in Main Library' });
    expect(screen.queryByLabelText('New library name')).toBeNull();
    expect(screen.getByText('Release Candidate')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Delete library' }));
    fireEvent.click(screen.getByRole('button', { name: 'Delete Release Candidate' }));
    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(([input]) => {
          const request = input instanceof Request ? input : null;
          return request?.method === 'DELETE' && request.url.endsWith('/libraries/library-archive');
        })
      ).toBe(true)
    );
    expect(
      fetchMock.mock.calls.some(([input]) =>
        String(input instanceof Request ? input.url : input).includes(
          '/libraries/00000000-0000-4000-8000-000000000001/sources'
        )
      )
    ).toBe(true);
  });

  it('requires typing the library name before deleting a non-empty catalog', async () => {
    const mainLibrary = {
      id: '00000000-0000-4000-8000-000000000001',
      name: 'Main Library',
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    const archiveLibrary = { ...mainLibrary, id: 'library-archive', name: 'Release Candidate' };
    const deletes: string[] = [];
    let deleted = false;
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(String(input), init);
      const url = new URL(request.url);
      if (request.method === 'DELETE') {
        deletes.push(url.pathname + url.search);
        if (url.searchParams.get('confirm') !== 'library-archive') {
          return new Response(
            JSON.stringify({
              error: {
                code: 'library_not_empty',
                message: 'The library still contains sources or scenes.',
                requestId: 'request-1',
                details: { sourceCount: 2, sceneCount: 14 },
              },
            }),
            { status: 409, headers: { 'Content-Type': 'application/json' } }
          );
        }
        deleted = true;
        return new Response(null, { status: 204 });
      }
      if (url.pathname === '/api/v1/libraries') {
        const items = deleted ? [mainLibrary] : [archiveLibrary, mainLibrary];
        return new Response(JSON.stringify({ items, nextCursor: null }));
      }
      return new Response(JSON.stringify({ items: [], nextCursor: null }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();
    await screen.findByText('Release Candidate');
    fireEvent.click(screen.getByRole('button', { name: 'Delete library' }));
    fireEvent.click(screen.getByRole('button', { name: 'Delete Release Candidate' }));

    const dialog = await screen.findByRole('dialog');
    expect(dialog).toHaveTextContent('2 locations and 14 scenes');
    expect(screen.queryByText('The library could not be deleted.')).toBeNull();
    const confirmButton = screen.getByRole('button', { name: 'Delete library and catalog' });
    expect(confirmButton).toBeDisabled();
    fireEvent.change(screen.getByLabelText('Type Release Candidate to confirm'), {
      target: { value: 'Release' },
    });
    expect(confirmButton).toBeDisabled();
    fireEvent.change(screen.getByLabelText('Type Release Candidate to confirm'), {
      target: { value: 'Release Candidate' },
    });
    fireEvent.click(confirmButton);

    await waitFor(() => expect(screen.queryByRole('dialog')).toBeNull());
    expect(deletes).toEqual([
      '/api/v1/libraries/library-archive',
      '/api/v1/libraries/library-archive?confirm=library-archive',
    ]);
    expect(screen.queryByText('Release Candidate')).toBeNull();
  });

  it('browses only server-provided media directories into the location field', async () => {
    const library = {
      id: 'library-1',
      name: 'Main Library',
      createdAt: '2026-08-09T12:00:00Z',
      updatedAt: '2026-08-09T12:00:00Z',
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(String(input), init);
      const url = new URL(request.url).pathname + new URL(request.url).search;
      if (url.startsWith('/api/v1/libraries?')) {
        return new Response(JSON.stringify({ items: [library], nextCursor: null }));
      }
      if (url.startsWith('/api/v1/system/source-directories')) {
        const selectedPath = new URL(request.url).searchParams.get('path') ?? '/media';
        return new Response(
          JSON.stringify({
            path: selectedPath,
            parentPath: selectedPath === '/media' ? null : '/media',
            roots: ['/media'],
            items: selectedPath === '/media' ? [{ name: 'Movies', path: '/media/Movies' }] : [],
            truncated: false,
          })
        );
      }
      return new Response(JSON.stringify({ items: [], nextCursor: null }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();
    await screen.findByRole('region', { name: 'Locations in Main Library' });
    fireEvent.click(screen.getByText('Add a location', { selector: 'h2' }));
    fireEvent.click(screen.getByRole('button', { name: 'Browse server' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Movies' }));
    await screen.findByText('/media/Movies');
    const useFolder = screen.getByRole('button', { name: 'Use this folder' });
    await waitFor(() => expect(useFolder).toBeEnabled());
    fireEvent.click(useFolder);

    expect(screen.getByLabelText('Location')).toHaveValue('/media/Movies');
  });
});

it('reviews path suggestions and sends only the chosen location with its revision', async () => {
  const library = { id: 'main', name: 'Main' };
  const sources = ['Movies', 'Scenes'].map((name) => ({
    name,
    id: name.toLowerCase(),
    libraryId: library.id,
    locator: '/media/' + name,
    kind: 'filesystem',
    enabled: true,
    contentType: 'mixed',
  }));
  const writes: unknown[] = [];
  vi.stubGlobal(
    'fetch',
    vi.fn(async (request: Request) => {
      const path = new URL(request.url).pathname;
      if (path.endsWith('/source-classifications')) {
        if (request.method === 'POST') {
          writes.push(await request.json());
          return Response.json({ updated: 1 });
        }
        return Response.json({
          items: sources.map((source) => ({
            sourceId: source.id,
            name: source.name,
            locator: source.locator,
            revision: 'v1',
            titleCount: 4,
            contentType: source.id === 'movies' ? 'film' : 'scene',
            suggestVR: false,
          })),
        });
      }
      return Response.json({
        items: path.endsWith('/libraries') ? [library] : path.endsWith('/sources') ? sources : [],
        nextCursor: null,
      });
    })
  );
  renderPage();
  fireEvent.click(await screen.findByRole('button', { name: 'Review location types' }));
  expect(await screen.findByLabelText('Type for Movies')).toHaveValue('film');
  fireEvent.change(screen.getByLabelText('Type for Scenes'), { target: { value: 'mixed' } });
  expect(writes).toHaveLength(0);
  fireEvent.click(screen.getByRole('button', { name: 'Apply to 1 location' }));
  expect(await screen.findByText('Updated 1 location')).toBeTruthy();
  expect(writes).toEqual([
    { items: [{ sourceId: 'movies', revision: 'v1', contentType: 'film' }] },
  ]);
  vi.unstubAllGlobals();
});

describe('Location organization', () => {
  afterEach(() => vi.unstubAllGlobals());
  const library = { id: 'main', name: 'Main' };
  const source = {
    id: 'archive',
    name: 'Archive',
    kind: 'filesystem',
    locator: '/media/archive',
    contentType: 'mixed',
    libraryId: library.id,
    enabled: true,
  };

  it('saves a relative folder, a tag and eligible discovery provider together', async () => {
    const writes: unknown[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const path = new URL(request.url).pathname;
        if (request.method === 'PATCH') {
          const input = await request.json();
          writes.push(input);
          return Response.json({ ...source, ...input });
        }
        if (path.endsWith('/entities/tag-1'))
          return Response.json({ entity: { id: 'tag-1', name: 'Drama' } });
        const items = path.endsWith('/libraries')
          ? [library]
          : path.endsWith('/sources')
            ? [source]
            : path.endsWith('/metadata/providers')
              ? [
                  {
                    id: 'movies',
                    name: 'Movie DB',
                    sceneDiscovery: true,
                    enabled: true,
                    outboundEnabled: true,
                  },
                  { id: 'images', name: 'Images', sceneDiscovery: false },
                ]
              : path.endsWith('/entities')
                ? [{ id: 'tag-1', name: 'Drama' }]
                : [];
        return Response.json({ items, nextCursor: null });
      })
    );
    renderPage();
    fireEvent.click(await screen.findByRole('button', { name: 'Rename Archive' }));
    const edit = within(screen.getByRole('region', { name: 'Locations in Main' }));
    fireEvent.click(edit.getByText('Folder rules, tags and metadata'));
    expect(await screen.findByRole('option', { name: 'Movie DB' })).toBeTruthy();
    expect(screen.queryByRole('option', { name: 'Images' })).toBeNull();
    fireEvent.change(screen.getByLabelText('Preferred discovery provider'), {
      target: { value: 'movies' },
    });
    fireEvent.change(screen.getByLabelText('Default tags'), { target: { value: 'Dra' } });
    fireEvent.click(await screen.findByRole('button', { name: 'Drama' }));
    fireEvent.click(edit.getByRole('button', { name: 'Add folder rule' }));
    fireEvent.change(screen.getByLabelText('Relative folder 1'), {
      target: { value: 'HD/Features' },
    });
    fireEvent.change(screen.getByLabelText('Folder type 1'), { target: { value: 'film' } });
    fireEvent.click(screen.getByRole('button', { name: 'Save changes' }));
    await waitFor(() =>
      expect(writes).toEqual([
        {
          name: 'Archive',
          organization: {
            preferredProviderId: 'movies',
            defaultTagIds: ['tag-1'],
            folderRules: [{ folder: 'HD/Features', contentType: 'film' }],
          },
        },
      ])
    );
  });

  it('keeps unclassified titles in the admin inbox with a link to classify them', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const url = new URL(request.url);
        const items =
          url.searchParams.get('contentType') === 'unclassified'
            ? [{ id: 'unknown', title: 'Needs a type' }]
            : [];
        return Response.json({ items, total: items.length, nextCursor: null });
      })
    );
    renderPage(<ReviewInboxAdmin libraryId={library.id} />);
    fireEvent.change(screen.getByLabelText('Review filter'), { target: { value: 'unclassified' } });
    expect(await screen.findByRole('link', { name: 'Needs a type' })).toHaveAttribute(
      'href',
      '/scene/unknown/edit?library=main'
    );
    expect(screen.queryByText(/Refresh selected metadata/)).toBeNull();
  });

  it('reviews copies and resolves a conflict without sending title metadata', async () => {
    const writes: unknown[] = [];
    const sources = [source, { ...source, id: 'films', name: 'Movies', contentType: 'film' }];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const url = new URL(request.url);
        if (url.pathname.endsWith('/source-classifications/resolve')) {
          writes.push(await request.json());
          return new Response(null, { status: 204 });
        }
        if (url.pathname.endsWith('/scenes')) {
          if (url.searchParams.has('review'))
            return Response.json({ items: [], total: 0, nextCursor: null });
          expect(url.searchParams.get('contentType')).toBe('conflict');
          const items = writes.length ? [] : [{ id: 'title', title: 'One title' }];
          return Response.json({ items, total: items.length, nextCursor: null });
        }
        const items = url.pathname.endsWith('/libraries')
          ? [library]
          : url.pathname.endsWith('/sources')
            ? sources
            : url.pathname.endsWith('/files')
              ? sources.map((s) => ({
                  sourceName: s.name,
                  sourceId: s.id,
                  locationId: s.id,
                  relativePath: s.name + '.mp4',
                  available: true,
                }))
              : [];
        return Response.json({ items, nextCursor: null });
      })
    );
    renderPage(<ReviewInboxAdmin libraryId={library.id} />);
    fireEvent.change(screen.getByLabelText('Review filter'), { target: { value: 'conflict' } });
    expect(screen.queryByText(/Refresh selected metadata/)).toBeNull();
    fireEvent.click(await screen.findByRole('button', { name: 'One title' }));
    expect(await screen.findByText('Movies.mp4')).toBeTruthy();
    expect(screen.getByText('Archive.mp4')).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Mark as film' }));
    await screen.findByText('No titles have conflicting types.');
    expect(writes).toEqual([{ sceneId: 'title', contentType: 'film' }]);
  });
});
