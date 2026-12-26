import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import CanonicalSceneCard from '../CanonicalSceneCard';
import SceneCard from '../SceneCard';
import { summaryCardMedia } from '../../platform/velvet/sceneCardMedia';
import RelatedSceneRecommendations from '../RelatedSceneRecommendations';
import PerformerRecommendations from '../PerformerRecommendations';
import HomepageRecommendationRail from '../../modules/homepage/components/HomepageRecommendationRail';
import { useHomepageFeed } from '../../modules/homepage/hooks/useHomepageFeed';
import { SettingsProvider } from '../../app/context/SettingsProvider';
import { SessionAuthProvider } from '../../app/context/SessionAuthProvider';
import { TanStackRouterTestProvider } from '../../test/TanStackRouterTestProvider';
import {
  listCanonicalScenes,
  type CanonicalSceneListItem,
} from '../../platform/velvet/canonicalScenesSdk';
import { listEntitySceneViews } from '../../platform/velvet/catalogViewModels';
import { selectScenePreview } from '../scenePreviewSelection';

// Every card source, given a stereo-packed scene, must reach the card's preview selection with
// the scene's stereo layout, so the hover preview shows one eye.
vi.mock('../scenePreviewSelection', async (importOriginal) => {
  const original = await importOriginal<typeof import('../scenePreviewSelection')>();
  return { ...original, selectScenePreview: vi.fn(original.selectScenePreview) };
});
vi.mock('../../modules/recommendations/useRecommendationFeedback', () => ({
  useRecommendationFeedback: () => ({
    items: [],
    update: vi.fn(),
    undo: null,
    error: false,
    enabled: true,
    canChoose: false,
  }),
}));
vi.mock('../../modules/recommendations/RecommendationFeedbackStatus', () => ({
  default: () => null,
}));
// The eye each card hands its thumbnail ribbon.
const ribbon = vi.hoisted(() => ({ eyes: [] as unknown[] }));
vi.mock('../SceneCardScrubber', () => ({
  default: ({ eye }: { eye?: unknown }) => {
    ribbon.eyes.push(eye);
    return null;
  },
}));

const previewUrl = '/api/v1/libraries/library-1/generated-assets/preview-1/content';
const stereoScene: CanonicalSceneListItem = {
  id: '01a1b97d-5088-76ee-a363-366a6f4e8107',
  libraryId: 'library-1',
  title: 'Fern Revisited',
  description: '',
  performers: [{ id: 'performer-1', name: 'Performer' }],
  studios: [{ id: 'studio-1', name: 'Studio' }],
  tags: [],
  durationMs: 60000,
  width: 7680,
  height: 3840,
  isVr: true,
  interactive: false,
  organized: true,
  createdAt: '2026-11-01T00:00:00Z',
  updatedAt: '2026-11-01T00:00:00Z',
  artworkState: 'missing',
  artworkUrl: '',
  previewState: 'ready',
  previewUrl,
  scrubberState: 'missing',
  scrubberUrl: '',
  previewSource: {
    projection: 'equirectangular_180',
    stereoLayout: 'side_by_side',
    eyeOrder: 'unspecified',
  },
  // The timeline comes from another version than the preview.
  scrubberSource: {
    projection: 'equirectangular_360',
    stereoLayout: 'top_bottom',
    eyeOrder: 'right_first',
  },
};
const recommendation = { scene: stereoScene, score: 1, reasons: [], sources: ['related'] };

const clients: QueryClient[] = [];
const renderSource = (node: React.ReactNode) => {
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  clients.push(client);
  return render(
    <QueryClientProvider client={client}>
      <SessionAuthProvider>
        <SettingsProvider>
          <TanStackRouterTestProvider renderDirect>{node}</TanStackRouterTestProvider>
        </SettingsProvider>
      </SessionAuthProvider>
    </QueryClientProvider>
  );
};

/** Every card cropped its ribbon from the timeline's own layout. */
const expectRibbonEyesFromTheTimeline = () => {
  expect(ribbon.eyes.length).toBeGreaterThan(0);
  for (const eye of ribbon.eyes) expect(eye).toEqual({ stereoLayout: 'top_bottom', index: 1 });
};

/** What the card's preview selection chose for the stereo scene, once a card rendered it. */
const selectedKind = async () => {
  await screen.findByRole('article');
  const calls = vi.mocked(selectScenePreview).mock.calls;
  const index = calls.findIndex(([scene]) => (scene as { id?: string }).id === stereoScene.id);
  expect(index).toBeGreaterThanOrEqual(0);
  return vi.mocked(selectScenePreview).mock.results[index].value;
};

