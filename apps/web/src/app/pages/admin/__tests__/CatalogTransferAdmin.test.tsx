import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import CatalogTransferAdmin, { deriveStashDeploymentKey } from '../CatalogTransferAdmin';
import { settled } from '../../../../test/pendingWork';

// Counting the page's work must start before React's scheduler is loaded.
await vi.hoisted(async () => {
  const { installPendingWork } = await import('../../../../test/pendingWork');
  installPendingWork();
});

describe('CatalogTransferAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  const uploadCatalog = (value: object) => {
    const file = new File([JSON.stringify(value)], 'catalog.json', {
      type: 'application/json',
    });
    fireEvent.change(screen.getByLabelText('Import catalog backup'), {
      target: { files: [file] },
    });
  };

  // The first library is selected in an effect after the list renders, and that remounts the
  // Stash panel (keyed by library). Wait for the selection so later clicks reach the final panel.
  const waitForLibrarySelection = async () => {
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Download catalog backup' })).toBeEnabled()
    );
  };

  it('derives the Stash source identity instead of asking the administrator to name it', () => {
    expect(deriveStashDeploymentKey('https://stash.example.org/graphql', null)).toBe(
      'stash-example-org'
    );
    expect(deriveStashDeploymentKey('', new File(['archive'], 'Family Stash Export.zip'))).toBe(
      'family-stash-export'
    );
  });

  it('names the Stash cutover as a migration and explains the supported source', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(
        async () =>
          new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          )
      )
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );
    await waitForLibrarySelection();
    expect(screen.getByText('Migrate from Stash')).toBeTruthy();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    expect(screen.getByRole('button', { name: 'Connect to Stash' })).toBeTruthy();
    expect(screen.queryByLabelText('Stash installation name')).toBeNull();
    expect(screen.getByLabelText('Stash URL')).toBeTruthy();
    expect(screen.getByLabelText('Stash API key')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Test connection' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Upload export ZIP' }));
    expect(screen.getByLabelText('Stash JSON export ZIP')).toBeTruthy();
  });

  it('tests a read-only Stash connection and populates its media folders', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input instanceof Request ? input : new Request(input);
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return Response.json({
          items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
          nextCursor: null,
        });
      }
      if (path === '/api/v1/libraries/library-1/sources') {
        return Response.json({
          items: [
            {
              id: 'source-1',
              libraryId: 'library-1',
              name: 'VR Scenes',
              kind: 'filesystem',
              locator: '/media/vr/scenes',
              enabled: true,
              createdAt: 'now',
              updatedAt: 'now',
            },
          ],
          nextCursor: null,
        });
      }
      if (path === '/api/v1/libraries/library-1/stash-imports/connection/test') {
        expect(request.method).toBe('POST');
        expect(await request.json()).toEqual({
          endpoint: 'http://host.docker.internal:9999',
          apiKey: 'secret',
        });
        return Response.json({ version: 'v0.31.1', mediaRoots: ['/old/media'] });
      }
      throw new Error(`Unexpected request: ${request.method} ${path}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );

    await waitForLibrarySelection();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    await screen.findByRole('option', { name: 'VR Scenes — /media/vr/scenes' });
    fireEvent.change(screen.getByLabelText('Stash API key'), { target: { value: 'secret' } });
    fireEvent.click(screen.getByRole('button', { name: 'Test connection' }));

    expect(await screen.findByText('Connected to Stash v0.31.1')).toBeTruthy();
    expect(screen.getByLabelText('Stash folder')).toHaveValue('/old/media');
    expect(screen.getByLabelText('Velvet location')).toHaveValue('source-1');
  });

  it('creates and selects a named Velvet location while mapping a Stash folder', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input instanceof Request ? input : new Request(input);
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return Response.json({
          items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
          nextCursor: null,
        });
      }
      if (path === '/api/v1/libraries/library-1/sources' && request.method === 'GET') {
        return Response.json({ items: [], nextCursor: null });
      }
      if (path === '/api/v1/libraries/library-1/sources' && request.method === 'POST') {
        expect(await request.json()).toEqual({
          name: 'Imported VR',
          kind: 'filesystem',
          locator: '/media/imported-vr',
          enabled: true,
        });
        return Response.json({
          id: 'source-created',
          libraryId: 'library-1',
          name: 'Imported VR',
          kind: 'filesystem',
          locator: '/media/imported-vr',
          enabled: true,
          createdAt: 'now',
          updatedAt: 'now',
        });
      }
      throw new Error(`Unexpected request: ${request.method} ${path}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );

    await waitForLibrarySelection();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    fireEvent.change(screen.getByLabelText('Velvet location'), {
      target: { value: '__create__' },
    });
    expect(screen.getByLabelText('Velvet location')).toHaveValue('__create__');
    expect(screen.getByText('Add a Velvet location')).toBeTruthy();
    expect(screen.getByText('Use the folder path as Velvet sees it on this server.')).toBeTruthy();
    fireEvent.change(screen.getByLabelText('Location name'), {
      target: { value: 'Imported VR' },
    });
    fireEvent.change(screen.getByLabelText('Server folder'), {
      target: { value: '/media/imported-vr' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Create and use location' }));

    await waitFor(() =>
      expect(screen.getByLabelText('Velvet location')).toHaveValue('source-created')
    );
    expect(screen.queryByRole('form', { name: 'Add a Velvet location' })).toBeNull();
  });

  it('shows the safe reason returned when Stash rejects a connection', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(input);
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/libraries') {
          return Response.json({
            items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          });
        }
        if (path === '/api/v1/libraries/library-1/sources') {
          return Response.json({ items: [], nextCursor: null });
        }
        if (path === '/api/v1/libraries/library-1/stash-imports/connection/test') {
          return Response.json(
            {
              error: {
                code: 'stash_authentication_failed',
                message: 'Stash rejected this API key. Use the API key from Stash Settings.',
              },
            },
            { status: 502 }
          );
        }
        throw new Error(`Unexpected request: ${request.method} ${path}`);
      })
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );

    await waitForLibrarySelection();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    fireEvent.change(screen.getByLabelText('Stash API key'), { target: { value: 'wrong' } });
    fireEvent.click(screen.getByRole('button', { name: 'Test connection' }));

    expect(
      await screen.findByText('Stash rejected this API key. Use the API key from Stash Settings.')
    ).toBeTruthy();
  });

  it('ignores a completed connection test after its URL changes', async () => {
    let resolveConnection!: (response: Response) => void;
    const deferredConnection = new Promise<Response>((resolve) => {
      resolveConnection = resolve;
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input instanceof Request ? input : new Request(input);
        const path = new URL(request.url).pathname;
        if (path === '/api/v1/libraries') {
          return Response.json({
            items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          });
        }
        if (path === '/api/v1/libraries/library-1/sources') {
          return Response.json({ items: [], nextCursor: null });
        }
        if (path === '/api/v1/libraries/library-1/stash-imports/connection/test') {
          return deferredConnection;
        }
        throw new Error(`Unexpected request: ${request.method} ${path}`);
      })
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );

    await waitForLibrarySelection();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    fireEvent.change(screen.getByLabelText('Stash API key'), { target: { value: 'secret' } });
    fireEvent.click(screen.getByRole('button', { name: 'Test connection' }));
    fireEvent.change(screen.getByLabelText('Stash URL'), {
      target: { value: 'http://different-stash.local/graphql' },
    });
    resolveConnection(Response.json({ version: 'v0.31.1', mediaRoots: ['/stale/media'] }));

    await waitFor(() =>
      expect(screen.queryByText('Connected to Stash v0.31.1')).not.toBeInTheDocument()
    );
    expect(screen.getByLabelText('Stash folder')).not.toHaveValue('/stale/media');
  });

  it('clears a connected preview when Stash changes before apply', async () => {
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input instanceof Request ? input : new Request(input);
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return Response.json({
          items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
          nextCursor: null,
        });
      }
      if (path === '/api/v1/libraries/library-1/sources') {
        return Response.json({
          items: [
            {
              id: 'source-1',
              libraryId: 'library-1',
              name: 'Scenes',
              kind: 'filesystem',
              locator: '/media/scenes',
              enabled: true,
              createdAt: 'now',
              updatedAt: 'now',
            },
          ],
          nextCursor: null,
        });
      }
      if (path.endsWith('/connection/test')) {
        return Response.json({ version: 'v0.31.1', mediaRoots: ['/old/media'] });
      }
      if (path.endsWith('/connection/plan')) {
        return Response.json({
          sourceVersion: 'v0.31.1',
          digest: 'a'.repeat(64),
          creates: 1,
          associations: 0,
          remaps: 1,
          ambiguities: 0,
          exclusions: 656091,
          unsupported: 0,
          pendingVerification: 0,
          exclusionGroups: [
            {
              kind: 'embedded_cover',
              reason: 'embedded bytes are not treated as generated artwork',
              count: 31978,
              examples: ['scenes/1.json', 'scenes/2.json'],
            },
            {
              kind: 'missing_reference',
              reason: 'referenced entity is absent from the pinned export',
              count: 624113,
              examples: ['Missing tag'],
            },
            {
              kind: 'untitled_scene',
              reason: 'scene has no title in Stash',
              count: 12,
              examples: ['/old/media/no-title.mp4'],
            },
            {
              kind: 'marker',
              reason: 'markers are not read over a connection',
              count: 3456,
              examples: [],
            },
          ],
        });
      }
      if (path.endsWith('/connection/apply')) {
        return Response.json(
          {
            error: {
              code: 'stash_preview_changed',
              message:
                'Stash changed after this preview. Preview the migration again before importing.',
            },
          },
          { status: 409 }
        );
      }
      throw new Error(`Unexpected request: ${request.method} ${path}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );

    await waitForLibrarySelection();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    fireEvent.change(screen.getByLabelText('Stash API key'), { target: { value: 'secret' } });
    fireEvent.click(screen.getByRole('button', { name: 'Test connection' }));
    await screen.findByText('Connected to Stash v0.31.1');
    await waitFor(() => expect(screen.getByLabelText('Stash folder')).toHaveValue('/old/media'));
    // Location sources load separately from the connection test; preview once the mapping has one.
    await waitFor(() => expect(screen.getByLabelText('Velvet location')).toHaveValue('source-1'));
    const previewButton = screen.getByRole('button', { name: 'Preview Stash migration' });
    await waitFor(() => expect(previewButton).toBeEnabled());
    // The preview reads the mapping through mutation options that update in an effect after
    // the render, so let the page settle before clicking.
    await settled();
    fireEvent.click(previewButton);
    await screen.findByText('Stash import preview');
    expect(screen.getByText('Embedded covers')).toBeTruthy();
    expect(screen.getByText('31,978')).toBeTruthy();
    expect(screen.getByText('Missing references')).toBeTruthy();
    expect(screen.getByText('624,113')).toBeTruthy();
    expect(screen.getByText('Untitled').closest('li')).toHaveTextContent(
      '12These scenes have no title in Stash. Add one there before you import, then preview again.'
    );
    expect(screen.getByText('Markers').closest('li')).toHaveTextContent(
      '3,456Markers are not read over the connection. To bring them along, import the export ZIP instead.'
    );
    expect(screen.getByText('scenes/1.json')).toBeTruthy();
    fireEvent.click(
      screen.getByLabelText('I understand these totals and want to import this exact plan.')
    );
    fireEvent.click(screen.getByRole('button', { name: 'Import from Stash' }));

    expect(
      await screen.findByText(
        'Stash changed after this preview. Preview the migration again before importing.'
      )
    ).toBeTruthy();
    expect(screen.queryByText('Stash import preview')).toBeNull();
    expect(screen.queryByRole('button', { name: 'Import from Stash' })).toBeNull();
  });

  it.each([
    ['plan', 400, 'unsupported_stash_version', 'This Stash is v0.33.0.', 'This Stash is v0.33.0.'],
    [
      'plan',
      500,
      'internal_error',
      'secret detail',
      'Velvet could not prepare the Stash migration preview.',
    ],
    ['apply', 409, 'stash_already_imported', 'Nothing was changed.', 'Nothing was changed.'],
    [
      'apply',
      500,
      'stash_import_failed',
      'secret detail',
      'The Stash import could not be completed.',
    ],
  ])('says why Stash cannot be imported: %s %i %s', async (step, status, code, message, shown) => {
    const empty = { associations: 0, ambiguities: 0, exclusions: 0, unsupported: 0 };
    const answers: Record<string, unknown> = {
      '/libraries': {
        items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
        nextCursor: null,
      },
      '/sources': {
        items: [
          {
            id: 'source-1',
            libraryId: 'library-1',
            name: 'Scenes',
            kind: 'filesystem',
            locator: '/media/scenes',
            enabled: true,
            createdAt: 'now',
            updatedAt: 'now',
          },
        ],
        nextCursor: null,
      },
      '/connection/test': { version: 'v0.31.1', mediaRoots: ['/old/media'] },
      '/connection/plan': {
        sourceVersion: 'v0.31.1',
        digest: 'a'.repeat(64),
        creates: 1,
        remaps: 1,
        pendingVerification: 0,
        exclusionGroups: [],
        ...empty,
      },
    };
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const path = new URL((input instanceof Request ? input : new Request(input)).url).pathname;
      if (path.endsWith(`/connection/${step}`)) {
        return Response.json({ error: { code, message } }, { status });
      }
      const answer = Object.entries(answers).find(([end]) => path.endsWith(end))?.[1];
      if (!answer) throw new Error(`unexpected ${path}`);
      return Response.json(answer);
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );

    await waitForLibrarySelection();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    fireEvent.change(screen.getByLabelText('Stash API key'), { target: { value: 'secret' } });
    fireEvent.click(screen.getByRole('button', { name: 'Test connection' }));
    await screen.findByText('Connected to Stash v0.31.1');
    await waitFor(() => expect(screen.getByLabelText('Stash folder')).toHaveValue('/old/media'));
    // Location sources load separately from the connection test; preview once the mapping has one.
    await waitFor(() => expect(screen.getByLabelText('Velvet location')).toHaveValue('source-1'));
    const previewButton = screen.getByRole('button', { name: 'Preview Stash migration' });
    await waitFor(() => expect(previewButton).toBeEnabled());
    // The preview reads the mapping through mutation options that update in an effect after
    // the render, so let the page settle before clicking.
    await settled();
    fireEvent.click(previewButton);
    if (step === 'apply') {
      await screen.findByText('Stash import preview');
      fireEvent.click(
        screen.getByLabelText('I understand these totals and want to import this exact plan.')
      );
      fireEvent.click(screen.getByRole('button', { name: 'Import from Stash' }));
    }
    expect(await screen.findByText(shown)).toBeInTheDocument();
    expect(screen.queryByText('secret detail')).not.toBeInTheDocument();
  });

  it('keeps Stash preview disabled until a folder is mapped to a Velvet location', async () => {
    let resolveSources: (response: Response) => void = () => undefined;
    const sourcesResponse = new Promise<Response>((resolve) => {
      resolveSources = resolve;
    });
    const planRequests: string[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input instanceof Request ? input : new Request(input);
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return Response.json({
          items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
          nextCursor: null,
        });
      }
      if (path === '/api/v1/libraries/library-1/sources') return sourcesResponse;
      if (path.endsWith('/connection/test')) {
        return Response.json({ version: 'v0.31.1', mediaRoots: ['/old/media'] });
      }
      if (path.endsWith('/connection/plan')) {
        planRequests.push(path);
        return Response.json(
          { error: { code: 'unexpected', message: 'unexpected' } },
          { status: 500 }
        );
      }
      throw new Error(`Unexpected request: ${request.method} ${path}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );

    await waitForLibrarySelection();
    fireEvent.click(screen.getByText('Migrate from Stash'));
    fireEvent.change(screen.getByLabelText('Stash API key'), { target: { value: 'secret' } });
    fireEvent.click(screen.getByRole('button', { name: 'Test connection' }));
    await screen.findByText('Connected to Stash v0.31.1');
    await waitFor(() => expect(screen.getByLabelText('Stash folder')).toHaveValue('/old/media'));

    // The connection is current but no Velvet location has loaded, so nothing can be previewed.
    const previewButton = screen.getByRole('button', { name: 'Preview Stash migration' });
    expect(screen.getByLabelText('Velvet location')).toHaveValue('');
    expect(previewButton).toBeDisabled();
    fireEvent.click(previewButton);
    expect(planRequests).toEqual([]);
    expect(screen.queryByText('Velvet could not prepare the Stash migration preview.')).toBeNull();

    resolveSources(
      Response.json({
        items: [
          {
            id: 'source-1',
            libraryId: 'library-1',
            name: 'Scenes',
            kind: 'filesystem',
            locator: '/media/scenes',
            enabled: true,
            createdAt: 'now',
            updatedAt: 'now',
          },
        ],
        nextCursor: null,
      })
    );
    await waitFor(() => expect(screen.getByLabelText('Velvet location')).toHaveValue('source-1'));
    await waitFor(() => expect(previewButton).toBeEnabled());
  });

  it('keeps preview evidence separate until explicit apply confirmation', async () => {
    let importCount = 0;
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input as Request;
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return new Response(
          JSON.stringify({
            items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          }),
          { headers: { 'Content-Type': 'application/json' } }
        );
      }
      importCount += 1;
      return new Response(
        JSON.stringify({
          applied: importCount > 1,
          resumed: false,
          sceneCount: 1,
          entityCount: 2,
          imageCount: 0,
          galleryCount: 0,
          conflicts: [{ kind: 'scene', id: 'scene-1', reason: 'Existing title' }],
          missingBlobSha256: [],
          resolvedLocations: 0,
          metadataLookupCount: 0,
        }),
        {
          headers: {
            'Content-Type': 'application/json',
            'X-Request-ID': `request-${importCount}`,
          },
        }
      );
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );
    await waitForLibrarySelection();
    uploadCatalog({ manifest: {}, scenes: [] });
    await screen.findByText('catalog.json');
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Preview import' })).not.toBeDisabled()
    );
    fireEvent.change(screen.getByLabelText('Source ID remaps'), {
      target: { value: 'source-old=source-new' },
    });
    fireEvent.change(screen.getByLabelText('Path prefix remaps'), {
      target: { value: 'old/path=new/path' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Preview import' }));
    expect(await screen.findByRole('heading', { name: 'Import preview' })).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Apply import' })).toBeDisabled();
    fireEvent.click(
      screen.getByLabelText('I reviewed this preview and want to apply these canonical changes.')
    );
    fireEvent.click(screen.getByRole('button', { name: 'Apply import' }));
    expect(await screen.findByRole('heading', { name: 'Import audit result' })).toBeTruthy();
    expect(screen.getByText(/request-2/)).toBeTruthy();
    expect(screen.getByText(/Existing title/)).toBeTruthy();
    const request = fetchMock.mock.calls.at(-1)?.[0] as Request;
    await expect(request.json()).resolves.toMatchObject({
      sourceRemap: { 'source-old': 'source-new' },
      pathRemap: { 'old/path': 'new/path' },
    });
  });

  it('discards preview confirmation when the target library changes', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input as Request;
        if (new URL(request.url).pathname === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [
                { id: 'library-1', name: 'One', createdAt: 'now', updatedAt: 'now' },
                { id: 'library-2', name: 'Two', createdAt: 'now', updatedAt: 'now' },
              ],
              nextCursor: null,
            })
          );
        }
        return new Response(
          JSON.stringify({
            applied: false,
            resumed: false,
            sceneCount: 0,
            entityCount: 0,
            imageCount: 0,
            galleryCount: 0,
            conflicts: [],
            missingBlobSha256: [],
            resolvedLocations: 0,
            metadataLookupCount: 0,
          })
        );
      })
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );
    await waitForLibrarySelection();
    uploadCatalog({ manifest: {}, scenes: [] });
    await screen.findByText('catalog.json');
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Preview import' })).not.toBeDisabled()
    );
    fireEvent.click(screen.getByRole('button', { name: 'Preview import' }));
    await screen.findByRole('heading', { name: 'Import preview' });
    fireEvent.click(
      screen.getByLabelText('I reviewed this preview and want to apply these canonical changes.')
    );
    fireEvent.change(screen.getByLabelText('Library'), { target: { value: 'library-2' } });
    expect(screen.queryByRole('button', { name: 'Apply import' })).toBeNull();
  });

  it('ignores an in-flight preview after the visible remaps change', async () => {
    let resolvePreview!: (response: Response) => void;
    const previewResponse = new Promise<Response>((resolve) => {
      resolvePreview = resolve;
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input as Request;
        if (new URL(request.url).pathname === '/api/v1/libraries') {
          return new Response(
            JSON.stringify({
              items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
              nextCursor: null,
            })
          );
        }
        return previewResponse;
      })
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );
    await waitForLibrarySelection();
    uploadCatalog({ manifest: {}, scenes: [] });
    await screen.findByText('catalog.json');
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Preview import' })).not.toBeDisabled()
    );
    fireEvent.change(screen.getByLabelText('Source ID remaps'), {
      target: { value: 'old=first' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Preview import' }));
    fireEvent.change(screen.getByLabelText('Source ID remaps'), {
      target: { value: 'old=second' },
    });
    resolvePreview(
      new Response(
        JSON.stringify({
          applied: false,
          resumed: false,
          sceneCount: 0,
          entityCount: 0,
          imageCount: 0,
          galleryCount: 0,
          conflicts: [],
          missingBlobSha256: [],
          resolvedLocations: 0,
          metadataLookupCount: 0,
        }),
        { headers: { 'Content-Type': 'application/json' } }
      )
    );

    await screen.findByRole('button', { name: 'Preview import' });
    expect(screen.queryByRole('heading', { name: 'Import preview' })).toBeNull();
  });

  it('does not allow export replacement while a preview is pending', async () => {
    let resolvePreview!: (response: Response) => void;
    const previewResponse = new Promise<Response>((resolve) => {
      resolvePreview = resolve;
    });
    const fetchMock = vi.fn(async (input: RequestInfo | URL) => {
      const request = input as Request;
      const path = new URL(request.url).pathname;
      if (path === '/api/v1/libraries') {
        return new Response(
          JSON.stringify({
            items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          })
        );
      }
      return previewResponse;
    });
    vi.stubGlobal('fetch', fetchMock);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <CatalogTransferAdmin />
      </QueryClientProvider>
    );
    await waitForLibrarySelection();
    uploadCatalog({ manifest: {}, scenes: [] });
    await screen.findByText('catalog.json');
    await waitFor(() =>
      expect(screen.getByRole('button', { name: 'Preview import' })).not.toBeDisabled()
    );
    fireEvent.click(screen.getByRole('button', { name: 'Preview import' }));
    expect(screen.getByRole('button', { name: 'Download catalog backup' })).toBeDisabled();
    resolvePreview(
      new Response(
        JSON.stringify({
          applied: false,
          resumed: false,
          sceneCount: 0,
          entityCount: 0,
          imageCount: 0,
          galleryCount: 0,
          conflicts: [],
          missingBlobSha256: [],
          resolvedLocations: 0,
          metadataLookupCount: 0,
        }),
        { headers: { 'Content-Type': 'application/json' } }
      )
    );
    await screen.findByRole('heading', { name: 'Import preview' });
    expect(screen.getByRole('button', { name: 'Download catalog backup' })).not.toBeDisabled();
  });
});
