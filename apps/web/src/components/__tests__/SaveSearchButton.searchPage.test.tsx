import React from 'react';
import { I18nProvider } from '@lingui/react';
import { i18n } from '@lingui/core';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { beforeEach, describe, expect, it, vi } from 'vitest';

import SaveSearchButton from '../SaveSearchButton';
import { captureCatalogSearch } from '../../modules/browse/savedSearchState';

const server = vi.hoisted(() => ({ searchPage: true, put: vi.fn() }));

vi.mock('../../platform/velvet/savedSearchesSdk', () => ({
  savedSearchesAvailable: async () => true,
  searchSavedSearchesAvailable: async () => server.searchPage,
  listSavedSearches: async () => [],
  putSavedSearch: async (...args: unknown[]) => server.put(...args),
  deleteSavedSearch: async () => undefined,
  newSavedSearchId: () => 'search-1',
}));
vi.mock('@tanstack/react-router', async (original) => ({
  ...(await original<typeof import('@tanstack/react-router')>()),
  Link: ({ children }: { children: React.ReactNode }) => <a href="/collection">{children}</a>,
}));

const captured = captureCatalogSearch(
  {
    query: 'harbor',
    kind: 'scene',
    sort: 'name',
    direction: 'desc',
    qMode: 'prefix',
    description: 'any',
    library: 'lib-1',
  },
  { contentCategory: 'gay' }
);

const save = async () => {
  render(
    <QueryClientProvider
      client={
        new QueryClient({
          defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
        })
      }
    >
      <I18nProvider i18n={i18n}>
        <SaveSearchButton captured={captured} />
      </I18nProvider>
    </QueryClientProvider>
  );
  fireEvent.click(await screen.findByRole('button', { name: 'Save search' }));
  fireEvent.click(screen.getByRole('button', { name: 'Save' }));
  await waitFor(() => expect(server.put).toHaveBeenCalledTimes(1));
  return server.put.mock.calls[0][1];
};

describe('saving the search page', () => {
  beforeEach(() => {
    server.put.mockReset();
    server.put.mockResolvedValue({});
  });

  it('saves the search page where the server stores it', async () => {
    server.searchPage = true;
    expect(await save()).toEqual({
      name: '“harbor” · Gay',
      page: 'search',
      query: 'harbor',
      filters: captured.filters,
    });
  });

  it('saves a Scenes search where the server cannot store the search page', async () => {
    server.searchPage = false;
    expect(await save()).toEqual({
      name: '“harbor” · Gay',
      page: 'scenes',
      query: 'harbor',
      filters: { contentCategory: 'gay', library: 'lib-1' },
    });
  });
});
