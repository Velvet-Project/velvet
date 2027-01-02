import React, { useLayoutEffect } from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';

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

// A version picked by hand plays from where the viewer is, on the same player.

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', sub: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

type PlayerProps = React.ComponentProps<typeof VidstackVideoPlayer>;
const player = vi.hoisted(() => ({
  mounts: 0,
  latest: undefined as undefined | PlayerProps,
}));

vi.mock('../../../components/VidstackVideoPlayer', () => ({
  default: function MockPlayer(props: PlayerProps) {
    // Both in the commit, so that a test never sees the source before the mount is counted.
    useLayoutEffect(() => {
      player.latest = props;
    });
    useLayoutEffect(() => {
      player.mounts += 1;
    }, []);
    return <video aria-label={props.title} src={props.load === 'custom' ? undefined : props.src} />;
  },
}));

const scenePath = `/api/v1/scenes/${SCENE_ID}`;
const planPath = `${scenePath}/playback-plans`;

let planRequests: Array<{ renditionId?: string; startPositionMs?: number }>;
// Hold the replacement plan and its playlist independently.
let holdPlan: Promise<void> | undefined;
let holdMaster: (() => Promise<void>) | undefined;

beforeEach(async () => {
  player.mounts = 0;
  player.latest = undefined;
  planRequests = [];
  holdPlan = undefined;
  holdMaster = undefined;
  window.localStorage.clear();
  window.sessionStorage.clear();
  appQueryClient.clear();
  appQueryClient.setQueryData(queryKeys.session(), null);
  const network = createFixtureNetwork();
  const scene: CanonicalScene = await (await network.fetch(scenePath)).json();
  scene.contentType = 'film';
  scene.urls = [
    'https://example.org/members/scenes/sample',
    'https://example.org/updates/sample',
    'https://example.org/updates/sample',
  ];
  const plan: PlaybackPlan = await (await network.fetch(planPath, { method: 'POST' })).json();
  const { renditions } = scene.editions[0].presentations[0];
  renditions.push({ ...renditions[0], id: 'rendition-2', label: '720p', width: 1280, height: 720 });
  let sessions = 0;
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
    const method = input instanceof Request ? input.method : (init?.method ?? 'GET');
    if (url.pathname === scenePath) return Response.json(scene);
    if (url.pathname === planPath && method === 'POST') {
      const raw = input instanceof Request ? await input.clone().text() : String(init?.body);
      const body = JSON.parse(raw) as { renditionId?: string; startPositionMs?: number };
      planRequests.push(body);
      if (holdPlan) await holdPlan;
      sessions += 1;
      const sessionId = `00000000-0000-4000-8000-0000000001${String(sessions).padStart(2, '0')}`;
      const rendition = renditions.find((item) => item.id === body.renditionId) ?? renditions[0];
      return Response.json({
        ...plan,
        rendition: { ...plan.rendition, id: rendition.id, label: rendition.label },
        sessionId,
        masterManifestUrl: `/api/v1/playback-sessions/${sessionId}/master.m3u8`,
      });
    }
    if (holdMaster && method === 'GET' && url.pathname.endsWith('/master.m3u8')) await holdMaster();
    return network.fetch(input, init);
  });
});

afterEach(() => {
  cleanup();
  clearPlaybackSessions();
  vi.restoreAllMocks();
});

const renderDetail = () => {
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
};

// A copied stream has a URL while the player is still waiting for its first playlist.
// Only simulate playback once the player is allowed to load that stream.
const waitForActiveStream = (source: RegExp) =>
  waitFor(() => {
    expect(player.latest?.src).toMatch(source);
    expect(player.latest?.load).toBe('eager');
  });

it('starts a version picked by hand at the live playhead, not where the scene opened', async () => {
  renderDetail();
  await waitForActiveStream(/0101\/master/);
  // The viewer watched to 4:10.
  act(() => player.latest!.onCurrentTimeChange?.(250));

  const second = player.latest!.versionOptions!.find((option) => option.label.startsWith('720p'));
  act(() => player.latest!.onSelectVersion!(second!.value));

  await waitFor(() => expect(planRequests.at(-1)?.renditionId).toBe('rendition-2'));
  expect(planRequests.at(-1)?.startPositionMs).toBe(250_000);
  await waitForActiveStream(/0102\/master/);
  expect(player.latest!.initialPosition).toBe(250);
  expect(await screen.findByLabelText(/720p/)).toBeInTheDocument();
});

it('keeps the current stream playing on the same player until the new version is ready', async () => {
  renderDetail();
  await waitForActiveStream(/0101\/master/);
  expect(player.mounts).toBe(1);
  act(() => player.latest!.onCurrentTimeChange?.(100));
  const plan = Promise.withResolvers<void>();
  const master = Promise.withResolvers<void>();
  holdPlan = plan.promise;
  holdMaster = vi.fn(() => master.promise);

  const second = player.latest!.versionOptions!.find((option) => option.label.startsWith('720p'));
  fireEvent.change(screen.getByRole('combobox', { name: 'Version' }), {
    target: { value: String(second!.value) },
  });
  await waitFor(() => expect(planRequests.at(-1)?.renditionId).toBe('rendition-2'));
  // The first stream plays on through both the plan and the held playlist request.
  act(() => player.latest!.onCurrentTimeChange?.(102));
  expect(player.latest!.src).toMatch(/0101\/master/);
  expect(screen.queryByText('Preparing…')).toBeNull();
  await act(async () => plan.resolve());
  await waitFor(() => expect(holdMaster).toHaveBeenCalledTimes(1));
  expect(player.latest!.load).toBe('eager');
  act(() => player.latest!.onCurrentTimeChange?.(104));
  expect(player.latest!.src).toMatch(/0101\/master/);
  expect(screen.queryByText('Preparing…')).toBeNull();

  await act(async () => master.resolve());
  await waitForActiveStream(/0102\/master/);
  // Resumed where playback had got to when the new stream was ready, on the same player.
  expect(player.latest!.initialPosition).toBe(104);
  expect(player.mounts).toBe(1);
});

const save = vi.hoisted(() => vi.fn().mockResolvedValue(undefined));
vi.mock('../../context/CollectionsProvider', () => ({
  useCollectionsAvailability: () => ({ available: true }),
}));
vi.mock('../../../hooks/useFavorites', () => ({
  useFavorites: () => ({ isSceneFavorited: () => false, addSceneFavorite: save }),
}));

it('distinguishes two paths on one site and saves the film once from details', async () => {
  renderDetail();
  expect(await screen.findByRole('link', { name: 'example.org/members' })).toHaveAttribute(
    'href',
    'https://example.org/members/scenes/sample'
  );
  expect(screen.getByRole('link', { name: 'example.org/updates' })).toHaveAttribute(
    'href',
    'https://example.org/updates/sample'
  );
  fireEvent.click(screen.getByRole('button', { name: 'Save to collection' }));
  await waitFor(() =>
    expect(save).toHaveBeenCalledWith(
      expect.objectContaining({ id: SCENE_ID, libraryId: expect.any(String) })
    )
  );
  expect(save).toHaveBeenCalledTimes(1);
});
