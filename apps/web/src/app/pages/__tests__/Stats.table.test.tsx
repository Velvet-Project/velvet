import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { render, screen, within } from '@testing-library/react';
import userEvent from '@testing-library/user-event';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import Stats from '../Stats';
import { queryKeys } from '../../../platform/query/keys';

const statsPayload = {
  serverTime: '2026-06-01T12:00:00.000Z',
  uptime: 126,
  stats: {
    activeNow: 2,
    active5m: 2,
    active30m: 2,
    totalTracked: 2,
    byClient: { Jellyfin: 2 },
    byDevice: { Browser: 2 },
  },
  clients: [
    {
      client: 'Alpha',
      device: 'Browser',
      version: '1.0.0',
      ip: '10.0.0.1',
      userId: 'user-alpha',
      requestCount: 2,
      lastPath: '/alpha',
      firstSeen: '2026-06-01T11:55:00.000Z',
      lastSeen: '2026-06-01T11:59:00.000Z',
      lastSeenAgo: '1m ago',
      activeDuration: '4m',
      userAgent: 'Alpha UA',
    },
    {
      client: 'Bravo',
      device: 'TV',
      version: '2.0.0',
      ip: '10.0.0.2',
      userId: 'user-bravo',
      requestCount: 12,
      lastPath: '/bravo',
      firstSeen: '2026-06-01T11:50:00.000Z',
      lastSeen: '2026-06-01T11:58:00.000Z',
      lastSeenAgo: '2m ago',
      activeDuration: '8m',
      userAgent: 'Bravo UA',
    },
  ],
};

const getClientRows = () => within(screen.getByRole('table')).getAllByRole('row').slice(1);

const renderStats = (queryClient = new QueryClient()) =>
  render(
    <QueryClientProvider client={queryClient}>
      <Stats />
    </QueryClientProvider>
  );

describe('Stats connected clients table', () => {
  beforeEach(() => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({
        ok: true,
        json: async () => statsPayload,
      }))
    );
  });

  it('sorts connected clients by request count through the Requests header', async () => {
    const user = userEvent.setup();

    renderStats();

    expect(await screen.findByText('Alpha')).toBeTruthy();
    expect(getClientRows()[0]).toHaveTextContent('Alpha');

    await user.click(screen.getByRole('button', { name: 'Sort by Requests' }));

    expect(getClientRows()[0]).toHaveTextContent('Bravo');
    expect(getClientRows()[1]).toHaveTextContent('Alpha');
    const header = screen.getByRole('columnheader', { name: 'Requests' });
    expect(header).toHaveAttribute('aria-sort', 'descending');
    await user.click(within(header).getByRole('button'));
    expect(header).toHaveAttribute('aria-sort', 'ascending');
    expect(getClientRows()[0]).toHaveTextContent('Alpha');
    expect(getClientRows()[1]).toHaveTextContent('Bravo');
  });

  it('renders fresh cached stats without a second lifecycle fetch', () => {
    const queryClient = new QueryClient();
    queryClient.setQueryData(queryKeys.jellyfinStats(), statsPayload);

    renderStats(queryClient);

    expect(screen.getByText('Alpha')).toBeInTheDocument();
    expect(fetch).not.toHaveBeenCalled();
  });

  it('shows the existing loading state while server activity is pending', () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(() => new Promise(() => {}))
    );

    renderStats();

    expect(screen.getByText('Loading server activity...')).toBeInTheDocument();
  });

  it('shows the existing request-failure state', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => ({ ok: false }))
    );

    renderStats();

    expect(await screen.findByText('We couldn’t load server activity.')).toBeInTheDocument();
  });
});
