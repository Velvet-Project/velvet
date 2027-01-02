import React from 'react';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { i18n } from '@lingui/core';
import { I18nProvider } from '@lingui/react';
import { afterEach, expect, it, vi } from 'vitest';

import MetadataLookupBacklog from '../MetadataLookupBacklog';

afterEach(() => vi.restoreAllMocks());

const backlog = {
  observedAt: '2026-11-13T09:00:00Z',
  metadataLookupsPaused: true,
  items: [
    {
      providerId: 'tt',
      key: 'timestamp.trade',
      name: 'Timestamp Trade',
      enabled: true,
      outboundEnabled: true,
      targets: 158720,
      overdue: 158164,
      oldestDueAt: '2026-10-23T00:00:00Z',
      fetched24h: 23,
      fetched7d: 7824,
      lastSuccessAt: '2026-11-13T08:00:00Z',
      lastErrorAt: '2026-11-12T08:00:00Z',
      lastErrorCode: 'rate_limited',
      hold: {
        until: '2026-11-13T12:00:00Z',
        active: true,
        reason: 'rate_limited',
        reasonAt: '2026-11-13T07:00:00Z',
        deferredTargets: 12,
      },
    },
    {
      providerId: 'tmdb',
      key: 'tmdb',
      name: 'TMDB Metadata 2',
      enabled: true,
      outboundEnabled: true,
      targets: 10,
      overdue: 0,
      fetched24h: 4,
      fetched7d: 9,
      lastSuccessAt: '2026-11-13T08:00:00Z',
      lastErrorAt: '2026-11-12T08:00:00Z',
      lastErrorCode: 'invalid_result',
      hold: { until: '2026-11-11T00:13:00Z', active: false, deferredTargets: 0 },
    },
  ],
};

it('shows each provider’s backlog, its hold and the metadata lookups pause', async () => {
  const requested: string[] = [];
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    requested.push(new URL(request.url).pathname);
    if (request.url.endsWith('/events')) {
      return Response.json({
        items: [
          ['a', 'run_requested', 0],
          ['a', 'run_completed', 2],
          ['b', 'run_failed', 3],
          ['c', 'run_requested', 4],
          ['c', 'run_requested', 5],
          ['c', 'run_completed', 9],
        ].map(([entityId, action, seconds]) => ({
          entityId,
          action,
          libraryId: 'library-1',
          providerId: 'tt',
          actor: 'system',
          detail: { code: 'rate_limited' },
          occurredAt: `2026-11-13T08:00:0${seconds}Z`,
        })),
      });
    }
    return Response.json(backlog);
  });
  if (!i18n.locale) {
    i18n.load('en', {});
    i18n.activate('en');
  }
  render(
    <I18nProvider i18n={i18n}>
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MetadataLookupBacklog
          providers={[
            { id: 'tmdb', libraryId: 'library-1', pluginId: 'app.velvetproject.metadata.tmdb' },
          ]}
          libraries={[{ id: 'library-1', name: 'Main' }]}
        />
      </QueryClientProvider>
    </I18nProvider>
  );
  const timestamp = (await screen.findByText('Timestamp Trade')).closest('li')!;
  expect(within(timestamp).getByText('Rate limited (429)')).toBeVisible();
  expect(within(timestamp).getByText('158,164 of 158,720')).toBeVisible();
  expect(within(timestamp).getByText('23 / 7,824')).toBeVisible();
  expect(
    within(timestamp).getByText('The service limited requests, so Velvet waits a minute.')
  ).toBeVisible();
  expect(within(timestamp).getByText('12 lookups wait for it to end')).toBeVisible();
  expect(screen.getByRole('button', { name: 'Lookup history for TMDB 2' })).toBeInTheDocument();
  const stash = screen.getByText('TMDB 2').closest('li')!;
  expect(within(stash).getByText('Successful')).toBeVisible();
  expect(screen.getByRole('status')).toHaveTextContent('Metadata lookups are paused.');
  expect(requested).toEqual(['/api/v1/libraries/library-1/metadata/provider-backlog']);
  fireEvent.click(within(timestamp).getByRole('button', { name: /Lookup history/ }));
  expect(within(timestamp).getByText('0.96 / hour')).toBeVisible();
  expect(await screen.findByText('Median lookup time: 2,000 ms (1 timed)')).toBeVisible();
  expect(screen.getByText('Recent events: 6 · Rate limits: 1')).toBeVisible();
  expect(requested.at(-1)).toBe('/api/v1/libraries/library-1/metadata/providers/tt/events');
  fireEvent.click(within(stash).getByRole('button', { name: /Lookup history/ }));
  expect(within(timestamp).getByRole('button', { name: /Lookup history/ })).toHaveAttribute(
    'aria-expanded',
    'false'
  );
  expect(within(stash).getByText('invalid_result')).toBeVisible();
  expect(within(stash).getByText(/Ended/)).toBeVisible();
});
