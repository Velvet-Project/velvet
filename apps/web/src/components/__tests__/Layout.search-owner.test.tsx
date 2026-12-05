import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import Layout from '../Layout';

const fetchSearchSuggestions = vi.hoisted(() => vi.fn());

vi.mock('../../app/context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({ isAuthenticated: true, logout: vi.fn() }),
}));
vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({ vrFilter: 'all', setVRFilter: vi.fn() }),
}));
vi.mock('../PillNav', () => ({ default: () => <div data-testid="pill-nav" /> }));
vi.mock('../ContentCategoryDropdown', () => ({ default: () => null }));
vi.mock('../QuickSettingsDropdown', () => ({ default: () => null }));
vi.mock('../MobileTabBar', () => ({ default: () => null }));
vi.mock('../PersistentMiniPlayerOverlay', () => ({ default: () => null }));
vi.mock('../../modules/search/components/SearchResultArtwork', () => ({
  default: () => <div aria-hidden="true" />,
}));
vi.mock('../../modules/search/searchClient', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../modules/search/searchClient')>()),
  fetchSearchSuggestions,
}));
// Suggestions come from the default library.
vi.mock('../../platform/velvet/librarySelection', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../platform/velvet/librarySelection')>()),
  librariesQueryOptions: () => ({
    queryKey: ['velvet', 'libraries'],
    queryFn: async () => [{ id: 'library-1' }],
  }),
}));
vi.mock('../../platform/velvet/serverName', () => ({
  useServerDisplayName: (brandName: string) => brandName,
}));
vi.mock('../../config/runtime', () => ({
  configService: {
    getConfigSync: () => ({ VITE_APP_NAME: 'Velvet', VITE_DISABLE_AUTH: 'false' }),
  },
}));

type MediaListener = (event: { matches: boolean }) => void;

let viewportWidth = 1440;
const mediaListeners = new Map<MediaListener, string>();
const matchesQuery = (query: string) => {
  const min = query.match(/min-width:\s*(\d+)px/);
  const max = query.match(/max-width:\s*(\d+)px/);
  return (!min || viewportWidth >= Number(min[1])) && (!max || viewportWidth <= Number(max[1]));
};

const setViewport = (width: number) => {
  viewportWidth = width;
  act(() => {
    mediaListeners.forEach((query, listener) => listener({ matches: matchesQuery(query) }));
    window.dispatchEvent(new Event('resize'));
  });
};

const renderLayout = () =>
  render(
    <QueryClientProvider client={new QueryClient()}>
      <TanStackRouterTestProvider layout={<Layout />}>
        <div>Home</div>
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );

describe('Layout global search owner', () => {
  beforeEach(() => {
    viewportWidth = 1440;
    mediaListeners.clear();
    window.localStorage.clear();
    document.body.style.overflow = '';
    Element.prototype.scrollIntoView = vi.fn();
    fetchSearchSuggestions.mockReset();
    fetchSearchSuggestions.mockResolvedValue({
      scenes: [{ id: 'scene-1', title: 'Alpha scene' }],
      performers: [],
      studios: [],
      tags: [],
    });
    Object.defineProperty(window, 'matchMedia', {
      configurable: true,
      writable: true,
      value: vi.fn((query: string) => ({
        get matches() {
          return matchesQuery(query);
        },
        media: query,
        addEventListener: (_type: string, listener: MediaListener) => {
          mediaListeners.set(listener, query);
        },
        removeEventListener: (_type: string, listener: MediaListener) => {
          mediaListeners.delete(listener);
        },
        addListener: vi.fn(),
        removeListener: vi.fn(),
        dispatchEvent: vi.fn(),
      })),
    });
  });

  it('opens and focuses exactly one search input for one global open event', async () => {
    renderLayout();
    const banner = await screen.findByRole('banner');

    act(() => {
      window.dispatchEvent(new CustomEvent('openSearch'));
    });

    const inputs = within(banner).getAllByRole('combobox', { name: /search content/i });
    expect(inputs).toHaveLength(1);
    await waitFor(() => expect(inputs[0]).toHaveFocus());
  });

  it('uses unique panel and option ids that the combobox actually references', async () => {
    renderLayout();
    const banner = await screen.findByRole('banner');
    const input = within(banner).getByRole('combobox', { name: /search content/i });

    fireEvent.focus(input);
    fireEvent.change(input, { target: { value: 'alpha' } });
    await screen.findByText('Alpha scene');
    expect(fetchSearchSuggestions).toHaveBeenCalledTimes(1);

    const panelId = input.getAttribute('aria-controls');
    expect(panelId).toBeTruthy();
    expect(panelId).not.toBe('search-results-panel');
    expect(document.getElementById(panelId!)).toHaveAttribute('role', 'listbox');

    fireEvent.keyDown(input, { key: 'ArrowDown' });
    const activeId = input.getAttribute('aria-activedescendant');
    expect(activeId).toBeTruthy();
    expect(activeId).not.toMatch(/^search-item-/);
    expect(document.getElementById(activeId!)).toHaveAttribute('role', 'option');

    const ids = Array.from(document.querySelectorAll('[id]')).map((element) => element.id);
    expect(new Set(ids).size).toBe(ids.length);
  });

  it('keeps the draft across a viewport change and never locks scroll from a hidden copy', async () => {
    renderLayout();
    const banner = await screen.findByRole('banner');
    const desktopInput = within(banner).getByRole('combobox', { name: /search content/i });
    fireEvent.focus(desktopInput);
    fireEvent.change(desktopInput, { target: { value: 'draft text' } });

    setViewport(390);

    expect(document.body.style.overflow).toBe('hidden');
    const mobileInputs = screen.getAllByRole('combobox', { name: /search content/i });
    expect(mobileInputs).toHaveLength(1);
    expect(mobileInputs[0]).toHaveValue('draft text');

    fireEvent.keyDown(mobileInputs[0], { key: 'Escape' });
    expect(document.body.style.overflow).toBe('');

    setViewport(1440);
    expect(document.body.style.overflow).toBe('');
  });

  it('returns focus to the open-search initiator when the mobile search closes', async () => {
    setViewport(390);
    renderLayout();
    const banner = await screen.findByRole('banner');
    const opener = within(banner).getByRole('button', { name: /open search/i });

    opener.focus();
    fireEvent.click(opener);
    const input = await screen.findByRole('combobox', { name: /search content/i });
    fireEvent.keyDown(input, { key: 'Escape' });

    await waitFor(() => expect(opener).toHaveFocus());
  });
});
