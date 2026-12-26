import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import CanonicalSceneCard from '../CanonicalSceneCard';
import SceneCard from '../SceneCard';
import SavedSceneCard from '../SavedSceneCard';
import SearchResultCard from '../../modules/search/components/SearchResultCard';
import { useHomepageFeed } from '../../modules/homepage/hooks/useHomepageFeed';
import { SettingsProvider } from '../../app/context/SettingsProvider';
import { SessionAuthProvider } from '../../app/context/SessionAuthProvider';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import { queryKeys } from '../../platform/query/keys';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

const previewUrl = '/api/v1/libraries/library-1/generated-assets/preview-1/content';
const scrubberUrl = '/api/v1/libraries/library-1/generated-assets/timeline-1/content';
const scene: CanonicalSceneListItem = {
  id: 'scene-1',
  libraryId: 'library-1',
  title: 'Preview scene',
  description: '',
  performers: [],
  studios: [],
  tags: [],
  durationMs: 60000,
  width: 1920,
  height: 1080,
  isVr: false,
  interactive: false,
  organized: false,
  createdAt: '2026-09-08T00:00:00Z',
  updatedAt: '2026-09-08T00:00:00Z',
  artworkState: 'missing',
  artworkUrl: '',
  previewState: 'ready',
  previewUrl,
  scrubberState: 'ready',
  scrubberUrl,
};

const clients: QueryClient[] = [];
const renderCard = (card = <CanonicalSceneCard scene={scene} imagesAllowed />) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  return render(
    <QueryClientProvider client={client}>
      <SessionAuthProvider>
        <SettingsProvider>
          <TanStackRouterTestProvider renderDirect>{card}</TanStackRouterTestProvider>
        </SettingsProvider>
      </SessionAuthProvider>
    </QueryClientProvider>
  );
};

