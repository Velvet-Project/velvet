import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import MediaDevicesAdmin from '../MediaDevicesAdmin';

const graph = (operation: string, overrides: Record<string, unknown> = {}) => ({
  operation,
  decode: 'gpu',
  scale: 'gpu',
  crop: 'none',
  encode: 'cpu',
  encoderName: 'libx264',
  notes: [],
  probe: 'passed',
  probeDurationMs: 210,
  probedAt: '2026-11-14T10:00:00Z',
  quarantined: false,
  background: { path: 'gpu', reason: 'no_measurement', measurements: [] },
  ...overrides,
});

const devices = {
  items: [
    {
      deviceId: 'nvidia-0123456789ab',
      backend: 'nvidia',
      runtimeSelector: '0',
      allowed: true,
      backgroundPinned: false,
      backgroundExcluded: false,
      playbackRank: 1,
      paused: false,
      graphs: [
        graph('preview_segments', { scaler: 'scale_cuda' }),
        graph('sprite_tile', {
          scaler: 'scale_cuda',
          background: {
            path: 'cpu',
            reason: 'measured',
            measurements: [
              {
                sourceClass: 'h264-8bit-uhd',
                hardwareMs: 1672,
                softwareMs: 922,
                hardwareFailed: false,
                path: 'cpu',
                reason: 'software_faster',
                measuredAt: '2026-11-14T10:00:00Z',
              },
            ],
          },
        }),
        graph('stereo_eye_crop', {
          scaler: 'scale_cuda',
          crop: 'cpu',
          notes: [
            'crop: scale_cuda cannot crop; the eye is cropped on the CPU from the small frame',
          ],
        }),
        graph('playback_transcode', {
          scaler: 'scale_cuda',
          encode: 'gpu',
          encoderName: 'h264_nvenc',
          probe: 'failed',
          probeReason: 'probe_failed',
        }),
      ],
    },
    {
      deviceId: 'vaapi-fedcba987654',
      backend: 'vaapi',
      runtimeSelector: '/dev/dri/renderD128',
      allowed: true,
      backgroundPinned: false,
      backgroundExcluded: false,
      paused: true,
      pausedUntil: '2026-11-14T11:00:00Z',
      decodeLimits: [{ decodeClass: 'hevc_beyond_uhd', limit: 1, inUse: 1, playback: 1 }],
      graphs: [
        graph('phash_frame', {
          scale: 'cpu',
          encoderName: 'bmp',
          encode: 'none',
          probe: 'unprobed',
          probeDurationMs: undefined,
          probedAt: undefined,
          notes: ["scale: Stash's CPU scale is the fingerprint reference"],
        }),
      ],
    },
    {
      deviceId: 'qsv-00aa11bb22cc',
      backend: 'qsv',
      runtimeSelector: '/dev/dri/renderD129',
      allowed: true,
      backgroundPinned: false,
      backgroundExcluded: false,
      paused: false,
      graphs: [
        graph('preview_segments', {
          encode: 'gpu',
          encoderName: 'h264_qsv',
          encodeMode: 'low_power_on',
          encodeModeFailures: [{ mode: 'default', reason: 'encoder_open_failed' }],
        }),
        graph('playback_transcode', {
          encode: 'gpu',
          encoderName: 'hevc_qsv',
          probe: 'failed',
          encodeModeFailures: [
            { mode: 'default', reason: 'encoder_open_failed' },
            { mode: 'low_power_on', reason: 'probe_timeout' },
            { mode: 'low_power_off', reason: 'some_new_code' },
          ],
        }),
      ],
    },
    {
      deviceId: 'software',
      backend: 'software',
      allowed: true,
      backgroundPinned: false,
      backgroundExcluded: false,
      paused: false,
      graphs: [
        graph('sprite_tile', {
          decode: 'cpu',
          scale: 'cpu',
          encoderName: 'mjpeg',
          probe: 'not_required',
          probeDurationMs: undefined,
        }),
      ],
    },
  ],
  lostDevices: [
    { key: 'pci:0000:01:00.0/10de:2684', backend: 'nvidia', lastSeenAt: '2026-12-01T08:00:00Z' },
  ],
};

