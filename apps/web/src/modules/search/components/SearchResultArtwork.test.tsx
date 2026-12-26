import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';
import TopResultCard from './TopResultCard';
import SceneResultsList from './SceneResultsList';
import SearchResultArtwork from './SearchResultArtwork';

vi.mock('../../../app/context/SettingsProvider', () => ({
  useSettings: () => ({ videoPreviewEnabled: true, blurImagesEnabled: false }),
}));
const navigate = vi.hoisted(() => vi.fn());
vi.mock('@tanstack/react-router', () => ({ useNavigate: () => navigate }));
const authority = vi.hoisted(() => ({ imagesAllowed: true }));
vi.mock('../../../app/context/ClientPolicyProvider', () => ({ useClientPolicy: () => authority }));
afterEach(() => {
  cleanup();
  navigate.mockClear();
  vi.unstubAllGlobals();
  vi.restoreAllMocks();
  authority.imagesAllowed = true;
});

it('opens films directly from both the top hit and ordinary suggestion buttons', () => {
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <TopResultCard
        item={{
          id: 'first',
          name: 'First feature',
          type: 'scene',
          contentType: 'film',
          artworkResolved: true,
        }}
        isSelected={false}
        onMouseEnter={() => {}}
      />
      <SceneResultsList
        scenes={[
          { id: 'second', title: 'Second feature', contentType: 'film', artworkResolved: true },
        ]}
        selectedIndex={null}
        baseIndex={1}
        onMouseEnter={() => {}}
        onSelect={() => {}}
      />
    </QueryClientProvider>
  );
  expect(screen.getByRole('heading', { name: 'Films' })).toBeVisible();
  fireEvent.click(screen.getByRole('option', { name: /First feature/ }));
  fireEvent.click(screen.getByRole('option', { name: /Second feature/ }));
  expect(navigate.mock.calls).toEqual([
    [{ type: 'route', to: '/film/$id', params: { id: 'first' } }],
    [{ type: 'route', to: '/film/$id', params: { id: 'second' } }],
  ]);
  client.clear();
});

it('moves a muted preview between suggestion rows on focus and honors the image policy', async () => {
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue();
  vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {});
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {});
  const client = new QueryClient();
  const previewUrl = '/api/v1/libraries/library-1/generated-assets/preview/content';
  const results = () => (
    <QueryClientProvider client={client}>
      <TopResultCard
        item={{ id: 'first', name: 'First', type: 'scene', artworkResolved: true, previewUrl }}
        isSelected={false}
        onMouseEnter={() => {}}
      />
      <SceneResultsList
        scenes={[{ id: 'second', title: 'Second', artworkResolved: true, previewUrl }]}
        selectedIndex={null}
        baseIndex={1}
        onMouseEnter={() => {}}
        onSelect={() => {}}
      />
    </QueryClientProvider>
  );
  const { container, rerender } = render(results());
  const [top, row] = screen.getAllByRole('option');
  fireEvent.focus(top);
  await waitFor(() => expect(top.querySelector('video')).toHaveAttribute('src', previewUrl));
  fireEvent.blur(top, { relatedTarget: row });
  fireEvent.focus(row);
  await waitFor(() => expect(row.querySelector('video')).toHaveAttribute('src', previewUrl));
  expect(container.querySelectorAll('video')).toHaveLength(1);
  expect(row.querySelector('video')?.muted).toBe(true);
  authority.imagesAllowed = false;
  rerender(results());
  expect(container.querySelector('video')).toBeNull();
  client.clear();
});

it('loads canonical artwork for discovery hits without artwork fields and keeps missing hits usable', async () => {
  const request = vi.fn(async (input: Request | string | URL) => {
    const path = new URL(input instanceof Request ? input.url : String(input), 'http://localhost')
      .pathname;
    if (path === '/api/v1/entities/performer-1')
      return Response.json({
        entity: { artworkState: 'ready', artworkUrl: '/portrait' },
        children: [],
        relationships: [],
      });
    if (path === '/api/v1/scenes/scene-1')
      return Response.json({ artworkState: 'ready', artworkUrl: '/scene-cover' });
    return new Response(null, { status: 404 });
  });
  vi.stubGlobal('fetch', request);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <TopResultCard
        item={{ id: 'performer-1', name: 'Performer', type: 'performer' }}
        isSelected={false}
        onMouseEnter={() => {}}
      />
      <SceneResultsList
        scenes={[
          { id: 'scene-1', title: 'Scene' },
          { id: 'missing', title: 'Unavailable artwork' },
        ]}
        selectedIndex={null}
        baseIndex={1}
        onMouseEnter={() => {}}
        onSelect={() => {}}
      />
    </QueryClientProvider>
  );
  await waitFor(() =>
    expect(
      screen.getByRole('heading', { name: 'Performer' }).closest('button')?.querySelector('img')
    ).toHaveAttribute('src', '/portrait')
  );
  expect(screen.getByRole('option', { name: 'Scene' }).querySelector('img')).toHaveAttribute(
    'src',
    '/scene-cover'
  );
  expect(screen.getByRole('option', { name: 'Unavailable artwork' })).toBeEnabled();
  client.clear();
});

