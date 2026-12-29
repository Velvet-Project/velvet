import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import CanonicalSceneDetail from '../CanonicalSceneDetail';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';
import { FavoritesProvider } from '../../context/FavoritesProvider';
import { queryClient as appQueryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import { SCENE_ID, createFixtureNetwork } from '../../../perf/fixtureNetwork';
import type { LoopRange, LoopRequest } from '../../../modules/clips/clipRange';
import type { Clip, ClipInput } from '../../../platform/velvet/clipsSdk';
import {
  observeOfflineAccount,
  retireOfflineAccount,
} from '../../../modules/user-data/accountState';

// Saved clips on the scene page: a clip opened from My Collection plays from its
// start and loops; the scene's own clips play in place; the A-B loop saves as a clip.

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'viewer', sub: 'viewer', roles: ['user'] },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

interface PlayerProps {
  initialPosition?: number;
  loopRequest?: LoopRequest;
  onSaveLoop?: (range: LoopRange) => void;
  onReady?: (video: HTMLVideoElement) => void;
}

const player = vi.hoisted(() => ({ latest: undefined as undefined | PlayerProps }));
vi.mock('../../../components/CanonicalPlaybackPlayer', () => ({
  default: (props: PlayerProps) => {
    player.latest = props;
    return <div data-testid="scene-player" />;
  },
}));

const chosen = vi.hoisted(() => ({ seeks: [] as number[] }));
vi.mock('../../../utils/playbackTrust', async (importOriginal) => {
  const actual = await importOriginal<typeof import('../../../utils/playbackTrust')>();
  return {
    ...actual,
    seekToChosenPosition: (media: HTMLMediaElement, seconds: number) => {
      chosen.seeks.push(seconds);
      actual.seekToChosenPosition(media, seconds);
    },
  };
});

const clips = vi.hoisted(() => ({
  available: true,
  stored: [] as Clip[],
  puts: [] as Array<{ id: string; body: ClipInput }>,
}));
vi.mock('../../../platform/velvet/clipAvailability', () => ({
  clipsAvailable: async () => clips.available,
}));
vi.mock('../../../platform/velvet/clipsSdk', () => ({
  listClips: async () => clips.stored,
  putClip: async (id: string, body: ClipInput) => {
    clips.puts.push({ id, body });
    return { id, createdAt: '2026-11-19T12:00:00Z', updatedAt: '2026-11-19T12:00:00Z', ...body };
  },
  deleteClip: async () => undefined,
  newClipId: () => 'new-clip',
}));

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

const fakeVideo = () => {
  const video = {
    currentTime: 0,
    paused: true,
    isConnected: true,
    play: vi.fn(() => {
      video.paused = false;
      return Promise.resolve();
    }),
  };
  return video;
};

const clip = (overrides: Partial<Clip>): Clip => ({
  id: 'clip-1',
  sceneId: SCENE_ID,
  startMs: 100_000,
  endMs: 112_500,
  name: 'The good part',
  createdAt: '2026-11-19T12:00:00Z',
  updatedAt: '2026-11-19T12:00:00Z',
  ...overrides,
});