describe('MediaDevicesAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('lists every vendor device with its health, graph steps, CPU reasons and probes', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(
          input instanceof Request ? input.url : String(input),
          window.location.origin
        );
        if (url.pathname === '/api/v1/system/media-devices') {
          return new Response(JSON.stringify(devices), {
            headers: { 'Content-Type': 'application/json' },
          });
        }
        throw new Error(`Unexpected request ${url.pathname}`);
      })
    );
    render(
      <QueryClientProvider
        client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
      >
        <MediaDevicesAdmin />
      </QueryClientProvider>
    );

    const nvidia = await screen.findByRole('article', { name: 'NVIDIA (CUDA / NVENC)' });
    expect(within(nvidia).getByText('Preferred for playback')).toBeInTheDocument();
    expect(within(nvidia).getByText('Failed (probe_failed)')).toBeInTheDocument();
    expect(within(nvidia).getByText('h264_nvenc')).toBeInTheDocument();
    expect(within(nvidia).getByText(/scale_cuda cannot crop/)).toBeInTheDocument();
    expect(
      within(nvidia).getByText('h264-8bit-uhd: GPU 1672 ms, CPU 922 ms → CPU (CPU faster)')
    ).toBeInTheDocument();
    expect(within(nvidia).getAllByText('no measurement yet (CPU)').length).toBeGreaterThan(0);

    const vaapi = screen.getByRole('article', { name: 'VAAPI (Intel or AMD on Linux)' });
    expect(within(vaapi).getByText(/Paused after a stall until/)).toBeInTheDocument();
    // An Intel GPU decodes one HEVC source beyond 4K at a time.
    expect(
      within(vaapi).getByText(/HEVC above 4096×2304 pixels: at most 1 at a time, 1 decoding now/)
    ).toBeInTheDocument();
    expect(within(nvidia).queryByText(/at most .* at a time/)).not.toBeInTheDocument();
    expect(within(vaapi).getByText('/dev/dri/renderD128')).toBeInTheDocument();
    expect(within(vaapi).getByText('Not probed yet')).toBeInTheDocument();
    expect(within(vaapi).getByText(/fingerprint reference/)).toBeInTheDocument();

    // The mode the encoder's probe proved, and quietly each mode refused before it.
    const qsv = screen.getByRole('article', { name: 'Intel Quick Sync' });
    expect(within(qsv).getByText('Runs in low-power mode')).toBeInTheDocument();
    expect(
      within(qsv).getByText('Refused first: default mode (the encoder would not open)')
    ).toHaveClass('text-pearl-500');
    expect(
      within(qsv).getByText(
        'No mode passed: default mode (the encoder would not open), low-power mode (the probe timed out), full-power mode (some_new_code)'
      )
    ).toBeInTheDocument();
    expect(within(nvidia).queryByText(/Runs in/)).toBeNull();

    const cpu = screen.getByRole('article', { name: 'CPU (software)' });
    expect(within(cpu).getByText('Not required')).toBeInTheDocument();
    expect(within(cpu).getByText('Sprite tiles')).toBeInTheDocument();
  });

  it('warns about lost GPUs and re-probes on request', async () => {
    const requests: string[] = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
        const request = input instanceof Request ? input : new Request(String(input), init);
        const url = new URL(request.url, window.location.origin);
        requests.push(`${request.method} ${url.pathname}`);
        if (url.pathname === '/api/v1/system/media-devices/probes' && request.method === 'POST') {
          return new Response(null, { status: 202 });
        }
        if (url.pathname === '/api/v1/system/media-devices') {
          return new Response(JSON.stringify(devices), {
            headers: { 'Content-Type': 'application/json' },
          });
        }
        throw new Error(`Unexpected request ${url.pathname}`);
      })
    );
    render(
      <QueryClientProvider client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}>
        <MediaDevicesAdmin />
      </QueryClientProvider>
    );
    const warning = await screen.findByRole('alert');
    expect(warning).toHaveTextContent('pci:0000:01:00.0/10de:2684');
    fireEvent.click(screen.getByRole('button', { name: 'Re-probe GPUs' }));
    await waitFor(() =>
      expect(requests).toContain('POST /api/v1/system/media-devices/probes')
    );
    await waitFor(() =>
      expect(requests.filter((entry) => entry === 'GET /api/v1/system/media-devices').length).toBeGreaterThan(1)
    );
  });
});
