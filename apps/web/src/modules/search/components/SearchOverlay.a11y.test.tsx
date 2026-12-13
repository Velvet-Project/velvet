import React from 'react';
import { createRef } from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import SearchOverlay from './SearchOverlay';
import { LinguiAppProvider, useAppLocale } from '../../../i18n/LinguiAppProvider';
import { dynamicActivate } from '../../../i18n/runtime';

vi.mock('../searchClient', () => ({ fetchTrendingSearchTags: async () => [] }));

const baseProps = {
  isOpen: true,
  query: 'abc',
  setQuery: vi.fn(),
  handleKeyDown: vi.fn(),
  selectedIndex: -1,
  isLoading: false,
  setIsOpen: vi.fn(),
  closeSearch: vi.fn(),
  suggestions: { scenes: [], performers: [], studios: [], tags: [] },
  hasResults: false,
  topResult: null,
  sceneBaseIndex: 0,
  performerBaseIndex: 0,
  studioBaseIndex: 0,
  navigate: vi.fn(),
  handleSearchAll: vi.fn(),
  panelRef: createRef<HTMLDivElement>(),
  recentSearches: [],
  removeSearch: vi.fn(),
  clearAll: vi.fn(),
};

beforeEach(async () => {
  window.localStorage.clear();
  await dynamicActivate('en');
});

describe('SearchOverlay accessibility', () => {
  it('keeps the input focused while recent searches load', async () => {
    const inputRef = createRef<HTMLInputElement>();
    const select = vi.fn();
    render(
      <SearchOverlay
        {...baseProps}
        isMobile={false}
        inputRef={inputRef}
        query=""
        recentSearches={['Fixture']}
        handleRecentSearchSelect={select}
      />
    );
    const input = screen.getByRole('combobox');
    input.focus();
    expect(screen.getByRole('status')).toHaveTextContent('Search suggestions ready');
    await act(() => vi.dynamicImportSettled());
    expect(input).toHaveFocus();
    await userEvent.click(screen.getByText('Fixture'));
    expect(select).toHaveBeenCalledWith('Fixture');
  });

  it('labels the desktop search combobox and announces empty results', () => {
    const inputRef = createRef<HTMLInputElement>();

    render(<SearchOverlay {...baseProps} isMobile={false} inputRef={inputRef} />);

    expect(screen.getByRole('combobox', { name: /search content/i })).toBeTruthy();
    expect(screen.getByRole('status')).toHaveTextContent('No results for “abc”');
  });

  it('names the pending search with one static, reduced-motion-safe status', () => {
    const inputRef = createRef<HTMLInputElement>();

    render(<SearchOverlay {...baseProps} isMobile={false} inputRef={inputRef} isLoading={true} />);

    const statuses = screen.getAllByRole('status');
    expect(statuses).toHaveLength(1);
    expect(statuses[0]).toHaveTextContent('Loading…');
    expect(statuses[0].querySelector('.animate-spin')).toHaveAttribute('aria-hidden', 'true');
  });

  it('labels the mobile search combobox', () => {
    const inputRef = createRef<HTMLInputElement>();

    render(<SearchOverlay {...baseProps} isMobile={true} inputRef={inputRef} />);

    expect(screen.getByRole('combobox', { name: /search content/i })).toBeTruthy();
  });

  it('updates the desktop placeholder when the app locale changes', async () => {
    const inputRef = createRef<HTMLInputElement>();
    const user = userEvent.setup();

    const Harness = () => {
      const { setLocale } = useAppLocale();

      return (
        <>
          <button type="button" onClick={() => void setLocale('es')}>
            Use Spanish
          </button>
          <SearchOverlay {...baseProps} isMobile={false} inputRef={inputRef} />
        </>
      );
    };

    render(
      <LinguiAppProvider>
        <Harness />
      </LinguiAppProvider>
    );

    expect(screen.getByPlaceholderText('Search... (⌘K)')).toBeTruthy();

    await user.click(screen.getByRole('button', { name: 'Use Spanish' }));

    await waitFor(() => {
      expect(screen.getByPlaceholderText('Buscar... (⌘K)')).toBeTruthy();
    });
  });
});
