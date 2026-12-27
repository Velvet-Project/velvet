import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../../test/TanStackRouterTestProvider';
import VerticalShelf from '../VerticalShelf';

const state = vi.hoisted(() => ({ history: [] as { id: string }[], list: vi.fn() }));
vi.mock('../../../../app/context/SettingsProvider', () => ({
  useSettings: () => ({ contentCategory: 'all', watchedSceneVisibility: 'hide' }),
}));
vi.mock('../../../../platform/settings/entityExclusions', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../../../platform/settings/entityExclusions')>()),
  filterScenesByExcludedEntities: (scenes: unknown[]) => scenes,
}));
vi.mock('../../../../app/context/ClientPolicyProvider', () => ({
  useScopedClientPolicy: () => ({ imagesAllowed: true }),
}));
vi.mock('../../../../app/context/PersistentMiniPlayerProvider', () => ({
  usePersistentMiniPlayer: () => ({ clearSession: () => {}, activateSession: () => {} }),
}));
vi.mock('../../../../hooks/useSessionHistory', () => ({
  useSessionHistory: () => ({ history: state.history }),
}));
vi.mock('../../../../components/CanonicalSceneCard', () => ({
  default: (p: { scene: { id: string }; onPlayVertical: (id: string) => void }) => (
    <button
      type="button"
      onClick={() => p.onPlayVertical(p.scene.id)}
    >{`Play ${p.scene.id}`}</button>
  ),
}));
vi.mock('../../../../platform/velvet/canonicalScenesSdk', () => ({
  listCanonicalScenes: state.list,
}));
vi.mock('../../../../platform/velvet/canonicalSceneQueries', () => ({
  canonicalSceneQueryOptions: (id: string) => ({
    queryKey: ['scene', id],
    queryFn: async () => ({
      id,
      contentType: 'scene',
      library: { id: 'library-1' },
      editions: [
        {
          id: 'e',
          presentations: [
            {
              id: 'p',
              kind: 'flat',
              stereoLayout: 'mono',
              renditions: [
                {
                  id: 'r',
                  durationMs: 90000,
                  width: 720,
                  height: 1280,
                  availability: [{ available: true }],
                },
              ],
            },
          ],
        },
      ],
    }),
  }),
}));
vi.mock('../../../playback/useScenePlayback', () => ({
  useScenePlayback: () => ({ ready: true, startSeconds: 0 }),
}));
vi.mock('../../../../components/CanonicalPlaybackPlayer', () => ({
  default: (p: { sceneId: string }) => <video data-testid="playing" data-id={p.sceneId} />,
}));

it('plays on into the second page while each view is recorded', async () => {
  state.list.mockImplementation(async (_library: string, cursor: string | null) => ({
    items: (cursor ? ['c', 'd'] : ['a', 'b']).map((id) => ({
      id,
      title: id,
      libraryId: 'library-1',
      contentType: 'scene',
      isVr: false,
      width: 1080,
      height: 1920,
    })),
    total: 4,
    nextCursor: cursor ? null : 'second',
  }));
  const client = new QueryClient();
  const tree = () => (
    <QueryClientProvider client={client}>
      <TanStackRouterTestProvider>
        <VerticalShelf libraryId="library-1" displayed={new Set()} feed={[]} feedback={[]} />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );
  const page = render(tree());
  fireEvent.click(await screen.findByRole('button', { name: 'Play a' }));
  for (const id of ['a', 'b', 'c', 'd']) {
    await waitFor(() => expect(screen.getByTestId('playing').dataset.id).toBe(id));
    state.history = [...state.history, { id }];
    page.rerender(tree());
    expect(screen.getByTestId('playing').dataset.id).toBe(id);
    if (id !== 'd') {
      const next = screen.getByRole('button', { name: 'Next' });
      await waitFor(() => expect(next).toBeEnabled());
      fireEvent.click(next);
    }
  }
  expect(state.list.mock.calls.map(([, cursor]) => cursor)).toEqual([null, 'second']);
});
