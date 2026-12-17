import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { describe, expect, it, vi } from 'vitest';

import PlaylistDetail from '../PlaylistDetail';
import { queryKeys } from '../../../platform/query/keys';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true }),
}));

vi.mock('../../context/SettingsProvider', () => ({
  useSettings: () => ({ thumbnailSize: 'medium', recommendationMode: 'smart' }),
}));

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
          scene: { id: 'hidden', title: 'Unavailable scene', paths: {} },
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
