import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import PlaybackDeliveryAdmin from '../PlaybackDeliveryAdmin';

const counts = (direct: number, remux: number, audioOnly: number, videoTranscode: number) => ({
  total: direct + remux + audioOnly + videoTranscode,
  direct,
  remux,
  audioOnly,
  videoTranscode,
});

const deliverySummary = (remembered: number) => ({
  generatedAt: '2026-11-13T12:00:00Z',
  rememberedDirectPlayFailures: remembered,
  windows: [
    {
      window: '24h',
      all: counts(23, 2, 1, 16),
      immersive: counts(20, 0, 0, 16),
      directPlayFallbacks: 1,
      topReasons: [
        { code: 'resolution_exceeds_client', count: 16 },
        { code: 'container_unsupported', count: 2 },
      ],
    },
    {
      window: '7d',
      all: counts(100, 5, 5, 40),
      immersive: counts(80, 0, 0, 40),
      directPlayFallbacks: 3,
      topReasons: [{ code: 'video_codec_unsupported', count: 30 }],
    },
  ],
});

const renderAdmin = () =>
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <PlaybackDeliveryAdmin />
    </QueryClientProvider>
  );

describe('PlaybackDeliveryAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('shows the direct/transcode share and top reasons, and clears remembered failures', async () => {
    let remembered = 4;
    const requests: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const request = input as Request;
        const url = new URL(request.url);
        requests.push(`${request.method} ${url.pathname}${url.search}`);
        if (url.pathname === '/api/v1/performance/playback-delivery') {
          return Response.json(deliverySummary(remembered));
        }
        if (url.pathname === '/api/v1/admin/playback/direct-play-failures') {
          const cleared = remembered;
          remembered = 0;
          return Response.json({ cleared });
        }
        return new Response(null, { status: 404 });
      })
    );

    renderAdmin();

    const table = await screen.findByRole('table', { name: 'Playback delivery' });
    const vrDay = within(table).getByRole('row', { name: /VR, last 24 hours/ });
    expect(vrDay).toHaveTextContent('36');
    expect(vrDay).toHaveTextContent('20 (56%)');
    expect(vrDay).toHaveTextContent('16 (44%)');
    const reasons = screen.getByRole('list', { name: 'Top transcode reasons, last 24 hours' });
    expect(within(reasons).getByText('Resolution above the client limit')).toBeInTheDocument();
    expect(within(reasons).getByText('16')).toBeInTheDocument();
    expect(screen.getByText(/4 remembered direct-play failures/)).toBeInTheDocument();

    fireEvent.click(screen.getByRole('button', { name: 'Forget direct-play failures' }));
    expect(await screen.findByText(/0 remembered direct-play failures/)).toBeInTheDocument();
    // Only the devices' failures: an encoder's overshoot memory is not a
    // direct-play failure and stays.
    expect(requests).toContain('DELETE /api/v1/admin/playback/direct-play-failures?scope=clients');
  });

  it('says when the server has no delivery statistics', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () => new Response(null, { status: 404 }))
    );
    renderAdmin();
    expect(
      await screen.findByText('Playback delivery statistics are not available from this server.')
    ).toBeInTheDocument();
  });

  it('names the transcode limit and network downshift reasons', async () => {
    const summary = deliverySummary(0);
    summary.windows[0].topReasons = [
      { code: 'transcode_resolution_limited', count: 3 },
      { code: 'network_downshift', count: 2 },
    ];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL((input as Request).url);
        if (url.pathname === '/api/v1/performance/playback-delivery') return Response.json(summary);
        return new Response(null, { status: 404 });
      })
    );
    renderAdmin();
    expect(await screen.findByText('Limited by the maximum transcode size')).toBeInTheDocument();
    expect(screen.getByText('Lowered for a slow network')).toBeInTheDocument();
  });
});
