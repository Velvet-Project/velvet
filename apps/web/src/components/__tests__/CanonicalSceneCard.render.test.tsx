import { queryKeys } from '../../platform/query/keys';
import { sceneCoverTarget } from '../../platform/velvet/catalogArtworkQueries';
import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, cleanup, fireEvent, render, screen } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import CanonicalSceneCard from '../CanonicalSceneCard';
import SceneCard from '../SceneCard';
import { useSceneCardPreview } from '../SceneCardPreview';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

const imageRenders = vi.hoisted(() => ({ count: 0 }));

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  useNavigate: () => vi.fn(),
  Link: ({
    to,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & {
    to: string;
    params?: unknown;
    search?: unknown;
  }) => {
    delete props.params;
    delete props.search;
    return <a href={to} {...props} />;
  },
}));
vi.mock('../AdminCardActions', () => ({ default: () => null }));
vi.mock('../PersonalCardActions', () => ({ default: () => null }));
vi.mock('../SceneCardPreview', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../SceneCardPreview')>()),
  useSceneCardPreview: vi.fn(() => ({
    interactions: {},
    preview: null,
    manualPreviewAllowed: true,
  })),
}));
vi.mock('../PolicyImage', async (importOriginal) => {
  const Actual = (await importOriginal<typeof import('../PolicyImage')>()).default;
  return {
    default: (props: React.ComponentProps<typeof Actual>) => {
      imageRenders.count += 1;
      return <Actual {...props} />;
    },
  };
});
vi.mock('../../hooks/usePlaybackWarmIntent', () => ({
  usePlaybackWarmIntent: () => ({}),
}));
vi.mock('../../app/context/SettingsProvider', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../app/context/SettingsProvider')>()),
  useSettings: () => ({ recommendationMode: 'off' }),
}));
vi.mock('../../platform/velvet/generatedAssetContent', async (importOriginal) => ({
  ...(await importOriginal<typeof import('../../platform/velvet/generatedAssetContent')>()),
  readGeneratedThumbnailTimeline: vi.fn(async () => [
    {
      start: 0,
      end: 60000,
      url: '/api/v1/libraries/library-1/generated-assets/sprite-1/content',
      x: 0,
      y: 0,
      width: 160,
      height: 90,
    },
  ]),
}));

const artworkUrl = '/api/v1/libraries/library-1/generated-assets/artwork-1/content';
const scrubberUrl = '/api/v1/libraries/library-1/generated-assets/timeline-1/content';
const scene: CanonicalSceneListItem = {
  id: 'scene-1',
  libraryId: 'library-1',
  title: 'Render scene',
  description: '',
  performers: [],
  studios: [],
  tags: [],
  durationMs: 60000,
  width: 1920,
  height: 1080,
  isVr: false,
  interactive: false,
  organized: true,
  createdAt: '2026-09-08T00:00:00Z',
  updatedAt: '2026-09-08T00:00:00Z',
  artworkState: 'ready',
  artworkUrl,
  previewState: 'missing',
  previewUrl: '',
  scrubberState: 'ready',
  scrubberUrl,
};

let client: QueryClient;
const wrap = (node: React.ReactNode) => (
  <QueryClientProvider client={client}>{node}</QueryClientProvider>
);
const previewCalls = () => vi.mocked(useSceneCardPreview).mock.calls;

beforeEach(() => {
  imageRenders.count = 0;
  vi.mocked(useSceneCardPreview).mockClear();
  client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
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
});

afterEach(() => {
  cleanup();
  client.clear();
  vi.unstubAllGlobals();
});

