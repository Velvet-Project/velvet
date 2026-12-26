import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

import GeneratedAssetsAdmin from '../GeneratedAssetsAdmin';

const asset = {
  id: 'asset-1',
  libraryId: 'library-1',
  blobId: 'blob-1',
  type: 'thumbnail',
  generatorVersion: 'thumbnail-v1',
  identityDigest: 'a'.repeat(64),
  status: 'failed',
  checksum: '',
  jobId: 'job-1',
  parameters: { width: 640, height: 360, timestampMs: 0 },
  sizeBytes: 0,
  attemptCount: 1,
  error: { code: 'software_generation_failed', message: 'Generation failed.' },
  staleAt: null,
  completedAt: null,
  createdAt: '2026-08-11T12:00:00Z',
  updatedAt: '2026-08-11T12:01:00Z',
  attempts: [
    {
      id: 'attempt-1',
      jobId: 'job-1',
      executor: 'nvidia',
      capabilityKey:
        'nvidia:gpu-a:thumbnail:aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa',
      status: 'failed',
      attempt: 1,
      error: { code: 'executor_failed', message: 'Hardware failed; software fallback was used.' },
      startedAt: '2026-08-11T12:00:00Z',
      completedAt: '2026-08-11T12:00:30Z',
    },
  ],
};

describe('GeneratedAssetsAdmin', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('shows lifecycle state and queues generation and regeneration without exposing paths', async () => {
    const requests: Array<{ url: string; method: string }> = [];
    const fetchMock = vi.fn(async (input: RequestInfo | URL, init?: RequestInit) => {
      const url = new URL(
        input instanceof Request ? input.url : String(input),
        window.location.origin
      );
      const method = input instanceof Request ? input.method : (init?.method ?? 'GET');
      requests.push({ url: url.href, method });
      if (url.pathname === '/api/v1/system/media-capabilities') {
        return new Response(
          JSON.stringify({
            items: [
              {
                key: 'software:default:thumbnail:unprobed',
                deviceId: 'default',
                backend: 'software',
                operation: 'thumbnail',
                packaged: true,
                visible: true,
                usable: true,
                healthy: true,
                eligible: true,
                reasonCodes: null,
              },
            ],
          }),
          { headers: { 'Content-Type': 'application/json' } }
        );
      }
      if (url.pathname === '/api/v1/libraries') {
        return new Response(
          JSON.stringify({
            items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          }),
          { headers: { 'Content-Type': 'application/json' } }
        );
      }
      if (url.pathname.endsWith('/generated-assets') && method === 'GET') {
        return new Response(JSON.stringify({ items: [asset] }), {
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.pathname.endsWith('/generated-assets/asset-1') && method === 'GET') {
        return new Response(JSON.stringify(asset), {
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.pathname.endsWith('/generated-assets/thumbnails')) {
        return new Response(JSON.stringify({ asset, job: { id: 'job-2' } }), {
          status: 202,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.pathname.endsWith('/generated-assets/seek')) {
        return new Response(JSON.stringify({ asset, job: { id: 'job-seek' } }), {
          status: 202,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      if (url.pathname.endsWith('/generated-assets/asset-1/regenerate')) {
        return new Response(JSON.stringify({ asset, job: { id: 'job-3' } }), {
          status: 202,
          headers: { 'Content-Type': 'application/json' },
        });
      }
      throw new Error(`Unexpected request ${method} ${url.pathname}`);
    });
    vi.stubGlobal('fetch', fetchMock);
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <GeneratedAssetsAdmin />
      </QueryClientProvider>
    );

    expect(await screen.findByRole('option', { name: 'Main' })).toBeTruthy();
    expect(await screen.findByRole('cell', { name: 'software' })).toBeTruthy();
    expect(await screen.findByRole('cell', { name: 'Failed' })).toBeTruthy();
    fireEvent.click(screen.getByRole('button', { name: 'Details' }));
    expect(await screen.findByText('Hardware failed; software fallback was used.')).toBeTruthy();
    expect(screen.queryByText(/storage|\/media/i)).toBeNull();
    fireEvent.change(screen.getByLabelText('Source blob ID'), { target: { value: 'blob-2' } });
    fireEvent.click(screen.getByRole('button', { name: 'Generate Thumbnail' }));
    await waitFor(() =>
      expect(requests.some((request) => request.url.endsWith('/generated-assets/thumbnails'))).toBe(
        true
      )
    );
    fireEvent.change(screen.getByLabelText('Asset type'), { target: { value: 'heatmap' } });
    fireEvent.change(screen.getByLabelText('Source blob ID'), { target: { value: 'blob-2' } });
    fireEvent.change(screen.getByLabelText('Rendition ID'), {
      target: { value: 'rendition-2' },
    });
    fireEvent.click(screen.getByRole('button', { name: 'Generate Seek heatmap' }));
    await waitFor(() =>
      expect(requests.some((request) => request.url.endsWith('/generated-assets/seek'))).toBe(true)
    );
    fireEvent.click(screen.getByRole('button', { name: 'Regenerate' }));
    await waitFor(() =>
      expect(
        requests.some((request) => request.url.endsWith('/generated-assets/asset-1/regenerate'))
      ).toBe(true)
    );
  });

  it('says a seek video regeneration waits for background processing', async () => {
    const seekVideo = { ...asset, id: 'asset-seek', type: 'seek_video', attempts: [] };
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: RequestInfo | URL) => {
        const url = new URL(
          input instanceof Request ? input.url : String(input),
          window.location.origin
        );
        const json = (body: unknown) =>
          new Response(JSON.stringify(body), { headers: { 'Content-Type': 'application/json' } });
        if (url.pathname === '/api/v1/system/media-capabilities') return json({ items: [] });
        if (url.pathname === '/api/v1/libraries') {
          return json({
            items: [{ id: 'library-1', name: 'Main', createdAt: 'now', updatedAt: 'now' }],
            nextCursor: null,
          });
        }
        if (url.pathname.endsWith('/generated-assets')) return json({ items: [seekVideo] });
        throw new Error(`Unexpected request ${url.pathname}`);
      })
    );
    const queryClient = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    render(
      <QueryClientProvider client={queryClient}>
        <GeneratedAssetsAdmin />
      </QueryClientProvider>
    );
    expect(await screen.findByText('Seek video')).toBeTruthy();
    expect(screen.getByRole('button', { name: 'Regenerate' }).getAttribute('title')).toMatch(
      /background lane.*background processing allows/
    );
    // The request form never offers a seek video: it has its own route.
    expect(screen.queryByRole('option', { name: 'Seek video' })).toBeNull();
  });
});
