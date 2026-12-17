import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

import LibraryFingerprintsAdmin from '../LibraryFingerprintsAdmin';

afterEach(() => vi.unstubAllGlobals());

const job = (overrides: Record<string, unknown>) => ({
  id: 'job-1',
  libraryId: 'library-1',
  type: 'fingerprint_backfill',
  idempotencyKey: 'fingerprint_backfill:1',
  parentJobId: '',
  status: 'succeeded',
  progress: { current: 0, total: 0, unit: 'videos' },
  attempt: 1,
  maxAttempts: 3,
  cancellationRequestedAt: null,
  result: null,
  error: { code: '', message: '' },
  startedAt: null,
  completedAt: null,
  createdAt: '2026-10-15T00:00:00Z',
  updatedAt: '2026-10-15T00:00:00Z',
  subtasks: [],
  ...overrides,
});

const status = (overrides: Record<string, unknown> = {}) => ({
  libraryId: 'library-1',
  videos: 164_000,
  withFingerprint: 95_150,
  missing: 68_850,
  queueable: 1_204,
  queued: 66_000,
  running: 2,
  failed: 30_705,
  failedByReason: [
    { reason: 'software_generation_failed', count: 28_128 },
    { reason: 'cancelled', count: 2_334 },
    { reason: 'media_decode_failed', count: 243 },
  ],
  completedLast24Hours: 2_512,
  queueMissing: null,
  retryFailed: null,
  ...overrides,
});

const renderSection = (fetchMock: ReturnType<typeof vi.fn>) => {
  vi.stubGlobal('fetch', fetchMock);
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  render(
    <QueryClientProvider client={client}>
      <LibraryFingerprintsAdmin libraryId="library-1" />
    </QueryClientProvider>
  );
  return client;
};

const posts = (fetchMock: ReturnType<typeof vi.fn>) =>
  fetchMock.mock.calls
    .map(([request]) => request as Request)
    .filter((request) => request.method === 'POST')
    .map((request) => new URL(request.url).pathname);

it('shows fingerprint coverage, work, and failures by reason', async () => {
  const fetchMock = vi.fn(async () => new Response(JSON.stringify(status())));
  const client = renderSection(fetchMock);
  const section = await screen.findByRole('region', { name: 'Fingerprints' });
  await within(section).findByText('95,150');
  const value = (label: string) => within(section).getByText(label).nextElementSibling?.textContent;
  expect(value('With fingerprint')).toBe('95,150');
  expect(value('Missing')).toBe('68,850');
  expect(value('Queued')).toBe('66,000');
  expect(value('Running')).toBe('2');
  expect(value('Failed')).toBe('30,705');
  expect(value('Completed in the last 24 hours')).toBe('2,512');
  expect(
    within(section).getByText('Software generation failed').nextElementSibling?.textContent
  ).toBe('28,128');
  expect(within(section).getByText('cancelled')).toBeTruthy();
  expect(new URL((fetchMock.mock.calls[0][0] as Request).url).pathname).toBe(
    '/api/v1/libraries/library-1/fingerprints'
  );
  client.clear();
});

it('queues missing fingerprints only after confirming how many videos are affected', async () => {
  let current = status();
  const fetchMock = vi.fn(async (request: Request) => {
    if (request.method === 'POST') {
      current = status({
        queueMissing: job({
          status: 'running',
          progress: { current: 200, total: 1_204, unit: 'videos' },
        }),
      });
      return new Response(JSON.stringify({ job: current.queueMissing, created: true }), {
        status: 202,
      });
    }
    return new Response(JSON.stringify(current));
  });
  const client = renderSection(fetchMock);
  fireEvent.click(await screen.findByRole('button', { name: 'Queue all missing' }));
  expect(screen.getByText('Queue fingerprint jobs for 1,204 videos that have none?')).toBeTruthy();
  expect(posts(fetchMock)).toEqual([]);

  fireEvent.click(screen.getByRole('button', { name: 'Cancel' }));
  expect(screen.queryByText(/Queue fingerprint jobs for/)).toBeNull();
  expect(posts(fetchMock)).toEqual([]);

  fireEvent.click(screen.getByRole('button', { name: 'Queue all missing' }));
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }));
  await waitFor(() =>
    expect(posts(fetchMock)).toEqual(['/api/v1/libraries/library-1/fingerprints/queue-missing'])
  );
  expect(await screen.findByText('In progress: 200 of 1,204 checked')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Queue all missing' })).toBeDisabled();
  client.clear();
});

it('retries failed fingerprints after a confirm that states the count, and reports the result', async () => {
  let current = status({ failed: 1, failedByReason: [{ reason: 'cancelled', count: 1 }] });
  const fetchMock = vi.fn(async (request: Request) => {
    if (request.method === 'POST') {
      current = status({
        failed: 0,
        failedByReason: [],
        retryFailed: job({
          type: 'fingerprint_retry',
          progress: { current: 1, total: 1, unit: 'assets' },
          result: { examined: 1, queued: 1, skipped: 0 },
        }),
      });
      return new Response(JSON.stringify({ job: current.retryFailed, created: true }), {
        status: 202,
      });
    }
    return new Response(JSON.stringify(current));
  });
  const client = renderSection(fetchMock);
  fireEvent.click(await screen.findByRole('button', { name: 'Retry failed' }));
  expect(
    screen.getByText(
      'Requeue 1 failed fingerprint job, including canceled ones and ones past the automatic retry limit?'
    )
  ).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }));
  await waitFor(() =>
    expect(posts(fetchMock)).toEqual(['/api/v1/libraries/library-1/fingerprints/retry-failed'])
  );
  expect(await screen.findByText('Last run queued 1 job.')).toBeTruthy();
  expect(screen.getByRole('button', { name: 'Retry failed' })).toBeDisabled();
  client.clear();
});

it('disables actions with nothing to do and reports a failed start', async () => {
  const fetchMock = vi.fn(async (request: Request) =>
    request.method === 'POST'
      ? new Response(JSON.stringify({ error: { code: 'service_unavailable', message: 'x' } }), {
          status: 503,
        })
      : new Response(JSON.stringify(status({ queueable: 0 })))
  );
  const client = renderSection(fetchMock);
  expect(await screen.findByRole('button', { name: 'Queue all missing' })).toBeDisabled();
  fireEvent.click(screen.getByRole('button', { name: 'Retry failed' }));
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }));
  expect(
    await screen.findByText(
      'The fingerprint operation could not be started. Refresh the status and try again.'
    )
  ).toBeTruthy();
  client.clear();
});

it('confirms only eligible failures and sends the selected reason', async () => {
  const current = status({
    failed: 6,
    failedByReason: [
      { reason: 'source_unavailable', count: 3, deferred: 1 },
      { reason: 'media_damaged', count: 3, deferred: 0 },
    ],
  });
  const fetchMock = vi.fn(async (request: Request) =>
    Response.json(request.method === 'POST' ? { job: job({}), created: true } : current)
  );
  const client = renderSection(fetchMock);
  fireEvent.click(await screen.findByRole('button', { name: 'Retry eligible (2)' }));
  expect(screen.getByText(/Requeue 2 failed/)).toBeTruthy();
  fireEvent.click(screen.getByRole('button', { name: 'Confirm' }));
  await waitFor(() =>
    expect(fetchMock.mock.calls.find(([r]) => r.method === 'POST')?.[0].url).toContain(
      'retry-failed?reason=source_unavailable'
    )
  );
  client.clear();
});