it('does not fetch artwork metadata or images when image policy denies it', () => {
  authority.imagesAllowed = false;
  const request = vi.fn();
  vi.stubGlobal('fetch', request);
  const client = new QueryClient();
  const { container } = render(
    <QueryClientProvider client={client}>
      <TopResultCard
        item={{ id: 'performer-1', name: 'Performer', type: 'performer' }}
        isSelected={false}
        onMouseEnter={() => {}}
      />
    </QueryClientProvider>
  );
  expect(request).not.toHaveBeenCalled();
  expect(container.querySelector('img')).toBeNull();
  client.clear();
});

const renderArtwork = (props: Partial<React.ComponentProps<typeof SearchResultArtwork>> = {}) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  const view = (next: Partial<React.ComponentProps<typeof SearchResultArtwork>>) => (
    <QueryClientProvider client={client}>
      <SearchResultArtwork
        id="scene-1"
        kind="scene"
        className="shrink-0 w-16 h-9 object-cover rounded bg-noir-700"
        {...next}
      />
    </QueryClientProvider>
  );
  const result = render(view(props));
  return { ...result, client, rerenderWith: (next: typeof props) => result.rerender(view(next)) };
};

it('reserves a fixed placeholder and reveals the image only after it loads', () => {
  vi.stubGlobal('fetch', vi.fn());
  const { container } = renderArtwork({ src: '/slow-cover' });
  const frame = container.firstElementChild as HTMLElement;
  const image = frame.querySelector('img')!;

  expect(frame).toHaveClass('w-16', 'h-9');
  expect(frame).toHaveAttribute('aria-hidden', 'true');
  expect(image).toHaveClass('opacity-0');

  fireEvent.load(image);
  expect(image).toHaveClass('opacity-100');
  expect(image).not.toHaveClass('opacity-0');
});

it('hides a failed image without retrying or falling back to other media', () => {
  const request = vi.fn();
  vi.stubGlobal('fetch', request);
  const { container, rerenderWith } = renderArtwork({ src: '/broken-cover' });
  const frame = container.firstElementChild as HTMLElement;

  fireEvent.error(frame.querySelector('img')!);
  expect(frame.querySelector('img')).toBeNull();
  expect(frame).toHaveClass('w-16', 'h-9');

  rerenderWith({ src: '/broken-cover' });
  expect(frame.querySelector('img')).toBeNull();
  expect(request).not.toHaveBeenCalled();
});

it('resets load state when the row is replaced with another hit', () => {
  vi.stubGlobal('fetch', vi.fn());
  const { container, rerenderWith } = renderArtwork({ src: '/broken-cover' });
  const frame = () => container.firstElementChild as HTMLElement;
  fireEvent.error(frame().querySelector('img')!);

  rerenderWith({ id: 'scene-2', src: '/next-cover' });
  const image = frame().querySelector('img');
  expect(image).toHaveAttribute('src', '/next-cover');
  expect(image).toHaveClass('opacity-0');
});

it.each([403, 404])('keeps the placeholder when artwork metadata answers %s', async (status) => {
  const request = vi.fn(async () => new Response(null, { status }));
  vi.stubGlobal('fetch', request);
  const { container, client } = renderArtwork({ id: 'scene-x' });

  await waitFor(() => expect(request).toHaveBeenCalledTimes(1));
  await new Promise((resolve) => setTimeout(resolve, 0));
  expect(container.querySelector('img')).toBeNull();
  expect(container.firstElementChild).toHaveClass('w-16', 'h-9');
  expect(request).toHaveBeenCalledTimes(1);
  client.clear();
});

it('requests nothing for a hit without an id or artwork source', () => {
  const request = vi.fn();
  vi.stubGlobal('fetch', request);
  const { container } = renderArtwork({ id: '' });

  expect(request).not.toHaveBeenCalled();
  expect(container.querySelector('img')).toBeNull();
  expect(container.firstElementChild).toHaveClass('w-16', 'h-9');
});

it('takes artwork, studio and release date from a card without reading each hit', () => {
  const request = vi.fn();
  vi.stubGlobal('fetch', request);
  const client = new QueryClient();
  render(
    <QueryClientProvider client={client}>
      <SceneResultsList
        scenes={[
          {
            id: 'scene-1',
            title: 'Scene',
            screenshot: '/scene-cover',
            studio_name: 'Studio',
            date: '2024-05-06',
            artworkResolved: true,
          },
          { id: 'scene-2', title: 'No artwork', artworkResolved: true },
        ]}
        selectedIndex={null}
        baseIndex={0}
        onMouseEnter={() => {}}
        onSelect={() => {}}
      />
    </QueryClientProvider>
  );
  const row = screen.getByRole('option', { name: /^Scene/ });
  expect(row.querySelector('img')).toHaveAttribute('src', '/scene-cover');
  expect(row).toHaveTextContent('Studio · May 2024');
  expect(screen.getByRole('option', { name: 'No artwork' }).querySelector('img')).toBeNull();
  expect(request).not.toHaveBeenCalled();
  client.clear();
});
