import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import ProcessingQueue from '../ProcessingQueue';
import LibraryProcessingAdmin from '../LibraryProcessingAdmin';

afterEach(() => vi.unstubAllGlobals());

it('retries one failed thumbnail through the asset endpoint without rescanning', async () => {
  const fetchMock = vi.fn(
    async (request: Request) =>
      new Response(
        JSON.stringify(
          request.method === 'POST'
            ? {}
            : {
                inspections: { pending: 0, running: 0, ready: 1, failed: 0 },
                thumbnails: { pending: 0, running: 0, ready: 0, failed: 1 },
                failures: [
                  {
                    kind: 'thumbnail',
                    id: 'asset-1',
                    code: 'generation_failed',
                    message: 'Thumbnail generation failed.',
                  },
                ],
              }
        )
      )
  );
  vi.stubGlobal('fetch', fetchMock);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <LibraryProcessingAdmin libraryId="library-1" />
    </QueryClientProvider>
  );
  expect(screen.getByRole('region', { name: 'Media processing' })).toHaveAttribute(
    'id',
    'media-processing'
  );
  expect(await screen.findByText('Media processing needs attention')).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Retry thumbnail asset-1' }));
  await waitFor(() =>
    expect(
      fetchMock.mock.calls.some(
        ([request]) =>
          request.method === 'POST' &&
          new URL(request.url).pathname ===
            '/api/v1/libraries/library-1/generated-assets/asset-1/regenerate'
      )
    ).toBe(true)
  );
  expect(fetchMock.mock.calls.filter(([request]) => request.method === 'POST')).toHaveLength(1);
  client.clear();
});

it('shows processing after inventory ends and retries only the selected failed item', async () => {
  const fetchMock = vi.fn(async (request: Request) => {
    if (request.method === 'POST') return new Response(null, { status: 202 });
    return new Response(
      JSON.stringify({
        inspections: { pending: 0, running: 0, ready: 2, failed: 1 },
        thumbnails: { pending: 1, running: 1, ready: 0, failed: 0 },
        failures: [
          {
            kind: 'inspection',
            id: 'blob-1',
            code: 'probe_failed',
            message: 'Media inspection failed. Check the source, then retry.',
          },
        ],
      })
    );
  });
  vi.stubGlobal('fetch', fetchMock);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <LibraryProcessingAdmin libraryId="library-1" />
    </QueryClientProvider>
  );
  expect(await screen.findByText('Thumbnails still processing')).toBeTruthy();
  expect(screen.getByRole('heading', { level: 2, name: 'Media processing' })).toBeTruthy();
  fireEvent.click(screen.getByText(/Review recent failures/));
  expect(screen.getByText(/Check that the file exists and is readable/)).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Retry inspection blob-1' }));
  await waitFor(() =>
    expect(
      fetchMock.mock.calls.some(
        ([request]) =>
          request.method === 'POST' &&
          new URL(request.url).pathname ===
            '/api/v1/libraries/library-1/processing/inspections/blob-1/retry'
      )
    ).toBe(true)
  );
  expect(fetchMock.mock.calls.filter(([request]) => request.method === 'POST')).toHaveLength(1);
  client.clear();
});

it('estimates from recent progress and resets when the queue changes or polling stalls', () => {
  const queue = (at: number, ready: number, total = 100) => (
    <ProcessingQueue
      label="Inspections"
      counts={{ running: 1, ready, failed: 0, pending: total - ready - 1 }}
      at={at}
    />
  );
  const { rerender } = render(queue(0, 10));
  rerender(queue(15000, 15));
  expect(screen.queryByText(/About/)).toBeNull();
  rerender(queue(30000, 20));
  expect(screen.getByText(/20 \/ min/)).toHaveTextContent('About 4 min left');
  rerender(queue(45000, 25, 200));
  expect(screen.queryByText(/About/)).toBeNull();
  rerender(queue(75000, 25, 200));
  expect(screen.getByText(/0 \/ min/)).toBeVisible();
  expect(screen.queryByText(/About/)).toBeNull();
  rerender(queue(200000, 60, 200));
  expect(screen.queryByText(/About/)).toBeNull();
});
