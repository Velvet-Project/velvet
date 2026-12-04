import React from 'react';
import { act, cleanup, render, screen } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import { SCENE_ID, createFixtureNetwork } from '../../../perf/fixtureNetwork';
import { queryClient as appQueryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import { clearPlaybackSessions } from '../../../platform/velvet/playbackSessions';
import type { CanonicalScene, PlaybackPlan } from '../../../platform/velvet/canonicalScenesSdk';
import type VidstackVideoPlayer from '../../../components/VidstackVideoPlayer';
import { FavoritesProvider } from '../../context/FavoritesProvider';
import { SettingsProvider } from '../../context/SettingsProvider';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import CanonicalSceneDetail from '../CanonicalSceneDetail';

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', sub: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

vi.mock('../../../components/VidstackVideoPlayer', () => ({
  default: ({
    duration,
    src,
    title,
    vttPath,
  }: React.ComponentProps<typeof VidstackVideoPlayer>) => (
    <video aria-label={title} src={src} data-duration={duration} data-thumbnails={vttPath} />
  ),
}));

const resumeDurations = vi.hoisted(() => [] as (number | undefined)[]);
vi.mock('../../../modules/playback/useScenePlayback', async (importOriginal) => {
  const actual =
    await importOriginal<typeof import('../../../modules/playback/useScenePlayback')>();
  return {
    ...actual,
    useScenePlayback: (options: Parameters<typeof actual.useScenePlayback>[0]) => {
      resumeDurations.push(options.durationSeconds);
      return actual.useScenePlayback(options);
    },
  };
});

const scenePath = `/api/v1/scenes/${SCENE_ID}`;
const planPath = `${scenePath}/playback-plans`;

const renderDetail = () => {
  window.localStorage.clear();
  window.sessionStorage.clear();
  appQueryClient.clear();
  appQueryClient.setQueryData(queryKeys.session(), null);
  const client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  render(
    <QueryClientProvider client={client}>
      <SettingsProvider>
        <SurfaceProvider>
          <FavoritesProvider>
            <TanStackRouterTestProvider initialEntries={[`/scene/${SCENE_ID}`]}>
              <CanonicalSceneDetail requestedSceneId={SCENE_ID} />
            </TanStackRouterTestProvider>
          </FavoritesProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );
  return client;
};

afterEach(() => {
  cleanup();
  clearPlaybackSessions();
  vi.restoreAllMocks();
});

it('shows the Auto plan rendition in the scene specs, player title and seek timeline', async () => {
  const network = createFixtureNetwork();
  const scene: CanonicalScene = await (await network.fetch(scenePath)).json();
  const plan: PlaybackPlan = await (await network.fetch(planPath, { method: 'POST' })).json();
  const presentation = scene.editions[0].presentations[0];
  const [original] = presentation.renditions;
  const vttPath = '/api/v1/generated-assets/seek-small/seek.vtt';
  const smaller: typeof original = {
    ...original,
    id: 'rendition-small',
    label: 'Catalog 720p',
    width: 1280,
    height: 720,
    durationMs: 120_000,
    frameRate: '24/1',
    seekAssets: [
      { assetId: 'seek-small', type: 'vtt', status: 'ready', generatorVersion: '1', url: vttPath },
    ],
  };
  presentation.renditions.push(smaller);
  const planResponse = Promise.withResolvers<Response>();
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const path = new URL(input instanceof Request ? input.url : String(input), 'http://localhost')
      .pathname;
    if (path === scenePath) return Promise.resolve(Response.json(scene));
    if (path === planPath) return planResponse.promise;
    return network.fetch(input, init);
  });

  renderDetail();
  expect(await screen.findByText('10:00')).toBeVisible();
  planResponse.resolve(
    Response.json({
      ...plan,
      rendition: {
        ...plan.rendition,
        id: smaller.id,
        label: '720p',
        width: 1280,
        height: 720,
        durationMs: 90_000,
      },
    })
  );

  expect(await screen.findByText('1:30')).toBeVisible();
  expect(screen.getByText('24')).toBeVisible();
  const video = await screen.findByLabelText('Fixture scene 1 — 720p');
  expect(video).toHaveAttribute('data-thumbnails', vttPath);
  expect(video).toHaveAttribute('data-duration', '90');
  // A shorter plan must not re-clamp the saved resume point to its end.
  expect(resumeDurations.filter((value) => value !== undefined).at(-1)).toBe(600);
});

