import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { useLocation } from '@tanstack/react-router';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import UnifiedSearch from '../UnifiedSearch';

vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({ contentCategory: 'all', excludedEntities: undefined }),
}));

const LocationProbe = () => {
  const location = useLocation();
  return <div data-testid="location-probe">{`${location.pathname}${location.searchStr}`}</div>;
};

describe('UnifiedSearch recent searches', () => {
  beforeEach(() => {
    window.localStorage.clear();
    window.localStorage.setItem('recentSearches', JSON.stringify(['Directors cut']));
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      writable: true,
      value: vi.fn().mockImplementation((query: string) => ({
        matches: false,
        media: query,
        onchange: null,
        addEventListener: vi.fn(),
        removeEventListener: vi.fn(),
        addListener: vi.fn(),
        removeListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    });
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ok: true,
        json: async () => ({ tags: [] }),
      }))
    );
  });

  it('opens the selected recent search through the search route', async () => {
    const user = userEvent.setup();

    render(
      <QueryClientProvider client={new QueryClient()}>
        <TanStackRouterTestProvider renderDirect initialEntries={['/']}>
          <UnifiedSearch />
          <LocationProbe />
        </TanStackRouterTestProvider>
      </QueryClientProvider>
    );

    await user.click(screen.getByRole('combobox', { name: /search content/i }));
    const recentSearchButton = (await screen.findByText('Directors cut')).closest('button');
    expect(recentSearchButton).not.toBeNull();
    await user.click(recentSearchButton!);

    await waitFor(() => {
      expect(screen.getByTestId('location-probe')).toHaveTextContent('/search?q=Directors+cut');
    });
  });
});
