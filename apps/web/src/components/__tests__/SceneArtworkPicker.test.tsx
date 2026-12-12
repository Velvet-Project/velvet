import React from 'react';
import { fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';
import SceneArtworkPicker from '../SceneArtworkPicker';

afterEach(() => vi.restoreAllMocks());

it('selects a ready provider alternative, excludes pending choices, and resets to automatic selection', async () => {
  const writes: Array<{ method: string; body?: unknown }> = [];
  let selected = 'first';
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    if (request.method !== 'GET') {
      const body = request.method === 'DELETE' ? undefined : await request.json();
      writes.push({ method: request.method, body });
      selected = request.method === 'DELETE' ? 'first' : body.assetId;
      if (request.method === 'DELETE') return new Response(null, { status: 204 });
    }
    return Response.json({
      assetId: selected,
      status: 'ready',
      candidates: [
        {
          assetId: 'first',
          source: 'stashdb',
          status: 'ready',
          url: '/first.jpg',
          width: 1280,
          height: 720,
          selected: selected === 'first',
        },
        {
          assetId: 'second',
          source: 'tpdb',
          status: 'ready',
          url: '/second.jpg',
          width: 1920,
          height: 1080,
          selected: selected === 'second',
        },
        {
          assetId: 'pending',
          source: 'tpdb',
          status: 'pending',
          url: '',
          width: 1920,
          height: 1080,
          selected: false,
        },
      ],
    });
  });
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <SceneArtworkPicker libraryId="main" sceneId="scene-1" imagesAllowed={true} />
    </QueryClientProvider>
  );
  expect(await screen.findByRole('button', { name: 'Select tpdb artwork 2' })).toBeEnabled();
  expect(screen.getByRole('button', { name: 'Select tpdb artwork 3' })).toBeDisabled();
  expect(screen.getAllByText('1920 × 1080', { selector: 'span' })).toHaveLength(2);
  fireEvent.click(screen.getByRole('button', { name: 'Select tpdb artwork 2' }));
  await waitFor(() => expect(writes).toEqual([{ method: 'PUT', body: { assetId: 'second' } }]));
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Select tpdb artwork 2' })).toHaveAttribute(
      'aria-pressed',
      'true'
    )
  );
  fireEvent.click(screen.getByRole('button', { name: 'Use automatic cover' }));
  await waitFor(() => expect(writes[1]).toEqual({ method: 'DELETE', body: undefined }));
  await waitFor(() =>
    expect(screen.getByRole('button', { name: 'Select stashdb artwork 1' })).toHaveAttribute(
      'aria-pressed',
      'true'
    )
  );
});

it('does not request cached artwork when the scene library forbids images', async () => {
  vi.spyOn(globalThis, 'fetch').mockResolvedValue(
    Response.json({
      assetId: 'first',
      status: 'ready',
      candidates: [
        {
          assetId: 'first',
          source: 'stashdb',
          status: 'ready',
          url: '/restricted-cover.jpg',
          width: 1280,
          height: 720,
          selected: true,
        },
      ],
    })
  );
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <SceneArtworkPicker libraryId="restricted" sceneId="scene-1" imagesAllowed={false} />
    </QueryClientProvider>
  );
  const choice = await screen.findByRole('button', { name: 'Select stashdb artwork 1' });
  expect(choice.querySelector('img')).not.toHaveAttribute('src');
});

it('uploads cover artwork from a file, URL, and clipboard through the same endpoint', async () => {
  const writes: unknown[] = [];
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const request =
      input instanceof Request
        ? input
        : new Request(new URL(String(input), 'http://localhost'), init);
    if (request.method === 'POST') {
      writes.push({ path: new URL(request.url).pathname, body: await request.json() });
      return Response.json({ artwork: { status: 'pending' }, asset: {}, job: {} }, { status: 202 });
    }
    return Response.json({ assetId: '', status: 'missing', candidates: [] });
  });
  const clipboardBlob = new Blob(['clipboard-image'], { type: 'image/png' });
  Object.defineProperty(navigator, 'clipboard', {
    configurable: true,
    value: {
      read: vi
        .fn()
        .mockResolvedValue([
          { types: ['image/png'], getType: vi.fn().mockResolvedValue(clipboardBlob) },
        ]),
    },
  });
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <SceneArtworkPicker libraryId="main" sceneId="scene-1" imagesAllowed={true} />
    </QueryClientProvider>
  );
  await screen.findByText('No provider artwork has been imported yet.');

  const file = new File(['file-image'], 'poster.png', { type: 'image/png' });
  fireEvent.change(screen.getByLabelText('Choose cover image file'), { target: { files: [file] } });
  await waitFor(() => expect(writes).toHaveLength(1));
  expect(writes[0]).toMatchObject({
    path: '/api/v1/libraries/main/artwork/scene/scene-1/cover/upload',
    body: { filename: 'poster.png' },
  });
  expect((writes[0] as { body: { dataBase64: string } }).body.dataBase64).toBeTruthy();

  fireEvent.change(screen.getByLabelText('Cover image URL'), {
    target: { value: 'https://images.example/poster.jpg' },
  });
  fireEvent.click(screen.getByRole('button', { name: 'Use image URL' }));
  await waitFor(() => expect(writes).toHaveLength(2));
  expect(writes[1]).toEqual({
    path: '/api/v1/libraries/main/artwork/scene/scene-1/cover/upload',
    body: { url: 'https://images.example/poster.jpg' },
  });

  fireEvent.click(screen.getByRole('button', { name: 'Paste image' }));
  await waitFor(() => expect(writes).toHaveLength(3));
  expect(writes[2]).toMatchObject({
    path: '/api/v1/libraries/main/artwork/scene/scene-1/cover/upload',
    body: { filename: 'clipboard.png' },
  });
});

it('distinguishes the TMDB poster and backdrop without relabeling other stills', async () => {
  const rows = [
    ['plugin-tmdb', 960, 1440],
    ['plugin-tmdb', 1485, 834],
    ['manual', 1280, 720],
    ['plugin-tmdb', 0, 0],
  ];
  vi.spyOn(globalThis, 'fetch').mockImplementation(async () =>
    Response.json({
      assetId: '0',
      status: 'ready',
      url: '/0.jpg',
      candidates: rows.map(([source, width, height], i) => ({
        assetId: String(i),
        source,
        width,
        height,
        status: 'ready',
        url: `/${i}.jpg`,
        selected: i === 0,
      })),
    })
  );
  render(
    <QueryClientProvider client={new QueryClient()}>
      <SceneArtworkPicker libraryId="main" sceneId="film" imagesAllowed isFilm />
    </QueryClientProvider>
  );
  expect(
    await screen.findByRole('button', { name: 'Select TMDB poster artwork 1' })
  ).toHaveAttribute('aria-pressed', 'true');
  expect(screen.getByRole('button', { name: 'Select TMDB backdrop artwork 2' })).toBeEnabled();
  expect(screen.getByRole('button', { name: 'Select manual artwork 3' })).toBeEnabled();
  expect(screen.getByRole('button', { name: 'Select plugin-tmdb artwork 4' })).toBeEnabled();
});
