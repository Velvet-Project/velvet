import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { SFWContacts, SFWLabels, SFWSenders } from '../MailDirectory';

const blocked = (name: string) => [{ id: `${name}-1`, name }];
vi.mock('../../../context/SettingsProvider', () => ({
  useSettings: () => ({
    vrFilter: 'all',
    excludedEntities: {
      scenes: [],
      performers: blocked('performer'),
      studios: blocked('studio'),
      tags: blocked('tag'),
    },
  }),
}));
vi.mock('../../../../components/sfw/SFWContext', () => ({
  useSFWSearch: () => ({ searchQuery: '' }),
}));
vi.mock('../../../../platform/velvet/librarySelection', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../../platform/velvet/librarySelection')>()),
  getDefaultLibraryId: async () => 'library-1',
}));

afterEach(() => vi.restoreAllMocks());

describe('the lists of discreet mode', () => {
  it.each([
    ['performer', SFWContacts, '/entity-directory/summary'],
    ['studio', SFWSenders, '/entity-directory/summary'],
    ['tag', SFWLabels, '/entity-directory'],
  ])('leave out what is blocked and come by name: %s', async (kind, List, path) => {
    const requests: URL[] = [];
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      requests.push(new URL(input instanceof Request ? input.url : String(input), location.origin));
      return Response.json({
        items: [
          {
            id: 'left',
            name: 'Left over',
            description: 'Its description',
            sceneCount: 3,
            artworkState: 'missing',
            artworkUrl: '',
          },
        ],
        total: 1,
      });
    });
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <List />
      </QueryClientProvider>
    );
    expect(await screen.findByText('Left over')).toBeInTheDocument();
    if (kind === 'tag') expect(screen.getByText('Its description')).toBeInTheDocument();
    expect(requests).toHaveLength(1);
    expect(requests[0].pathname).toBe(`/api/v1/libraries/library-1${path}`);
    expect(Object.fromEntries(requests[0].searchParams)).toEqual({
      kind,
      sort: 'name',
      direction: 'asc',
      limit: '50',
      excludeEntityId: `${kind}-1`,
    });
  });

  it.each([
    ['performer', SFWContacts],
    ['studio', SFWSenders],
    ['tag', SFWLabels],
  ])('start again when the place in the list has expired: %s', async (_kind, List) => {
    // As after 15 minutes, or a change to the catalog: the first cursor is no longer good.
    const cursors: Array<string | null> = [];
    let firstPages = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
      const cursor = url.searchParams.get('cursor');
      cursors.push(cursor);
      if (cursor === 'cursor-1')
        return Response.json(
          { error: { code: 'directory_cursor_expired', message: 'read it again' } },
          { status: 409 }
        );
      const item = (name: string) => ({ id: name, name, description: '', sceneCount: 1 });
      if (cursor) return Response.json({ items: [item('Second page')], total: 2 });
      firstPages += 1;
      return Response.json({
        items: [item('First page')],
        total: 2,
        nextCursor: `cursor-${firstPages}`,
      });
    });
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <List />
      </QueryClientProvider>
    );
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    await waitFor(() => expect(cursors).toEqual([null, 'cursor-1', null]));
    expect(await screen.findByText('First page')).toBeInTheDocument();
    expect(screen.queryByRole('alert')).toBeNull();
    fireEvent.click(await screen.findByRole('button', { name: 'Load more' }));
    expect(await screen.findByText('Second page')).toBeInTheDocument();
    expect(cursors).toEqual([null, 'cursor-1', null, 'cursor-2']);
  });
});