// A plan can play the version the page chose and still change what the page shows, as a
// transcode of it does.
it.each([
  { change: 'label', rendition: { label: '720p' }, title: 'Fixture scene 1 — 720p' },
  { change: 'duration', rendition: { durationMs: 90_000 }, text: '1:30' },
  { change: 'projection', presentation: { projection: 'equirectangular_180' }, text: '180°' },
  { change: 'stereo layout', presentation: { stereoLayout: 'side_by_side' }, text: '3D (SBS)' },
])('shows an Auto plan of the chosen version that changes its $change', async (variant) => {
  const network = createFixtureNetwork();
  const plan: PlaybackPlan = await (await network.fetch(planPath, { method: 'POST' })).json();
  const planResponse = Promise.withResolvers<Response>();
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const path = new URL(input instanceof Request ? input.url : String(input), 'http://localhost')
      .pathname;
    return path === planPath ? planResponse.promise : network.fetch(input, init);
  });

  renderDetail();
  expect(await screen.findByText('10:00')).toBeVisible();
  planResponse.resolve(
    Response.json({
      ...plan,
      rendition: { ...plan.rendition, ...variant.rendition },
      presentation: { ...plan.presentation, ...variant.presentation },
    })
  );

  if (variant.title) expect(await screen.findByLabelText(variant.title)).toBeInTheDocument();
  else expect(await screen.findByText(variant.text!)).toBeVisible();
});

it('shows the catalog details of an Auto plan that plays a twin of the chosen version', async () => {
  const network = createFixtureNetwork();
  const scene: CanonicalScene = await (await network.fetch(scenePath)).json();
  const plan: PlaybackPlan = await (await network.fetch(planPath, { method: 'POST' })).json();
  const { renditions } = scene.editions[0].presentations[0];
  const vttPath = '/api/v1/generated-assets/seek-twin/seek.vtt';
  // Same label and length as the chosen version; only its id, frame rate and timeline differ.
  renditions.push({
    ...renditions[0],
    id: 'rendition-twin',
    frameRate: '24/1',
    seekAssets: [
      { assetId: 'seek-twin', type: 'vtt', status: 'ready', generatorVersion: '1', url: vttPath },
    ],
  });
  const planResponse = Promise.withResolvers<Response>();
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const path = new URL(input instanceof Request ? input.url : String(input), 'http://localhost')
      .pathname;
    if (path === scenePath) return Promise.resolve(Response.json(scene));
    if (path === planPath) return planResponse.promise;
    return network.fetch(input, init);
  });

  renderDetail();
  expect(await screen.findByText('10:00')).toBeVisible();
  planResponse.resolve(
    Response.json({ ...plan, rendition: { ...plan.rendition, id: 'rendition-twin' } })
  );

  const video = await screen.findByLabelText('Fixture scene 1 — 1080p');
  await vi.waitFor(() => expect(video).toHaveAttribute('data-thumbnails', vttPath));
  expect(screen.getByText('24')).toBeVisible();
});

it('keeps the same video and playhead when its Auto selection becomes unavailable on refetch', async () => {
  const network = createFixtureNetwork();
  const scene: CanonicalScene = await (await network.fetch(scenePath)).json();
  const { renditions } = scene.editions[0].presentations[0];
  const [original] = renditions;
  renditions.push({ ...original, id: 'rendition-fallback', label: 'Fallback' });
  vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => {
    const path = new URL(input instanceof Request ? input.url : String(input), 'http://localhost')
      .pathname;
    return path === scenePath ? Promise.resolve(Response.json(scene)) : network.fetch(input, init);
  });

  const client = renderDetail();
  const video = await screen.findByLabelText<HTMLVideoElement>('Fixture scene 1 — 1080p');
  video.currentTime = 37;

  scene.title = 'Refetched scene';
  original.availability = original.availability.map((location) => ({
    ...location,
    available: false,
  }));
  await act(() => client.invalidateQueries({ queryKey: queryKeys.canonicalScene(SCENE_ID) }));

  expect(await screen.findByRole('heading', { name: 'Refetched scene' })).toBeVisible();
  expect(screen.getByLabelText('Refetched scene — 1080p')).toBe(video);
  expect(video.currentTime).toBe(37);
});