describe('CanonicalSceneCard render ownership', () => {
  it('skips re-rendering for an unchanged scene but renders policy and favorite changes', () => {
    const onOpen = vi.fn();
    const onFavoriteClick = vi.fn();
    const view = render(
      wrap(
        <CanonicalSceneCard
          scene={scene}
          imagesAllowed
          onOpen={onOpen}
          collectionsEnabled
          favorited={false}
          onFavoriteClick={onFavoriteClick}
        />
      )
    );
    const initial = imageRenders.count;
    view.rerender(
      wrap(
        <CanonicalSceneCard
          scene={scene}
          imagesAllowed
          onOpen={onOpen}
          collectionsEnabled
          favorited={false}
          onFavoriteClick={onFavoriteClick}
        />
      )
    );
    expect(imageRenders.count).toBe(initial);

    view.rerender(
      wrap(
        <CanonicalSceneCard
          scene={scene}
          imagesAllowed
          onOpen={onOpen}
          collectionsEnabled
          favorited
          onFavoriteClick={onFavoriteClick}
        />
      )
    );
    expect(screen.getByRole('button', { name: 'Remove from collection' })).toHaveAttribute(
      'aria-pressed',
      'true'
    );

    view.rerender(
      wrap(
        <CanonicalSceneCard
          scene={scene}
          imagesAllowed={false}
          onOpen={onOpen}
          collectionsEnabled
          favorited
          onFavoriteClick={onFavoriteClick}
        />
      )
    );
    expect(screen.getByRole('img', { name: 'Render scene cover' })).not.toHaveAttribute('src');

    view.rerender(
      wrap(
        <CanonicalSceneCard
          scene={{ ...scene, title: 'Renamed scene' }}
          imagesAllowed={false}
          onOpen={onOpen}
          collectionsEnabled
          favorited
          onFavoriteClick={onFavoriteClick}
        />
      )
    );
    expect(screen.getByRole('link', { name: 'Open Renamed scene' })).toBeInTheDocument();
  });

  it('passes the scene id to a shared open callback', () => {
    const onOpen = vi.fn();
    render(wrap(<CanonicalSceneCard scene={scene} imagesAllowed onOpen={onOpen} />));
    fireEvent.click(screen.getByRole('link', { name: 'Open Render scene' }));
    expect(onOpen).toHaveBeenCalledWith('scene-1');
  });

  it('keeps SceneCard memoized for an unchanged scene', () => {
    const homeScene = {
      id: 'scene-2',
      title: 'Home scene',
      libraryId: 'library-1',
      paths: { screenshot: artworkUrl },
    };
    const reason = { type: 'performer_pick' as const, performerName: 'Performer' };
    const Parent = ({ tick }: { tick: number }) => (
      <div data-tick={tick}>
        <SceneCard scene={homeScene} feedReason={reason} />
      </div>
    );
    const view = render(wrap(<Parent tick={0} />));
    const initial = imageRenders.count;
    view.rerender(wrap(<Parent tick={1} />));
    expect(imageRenders.count).toBe(initial);
  });

  it('keeps live scrub feedback in the scrubber and commits the final position on leave', async () => {
    render(wrap(<CanonicalSceneCard scene={scene} imagesAllowed />));
    const slider = screen.getByRole('slider', { name: 'Preview position' });
    vi.spyOn(slider, 'getBoundingClientRect').mockReturnValue(new DOMRect(0, 0, 200, 44));
    fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 20 });
    expect(await screen.findByRole('img', { name: 'Preview at 00:06' })).toBeInTheDocument();
    const cardRendersAfterActivation = previewCalls().length;

    for (const clientX of [40, 60, 80, 100, 120]) {
      fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX });
    }
    // Visible scrub feedback still follows the pointer.
    expect(await screen.findByRole('img', { name: 'Preview at 00:36' })).toBeInTheDocument();
    expect(screen.getByRole('slider')).toHaveAttribute('aria-valuetext', '00:36');
    // The card itself does not re-render per pointer move.
    expect(previewCalls().length).toBe(cardRendersAfterActivation);
    expect(previewCalls().at(-1)?.[3]).toBeUndefined();

    act(() => {
      fireEvent.pointerLeave(slider.parentElement!, {
        pointerType: 'mouse',
        relatedTarget: screen.getByRole('article'),
      });
    });
    expect(previewCalls().at(-1)?.[2]).toBe(false);
    expect(previewCalls().at(-1)?.[3]).toEqual({
      sceneId: 'scene-1',
      timelineUrl: scrubberUrl,
      positionMs: 36000,
      display: 'flat',
    });
  });

  it('commits the keyboard scrub position when the scrubber is closed', async () => {
    render(wrap(<CanonicalSceneCard scene={scene} imagesAllowed />));
    const slider = screen.getByRole('slider', { name: 'Preview position' });
    fireEvent.focus(slider);
    fireEvent.change(slider, { target: { value: '45000' } });
    expect(slider).toHaveAttribute('aria-valuetext', '00:45');
    fireEvent.keyDown(slider, { key: 'Escape' });
    expect(previewCalls().at(-1)?.[2]).toBe(false);
    expect(previewCalls().at(-1)?.[3]).toEqual(expect.objectContaining({ positionMs: 45000 }));
  });
});

