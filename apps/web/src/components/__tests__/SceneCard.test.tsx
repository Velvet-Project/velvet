import React from 'react';
import { fireEvent, render, screen } from '@testing-library/react';
import { useLocation } from '@tanstack/react-router';
import { TanStackRouterTestProvider as MemoryRouter } from '../../test/TanStackRouterTestProvider';
import { beforeEach, describe, expect, it, vi } from 'vitest';
import SceneCard from '../SceneCard';
import HomepageFeed from '../../modules/homepage/components/HomepageFeed';

class ResizeObserverMock {
  observe() {}
  disconnect() {}
  unobserve() {}
}

let mockVideoPreviewEnabled = false;
const mockWarmMediaSource = vi.hoisted(() => vi.fn());
const mockUseCanonicalSceneArtwork = vi.hoisted(() => vi.fn());

vi.mock('../AdminCardActions', () => ({ default: () => null }));
vi.mock('../PersonalCardActions', () => ({ default: () => null }));
vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({
    thumbnailSize: 'medium',
    videoPreviewEnabled: mockVideoPreviewEnabled,
    recommendationMode: 'smart',
  }),
}));

vi.mock('../../app/context/CollectionsProvider', () => ({
  useCollectionsAvailability: () => ({ available: true, isLoading: false }),
}));

vi.mock('../../hooks/useFavorites', () => ({
  useFavorites: () => ({
    isSceneFavorited: () => false,
    addSceneFavorite: vi.fn(),
    removeSceneFavorite: vi.fn(),
  }),
}));

vi.mock('../../utils/media', () => ({
  getProxyPath: (value?: string) => value ?? '',
}));

vi.mock('../../hooks/useCanonicalSceneArtwork', () => ({
  useCanonicalSceneArtwork: mockUseCanonicalSceneArtwork,
}));

vi.mock('../../hooks/usePlaybackWarmIntent', () => ({
  usePlaybackWarmIntent: () => ({}),
}));

vi.mock('../../utils/mediaWarmup', () => ({
  warmMediaSource: mockWarmMediaSource,
}));

vi.mock('../SmartImage', () => ({
  default: ({ src, alt, className }: { src: string; alt: string; className: string }) => (
    <img src={src} alt={alt} className={className} />
  ),
}));

const LocationProbe = () => {
  const location = useLocation();
  return <div data-testid="location-probe">{location.pathname}</div>;
};

