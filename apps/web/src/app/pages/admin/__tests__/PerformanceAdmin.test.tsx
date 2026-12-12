import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import PerformanceAdmin from '../PerformanceAdmin';

const summary = (window: string) => ({
  window,
  generatedAt: '2026-10-05T12:00:00Z',
  journeys: [
    {
      journey: 'app_ready',
      platform: 'web',
      count: 42,
      p50Ms: 812,
      p75Ms: 1040.4,
      p95Ms: 2210,
    },
    {
      journey: 'play_first_frame',
      platform: 'ios',
      count: 3,
      p50Ms: null,
      p75Ms: null,
      p95Ms: null,
    },
    {
      journey: 'scene_open',
      platform: 'web',
      count: 9,
      p50Ms: 300,
      p75Ms: 410,
      p95Ms: 900,
      serverP75Ms: 120,
    },
  ],
});

const startup = {
  generatedAt: '2026-10-05T12:00:00Z',
  capacity: 512,
  sampleCount: 11,
  stages: [
    { stage: 'session_to_pipeline', count: 11, p50Ms: 40, p75Ms: 55, p95Ms: 90 },
    { stage: 'session_to_first_served', count: 11, p50Ms: 600, p75Ms: 750, p95Ms: 1300 },
  ],
};

const renderAdmin = () =>
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <PerformanceAdmin />
    </QueryClientProvider>
  );

describe('PerformanceAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('keeps the journey and platform visible with a disclosure for phone metrics', async () => {
    vi.stubGlobal('matchMedia', () => ({
      matches: true,
      addEventListener: vi.fn(),
      removeEventListener: vi.fn(),
    }));
    vi.stubGlobal('fetch', async (input: Request) =>
      input.url.includes('journey-timings')
        ? Response.json(summary('24h'))
        : new Response(null, { status: 404 })
    );
    renderAdmin();
    const table = await screen.findByRole('table', { name: 'Journey timings' });
    const row = within(table).getByRole('row', { name: /App ready/ });
    expect(within(row).getAllByRole('cell')).toHaveLength(3);
    expect(within(row).getByText('Web')).toBeVisible();
    fireEvent.click(within(row).getByText('Details'));
    expect(within(row).getByText('812 ms')).toBeVisible();
    expect(within(row).getByText('p50')).toBeVisible();
  });

  it('shows journey percentiles per platform, switches windows, and lists startup stages', async () => {
    const requested: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL((input as Request).url);
        requested.push(`${url.pathname}${url.search}`);
        if (url.pathname === '/api/v1/performance/journey-timings/summary') {
          return Response.json(summary(url.searchParams.get('window') ?? '24h'));
        }
        if (url.pathname === '/api/v1/performance/playback-startup') {
          return Response.json(startup);
        }
        return new Response(null, { status: 404 });
      })
    );

    renderAdmin();

    const journeys = await screen.findByRole('table', { name: 'Journey timings' });
    const appReady = within(journeys).getByRole('row', { name: /App ready/ });
    expect(
      within(appReady)
        .getAllByRole('cell')
        .map((cell) => cell.textContent)
    ).toEqual(['App ready', 'Web', '42', '812 ms', '1,040 ms', '2,210 ms', '—']);
    const sparse = within(journeys).getByRole('row', { name: /Play to first frame/ });
    expect(within(sparse).getAllByRole('cell')[3].textContent).toBe('—');
    expect(
      within(within(journeys).getByRole('row', { name: /Scene open/ })).getAllByRole('cell')[6]
        .textContent
    ).toBe('120 ms');
    expect(requested).toContain('/api/v1/performance/journey-timings/summary?window=24h');

    fireEvent.change(screen.getByRole('combobox', { name: 'Time window' }), {
      target: { value: '7d' },
    });
    expect(await screen.findByText(/Showing the last 7 days\./)).toBeInTheDocument();
    expect(requested).toContain('/api/v1/performance/journey-timings/summary?window=7d');

    const stages = await screen.findByRole('table', { name: 'Server playback startup' });
    expect(
      within(stages).getByRole('row', { name: /Session to first segment served/ })
    ).toHaveTextContent('750 ms');
  });

  it('shows an error state when the server cannot produce the summaries', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        Response.json(
          { error: { code: 'internal', message: 'Summary unavailable.' } },
          { status: 500 }
        )
      )
    );

    renderAdmin();

    expect(await screen.findByText('Journey timings could not be loaded.')).toBeInTheDocument();
    expect(
      await screen.findByText('Playback startup stages are not available from this server.')
    ).toBeInTheDocument();
  });

  it('explains when the server has journey collection turned off', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL((input as Request).url);
        if (url.pathname === '/api/v1/performance/journey-timings/summary') {
          return Response.json(
            { code: 'performance_journeys_disabled', error: { message: 'Disabled.' } },
            { status: 404 }
          );
        }
        return Response.json(startup);
      })
    );

    renderAdmin();

    expect(await screen.findByText(/Journey timing collection is turned off/)).toBeInTheDocument();
    expect(screen.queryByRole('table', { name: 'Journey timings' })).not.toBeInTheDocument();
  });
});
