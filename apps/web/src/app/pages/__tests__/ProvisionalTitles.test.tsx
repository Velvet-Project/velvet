import React from 'react';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import ProvisionalTitles from '../ProvisionalTitles';

const navigate = vi.hoisted(() => vi.fn());
vi.mock('@tanstack/react-router', () => ({ useNavigate: () => navigate }));

const title = { id: 'file.1234', title: 'Mountain Walk', sizeBytes: 4_500_000_000 };
function setup(status: () => Promise<Response>) {
  const fetcher = vi.spyOn(globalThis, 'fetch').mockImplementation(async (input) => {
    const request = input as Request;
    const path = new URL(request.url).pathname;
    if (path.endsWith('/provisional-titles')) {
      const query = new URL(request.url).searchParams.get('q');
      if (query === 'Acme')
        return Response.json({
          items: [
            {
              ...title,
              studioName: 'Acme',
              releaseYear: 2024,
              performerNames: ['Alex', 'Bo'],
              resolution: '2160p',
            },
          ],
          nextCursor: null,
        });
      return Response.json({ items: query ? [] : [title], nextCursor: null });
    }
    if (path.endsWith('/file.1234/play') && request.method === 'POST')
      return Response.json({ status: 'queued' });
    if (path.endsWith('/file.1234') && request.method === 'GET') return status();
    throw new Error(path);
  });
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const onWaiting = vi.fn();
  const view = (scanning: boolean) => (
    <QueryClientProvider client={client}>
      <ProvisionalTitles libraryId="lib" kind="scene" scanning={scanning} onWaiting={onWaiting} />
    </QueryClientProvider>
  );
  const rendered = render(view(true));
  return { fetcher, client, onWaiting, finish: () => rendered.rerender(view(false)) };
}
afterEach(() => {
  vi.restoreAllMocks();
  navigate.mockClear();
});

it('promotes only on Play and waits for the canonical scene, including after the scan ends', async () => {
  let ready = false;
  const { fetcher, client, onWaiting, finish } = setup(async () =>
    Response.json(ready ? { status: 'ready', sceneId: 'real-scene' } : { status: 'inspecting' })
  );
  const play = await screen.findByRole('button', { name: 'Play Mountain Walk' });
  expect(fetcher).toHaveBeenCalledTimes(1);
  expect(screen.getByText('4.5 GB')).toBeVisible();
  fireEvent.click(play);
  expect(onWaiting).toHaveBeenCalledWith(true);
  expect(await screen.findByText('Checking video format…')).toBeVisible();
  expect(navigate).not.toHaveBeenCalled();
  finish();
  ready = true;
  await act(async () => {
    await client.invalidateQueries({ queryKey: ['velvet', 'provisional-play'] });
  });
  await waitFor(() =>
    expect(navigate).toHaveBeenCalledWith({ to: '/scene/$id', params: { id: 'real-scene' } })
  );
  expect(fetcher.mock.calls.filter(([req]) => (req as Request).method === 'POST')).toHaveLength(1);
});
it('stops waiting without starting playback or canceling the scan', async () => {
  let resolve!: (r: Response) => void;
  const later = new Promise<Response>((done) => {
    resolve = done;
  });
  const { fetcher, onWaiting } = setup(() => later);
  fireEvent.click(await screen.findByRole('button', { name: 'Play Mountain Walk' }));
  await waitFor(() => expect(fetcher).toHaveBeenCalledTimes(3));
  fireEvent.click(screen.getByRole('button', { name: 'Stop waiting' }));
  await act(async () => {
    resolve(Response.json({ status: 'ready', sceneId: 'too-late' }));
    await later;
  });
  expect(onWaiting).toHaveBeenLastCalledWith(false);
  expect(navigate).not.toHaveBeenCalled();
  expect(await screen.findByRole('button', { name: 'Play Mountain Walk' })).toBeVisible();
  expect(fetcher).toHaveBeenCalledTimes(3);
});

it('searches filename hints across the scan without triggering verification', async () => {
  const { fetcher } = setup(async () => Response.json({ status: 'queued' }));
  const input = await screen.findByRole('searchbox', { name: 'Search' });
  fireEvent.change(input, { target: { value: 'Acme' } });
  expect(await screen.findByText('Acme · 2024 · 2160p · 4.5 GB')).toBeVisible();
  expect(screen.getByText('Alex, Bo')).toBeVisible();
  fireEvent.change(input, { target: { value: 'absent' } });
  expect(await screen.findByText('No matches.')).toBeVisible();
  expect(screen.queryByRole('button', { name: 'Play Mountain Walk' })).not.toBeInTheDocument();
  input.focus();
  fireEvent.change(input, { target: { value: '' } });
  expect(await screen.findByRole('button', { name: 'Play Mountain Walk' })).toBeVisible();
  expect(input).toHaveFocus();
  expect(fetcher.mock.calls.every(([req]) => (req as Request).method === 'GET')).toBe(true);
});
