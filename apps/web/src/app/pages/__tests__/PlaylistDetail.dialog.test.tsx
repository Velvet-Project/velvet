import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { describe, expect, it, vi } from 'vitest';

import PlaylistDetail from '../PlaylistDetail';
import { queryKeys } from '../../../platform/query/keys';
import * as playlistQueries from '../../../platform/query/playlistQueryOptions';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true }),
}));

vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({ thumbnailSize: 'medium', recommendationMode: 'smart' }),
}));

vi.mock('../../../platform/query/playlistQueryOptions', { spy: true });

vi.mock('../../../components/SceneCard', () => ({
  default: ({ scene }: { scene: { title?: string } }) => <a href="#scene">{scene.title}</a>,
}));

const playlist = {
  id: 'weekend',
  name: 'Weekend picks',
  description: null,
  itemCount: 0,
  createdAt: 1_700_000_000,
  updatedAt: 1_700_000_000,
  items: [],
};

describe('PlaylistDetail delete confirmation', () => {
  it('lets the user dismiss the delete confirmation', async () => {
    const queryClient = new QueryClient();
    const user = userEvent.setup();
    queryClient.setQueryData(queryKeys.playlist('weekend'), playlist);

    render(
      <QueryClientProvider client={queryClient}>
        <TanStackRouterTestProvider initialEntries={['/playlist/weekend']}>
          <PlaylistDetail />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    await user.click(await screen.findByTitle('Delete list'));

    expect(
      await screen.findByRole('alertdialog', { name: 'Delete list confirmation' })
    ).toBeInTheDocument();

    await user.click(screen.getByRole('button', { name: 'Cancel' }));

    await waitFor(() => {
      expect(screen.queryByRole('alertdialog', { name: 'Delete list confirmation' })).toBeNull();
    });
  });
});

describe('PlaylistDetail Unavailable Entries', () => {
  it('shows an Unavailable Entry in place in the unavailable style, removable but not openable', async () => {
    const queryClient = new QueryClient();
    queryClient.setQueryData(queryKeys.playlist('weekend'), {
      ...playlist,
      itemCount: 2,
      items: [
        {
          id: 'hidden',
          unavailable: true,
          position: 0,
          addedAt: 1_700_000_000,
          scene: { id: 'hidden', title: '', unavailable: true, paths: {} },
        },
        {
          id: 'listed',
          sceneId: 'scene-a',
          position: 1,
          addedAt: 1_700_000_000,
          scene: { id: 'scene-a', title: 'Scene A', paths: {} },
        },
      ],
    });

    render(
      <QueryClientProvider client={queryClient}>
        <TanStackRouterTestProvider initialEntries={['/playlist/weekend']}>
          <PlaylistDetail />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    const unavailable = await screen.findByText('Unavailable scene');
    expect(screen.getByText('2 scenes')).toBeInTheDocument();
    expect(unavailable.closest('[inert]')).not.toBeNull();
    expect(screen.getByText('Scene A').closest('[inert]')).toBeNull();
    expect(screen.getAllByRole('button', { name: 'Remove scene from list' })).toHaveLength(2);
    expect(screen.getByRole('link', { name: /Play All/ })).toHaveAttribute(
      'href',
      expect.stringContaining('scene-a')
    );
  });
});

vi.mock('../ClipViewer', () => ({
  default: ({ items }: { items: { id: string }[] }) => (
    <div role="dialog">{items.map((item) => item.id).join(',')}</div>
  ),
}));

it('plays only vertical clips in saved order from a mixed list', async () => {
  const client = new QueryClient();
  const user = userEvent.setup();
  client.setQueryData(queryKeys.playlist('weekend'), {
    ...playlist,
    itemCount: 3,
    items: ['second', 'landscape', 'first'].map((id, position) => ({
      id,
      sceneId: id,
      position,
      scene: {
        id,
        title: id,
        libraryId: 'library',
        paths: {},
        hasVerticalClip: id !== 'landscape',
      },
    })),
  });
  render(
    <QueryClientProvider client={client}>
      <TanStackRouterTestProvider initialEntries={['/playlist/weekend']}>
        <PlaylistDetail />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
  await user.click(await screen.findByRole('button', { name: 'Play verticals' }));
  expect(await screen.findByRole('dialog')).toHaveTextContent('second,first');
});

describe('PlaylistDetail load errors', () => {
  const show = async (failure: Error) => {
    vi.spyOn(playlistQueries, 'playlistQueryOptions').mockReturnValue({
      queryKey: ['playlists', 'failing'],
      queryFn: () => Promise.reject(failure),
    } as never);
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <TanStackRouterTestProvider initialEntries={['/playlist/weekend']}>
          <PlaylistDetail />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    return (await screen.findByRole('heading')).textContent;
  };

  it('says that a missing list is gone', async () => {
    expect(await show(new playlistQueries.PlaylistMissingError('internal'))).toBe('List not found');
    expect(screen.getByText(/doesn't exist or has been deleted/)).toBeVisible();
  });

  it('replaces a cached list once a refetch finds it gone', async () => {
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    const queryKey = ['playlists', 'cached'];
    client.setQueryData(queryKey, playlist);
    vi.spyOn(playlistQueries, 'playlistQueryOptions').mockReturnValue({
      queryKey,
      queryFn: () => Promise.reject(new playlistQueries.PlaylistMissingError('internal')),
      staleTime: Infinity,
    } as never);
    render(
      <QueryClientProvider client={client}>
        <TanStackRouterTestProvider initialEntries={['/playlist/weekend']}>
          <PlaylistDetail />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    expect(await screen.findByRole('heading', { name: 'Weekend picks' })).toBeVisible();

    await client.invalidateQueries({ queryKey });

    expect(await screen.findByRole('heading', { name: 'List not found' })).toBeVisible();
    expect(screen.queryByText('Weekend picks')).toBeNull();
  });

  it('shows no internal message, and does not call the list deleted, when loading fails', async () => {
    expect(await show(new Error('internal'))).toBe('Couldn’t load this list — try refreshing');
    expect(screen.queryByText(/doesn't exist or has been deleted/)).toBeNull();
  });
});

describe('PlaylistDetail failed changes', () => {
  const open = async (list: object = playlist) => {
    vi.spyOn(console, 'error').mockImplementation(() => {});
    const client = new QueryClient();
    vi.spyOn(playlistQueries, 'playlistQueryOptions').mockReturnValue({
      queryKey: ['playlists', 'open'],
      queryFn: () => Promise.resolve(list),
    } as never);
    render(
      <QueryClientProvider client={client}>
        <TanStackRouterTestProvider initialEntries={['/playlist/weekend']}>
          <PlaylistDetail />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    await screen.findByRole('heading', { name: 'Weekend picks' });
    return userEvent.setup();
  };

  it('keeps the list and the edited name when saving fails', async () => {
    vi.spyOn(playlistQueries, 'updatePlaylist').mockRejectedValue(new Error('internal'));
    const user = await open();
    await user.click(screen.getByTitle('Edit list'));
    await user.type(screen.getByDisplayValue('Weekend picks'), ' 2');
    await user.click(screen.getByRole('button', { name: 'Save' }));

    expect(await screen.findByText('Couldn’t save your changes — try again')).toBeVisible();
    expect(screen.getByDisplayValue('Weekend picks 2')).toBeVisible();
    expect(screen.getByText('No scenes yet')).toBeVisible();
  });

  it('keeps the list and closes the question when deleting fails', async () => {
    vi.spyOn(playlistQueries, 'deletePlaylist').mockRejectedValue(new Error('internal'));
    const user = await open();
    await user.click(screen.getByTitle('Delete list'));
    await user.click(await screen.findByRole('button', { name: 'Delete' }));

    expect(await screen.findByText('Couldn’t delete this list — try again')).toBeVisible();
    expect(screen.getByRole('heading', { name: 'Weekend picks' })).toBeVisible();
    expect(screen.queryByRole('alertdialog')).toBeNull();
  });

  it('keeps the list and reports a failed reorder without waiting for the refetch', async () => {
    vi.spyOn(playlistQueries, 'reorderPlaylistItems').mockRejectedValue(new Error('internal'));
    vi.spyOn(playlistQueries, 'invalidatePlaylistCaches').mockReturnValue(new Promise(() => {}));
    await open({
      ...playlist,
      itemCount: 2,
      items: ['Scene A', 'Scene B'].map((title, position) => ({
        id: title,
        sceneId: title,
        position,
        addedAt: 1_700_000_000,
        scene: { id: title, title, paths: {} },
      })),
    });
    const card = (title: string) => screen.getByText(title).closest('[draggable]')!;
    fireEvent.dragStart(card('Scene A'), { dataTransfer: {} });
    fireEvent.dragOver(card('Scene B'));
    fireEvent.dragEnd(card('Scene A'));

    expect(await screen.findByRole('alert')).toHaveTextContent(
      'Couldn’t save the new order — try again'
    );
    expect(screen.getByText('Scene A')).toBeVisible();
    expect(screen.getByText('Scene B')).toBeVisible();
  });
});