describe('card sources carry the stereo layout to the preview selection', () => {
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
              ? { items: [stereoScene], nextCursor: null, total: 1 }
              : path.endsWith('/recommendations')
                ? { items: [recommendation], nextCursor: null }
                : path.endsWith('/entities')
                  ? { items: [], nextCursor: null }
                  : { authenticated: false };
        return new Response(JSON.stringify(value), {
          headers: { 'Content-Type': 'application/json' },
        });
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
      'matchMedia',
      vi.fn((query: string) => ({
        matches: false,
        media: query,
        addEventListener() {},
        removeEventListener() {},
      }))
    );
  });

  afterEach(() => {
    cleanup();
    clients.splice(0).forEach((client) => client.clear());
    vi.mocked(selectScenePreview).mockClear();
    ribbon.eyes = [];
    vi.unstubAllGlobals();
  });

  it('Scenes browse (listCanonicalScenes)', async () => {
    const page = await listCanonicalScenes('library-1');
    renderSource(<CanonicalSceneCard scene={page.items[0]} imagesAllowed />);
    expect(await selectedKind()).toMatchObject({
      kind: 'one-eye',
      eye: { stereoLayout: 'side_by_side', index: 0 },
    });
    expectRibbonEyesFromTheTimeline();
  });

  it('a VR device takes the stereo display path and crops no ribbon', async () => {
    localStorage.setItem('vr_mode', 'true');
    renderSource(
      <CanonicalSceneCard
        scene={{
          ...stereoScene,
          stereoPreviewState: 'ready',
          stereoPreviewUrl: '/api/v1/libraries/library-1/generated-assets/stereo-1/content',
          stereoPreview: {
            packing: 'side_by_side',
            crop: 'centre',
            eyeWidth: 480,
            eyeHeight: 480,
            cropDegrees: 90,
            sourceProjection: 'equirectangular_180',
            sourceStereoLayout: 'side_by_side',
          },
        }}
        imagesAllowed
      />
    );
    expect(await selectedKind()).toMatchObject({ kind: 'stereo' });
    expect(ribbon.eyes.length).toBeGreaterThan(0);
    for (const eye of ribbon.eyes) expect(eye).toBeUndefined();
  });

  it('performer and studio pages (listEntitySceneViews)', async () => {
    const page = await listEntitySceneViews('library-1', 'studio', 'studio-1');
    renderSource(<CanonicalSceneCard scene={page.scenes[0]} imagesAllowed />);
    expect(await selectedKind()).toMatchObject({ kind: 'one-eye' });
    expectRibbonEyesFromTheTimeline();
  });

  it("the scene page's related scenes", async () => {
    renderSource(
      <RelatedSceneRecommendations libraryId="library-1" sceneId="scene-0" imagesAllowed />
    );
    expect(await selectedKind()).toMatchObject({ kind: 'one-eye' });
    expectRibbonEyesFromTheTimeline();
  });

  it("a performer's recommended scenes", async () => {
    renderSource(
      <PerformerRecommendations
        libraryId="library-1"
        performerId="performer-1"
        imagesAllowed
        isAdmin={false}
      />
    );
    expect(await selectedKind()).toMatchObject({ kind: 'one-eye' });
    expectRibbonEyesFromTheTimeline();
  });

  it('the Home feed and its featured-performer rail', async () => {
    const Home = () => {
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
          <HomepageRecommendationRail
            recommendationMode="local"
            performerList={[]}
            featuredPerformer={{ id: 'performer-1', name: 'Performer' }}
            featuredPerformerHeading="More with Performer"
            performerRailScenes={feed.newContentPool}
            thumbnailSize="medium"
          />
        </>
      );
    };
    renderSource(<Home />);
    await waitFor(() => expect(screen.getAllByRole('article')).toHaveLength(2));
    const results = vi
      .mocked(selectScenePreview)
      .mock.calls.flatMap(([scene], index) =>
        (scene as { id?: string }).id === stereoScene.id
          ? [vi.mocked(selectScenePreview).mock.results[index].value]
          : []
      );
    expect(results.length).toBeGreaterThanOrEqual(2);
    for (const result of results) expect(result).toMatchObject({ kind: 'one-eye' });
    expectRibbonEyesFromTheTimeline();
  });

  it('saved scenes keep the preview and timeline from their respective versions', async () => {
    const saved = {
      id: stereoScene.id,
      title: stereoScene.title,
      libraryId: stereoScene.libraryId,
      addedAt: 1,
      files: [{ duration: 60 }],
      ...summaryCardMedia(stereoScene),
    };
    renderSource(<SceneCard scene={saved} showProgress={false} />);
    expect(await selectedKind()).toMatchObject({ kind: 'one-eye' });
    expectRibbonEyesFromTheTimeline();
  });

  it.each([
    [
      'Favorites',
      {
        id: stereoScene.id,
        title: stereoScene.title,
        libraryId: 'library-1',
        addedAt: 1,
        paths: { screenshot: '' },
        files: [{ duration: 60 }],
      },
    ],
    [
      'a list',
      { id: stereoScene.id, title: stereoScene.title, paths: {}, files: [{ duration: 60 }] },
    ],
  ])('%s with missing preview data never plays a doubled clip', async (_source, scene) => {
    renderSource(<SceneCard scene={scene} showProgress={false} />);
    expect(await selectedKind()).toEqual({ kind: 'none' });
  });
});
