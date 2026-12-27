import React from 'react';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import type { ExcludedEntities } from '../../../platform/settings/entityExclusions';
import CanonicalScenes from '../CanonicalScenes';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));
const blocked = vi.hoisted(() => ({ current: {} as ExcludedEntities }));
vi.mock('../../context/SettingsProvider', async (importOriginal) => {
  const original = await importOriginal<typeof import('../../context/SettingsProvider')>();
  return {
    ...original,
    useSettings: () => ({ ...original.useSettings(), excludedEntities: blocked.current }),
  };
});

const libraryId = '00000000-0000-4000-8000-000000000001';
// Core's published bounds.
const BOUNDS = {
  excludeSceneId: 200,
  excludePerformerId: 50,
  excludeStudioId: 50,
  excludeTagId: 50,
};

describe('Scenes for a viewer with more blocks than a read takes', () => {
  const answers: number[] = [];
  beforeEach(() => {
    answers.length = 0;
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
      const url = new URL(input instanceof Request ? input.url : String(input), location.origin);
      if (url.pathname === '/api/v1/libraries')
        return Response.json({
          items: [{ id: libraryId, name: 'Main library' }],
          nextCursor: null,
        });
      if (url.pathname === `/api/v1/libraries/${libraryId}/scenes`) {
        const refused = Object.entries(BOUNDS).some(
          ([name, bound]) => url.searchParams.getAll(name).length > bound
        );
        answers.push(refused ? 400 : 200);
        return refused
          ? Response.json({ code: 'invalid_request', message: 'too many' }, { status: 400 })
          : Response.json({ items: [], nextCursor: null, total: 0 });
      }
      return new Response(null, { status: 404 });
    });
  });
  afterEach(() => vi.restoreAllMocks());

  it('loads, and the filter panel says which blocks do not work', async () => {
    const list = (name: string, count: number) =>
      Array.from({ length: count }, (_, index) => ({
        id: `00000000-0000-4000-8000-${name}${String(index).padStart(11, '0')}`,
        name: `${name} ${index + 1}`,
      }));
    blocked.current = {
      scenes: list('a', 201),
      performers: list('b', 51),
      studios: list('c', 50),
      tags: list('d', 49),
    };
    const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
    render(
      <QueryClientProvider client={client}>
        <SettingsProvider>
          <SurfaceProvider>
            <TanStackRouterTestProvider initialEntries={['/scenes']}>
              <CanonicalScenes />
            </TanStackRouterTestProvider>
          </SurfaceProvider>
        </SettingsProvider>
      </QueryClientProvider>
    );

    await screen.findByText('No canonical scenes match this view.');
    await waitFor(() => expect(new Set(answers)).toEqual(new Set([200])));

    fireEvent.click(screen.getByRole('button', { name: 'Filters' }));
    const panel = await screen.findByRole('dialog', { name: 'Filters' });
    expect(await within(panel).findByLabelText('Hide performer')).toBeDisabled();
    expect(within(panel).getByLabelText('Hide performer')).toHaveAccessibleDescription(
      /^Performers: 51 blocked/
    );
    expect(within(panel).getByLabelText('Hide studio')).toBeDisabled();
    expect(within(panel).getByLabelText('Hide tag')).toBeEnabled();
    // Filtering by a performer is not limited by the blocks.
    expect(within(panel).getByLabelText('Performer')).toBeEnabled();
    expect(within(panel).getByText(/^Performers: 51 blocked/)).toHaveTextContent(
      'Not working there: b 51.'
    );
    expect(within(panel).getByText(/^Studios: you can block up to 50/)).toBeVisible();
    expect(within(panel).queryByText(/^Tags: /)).toBeNull();
  });
});
