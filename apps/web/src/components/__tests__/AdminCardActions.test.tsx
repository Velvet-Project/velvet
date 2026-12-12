import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, expect, it, vi } from 'vitest';
import AdminCardActions from '../AdminCardActions';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

const mocks = vi.hoisted(() => ({
  user: { roles: ['admin'] },
  navigate: vi.fn(),
  queue: vi.fn(),
  close: vi.fn(),
}));

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ user: mocks.user }),
}));
vi.mock('@tanstack/react-router', () => ({ useNavigate: () => mocks.navigate }));
vi.mock('../../platform/admin/metadataQueries', () => ({ queueSceneMetadataRefresh: mocks.queue }));
beforeEach(() => {
  mocks.user.roles = ['admin'];
  vi.clearAllMocks();
});

const show = (contentType: 'film' | 'scene', libraryId = 'library-b') => {
  const client = new QueryClient();
  const scene = { id: 'title', libraryId, contentType } as CanonicalSceneListItem;
  render(
    <QueryClientProvider client={client}>
      <AdminCardActions scene={scene} close={mocks.close} />
    </QueryClientProvider>
  );
  return client;
};

it('exposes no metadata actions to viewers or cards without a library', () => {
  show('film', '');
  mocks.user.roles = ['viewer'];
  show('scene');
  expect(screen.queryByRole('button')).toBeNull();
  expect(mocks.queue).not.toHaveBeenCalled();
});

it.each(['film', 'scene'] as const)(
  'opens the corresponding %s editor tab without refreshing providers',
  async (kind) => {
    const user = userEvent.setup();
    show(kind);
    for (const [label, hash] of Object.entries({
      'Edit metadata': 'details',
      'Change artwork': 'artwork',
      'Match item': 'metadata',
      'View file information': 'info',
    })) {
      await user.click(screen.getByRole('button', { name: label }));
      expect(mocks.navigate).toHaveBeenLastCalledWith(
        expect.objectContaining({
          to: `/${kind}/$id/edit`,
          params: { id: 'title' },
          hash,
        })
      );
    }
    expect(mocks.queue).not.toHaveBeenCalled();
  }
);

it.each(['film', 'scene'] as const)(
  'refreshes only the selected %s and signals rejected refreshes',
  async (kind) => {
    const client = show(kind);
    mocks.queue
      .mockResolvedValueOnce({ accepted: ['title'] })
      .mockResolvedValueOnce({ accepted: [] });
    const user = userEvent.setup();
    const button = screen.getByRole('button', { name: 'Refresh metadata' });
    await user.click(button);
    await waitFor(() => expect(mocks.close).toHaveBeenCalledOnce());
    expect(mocks.queue).toHaveBeenCalledWith(
      client,
      'library-b',
      ['title'],
      expect.any(String),
      expect.any(Object)
    );
    expect(mocks.queue.mock.calls[0][4].isFilm()).toBe(kind === 'film');
    await user.click(button);
    expect(await screen.findByRole('alert')).toBeVisible();
    expect(mocks.close).toHaveBeenCalledOnce();
  }
);