describe('scene card generated previews', () => {
  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: Request | string | URL) => {
        const path = new URL(
          input instanceof Request ? input.url : String(input),
          'http://localhost'
        ).pathname;
        const value =
          path === '/api/v1/libraries'
            ? { items: [{ id: 'library-1', name: 'Main' }], nextCursor: null }
            : path === '/api/v1/libraries/library-1/scenes'
              ? { items: [scene], nextCursor: null, total: 1 }
              : path.endsWith('/entities')
                ? { items: [], nextCursor: null }
                : { authenticated: false };
        return new Response(JSON.stringify(value));
      })
    );
    vi.stubGlobal(
      'ResizeObserver',
      class {
        observe() {}
        unobserve() {}
        disconnect() {}
      }
    );
    vi.stubGlobal(
      'PointerEvent',
      class extends MouseEvent {
        pointerType: string;
        constructor(type: string, init: PointerEventInit = {}) {
          super(type, init);
          this.pointerType = init.pointerType || 'mouse';
        }
      }
    );
    vi.stubGlobal(
      'matchMedia',
      vi.fn((query: string) => ({
        matches: query === '(hover: hover) and (pointer: fine)',
        media: query,
        addEventListener() {},
        removeEventListener() {},
      }))
    );
    vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue();
    vi.spyOn(HTMLMediaElement.prototype, 'pause').mockImplementation(() => {});
    vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => {});
  });

  afterEach(() => {
    cleanup();
    clients.splice(0).forEach((client) => client.clear());
    vi.useRealTimers();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('plays a supplied canonical preview only after intentional hover and releases it on exit', async () => {
    const { container } = renderCard();
    const card = screen.getByRole('article');
    expect(container.querySelector('video')).toBeNull();
    vi.useFakeTimers();
    fireEvent.pointerEnter(card, { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    const video = container.querySelector('video');
    expect(video).not.toBeNull();
    expect(video).toHaveAttribute('src', previewUrl);
    expect(video?.muted).toBe(true);
    expect(video).toHaveAttribute('playsinline');
    expect(HTMLMediaElement.prototype.play).toHaveBeenCalled();

    fireEvent.pointerLeave(card);
    expect(container.querySelector('video')).toBeNull();
    expect(video).not.toHaveAttribute('src');
    expect(HTMLMediaElement.prototype.pause).toHaveBeenCalled();
  });

  it('fills a Vertical with its cover, moving preview and padded sprite in one frame', async () => {
    const originalFetch = vi.mocked(fetch).getMockImplementation()!;
    vi.mocked(fetch).mockImplementation(async (input, init) =>
      String(input) === scrubberUrl
        ? new Response(
            'WEBVTT\n\n00:00:00.000 --> 00:01:00.000\n../sprite-1/content#xywh=0,0,160,90\n'
          )
        : originalFetch(input, init)
    );
    const { container } = renderCard(
      <CanonicalSceneCard
        scene={{ ...scene, width: 1080, height: 1920, artworkState: 'ready', artworkUrl: '/cover' }}
        imagesAllowed
        onPlayVertical={vi.fn()}
      />
    );
    const holder = screen.getByTestId('scene-preview-holder');
    expect(holder.closest('.aspect-video')).toBeNull();
    expect(holder.parentElement?.parentElement).toHaveClass('aspect-[9/16]');
    expect(holder).not.toHaveClass('film-preview');
    expect(container.querySelector('img[data-cover]')).toHaveClass('object-cover');
    vi.useFakeTimers();
    fireEvent.pointerEnter(screen.getByRole('article'), { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    expect(holder.querySelector('video')).toHaveAttribute('src', previewUrl);
    vi.useRealTimers();
    const slider = screen.getByRole('slider');
    vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 44));
    fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 50 });
    expect(await screen.findByRole('img', { name: 'Preview at 00:15' })).toHaveAttribute(
      'preserveAspectRatio',
      'xMidYMid slice'
    );
  });

  it('reuses the authorized detail warmup for old screenshot-only saves', async () => {
    const saved = {
      id: scene.id,
      libraryId: scene.libraryId,
      addedAt: 1,
      title: scene.title,
      paths: { screenshot: '' },
      files: [{ duration: 60 }],
    };
    const { container } = renderCard(<SavedSceneCard scene={saved} />);
    const client = clients.at(-1)!;
    client.setQueryData(queryKeys.canonicalScene(scene.id), {
      id: scene.id,
      library: { id: scene.libraryId },
      artworkUrl: '',
      contentType: 'scene',
      editions: [
        {
          presentations: [
            {
              projection: 'rectilinear',
              stereoLayout: 'mono',
              renditions: [
                {
                  width: 1920,
                  height: 1080,
                  durationMs: 60_000,
                  seekAssets: [{ type: 'preview', status: 'ready', url: previewUrl }],
                },
              ],
            },
          ],
        },
      ],
    });
    expect(container.querySelector('video')).toBeNull();
    fireEvent.focus(screen.getByRole('link', { name: 'Open Preview scene' }));
    await waitFor(() =>
      expect(container.querySelector('video')).toHaveAttribute('src', previewUrl)
    );
    expect(saved.paths).toEqual({ screenshot: '' });
    expect(
      vi.mocked(fetch).mock.calls.some(([url]) => String(url).endsWith('/scenes/' + scene.id))
    ).toBe(false);
  });

  it('plays and releases muted previews on scene search results', async () => {
    const { container } = renderCard(
      <SearchResultCard
        libraryId={scene.libraryId}
        item={{
          id: scene.id,
          title: scene.title,
          kind: 'scene',
          subtitle: '',
          previewUrl,
          createdAt: scene.createdAt,
          updatedAt: scene.updatedAt,
          target: { entityKind: 'scene', entityId: scene.id, type: 'detail' },
        }}
      />
    );
    const card = screen.getByRole('link');
    vi.useFakeTimers();
    fireEvent.pointerEnter(card, { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    const video = container.querySelector('video');
    expect(video).toHaveAttribute('src', previewUrl);
    expect(video?.muted).toBe(true);
    fireEvent.pointerLeave(card);
    expect(container.querySelector('video')).toBeNull();
  });

  it.each([true, false])(
    'offers the thumbnail ribbon on hover or touch without opening playback or requesting generation (autoplay=%s)',
    async (autoplay) => {
      localStorage.setItem('videoPreviewEnabled', String(autoplay));
      const spriteUrl = '/api/v1/libraries/library-1/generated-assets/sprite-1/content';
      const scrubScene = { ...scene, scrubberState: 'ready' as const, scrubberUrl };
      const originalFetch = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation(async (input, init) =>
        String(input) === scrubberUrl
          ? new Response(
              `WEBVTT\n\n00:00:00.000 --> 00:00:30.000\n../sprite-1/content#xywh=0,0,160,90\n\n00:00:30.000 --> 00:01:00.000\n../sprite-1/content#xywh=160,0,160,90\n`
            )
          : originalFetch(input, init)
      );
      const onOpen = vi.fn();
      const { container } = renderCard(
        <CanonicalSceneCard scene={scrubScene} imagesAllowed onOpen={onOpen} />
      );
      expect(vi.mocked(fetch).mock.calls.some(([url]) => url === scrubberUrl)).toBe(false);
      const slider = screen.getByRole('slider', { name: 'Preview position' });
      expect(slider).toBeEnabled();
      expect(slider.closest('a')).toBeNull();
      expect(container.querySelector('output')).toBeNull();
      vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 44));
      fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 50 });
      expect(await screen.findByRole('img', { name: 'Preview at 00:15' })).toBeInTheDocument();
      fireEvent.pointerDown(slider, { pointerType: 'touch' });
      fireEvent.change(slider, { target: { value: '45000' } });
      expect(slider).toHaveAttribute('aria-valuetext', '00:45');
      expect(await screen.findByRole('img', { name: 'Preview at 00:45' })).toBeInTheDocument();
      expect(container.querySelector('image')).toHaveAttribute('href', spriteUrl);
      expect(container.querySelector('video')).toBeNull();
      expect(onOpen).not.toHaveBeenCalled();
      expect(
        vi
          .mocked(fetch)
          .mock.calls.every(
            ([url]) =>
              !/playback|\/scenes\/scene-1|\/generated-assets\/(?:seek|clips)|\/stream/.test(
                String(url)
              )
          )
      ).toBe(true);
      fireEvent.keyDown(slider, { key: 'Escape' });
      expect(screen.getByRole('slider')).toBeVisible();
      expect(screen.queryByRole('img', { name: 'Preview at 00:45' })).not.toBeInTheDocument();
      expect(slider).toHaveFocus();
      expect(screen.queryByRole('button', { name: 'Close scrubber' })).not.toBeInTheDocument();
    }
  );

  it('scrubs forward from the left edge in an RTL card and mirrors the overlay chrome', async () => {
    const root = document.documentElement;
    const originalDirection = root.dir;
    root.dir = 'rtl';
    try {
      renderCard();
      const slider = screen.getByRole('slider', { name: 'Preview position' });
      vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(10, 0, 200, 44));

      expect(slider).toHaveAttribute('dir', 'ltr');
      fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 60 });
      const timestamp = await screen.findByText('00:15');
      expect(timestamp.closest('output')).toHaveClass('start-2');
      expect(screen.getByRole('button', { name: 'Close scrubber' })).toHaveClass('end-1');
      expect(slider).toHaveAttribute('aria-valuetext', '00:15');
    } finally {
      root.dir = originalDirection;
    }
  });

  it.each(['blurred', 'restricted', 'missing', 'stale', 'legacy URL', 'other library'])(
    'does not offer or fetch a scrubber when %s applies',
    (restriction) => {
      if (restriction === 'blurred') localStorage.setItem('blurImagesEnabled', 'true');
      const item: CanonicalSceneListItem = { ...scene };
      if (restriction === 'missing' || restriction === 'stale') item.scrubberState = restriction;
      if (restriction === 'legacy URL') item.scrubberUrl = '/media/scene/scene-1_sprite.vtt';
      if (restriction === 'other library')
        item.scrubberUrl = scrubberUrl.replace('library-1', 'library-2');
      renderCard(<CanonicalSceneCard scene={item} imagesAllowed={restriction !== 'restricted'} />);
      expect(screen.queryByRole('button', { name: 'Scrub Preview scene' })).not.toBeInTheDocument();
      expect(screen.queryByRole('slider')).not.toBeInTheDocument();
      expect(screen.queryByText('Thumbnails not ready')).not.toBeInTheDocument();
      expect(
        vi.mocked(fetch).mock.calls.some(([url]) => String(url).includes('generated-assets'))
      ).toBe(false);
    }
  );

  it('leaves ribbon scrubbing and continues muted playback at that source position until the card is left', async () => {
    const originalFetch = vi.mocked(fetch).getMockImplementation()!;
    vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockReturnValue('probably');
    vi.mocked(fetch).mockImplementation(async (input, init) => {
      const url = input instanceof Request ? input.url : String(input);
      if (url === scrubberUrl)
        return new Response(
          'WEBVTT\n\n00:00:00.000 --> 00:01:00.000\n../sprite-1/content#xywh=0,0,160,90\n'
        );
      if (url.endsWith('/scenes/00000000-0000-4000-8000-000000000009'))
        return Response.json({
          id: scene.id,
          editions: [
            {
              id: 'edition-1',
              presentations: [
                {
                  id: 'presentation-1',
                  renditions: [
                    {
                      id: 'rendition-1',
                      seekAssets: [{ type: 'vtt', status: 'ready', url: scrubberUrl }],
                    },
                  ],
                },
              ],
            },
          ],
        });
      if (url.endsWith('/scene-aliases/stash/scene-1'))
        return Response.json({ sceneId: '00000000-0000-4000-8000-000000000009' });
      if (url.endsWith('/playback-plans'))
        return Response.json({
          sceneId: scene.id,
          editionId: 'edition-1',
          presentation: { id: 'presentation-1', stereoLayout: 'mono' },
          rendition: { id: 'rendition-1', durationMs: 60000 },
          sessionId: 'preview-session',
          masterManifestUrl: '/api/v1/playback-sessions/preview-session/master.m3u8',
        });
      if (url.endsWith('/master.m3u8')) return new Response('', { status: 200 });
      return originalFetch(input, init);
    });
    const { container } = renderCard(
      <CanonicalSceneCard
        scene={{ ...scene, id: '00000000-0000-4000-8000-000000000009' }}
        imagesAllowed
      />
    );
    const card = screen.getByRole('article');
    fireEvent.pointerEnter(card, { pointerType: 'mouse' });
    const slider = screen.getByRole('slider', { name: 'Preview position' });
    vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 44));
    fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 100 });
    expect(await screen.findByRole('img', { name: 'Preview at 00:30' })).toBeVisible();
    // Fake timers step the resume delay after scrubbing instead of waiting for it.
    vi.useFakeTimers({ shouldAdvanceTime: true });
    fireEvent.pointerLeave(slider.parentElement!, { pointerType: 'mouse', relatedTarget: card });
    await act(async () => {
      await vi.advanceTimersByTimeAsync(650);
    });
    await vi.waitFor(() =>
      expect(container.querySelector('video')).toHaveAttribute(
        'src',
        '/api/v1/playback-sessions/preview-session/master.m3u8'
      )
    );
    const video = container.querySelector('video')!;
    fireEvent.loadedMetadata(video);
    expect(video.currentTime).toBe(30);
    expect(video.muted).toBe(true);
    expect(screen.queryByRole('img', { name: 'Preview at 00:30' })).not.toBeInTheDocument();
    fireEvent.pointerLeave(card);
    expect(container.querySelector('video')).toBeNull();
    expect(video).not.toHaveAttribute('src');
  });

  describe('the streaming continuation after scrubbing a stereo scene', () => {
    /** Scrubs the ribbon, leaves it, and returns the continuation's video. */
    const continueAfterScrub = async (stereoLayout: 'side_by_side' | 'top_bottom') => {
      const originalFetch = vi.mocked(fetch).getMockImplementation()!;
      vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockReturnValue('probably');
      vi.mocked(fetch).mockImplementation(async (input, init) => {
        const url = input instanceof Request ? input.url : String(input);
        if (url === scrubberUrl)
          return new Response(
            'WEBVTT\n\n00:00:00.000 --> 00:01:00.000\n../sprite-1/content#xywh=0,0,320,160\n'
          );
        if (url.endsWith('/scenes/00000000-0000-4000-8000-000000000009'))
          return Response.json({
            id: scene.id,
            editions: [
              {
                id: 'edition-1',
                presentations: [
                  {
                    id: 'presentation-1',
                    renditions: [
                      {
                        id: 'rendition-1',
                        seekAssets: [{ type: 'vtt', status: 'ready', url: scrubberUrl }],
                      },
                    ],
                  },
                ],
              },
            ],
          });
        if (url.endsWith('/playback-plans'))
          return Response.json({
            sceneId: scene.id,
            editionId: 'edition-1',
            // The server's flat eye for a flat display: the left eye of the packed frame.
            presentation: {
              id: 'presentation-1',
              stereoLayout,
              eyeOrder: 'left_first',
              viewMode: 'viewport_2d',
              flatEyeMode: 'left',
            },
            rendition: { id: 'rendition-1', durationMs: 60000 },
            sessionId: 'preview-session',
            masterManifestUrl: '/api/v1/playback-sessions/preview-session/master.m3u8',
          });
        if (url.endsWith('/master.m3u8')) return new Response('', { status: 200 });
        return originalFetch(input, init);
      });
      const { container } = renderCard(
        <CanonicalSceneCard
          scene={{
            ...scene,
            id: '00000000-0000-4000-8000-000000000009',
            isVr: true,
            scrubberSource: {
              projection: 'equirectangular_180',
              stereoLayout,
              eyeOrder: 'left_first',
            },
          }}
          imagesAllowed
        />
      );
      const card = screen.getByRole('article');
      fireEvent.pointerEnter(card, { pointerType: 'mouse' });
      const slider = screen.getByRole('slider', { name: 'Preview position' });
      vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 44));
      fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 100 });
      await screen.findByRole('img', { name: 'Preview at 00:30' });
      vi.useFakeTimers({ shouldAdvanceTime: true });
      fireEvent.pointerLeave(slider.parentElement!, { pointerType: 'mouse', relatedTarget: card });
      await act(async () => {
        await vi.advanceTimersByTimeAsync(650);
      });
      await vi.waitFor(() =>
        expect(container.querySelector('video')).toHaveAttribute(
          'src',
          '/api/v1/playback-sessions/preview-session/master.m3u8'
        )
      );
      return container.querySelector('video')!;
    };

    it.each([
      ['side_by_side', { width: '200%' }],
      ['top_bottom', { height: '200%' }],
    ] as const)('keeps one eye of a %s stream on a flat screen', async (stereoLayout, crop) => {
      expect(await continueAfterScrub(stereoLayout)).toHaveStyle(crop);
    });

    it.each(['side_by_side', 'top_bottom'] as const)(
      'plays a %s stream whole on a VR device',
      async (stereoLayout) => {
        localStorage.setItem('vr_mode', 'true');
        const video = await continueAfterScrub(stereoLayout);
        expect(video.style.width).toBe('');
        expect(video.style.height).toBe('');
        expect(video.style.left).toBe('');
        expect(video.style.top).toBe('');
      }
    );
  });

  it.each(['missing file', 'external sprite', 'other-library sprite', 'malformed timeline'])(
    'keeps the cover and offers an exit when the timeline has a %s',
    async (failure) => {
      vi.mocked(fetch).mockResolvedValue(
        new Response(
          failure === 'malformed timeline'
            ? 'not a timeline'
            : `WEBVTT\n\n00:00:00.000 --> 00:01:00.000\n${failure === 'external sprite' ? 'https://external.example/sprite.jpg' : '/api/v1/libraries/library-2/generated-assets/sprite-1/content'}#xywh=0,0,160,90\n`,
          { status: failure === 'missing file' ? 404 : 200 }
        )
      );
      const { container } = renderCard();
      fireEvent.pointerDown(screen.getByRole('slider', { name: 'Preview position' }), {
        pointerType: 'touch',
      });
      expect(await screen.findByText('Thumbnails unavailable')).toBeInTheDocument();
      expect(container.querySelector('image')).toBeNull();
      expect(container.querySelector('video')).toBeNull();
      fireEvent.click(screen.getByRole('button', { name: 'Close scrubber' }));
      expect(screen.getByRole('slider', { name: 'Preview position' })).toHaveFocus();
      expect(screen.queryByRole('button', { name: 'Close scrubber' })).not.toBeInTheDocument();
    }
  );

  it('carries the generated browse preview through the Home feed and plays it without a detail or playback request', async () => {
    const HomeFeed = () => {
      const feed = useHomepageFeed({
        history: [],
        contentCategory: 'all',
        vrFilter: 'all',
        watchedSceneVisibility: 'show',
      });
      return (
        <>
          {feed.newContentPool.map((item) => (
            <SceneCard key={item.id} scene={item} showProgress={false} />
          ))}
        </>
      );
    };
    const { container } = renderCard(<HomeFeed />);
    await screen.findByRole('article');
    expect(screen.getByRole('slider', { name: 'Preview position' })).toBeVisible();
    vi.useFakeTimers();
    fireEvent.pointerEnter(screen.getByRole('article'), { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    expect(container.querySelector('video')).toHaveAttribute('src', previewUrl);
    const requests = vi
      .mocked(fetch)
      .mock.calls.map(([input]) => (input instanceof Request ? input.url : String(input)));
    expect(
      requests.some((url) =>
        /playback|\/scenes\/scene-1|\/generated-assets\/(?:seek|clips)|\/stream/.test(url)
      )
    ).toBe(false);
  });

  it('allows keyboard preview, stops on Escape, and waits for a fresh interaction before restarting', async () => {
    const { container } = renderCard();
    const link = screen.getByRole('link', { name: 'Open Preview scene' });
    vi.useFakeTimers();
    fireEvent.focus(link);
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    expect(container.querySelector('video')).toHaveAttribute('src', previewUrl);
    fireEvent.keyDown(link, { key: 'Escape' });
    await act(async () => {
      vi.advanceTimersByTime(1000);
    });
    expect(container.querySelector('video')).toBeNull();
    fireEvent.blur(link, { relatedTarget: document.body });
    fireEvent.focus(link);
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    expect(container.querySelector('video')).toHaveAttribute('src', previewUrl);
    fireEvent.blur(link, { relatedTarget: document.body });
    expect(container.querySelector('video')).toBeNull();
  });

  it.each([
    'disabled',
    'blurred',
    'restricted',
    'reduce motion setting',
    'device reduced motion',
    'coarse pointer',
    'touch',
    'missing clip',
    'legacy URL',
  ])('does not start media when %s applies', async (restriction) => {
    if (restriction === 'disabled') localStorage.setItem('videoPreviewEnabled', 'false');
    if (restriction === 'blurred') localStorage.setItem('blurImagesEnabled', 'true');
    if (restriction === 'reduce motion setting') localStorage.setItem('motionPreference', 'reduce');
    if (restriction === 'device reduced motion' || restriction === 'coarse pointer') {
      vi.mocked(window.matchMedia).mockImplementation(
        (query) =>
          ({
            matches: query.includes('prefers-reduced-motion')
              ? restriction === 'device reduced motion'
              : restriction !== 'coarse pointer',
            media: query,
            addEventListener() {},
            removeEventListener() {},
          }) as unknown as MediaQueryList
      );
    }
    const input = {
      ...scene,
      ...(restriction === 'missing clip'
        ? { previewState: 'missing' as const, previewUrl: '' }
        : {}),
      ...(restriction === 'legacy URL'
        ? { previewUrl: 'https://provider.example/preview.mp4' }
        : {}),
    };
    const { container } = renderCard(
      <CanonicalSceneCard scene={input} imagesAllowed={restriction !== 'restricted'} />
    );
    vi.useFakeTimers();
    fireEvent.pointerEnter(screen.getByRole('article'), {
      pointerType: restriction === 'touch' ? 'touch' : 'mouse',
    });
    await act(async () => {
      vi.advanceTimersByTime(1200);
    });
    expect(container.querySelector('video')).toBeNull();
    expect(HTMLMediaElement.prototype.play).not.toHaveBeenCalled();
  });

  it('releases playback when the page hides and does not restart until another interaction', async () => {
    const hidden = vi.spyOn(document, 'hidden', 'get').mockReturnValue(false);
    const { container } = renderCard();
    const card = screen.getByRole('article');
    vi.useFakeTimers();
    fireEvent.pointerEnter(card, { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    const video = container.querySelector('video');
    expect(video).not.toBeNull();
    hidden.mockReturnValue(true);
    fireEvent(document, new Event('visibilitychange'));
    expect(container.querySelector('video')).toBeNull();
    expect(video).not.toHaveAttribute('src');
    hidden.mockReturnValue(false);
    fireEvent(document, new Event('visibilitychange'));
    await act(async () => {
      vi.advanceTimersByTime(1000);
    });
    expect(container.querySelector('video')).toBeNull();
  });

  it.each(['before pointer up', 'after pointer up'])(
    'does not mistake touch focus %s for keyboard intent and permits later keyboard focus',
    async (timing) => {
      const { container } = renderCard();
      const link = screen.getByRole('link', { name: 'Open Preview scene' });
      vi.useFakeTimers();
      fireEvent.pointerEnter(link, { pointerType: 'touch' });
      fireEvent.pointerDown(link, { pointerType: 'touch' });
      if (timing === 'before pointer up') fireEvent.focus(link);
      fireEvent.pointerUp(link, { pointerType: 'touch' });
      fireEvent.pointerLeave(link, { pointerType: 'touch' });
      if (timing === 'after pointer up') fireEvent.focus(link);
      await act(async () => {
        vi.advanceTimersByTime(1000);
      });
      expect(container.querySelector('video')).toBeNull();
      expect(HTMLMediaElement.prototype.play).not.toHaveBeenCalled();
      fireEvent.blur(link, { relatedTarget: document.body });
      fireEvent.keyDown(document.body, { key: 'Tab' });
      fireEvent.focus(link);
      await act(async () => {
        vi.advanceTimersByTime(600);
      });
      expect(container.querySelector('video')).toHaveAttribute('src', previewUrl);
    }
  );

  it('waits again before loading a different scene into a reused card', async () => {
    const ReusedCard = () => {
      const [current, setCurrent] = React.useState(scene);
      return (
        <>
          <button
            onClick={() =>
              setCurrent({
                ...scene,
                id: 'scene-2',
                previewUrl: '/api/v1/libraries/library-1/generated-assets/preview-2/content',
              })
            }
          >
            Next scene
          </button>
          <CanonicalSceneCard scene={current} imagesAllowed />
        </>
      );
    };
    const { container } = renderCard(<ReusedCard />);
    vi.useFakeTimers();
    fireEvent.pointerEnter(screen.getByRole('article'), { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    const oldVideo = container.querySelector('video');
    vi.mocked(HTMLMediaElement.prototype.play).mockClear();
    fireEvent.click(screen.getByRole('button', { name: 'Next scene' }));
    expect(oldVideo).not.toHaveAttribute('src');
    expect(HTMLMediaElement.prototype.play).not.toHaveBeenCalled();
    expect(container.querySelector('video')).toBeNull();
    await act(async () => {
      vi.advanceTimersByTime(600);
    });
    expect(container.querySelector('video')).toHaveAttribute(
      'src',
      '/api/v1/libraries/library-1/generated-assets/preview-2/content'
    );
  });

  it('starts a settled hover at 200ms and releases it when scrolling', async () => {
    const { container } = renderCard();
    vi.useFakeTimers();
    fireEvent.pointerEnter(screen.getByRole('article'), { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(199);
    });
    expect(container.querySelector('video')).toBeNull();
    await act(async () => {
      vi.advanceTimersByTime(1);
    });
    expect(container.querySelector('video')).not.toBeNull();
    fireEvent.scroll(document);
    expect(container.querySelector('video')).toBeNull();
  });

  it('cancels a brief hover before any media is requested', async () => {
    const { container } = renderCard();
    vi.useFakeTimers();
    fireEvent.pointerEnter(screen.getByRole('article'), { pointerType: 'mouse' });
    await act(async () => {
      vi.advanceTimersByTime(100);
    });
    fireEvent.pointerLeave(screen.getByRole('article'));
    await act(async () => {
      vi.advanceTimersByTime(1000);
    });
    expect(container.querySelector('video')).toBeNull();
    expect(HTMLMediaElement.prototype.play).not.toHaveBeenCalled();
  });

  it.each(['media error', 'autoplay denied', 'unmount'])(
    'releases the preview and retains still-image fallback after %s',
    async (failure) => {
      const { container, unmount } = renderCard();
      if (failure === 'autoplay denied')
        vi.mocked(HTMLMediaElement.prototype.play).mockRejectedValue(
          new DOMException('Not allowed', 'NotAllowedError')
        );
      vi.useFakeTimers();
      fireEvent.pointerEnter(screen.getByRole('article'), { pointerType: 'mouse' });
      await act(async () => {
        vi.advanceTimersByTime(600);
      });
      const video = container.querySelector('video');
      if (failure === 'media error') fireEvent.error(video!);
      if (failure === 'unmount') unmount();
      expect(container.querySelector('video')).toBeNull();
      if (video) expect(video).not.toHaveAttribute('src');
      if (failure !== 'unmount')
        expect(screen.getByRole('link', { name: 'Open Preview scene' })).toBeInTheDocument();
      expect(HTMLMediaElement.prototype.pause).toHaveBeenCalled();
    }
  );

  describe('VR scenes', () => {
    const stereoUrl = '/api/v1/libraries/library-1/generated-assets/stereo-1/content';
    const vrScene: CanonicalSceneListItem = {
      ...scene,
      isVr: true,
      scrubberState: 'missing',
      scrubberUrl: '',
      previewSource: {
        projection: 'equirectangular_180',
        stereoLayout: 'side_by_side',
        eyeOrder: 'left_first',
      },
    };
    const hover = async (item: CanonicalSceneListItem) => {
      const { container } = renderCard(<CanonicalSceneCard scene={item} imagesAllowed />);
      vi.useFakeTimers();
      fireEvent.pointerEnter(screen.getByRole('article'), { pointerType: 'mouse' });
      await act(async () => {
        vi.advanceTimersByTime(600);
      });
      return container.querySelector('video');
    };
    const placeEye = (video: HTMLVideoElement, width: number, height: number) => {
      Object.defineProperty(video, 'videoWidth', { configurable: true, value: width });
      Object.defineProperty(video, 'videoHeight', { configurable: true, value: height });
      Object.defineProperty(video.parentElement!, 'clientWidth', {
        configurable: true,
        value: 320,
      });
      Object.defineProperty(video.parentElement!, 'clientHeight', {
        configurable: true,
        value: 180,
      });
      fireEvent.loadedMetadata(video);
      fireEvent.playing(video);
    };

    it('plays one eye of the ordinary preview on a flat display with both clips ready', async () => {
      const video = await hover({
        ...vrScene,
        stereoPreviewState: 'ready',
        stereoPreviewUrl: stereoUrl,
        stereoPreview: {
          packing: 'side_by_side',
          crop: 'centre',
          eyeWidth: 480,
          eyeHeight: 480,
          cropDegrees: 90,
          sourceProjection: 'equirectangular_180',
          sourceStereoLayout: 'side_by_side',
        },
      });
      expect(video).toHaveAttribute('src', previewUrl);
      expect(video).toHaveAttribute('data-preview-eye', 'side_by_side:0');
      // Hidden until the eye is placed, so the doubled frame is never seen.
      fireEvent.playing(video!);
      expect(video).toHaveClass('opacity-0');
      placeEye(video!, 320, 160);
      expect(video).toHaveClass('opacity-100');
      expect(video).toHaveStyle({ width: '200%', left: '0%' });
    });

    it("crops today's clip to one eye while the stereo clip is not ready", async () => {
      const video = await hover({ ...vrScene, stereoPreviewState: 'pending' });
      expect(video).toHaveAttribute('src', previewUrl);
      expect(video).toHaveAttribute('data-preview-eye', 'side_by_side:0');
      placeEye(video!, 320, 160);
      expect(video).toHaveStyle({ width: '200%', left: '0%' });
    });

    /** Scrubs the card's ribbon over a one-cue timeline and returns the drawn frame. */
    const scrub = async (item: CanonicalSceneListItem, cell = '0,0,320,160') => {
      const originalFetch = vi.mocked(fetch).getMockImplementation()!;
      vi.mocked(fetch).mockImplementation(async (input, init) =>
        String(input) === scrubberUrl
          ? new Response(
              `WEBVTT\n\n00:00:00.000 --> 00:01:00.000\n../sprite-1/content#xywh=${cell}\n`
            )
          : originalFetch(input, init)
      );
      renderCard(<CanonicalSceneCard scene={item} imagesAllowed />);
      const slider = screen.getByRole('slider', { name: 'Preview position' });
      vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 44));
      fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 50 });
      const svg = await screen.findByRole('img', { name: 'Preview at 00:15' });
      const image = svg.querySelector('image')!;
      // The sprite is drawn only inside its clip: the rectangle a viewer can see.
      const clipId = image.getAttribute('clip-path')?.match(/^url\(#(.+)\)$/)?.[1];
      const clip = clipId ? svg.querySelector(`clipPath[id="${clipId}"] rect`) : null;
      return {
        viewBox: svg.getAttribute('viewBox'),
        clip: clip
          ? ['x', 'y', 'width', 'height'].map((name) => clip.getAttribute(name)).join(' ')
          : null,
      };
    };
    const timeline = (stereoLayout: string, eyeOrder: string): CanonicalSceneListItem => ({
      ...vrScene,
      scrubberState: 'ready',
      scrubberUrl,
      previewSource: undefined,
      scrubberSource: { projection: 'equirectangular_180', stereoLayout, eyeOrder },
    });

    it.each([
      ['side_by_side', 'left_first', '0,0,320,160', '0 0 160 160'],
      ['side_by_side', 'right_first', '0,0,320,160', '160 0 160 160'],
      ['top_bottom', 'left_first', '0,0,320,320', '0 0 320 160'],
      ['top_bottom', 'right_first', '0,0,320,320', '0 160 320 160'],
    ])(
      "draws and clips one eye of a %s %s timeline's ribbon cell",
      async (stereoLayout, eyeOrder, cell, eye) => {
        expect(await scrub(timeline(stereoLayout, eyeOrder), cell)).toEqual({
          viewBox: eye,
          clip: eye,
        });
      }
    );

    it("crops the ribbon from the timeline's own layout, never the preview's", async () => {
      expect(
        await scrub({ ...timeline('mono', 'not_applicable'), previewSource: vrScene.previewSource })
      ).toEqual({ viewBox: '0 0 320 160', clip: '0 0 320 160' });
    });

    it("scrubs a mono scene's whole thumbnail cell", async () => {
      expect(await scrub({ ...scene })).toEqual({
        viewBox: '0 0 320 160',
        clip: '0 0 320 160',
      });
    });

    describe('on a VR device', () => {
      beforeEach(() => localStorage.setItem('vr_mode', 'true'));

      it('plays the ready stereo clip as it is', async () => {
        const video = await hover({
          ...vrScene,
          stereoPreviewState: 'ready',
          stereoPreviewUrl: stereoUrl,
          stereoPreview: {
            packing: 'side_by_side',
            crop: 'centre',
            eyeWidth: 480,
            eyeHeight: 480,
            cropDegrees: 90,
            sourceProjection: 'equirectangular_180',
            sourceStereoLayout: 'side_by_side',
          },
        });
        expect(video).toHaveAttribute('src', stereoUrl);
        expect(video).not.toHaveAttribute('data-preview-eye');
      });

      it('plays the packed preview as it is while the stereo clip is not ready', async () => {
        const video = await hover({ ...vrScene, stereoPreviewState: 'pending' });
        expect(video).toHaveAttribute('src', previewUrl);
        expect(video).not.toHaveAttribute('data-preview-eye');
      });

      it("draws a stereo timeline's whole ribbon cell", async () => {
        expect(await scrub(timeline('side_by_side', 'left_first'))).toEqual({
          viewBox: '0 0 320 160',
          clip: '0 0 320 160',
        });
      });
    });

    it('plays a flat scene preview whole', async () => {
      const video = await hover(scene);
      expect(video).toHaveAttribute('src', previewUrl);
      expect(video).not.toHaveAttribute('data-preview-eye');
      expect(video).toHaveClass('object-cover');
    });
  });
});