describe('CanonicalSceneCard artwork priority', () => {
  it('loads leading artwork eagerly at high priority and later artwork lazily', () => {
    render(
      wrap(
        <>
          <CanonicalSceneCard scene={scene} imagesAllowed imagePriority="high" />
          <CanonicalSceneCard
            scene={{ ...scene, id: 'scene-3', title: 'Later scene' }}
            imagesAllowed
          />
        </>
      )
    );
    const leading = screen.getByRole('img', { name: 'Render scene cover' });
    expect(leading).toHaveAttribute('loading', 'eager');
    expect(leading).toHaveAttribute('fetchpriority', 'high');
    expect(leading).toHaveAttribute('decoding', 'async');
    expect(leading).toHaveAttribute('src', artworkUrl);
    const later = screen.getByRole('img', { name: 'Later scene cover' });
    expect(later).toHaveAttribute('loading', 'lazy');
    expect(later).toHaveAttribute('fetchpriority', 'low');
    expect(later).toHaveAttribute('decoding', 'async');
  });

  it('never requests leading artwork before policy allows images', () => {
    const view = render(
      wrap(<CanonicalSceneCard scene={scene} imagesAllowed={false} imagePriority="high" />)
    );
    const image = screen.getByRole('img', { name: 'Render scene cover' });
    expect(image).not.toHaveAttribute('src');
    view.rerender(wrap(<CanonicalSceneCard scene={scene} imagesAllowed imagePriority="high" />));
    expect(screen.getByRole('img', { name: 'Render scene cover' })).toHaveAttribute(
      'src',
      artworkUrl
    );
  });
});

describe('CanonicalSceneCard unmatched scenes', () => {
  const unmatched: CanonicalSceneListItem = { ...scene, id: 'scene-unmatched', organized: false };

  it('shows viewers a neutral pending mark on a scene whose details are not matched yet', () => {
    render(wrap(<CanonicalSceneCard scene={unmatched} imagesAllowed />));

    expect(screen.getByRole('img', { name: 'Details pending' })).toBeTruthy();
    expect(screen.queryByRole('img', { name: 'Unmatched' })).toBeNull();
  });

  it('keeps the administrator warning instead of the pending mark', () => {
    render(wrap(<CanonicalSceneCard scene={unmatched} imagesAllowed showUnorganizedStatus />));

    expect(screen.getByRole('img', { name: 'Unmatched' })).toBeTruthy();
    expect(screen.queryByRole('img', { name: 'Details pending' })).toBeNull();
  });

  it('shows no mark on a matched scene', () => {
    render(wrap(<CanonicalSceneCard scene={scene} imagesAllowed />));

    expect(screen.queryByRole('img', { name: 'Details pending' })).toBeNull();
    expect(screen.queryByRole('img', { name: 'Unmatched' })).toBeNull();
  });
});

it('opens the film route from both poster and title', () => {
  const view = render(
    wrap(<CanonicalSceneCard scene={{ ...scene, contentType: 'film' }} imagesAllowed />)
  );
  expect(view.container.querySelectorAll('a[href="/film/$id"]')).toHaveLength(2);
});

it('keeps Home posters to a title and release year', () => {
  const view = render(
    wrap(
      <CanonicalSceneCard
        scene={{ ...scene, contentType: 'film', releaseDate: '2015-04-01' }}
        imagesAllowed
        compactPoster
        showProgress={false}
      />
    )
  );
  expect(view.container.querySelector('article')?.textContent).toBe(scene.title + '2015');
});

it('widens a film in its row and restores adjacent posters without replacing the scrubber', () => {
  const width = vi.spyOn(document.documentElement, 'clientWidth', 'get').mockReturnValue(1000);
  const box = vi.spyOn(HTMLElement.prototype, 'getBoundingClientRect').mockImplementation(function (
    this: HTMLElement
  ) {
    return new DOMRect(0, 0, this.hasAttribute('data-film-grid') ? 600 : 140, 285);
  });
  try {
    vi.mocked(useSceneCardPreview).mockReturnValueOnce({
      interactions: {},
      preview: <video muted />,
      manualPreviewAllowed: true,
    } as ReturnType<typeof useSceneCardPreview>);
    const view = render(
      wrap(
        <ul
          data-film-grid
          style={{
            display: 'grid',
            gridTemplateColumns: '140px 140px 140px 140px',
            columnGap: '12px',
          }}
        >
          <li />
          <li />
          <li />
          <li>
            <CanonicalSceneCard
              scene={{
                ...scene,
                contentType: 'film',
                studios: [{ id: 'studio', name: 'Example studio' }],
                performers: [{ id: 'actor', name: 'Sample actor' }],
              }}
              imagesAllowed
              compactPoster
            />
          </li>
          <li />
        </ul>
      )
    );
    const video = view.container.querySelector('video')!;
    const slider = screen.getByRole('slider');
    expect(screen.queryByTestId('film-quick-preview')).toBeNull();
    const checkCredits = () => {
      expect(screen.getByRole('link', { name: 'Sample actor' })).toHaveAttribute(
        'href',
        '/performer/$id'
      );
      expect(screen.getByRole('link', { name: 'Example studio' })).toHaveAttribute(
        'href',
        '/studio/$id'
      );
    };
    checkCredits();
    fireEvent.playing(video);
    checkCredits();
    const overlay = screen.getByTestId('film-quick-preview');
    const cells = screen.getAllByRole('listitem');
    expect(overlay).not.toHaveClass('absolute');
    expect(parseFloat(cells[3].style.flexBasis)).toBeGreaterThan(140);
    expect(parseFloat(cells[0].style.flexBasis)).toBeLessThan(140);
    expect(cells[4].style.flexBasis).toBe('141px');
    expect(cells[3].style.height).toBe('285px');
    expect(overlay).toHaveTextContent('Example studio');
    expect(overlay).toHaveTextContent('Sample actor');
    expect(overlay).toHaveTextContent('1080p');
    expect(overlay).toHaveTextContent('1:00');
    expect(overlay).toContainElement(slider);
    expect(overlay).toContainElement(video);
    expect(screen.getByTestId('scene-preview-holder')).toHaveClass('bg-black');
    fireEvent.pointerMove(slider, { pointerType: 'mouse', clientX: 900, clientY: 300 });
    expect(screen.getByTestId('film-quick-preview')).toContainElement(slider);
    fireEvent.pointerLeave(overlay, { pointerType: 'mouse' });
    expect(cells[3].style.flexBasis).toBe('');
    expect(cells[0].style.height).toBe('');
    checkCredits();
    expect(screen.getByTestId('scene-preview-holder')).not.toHaveClass('bg-black');
    expect(screen.queryByTestId('film-quick-preview')).toBeNull();
    expect(screen.getByRole('slider')).toBe(slider);
  } finally {
    width.mockRestore();
    box.mockRestore();
  }
});

