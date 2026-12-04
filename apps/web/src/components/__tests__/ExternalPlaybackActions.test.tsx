import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import ExternalPlaybackActions from '../ExternalPlaybackActions';

afterEach(() => vi.restoreAllMocks());

function mount() {
  return render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <ExternalPlaybackActions
        sceneId="scene"
        viewerId="viewer"
        selection={{
          editionId: 'edition',
          presentationId: 'presentation',
          renditionId: 'rendition',
          xrMode: 'theater',
        }}
      />
    </QueryClientProvider>
  );
}

it('offers no launch action for an absent or disabled integration', async () => {
  const fetch = vi.spyOn(globalThis, 'fetch').mockResolvedValue(Response.json({ items: [] }));
  mount();
  await waitFor(() => expect(fetch).toHaveBeenCalled());
  expect(screen.queryByRole('button')).not.toBeInTheDocument();
});

it('authorizes the selected rendition, exposes a real native link, and revokes only on explicit stop', async () => {
  const calls: Array<{ method: string; path: string; body?: unknown }> = [];
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request = input instanceof Request ? input : new Request(String(input), init);
    const path = new URL(request.url).pathname;
    calls.push({
      method: request.method,
      path,
      body: request.method === 'POST' ? await request.json() : undefined,
    });
    if (request.method === 'POST')
      return Response.json(
        {
          id: 'grant',
          launchUrl: 'deovr://https://velvet.test/api/v1/playback-grants/opaque/video.json',
          expiresAt: new Date(Date.now() + 3600000).toISOString(),
        },
        { status: 201 }
      );
    if (request.method === 'DELETE') return new Response(null, { status: 204 });
    if (path === '/api/v1/external-playback') return Response.json({ items: [] });
    return Response.json({ items: [{ id: 'app.velvetproject.protocol.deovr', name: 'DeoVR' }] });
  });
  const mounted = mount();
  fireEvent.click(await screen.findByRole('button', { name: 'Play in DeoVR' }));
  const link = await screen.findByRole('link', { name: 'Open DeoVR' });
  expect(link).toHaveAttribute(
    'href',
    'deovr://https://velvet.test/api/v1/playback-grants/opaque/video.json'
  );
  expect(link).toHaveAttribute('rel', 'noreferrer');
  expect(calls.find((call) => call.method === 'POST')).toEqual({
    method: 'POST',
    path: '/api/v1/scenes/scene/external-playback',
    body: {
      targetId: 'app.velvetproject.protocol.deovr',
      editionId: 'edition',
      presentationId: 'presentation',
      renditionId: 'rendition',
      xrMode: 'theater',
    },
  });
  fireEvent.click(screen.getByRole('button', { name: 'Stop external playback' }));
  await screen.findByRole('button', { name: 'Play in DeoVR' });
  expect(calls.filter((call) => call.method === 'DELETE')).toHaveLength(1);
  fireEvent.click(screen.getByRole('button', { name: 'Play in DeoVR' }));
  await screen.findByRole('link', { name: 'Open DeoVR' });
  mounted.unmount();
  expect(calls.filter((call) => call.method === 'DELETE')).toHaveLength(1);
});

it('keeps Web playback available after an unsupported launch without showing raw server errors', async () => {
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const request = input as Request;
    return request.method === 'POST'
      ? Response.json(
          { error: { code: 'external_media_unsupported', message: 'secret filesystem path' } },
          { status: 409 }
        )
      : Response.json({ items: [{ id: 'deovr', name: 'DeoVR' }] });
  });
  mount();
  fireEvent.click(await screen.findByRole('button', { name: 'Play in DeoVR' }));
  expect(await screen.findByRole('alert')).toHaveTextContent('Use Web playback');
  expect(screen.queryByText(/secret filesystem/)).not.toBeInTheDocument();
  expect(screen.queryByRole('link')).not.toBeInTheDocument();
});

it('recovers revocation handles after remount and announces stopping until the server confirms', async () => {
  let finish: () => void = () => {};
  let stopped = false;
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const request = input as Request;
    if (request.method === 'DELETE') {
      await new Promise<void>((resolve) => {
        finish = resolve;
      });
      stopped = true;
      return new Response(null, { status: 204 });
    }
    if (new URL(request.url).pathname === '/api/v1/external-playback')
      return Response.json({
        items: stopped
          ? []
          : [
              {
                id: 'previous-grant',
                targetId: 'deovr',
                sceneId: 'another-scene',
                expiresAt: new Date(Date.now() + 60000).toISOString(),
              },
            ],
      });
    return Response.json({ items: [{ id: 'deovr', name: 'DeoVR' }] });
  });
  mount();
  fireEvent.click(await screen.findByRole('button', { name: 'Stop external playback' }));
  expect(await screen.findByRole('status')).toHaveTextContent('Stopping external playback…');
  expect(screen.getByRole('button', { name: 'Stop external playback' })).toBeDisabled();
  await act(async () => finish());
  await waitFor(() =>
    expect(screen.queryByRole('button', { name: 'Stop external playback' })).not.toBeInTheDocument()
  );
  expect(screen.queryByRole('link')).not.toBeInTheDocument();
});
