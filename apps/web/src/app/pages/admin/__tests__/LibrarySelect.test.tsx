import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import { queryKeys } from '../../../../platform/query/keys';
import AssistedCurationAdmin from '../AssistedCurationAdmin';
import CatalogEntitiesAdmin from '../CatalogEntitiesAdmin';
import CatalogTransferAdmin from '../CatalogTransferAdmin';
import DedupeReviewAdmin from '../DedupeReviewAdmin';
import GeneratedAssetsAdmin from '../GeneratedAssetsAdmin';
import JobOperationsAdmin from '../JobOperationsAdmin';
import LibrarySelect from '../LibrarySelect';
import MediaProcessingTools from '../MediaProcessingTools';
import StorageLifecycleAdmin from '../StorageLifecycleAdmin';
import { processingMonitorQuery } from '../../../../platform/admin/processingControl';

vi.mock('../LibraryFingerprintsAdmin', () => ({ default: () => null }));
vi.mock('../BackgroundProcessorAdmin', () => ({ default: () => null }));
vi.mock('../PreviewGenerationAdmin', () => ({ default: () => null }));
vi.mock('../PreviewSamplingAdmin', () => ({ default: () => null }));
vi.mock('../MediaDevicesAdmin', () => ({ default: () => null }));

const library = (id: string, name: string) => ({ id, name, createdAt: 'now', updatedAt: 'now' });
const main = library('library-1', 'Main Library');
const archive = library('library-2', 'Archive');

const picker = () => screen.queryByRole('combobox', { name: 'Library', hidden: true });

const stubLibraries = (answer: () => Promise<Response>) =>
  vi.stubGlobal(
    'fetch',
    vi.fn((input: RequestInfo | URL) =>
      new URL((input as Request).url).pathname === '/api/v1/libraries'
        ? answer()
        : Promise.resolve(new Response('{}', { status: 503 }))
    )
  );
const listed = (...items: unknown[]) =>
  stubLibraries(async () => new Response(JSON.stringify({ items, nextCursor: null })));

const renderPage = (page: React.ReactElement) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(<QueryClientProvider client={client}>{page}</QueryClientProvider>);
  return client;
};
const loaded = (client: QueryClient) =>
  waitFor(() => expect(client.getQueryState(queryKeys.libraries())?.status).not.toBe('pending'));

describe('LibrarySelect', () => {
  afterEach(() => vi.unstubAllGlobals());

  describe.each([
    ['Assisted curation', AssistedCurationAdmin],
    ['Catalog entries', CatalogEntitiesAdmin],
    ['Import / export', CatalogTransferAdmin],
    ['Duplicate review', DedupeReviewAdmin],
    ['Generated assets', GeneratedAssetsAdmin],
    ['Activity', JobOperationsAdmin],
    ['Storage lifecycle', StorageLifecycleAdmin],
  ] as [string, React.ComponentType][])('on %s', (_name, Page) => {
    it('is absent while the list loads and with one library', async () => {
      listed(main);
      const client = renderPage(<Page />);
      expect(picker()).toBeNull();
      await loaded(client);
      expect(picker()).toBeNull();
    });

    it('offers every library when there are two', async () => {
      listed(main, archive);
      renderPage(<Page />);
      await waitFor(() => expect(picker()).toHaveValue('library-1'));
      fireEvent.change(picker()!, { target: { value: 'library-2' } });
      expect(picker()).toHaveValue('library-2');
    });

    it('is absent when the list could not be loaded', async () => {
      stubLibraries(async () => new Response('{}', { status: 503 }));
      await loaded(renderPage(<Page />));
      expect(picker()).toBeNull();
      expect(screen.queryByText(/libraries/i)).toBeNull();
    });
  });

  it('leaves a deleted library, also when that hides the picker', async () => {
    listed(main, archive);
    const client = renderPage(<JobOperationsAdmin />);
    await waitFor(() => expect(picker()).toHaveValue('library-1'));
    fireEvent.change(picker()!, { target: { value: 'library-2' } });
    const jobsAsked = () =>
      vi
        .mocked(fetch)
        .mock.calls.map(([input]) => new URL((input as Request).url).pathname)
        .filter((path) => path.endsWith('/jobs'));
    await waitFor(() => expect(jobsAsked().at(-1)).toContain('library-2'));

    act(() => client.setQueryData(queryKeys.libraries(), [main]));
    await waitFor(() => expect(picker()).toBeNull());
    await act(() => client.invalidateQueries());
    expect(jobsAsked().at(-1)).toContain('library-1');
  });

  it('keeps the selection while the list is unknown', () => {
    const onChange = vi.fn();
    const { rerender } = render(
      <LibrarySelect libraries={undefined} value="library-2" onChange={onChange} />
    );
    expect(picker()).toBeNull();
    rerender(<LibrarySelect libraries={[main, archive]} value="library-2" onChange={onChange} />);
    expect(picker()).toHaveValue('library-2');
    expect(onChange).not.toHaveBeenCalled();
  });
});

it.each([
  ['Background work', [main]],
  ['All libraries', [main, archive]],
])('heads the server totals with "%s"', (heading, libraries) => {
  const client = new QueryClient();
  client.setQueryData(queryKeys.libraries(), libraries);
  client.setQueryData(processingMonitorQuery().queryKey, {
    queued: 1,
    running: 0,
    failed: 0,
  } as never);
  render(
    <QueryClientProvider client={client}>
      <MediaProcessingTools libraryId="library-1" />
    </QueryClientProvider>
  );
  expect(screen.getByRole('heading', { name: heading })).toBeInTheDocument();
});