it('opens film actions without navigation, suspends preview, and restores focus after Escape', async () => {
  const onOpen = vi.fn();
  const feedback = vi.fn();
  render(
    wrap(
      <CanonicalSceneCard
        scene={{ ...scene, contentType: 'film' }}
        imagesAllowed
        onOpen={onOpen}
        onRecommendationFeedback={feedback}
      />
    )
  );
  const trigger = screen.getByRole('button', { name: 'More actions for Render scene' });
  fireEvent.click(trigger);
  const action = await screen.findByRole('button', { name: 'View film' });
  expect(previewCalls().at(-1)?.[1]).toBe(false);
  expect(onOpen).not.toHaveBeenCalled();
  fireEvent.keyDown(action, { key: 'Escape' });
  expect(screen.queryByRole('dialog')).toBeNull();
  expect(trigger).toHaveFocus();
  fireEvent.click(trigger);
  await act(async () => {
    fireEvent.click(await screen.findByRole('button', { name: 'Not interested' }));
  });
  expect(feedback).toHaveBeenCalledWith({
    kind: 'scene',
    id: scene.id,
    libraryId: scene.libraryId,
    action: 'dismiss',
  });
  expect(screen.queryByRole('dialog')).toBeNull();
  expect(onOpen).not.toHaveBeenCalled();
});

describe('landscape film artwork', () => {
  const film = { ...scene, contentType: 'film' as const };
  const wide = artworkUrl.replace('artwork-1', 'wide');
  const poster = {
    selected: true,
    width: 600,
    height: 900,
    source: 'plugin-tmdb',
    status: 'ready',
    url: artworkUrl,
  };
  const setup = (recipeVersion = 'provider-scene-cover-v1') => {
    vi.stubGlobal('IntersectionObserver', undefined);
    client.setQueryData(queryKeys.catalogArtwork(sceneCoverTarget(scene.libraryId, scene.id)), {
      libraryId: scene.libraryId,
      targetId: scene.id,
      url: artworkUrl,
      recipeVersion,
      candidates: [poster, { ...poster, selected: false, width: 1600, url: wide }],
    });
    return render(wrap(<CanonicalSceneCard scene={film} landscape imagesAllowed />));
  };
  it('uses a wide provider image, then a generated still and finally the original poster on errors', async () => {
    setup();
    const image = screen.getByAltText('Render scene cover');
    expect(image).toHaveAttribute('src', wide);
    expect(image).toHaveClass('object-cover');
    fireEvent.error(image);
    const still = await screen.findByAltText('Render scene still');
    expect(still).toHaveAttribute(
      'src',
      '/api/v1/libraries/library-1/generated-assets/sprite-1/backup-still'
    );
    fireEvent.error(still);
    expect(screen.getByAltText('Render scene cover')).toHaveAttribute('src', artworkUrl);
  });
  it('respects a manually chosen cover', () => {
    setup('manual');
    expect(screen.getByAltText('Render scene cover')).toHaveAttribute('src', artworkUrl);
  });
});
