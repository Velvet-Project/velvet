import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import CatalogEntitiesAdmin from '../CatalogEntitiesAdmin';

const renderPage = () => {
  const queryClient = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  return render(
    <QueryClientProvider client={queryClient}>
      <CatalogEntitiesAdmin />
    </QueryClientProvider>
  );
};

describe('CatalogEntitiesAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('creates and edits a canonical identity in the selected library', async () => {
    const library = {
      id: 'library-1',
      name: 'Main Collection',
      createdAt: '2026-08-10T12:00:00Z',
      updatedAt: '2026-08-10T12:00:00Z',
    };
    const entity = {
      id: 'tag-1',
      libraryId: library.id,
      kind: 'tag',
      name: 'Feature',
      description: '',
      parentId: null,
      createdAt: '2026-08-10T12:00:00Z',
      updatedAt: '2026-08-10T12:00:00Z',
    };
    let currentEntity = entity;
    const catalogItems: (typeof entity)[] = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const request = input instanceof Request ? input : new Request(String(input), init);
      const url = new URL(request.url).pathname + new URL(request.url).search;
      if (url.startsWith('/api/v1/libraries?')) {
        return new Response(JSON.stringify({ items: [library], nextCursor: null }));
      }
      if (url.includes('/entities?kind=tag&limit=50')) {
        return new Response(
          JSON.stringify({ items: catalogItems, total: catalogItems.length, nextCursor: null })
        );
      }
      if (url.endsWith('/entities') && request.method === 'POST') {
        catalogItems.push(currentEntity);
        return new Response(JSON.stringify(currentEntity), { status: 201 });
      }
      if (url.endsWith('/entities/tag-1') && request.method === 'PATCH') {
        currentEntity = { ...currentEntity, name: 'Updated feature' };
        catalogItems[0] = currentEntity;
        return new Response(JSON.stringify(currentEntity));
      }
      if (url.endsWith('/entities/tag-1/metadata?field=name')) {
        return new Response(JSON.stringify({ claims: [], resolution: null, overrideHistory: [] }));
      }
      if (url.endsWith('/entities/tag-1')) {
        return new Response(
          JSON.stringify({
            entity: currentEntity,
            parent: null,
            children: [],
            scenes: [],
            markers: [],
            childCount: 0,
            sceneCount: 0,
            markerCount: 0,
            externalAliasCount: 0,
            metadataClaimCount: 0,
            externalAliases: [],
            metadataClaims: [],
          })
        );
      }
      return new Response(JSON.stringify({ items: [], total: 0, nextCursor: null }));
    });
    vi.stubGlobal('fetch', fetchMock);

    renderPage();
    expect(screen.getByText('Manual catalog corrections').closest('details')).not.toHaveAttribute(
      'open'
    );
    fireEvent.click(screen.getByText('Manual catalog corrections'));
    await screen.findByRole('option', { name: 'Main Collection' });
    fireEvent.change(screen.getByLabelText('Entity type'), { target: { value: 'tag' } });
    expect(await screen.findByText('No tags yet.')).toBeTruthy();

    fireEvent.change(screen.getByLabelText('Name'), { target: { value: 'Feature' } });
    fireEvent.click(screen.getByRole('button', { name: 'Add' }));
    expect(await screen.findByRole('button', { name: 'Feature' })).toBeTruthy();
    expect(
      await screen.findByText('0 related scenes · 0 markers · 0 children · 0 metadata claims')
    ).toBeTruthy();
    expect(await screen.findByText('No provider evidence for this field.')).toBeTruthy();

    fireEvent.change(screen.getByLabelText('Edit name'), {
      target: { value: 'Updated feature' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Save' }));

    await waitFor(() =>
      expect(
        fetchMock.mock.calls.some(
          ([request]) => request instanceof Request && request.method === 'PATCH'
        )
      ).toBe(true)
    );
    const patchRequest = fetchMock.mock.calls
      .map(([request]) => request)
      .find(
        (request): request is Request => request instanceof Request && request.method === 'PATCH'
      );
    await expect(patchRequest?.clone().json()).resolves.toEqual({ name: 'Updated feature' });
    expect(await screen.findByRole('button', { name: 'Updated feature' })).toBeTruthy();

    fireEvent.change(screen.getByLabelText('Parent'), { target: { value: 'tag-1' } });
    fireEvent.change(screen.getByLabelText('Entity type'), { target: { value: 'performer' } });
    fireEvent.change(screen.getByLabelText('Entity type'), { target: { value: 'tag' } });
    await screen.findByRole('button', { name: 'Updated feature' });
    expect(screen.getByLabelText('Parent')).toHaveValue('');
  });
});
