import React from 'react';
import { render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../../test/TanStackRouterTestProvider';
import type { ExcludedEntities } from '../../../../platform/settings/entityExclusions';
import VerticalShelf from '../VerticalShelf';

const state = vi.hoisted(() => ({
  settings: {} as Record<string, unknown>,
  history: [] as { id: string }[],
  scenes: [] as unknown[],
  list: vi.fn(),
}));
vi.mock('../../../../app/context/SettingsProvider', () => ({ useSettings: () => state.settings }));
vi.mock('../../../../app/context/ClientPolicyProvider', () => ({
  useScopedClientPolicy: () => ({ imagesAllowed: true }),
}));
vi.mock('../../../../hooks/useSessionHistory', () => ({
  useSessionHistory: () => ({ history: state.history }),
}));
vi.mock('../../../../components/CanonicalSceneCard', () => ({
  default: ({ scene }: { scene: { title: string } }) => <span>{scene.title}</span>,
}));
vi.mock('../../../../platform/velvet/canonicalScenesSdk', () => ({
  listCanonicalScenes: state.list,
}));

const list = (type: string, count: number) =>
  Array.from({ length: count }, (_, index) => ({
    id: `${type}-${index}`,
    name: `${type} ${index}`,
  }));
const portrait = (id: string, links: object = {}) => ({
  id,
  title: id,
  libraryId: 'library-1',
  contentType: 'scene',
  isVr: false,
  width: 1080,
  height: 1920,
  studios: [],
  performers: [],
  tags: [],
  ...links,
});

describe('Verticals on Home for a viewer with more blocks than a read takes', () => {
  beforeEach(() => {
    const excludedEntities: ExcludedEntities = {
      scenes: list('scenes', 201),
      performers: list('performers', 51),
      studios: list('studios', 51),
      tags: list('tags', 51),
    };
    state.settings = { contentCategory: 'all', watchedSceneVisibility: 'show', excludedEntities };
    state.history = [];
    state.list.mockReset().mockImplementation(async () => ({
      items: [
        portrait('allowed', { performers: [{ id: 'other', name: 'Other' }] }),
        portrait('scenes-200'),
        portrait('by performer', { performers: list('performers', 51).slice(50) }),
        portrait('by studio', { studios: list('studios', 51).slice(50) }),
        portrait('by tag', { tags: list('tags', 51).slice(50) }),
        portrait('watched'),
      ],
      total: 6,
      nextCursor: null,
    }));
  });

  const shown = async () => {
    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider>
          <VerticalShelf libraryId="library-1" displayed={new Set()} feed={[]} feedback={[]} />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );
    await screen.findByText('allowed');
    return screen.getAllByRole('listitem').map((item) => item.textContent);
  };

  it('shows none of the scenes past the limits', async () => {
    expect(await shown()).toEqual(['allowed', 'watched']);
  });

  it('hides watched scenes the blocked ones left no room for', async () => {
    state.settings.watchedSceneVisibility = 'hide';
    state.history = [{ id: 'watched' }];
    expect(await shown()).toEqual(['allowed']);
  });
});