describe('CanonicalSceneDetail saved clips', () => {
  const renderDetail = (entry = `/scene/${SCENE_ID}`, userData?: object) => {
    const client = new QueryClient({
      defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
    });
    if (userData)
      for (const cache of [client, appQueryClient])
        cache.setQueryData(queryKeys.userDataStatus(), userData);
    return render(
      <QueryClientProvider client={client}>
        <SettingsProvider>
          <SurfaceProvider>
            <FavoritesProvider>
              <TanStackRouterTestProvider initialEntries={[entry]}>
                <CanonicalSceneDetail requestedSceneId={SCENE_ID} />
              </TanStackRouterTestProvider>
            </FavoritesProvider>
          </SurfaceProvider>
        </SettingsProvider>
      </QueryClientProvider>
    );
  };

  beforeEach(() => {
    window.localStorage.clear();
    window.sessionStorage.clear();
    player.latest = undefined;
    chosen.seeks = [];
    Object.assign(clips, { available: true, stored: [], puts: [] });
    vi.stubGlobal('IntersectionObserver', InertIntersectionObserver);
    appQueryClient.clear();
    appQueryClient.setQueryData(queryKeys.session(), null);
    // Saved clips and searches are read for a signed-in account (see accountQueries).
    observeOfflineAccount('oidc\0https://auth.test\0viewer', 'v'.repeat(64));
    const network = createFixtureNetwork();
    vi.spyOn(globalThis, 'fetch').mockImplementation((input, init) => network.fetch(input, init));
  });

  afterEach(() => {
    retireOfflineAccount();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it.each([
    [true, true],
    [false, false],
  ])(
    'asks for a mark only when the menu opens, and offers the undo: %s',
    async (watched, offered) => {
      const network = vi.mocked(globalThis.fetch).getMockImplementation()!;
      const asked = vi.fn(() => Response.json({ watched }));
      vi.mocked(globalThis.fetch).mockImplementation(async (input, init) =>
        (input instanceof Request ? input.url : String(input)).endsWith(
          `/api/v1/history/${SCENE_ID}/watched`
        )
          ? asked()
          : network(input, init)
      );
      renderDetail(undefined, { available: true, watchedFilterAvailable: true });
      await waitFor(() => expect(player.latest).toBeDefined());
      const menu = await screen.findByRole('button', { name: 'More title actions' });
      await act(async () => new Promise((resolve) => setTimeout(resolve, 100)));
      expect(asked).not.toHaveBeenCalled();
      const details = menu.closest('details')!;
      details.open = true;
      fireEvent(details, new Event('toggle'));
      await screen.findByRole('button', { name: 'View play history' });
      await waitFor(() => expect(asked).toHaveBeenCalledOnce());
      if (offered) await screen.findByRole('button', { name: 'Mark as unwatched' });
      else expect(screen.queryByRole('button', { name: 'Mark as unwatched' })).toBeNull();
    }
  );

  it.each([
    ['where the plugin keeps no marks', 'local', { available: true }],
    ['in a private session', 'ghost', { available: true, watchedFilterAvailable: true }],
  ])('has no such menu %s', async (_name, mode, userData) => {
    window.localStorage.setItem('sessionMode', mode);
    renderDetail(undefined, userData);
    await waitFor(() => expect(player.latest).toBeDefined());
    expect(screen.queryByRole('button', { name: 'More title actions' })).toBeNull();
    const urls = vi
      .mocked(globalThis.fetch)
      .mock.calls.map(([input]) => (input instanceof Request ? input.url : String(input)));
    expect(urls.filter((url) => url.endsWith('/watched'))).toEqual([]);
  });

  it('opens a clip from its range in the URL: playing from its start, looping its range', async () => {
    renderDetail(`/scene/${SCENE_ID}?loopStart=754000&loopEnd=790500`);
    await waitFor(() => expect(player.latest).toBeDefined());
    expect(player.latest!.initialPosition).toBe(754);
    expect(player.latest!.loopRequest).toMatchObject({ startSeconds: 754, endSeconds: 790.5 });
  });

  it('ignores a range no clip could hold and starts as usual', async () => {
    renderDetail(`/scene/${SCENE_ID}?loopStart=790500&loopEnd=754000`);
    await waitFor(() => expect(player.latest).toBeDefined());
    expect(player.latest!.loopRequest).toBeUndefined();
    expect(player.latest!.initialPosition).not.toBe(790.5);
  });

  it("lists the scene's own clips and plays one in place, looped, from its start", async () => {
    clips.stored = [
      clip({}),
      clip({ id: 'elsewhere', sceneId: 'another-scene', name: 'Elsewhere' }),
    ];
    renderDetail();
    const section = await screen.findByRole('region', { name: 'Saved clips' });
    expect(within(section).queryByText('Elsewhere')).toBeNull();
    const video = fakeVideo();
    await waitFor(() => expect(player.latest).toBeDefined());
    act(() => player.latest!.onReady?.(video as unknown as HTMLVideoElement));

    fireEvent.click(within(section).getByRole('button', { name: 'Play The good part' }));
    expect(player.latest!.loopRequest).toMatchObject({ startSeconds: 100, endSeconds: 112.5 });
    expect(chosen.seeks).toEqual([100]);
    expect(video.play).toHaveBeenCalledTimes(1);

    // Playing it again asks again, so a cleared loop comes back.
    const first = player.latest!.loopRequest!.key;
    fireEvent.click(within(section).getByRole('button', { name: 'Play The good part' }));
    expect(player.latest!.loopRequest!.key).not.toBe(first);
  });

  it('shows no clip list and offers no Save clip without server clips', async () => {
    clips.available = false;
    clips.stored = [clip({})];
    renderDetail();
    await waitFor(() => expect(player.latest).toBeDefined());
    expect(player.latest!.onSaveLoop).toBeUndefined();
    expect(screen.queryByRole('region', { name: 'Saved clips' })).toBeNull();
  });

  it('saves the A-B loop as a clip of this scene, named after the scene and its range', async () => {
    renderDetail();
    await waitFor(() => expect(player.latest?.onSaveLoop).toBeDefined());
    act(() => player.latest!.onSaveLoop!({ startSeconds: 12.2, endSeconds: 24.5 }));
    const dialog = await screen.findByRole('dialog', { name: 'Save clip' });
    const name = within(dialog).getByRole('textbox', { name: 'Name' }) as HTMLInputElement;
    expect(name.value).toBe('Fixture scene 1 0:12–0:24');
    fireEvent.click(within(dialog).getByRole('button', { name: 'Save' }));
    await within(dialog).findByText('Clip saved.');
    expect(clips.puts).toEqual([
      {
        id: 'new-clip',
        body: {
          sceneId: SCENE_ID,
          startMs: 12_200,
          endMs: 24_500,
          name: 'Fixture scene 1 0:12–0:24',
        },
      },
    ]);
  });
});