describe('SceneCard', () => {
  beforeEach(() => {
    vi.stubGlobal('ResizeObserver', ResizeObserverMock);
    mockVideoPreviewEnabled = false;
    mockWarmMediaSource.mockClear();
    mockUseCanonicalSceneArtwork.mockClear();

    Object.defineProperty(HTMLElement.prototype, 'clientWidth', {
      configurable: true,
      get() {
        return 100;
      },
    });

    Object.defineProperty(HTMLElement.prototype, 'scrollWidth', {
      configurable: true,
      get() {
        return 220;
      },
    });
  });

  it('opens the actual homepage recommendation explanation', async () => {
    render(
      <MemoryRouter renderDirect>
        <HomepageFeed
          thumbnailSize="medium"
          visibleFeed={[
            {
              id: 'recommended-scene',
              title: 'Scene one',
              feedReason: { type: 'recommendation', because: 'Scene two' },
            },
          ]}
          isLoading={false}
        />
      </MemoryRouter>
    );
    fireEvent.click(screen.getByRole('button', { name: 'More actions for Scene one' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Why this scene?' }));
    expect(await screen.findByText('Because you watched Scene two')).toBeVisible();
  });

  it('renders the canonical thumbnail supplied by the browse response without a detail lookup', () => {
    const artworkUrl =
      '/api/v1/libraries/00000000-0000-4000-8000-000000000001/generated-assets/2dc8d489-1bde-4c78-a33a-58b5eb171246/content';
    const { rerender } = render(
      <MemoryRouter renderDirect>
        <SceneCard scene={{ id: 'scene-artwork', title: 'Scene Artwork', paths: {} }} />
      </MemoryRouter>
    );
    expect(screen.queryByRole('img', { name: 'Scene Artwork cover' })).not.toBeInTheDocument();

    rerender(
      <MemoryRouter renderDirect>
        <SceneCard
          scene={{ id: 'scene-artwork', title: 'Scene Artwork', paths: { screenshot: artworkUrl } }}
        />
      </MemoryRouter>
    );

    expect(screen.getByRole('img', { name: 'Scene Artwork cover' })).toHaveAttribute(
      'src',
      artworkUrl
    );
    expect(mockUseCanonicalSceneArtwork).not.toHaveBeenCalled();
  });

  it('does not start a canonical artwork detail request for each browse card', () => {
    render(
      <MemoryRouter renderDirect>
        <>
          {Array.from({ length: 24 }, (_, index) => (
            <SceneCard
              key={index}
              scene={{
                id: `scene-${index}`,
                title: `Scene ${index}`,
                paths: { screenshot: `/legacy-${index}.jpg` },
                tags: [],
                files: [],
              }}
            />
          ))}
        </>
      </MemoryRouter>
    );

    expect(mockUseCanonicalSceneArtwork).not.toHaveBeenCalled();
    expect(screen.queryAllByRole('img')).toHaveLength(0);
  });

  it('keeps the caption menu at a 44px touch target', () => {
    render(
      <MemoryRouter renderDirect>
        <SceneCard
          scene={{
            id: 'scene-1',
            title: 'Scene One',
            paths: { screenshot: '/scene-1.jpg' },
            tags: [],
            files: [],
          }}
        />
      </MemoryRouter>
    );

    const bookmarkButton = screen.getByRole('button', { name: /More actions for/ });
    expect(bookmarkButton.className).toContain('h-11');
    expect(bookmarkButton.className).toContain('w-11');
  });

  it('keeps the card shadow depth stable on hover', () => {
    const { container } = render(
      <MemoryRouter renderDirect>
        <SceneCard
          scene={{
            id: 'scene-stable-hover',
            title: 'Stable Hover',
            paths: { screenshot: '/stable-hover.jpg' },
            tags: [],
            files: [],
          }}
        />
      </MemoryRouter>
    );

    const cardSurface = container.querySelector('article') as HTMLElement;
    expect(cardSurface.className).toContain('media-card');
    expect(cardSurface.className).not.toContain('shadow-card');
    expect(cardSurface.className).not.toContain('group-hover:shadow-card-hover');
  });

  it('reserves a preview layer when the scene has no preview video', () => {
    render(
      <MemoryRouter renderDirect>
        <SceneCard
          scene={{
            id: 'scene-without-preview',
            title: 'No Preview Scene',
            paths: { screenshot: '/without-preview.jpg' },
            tags: [],
            files: [],
          }}
        />
      </MemoryRouter>
    );

    const previewHolder = screen.getByTestId('scene-preview-holder');
    expect(previewHolder.className).toContain('absolute');
    expect(previewHolder.className).toContain('inset-0');
    expect(previewHolder.querySelector('video')).toBeNull();
  });

  it('keeps scene navigation separate from nested entity and favorite actions', async () => {
    const { container } = render(
      <MemoryRouter renderDirect initialEntries={['/scenes']}>
        <LocationProbe />
        <SceneCard
          scene={{
            id: 'scene-links',
            title: 'Scene With Links',
            paths: { screenshot: '/scene-links.jpg' },
            tags: [],
            files: [],
            studio: { id: 'studio-1', name: 'Studio One' },
            performers: [{ id: 'performer-1', name: 'Performer One' }],
          }}
        />
      </MemoryRouter>
    );

    const anchors = Array.from(container.querySelectorAll('a'));
    expect(anchors.some((anchor) => anchor.querySelector('a, button, [role="button"]'))).toBe(
      false
    );

    fireEvent.click(screen.getByRole('button', { name: /More actions for/ }));
    fireEvent.click(await screen.findByRole('button', { name: 'Save to collection' }));
    expect(screen.getByTestId('location-probe').textContent).toBe('/scenes');

    fireEvent.click(screen.getByRole('link', { name: 'Studio One' }));
    expect(screen.getByTestId('location-probe').textContent).toBe('/studio/studio-1');

    fireEvent.click(screen.getByRole('link', { name: 'Performer One' }));
    expect(screen.getByTestId('location-probe').textContent).toBe('/performer/performer-1');

    fireEvent.click(screen.getByRole('link', { name: 'Open Scene With Links' }));
    expect(screen.getByTestId('location-probe').textContent).toBe('/scene/scene-links');
  });

  it('clamps long titles on the shared card', () => {
    render(
      <MemoryRouter renderDirect>
        <div>
          <SceneCard
            scene={{
              id: 'scene-2',
              title: 'A Very Long Scene Title That Should Overflow The Card Width',
              paths: { screenshot: '/scene-2.jpg' },
              tags: [],
              files: [],
            }}
          />
          <SceneCard
            scene={{
              id: 'scene-4',
              title: 'Another Very Long Scene Title That Also Overflows The Card Width',
              paths: { screenshot: '/scene-4.jpg' },
              tags: [],
              files: [],
            }}
          />
        </div>
      </MemoryRouter>
    );

    const firstTitle = screen.getByText(/A Very Long Scene Title/);
    const secondTitle = screen.getByText(/Another Very Long Scene Title/);

    expect(firstTitle.className).toContain('line-clamp-2');
    expect(secondTitle.className).toContain('line-clamp-2');
    expect(firstTitle.className).not.toContain('scene-card-text-scroll');
    expect(secondTitle.className).not.toContain('scene-card-text-scroll');
  });

  it('does not give card hover previews a raw media-file URL', () => {
    mockVideoPreviewEnabled = true;
    const play = vi.fn().mockResolvedValue(undefined);

    Object.defineProperty(HTMLMediaElement.prototype, 'play', {
      configurable: true,
      value: play,
    });

    render(
      <MemoryRouter renderDirect>
        <SceneCard
          scene={{
            id: 'scene-hover-preview',
            title: 'Hover Preview Scene',
            paths: { screenshot: '/scene-hover-preview.jpg', preview: '/scene-hover-preview.mp4' },
            tags: [],
            files: [{ duration: 100 }],
          }}
        />
      </MemoryRouter>
    );

    fireEvent.mouseEnter(screen.getByRole('link', { name: 'Open Hover Preview Scene' }));

    expect(
      screen.getByRole('link', { name: 'Open Hover Preview Scene' }).querySelector('video')
    ).toBeNull();
    expect(play).not.toHaveBeenCalled();
  });

  it('does not warm a raw scene stream when a preview card is hovered', () => {
    mockVideoPreviewEnabled = true;

    render(
      <MemoryRouter renderDirect>
        <SceneCard
          scene={{
            id: 'scene-hover-warmup',
            title: 'Warmup Scene',
            paths: {
              screenshot: '/scene-hover-warmup.jpg',
              preview: '/scene-hover-warmup-preview.mp4',
              stream: '/scene-hover-warmup-stream.mp4',
            },
            tags: [],
            files: [{ duration: 100 }],
          }}
        />
      </MemoryRouter>
    );

    fireEvent.mouseEnter(screen.getByRole('link', { name: 'Open Warmup Scene' }));

    expect(mockWarmMediaSource).not.toHaveBeenCalled();
  });

  it('does not expose a raw preview through the card scrub surface', () => {
    mockVideoPreviewEnabled = true;
    window.HTMLMediaElement.prototype.pause = vi.fn();

    render(
      <MemoryRouter renderDirect>
        <SceneCard
          scene={{
            id: 'scene-3',
            title: 'Preview Scene',
            paths: { screenshot: '/scene-3.jpg', preview: '/scene-3.mp4' },
            tags: [],
            files: [{ duration: 100 }],
          }}
        />
      </MemoryRouter>
    );

    const card = screen.getByRole('article');
    const cardLink = screen.getByRole('link', { name: 'Open Preview Scene' });
    fireEvent.mouseEnter(cardLink);

    fireEvent.mouseMove(card.querySelector('.aspect-video') as HTMLDivElement, {
      clientX: 80,
      clientY: 75,
    });
    expect(card.querySelector('video')).toBeNull();
  });
});
