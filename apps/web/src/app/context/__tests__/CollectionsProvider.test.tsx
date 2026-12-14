import React from 'react';
import { QueryClientProvider } from '@tanstack/react-query';
import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import { queryClient } from '../../../platform/query/client';
import { CollectionsProvider, useCollectionsAvailability } from '../CollectionsProvider';

const settings = vi.hoisted(() => ({ recommendationMode: 'off' }));
const session = vi.hoisted(() => ({ isLoading: false, initialUserDataPending: false }));
vi.mock('../SessionAuthProvider', () => ({
  useSessionAuth: () => session,
}));
vi.mock('../SettingsProvider', () => ({ useSettings: () => settings }));

const Consumer = () => {
  const { available, isLoading, initializing } = useCollectionsAvailability();
  return (
    <output aria-busy={initializing}>
      {isLoading ? 'loading' : available ? 'available' : 'unavailable'}
    </output>
  );
};
const view = () => (
  <QueryClientProvider client={queryClient}>
    <CollectionsProvider>
      <Consumer />
    </CollectionsProvider>
  </QueryClientProvider>
);

beforeEach(() => {
  queryClient.clear();
  session.isLoading = false;
  settings.recommendationMode = 'off';
});
afterEach(() => {
  cleanup();
  queryClient.clear();
  vi.restoreAllMocks();
});

it('waits for identity even when collections are already available', async () => {
  session.isLoading = true;
  vi.spyOn(globalThis, 'fetch').mockImplementation(async () =>
    Response.json({ userData: { enabled: true, available: true } })
  );
  const mounted = render(view());
  expect(await screen.findByText('available')).toHaveAttribute('aria-busy', 'true');
  session.isLoading = false;
  mounted.rerender(view());
  expect(screen.getByText('available')).toHaveAttribute('aria-busy', 'false');
});

it('shares optional activation and browser personalization availability through the collection context', async () => {
  let enabled: boolean | undefined = false;
  let available = false;
  vi.spyOn(globalThis, 'fetch').mockImplementation(async () =>
    Response.json({ userData: { enabled, available } })
  );
  const mounted = render(view());
  expect(await screen.findByText('unavailable')).toBeInTheDocument();

  // Browser-only activation exposes collections without granting server persistence.
  enabled = true;
  await act(async () => {
    await queryClient.invalidateQueries();
  });
  expect(await screen.findByText('available')).toBeInTheDocument();

  enabled = false;
  await act(async () => {
    await queryClient.invalidateQueries();
  });
  expect(await screen.findByText('unavailable')).toBeInTheDocument();

  settings.recommendationMode = 'local';
  mounted.rerender(view());
  expect(await screen.findByText('available')).toBeInTheDocument();
  settings.recommendationMode = 'off';
  mounted.rerender(view());
  // Older servers expose storage authority without an activation field.
  enabled = undefined;
  available = true;
  await act(async () => {
    await queryClient.invalidateQueries();
  });
  await waitFor(() => expect(screen.getByText('available')).toBeInTheDocument());
});
