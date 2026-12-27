import React from 'react';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { Link, useLocation } from '@tanstack/react-router';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { TanStackRouterTestProvider } from '../../../test/TanStackRouterTestProvider';
import CanonicalSceneDetail from '../CanonicalSceneDetail';
import { SurfaceProvider } from '../../context/SurfaceProvider';
import { SettingsProvider } from '../../context/SettingsProvider';
import { FavoritesProvider } from '../../context/FavoritesProvider';
import { queryClient as appQueryClient } from '../../../platform/query/client';
import { queryKeys } from '../../../platform/query/keys';
import { LIBRARY_ID, SCENE_ID, createFixtureNetwork } from '../../../perf/fixtureNetwork';
import { resetVRLayoutRechecks } from '../vrLayoutRecheck';

const session = vi.hoisted(() => ({
  user: { id: 'admin-user', authDisabled: true } as Record<string, unknown>,
}));

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: session.user,
    isLoading: false,
    isAuthenticated: true,
  }),
}));

interface PlayerProps {
  onReady?: (video: HTMLVideoElement) => void;
  renditionId: string;
  onCurrentTimeChange?: (position: number) => void;
}

const player = vi.hoisted(() => ({
  renders: 0,
  latest: undefined as undefined | PlayerProps,
}));

vi.mock('../../../components/CanonicalPlaybackPlayer', () => ({
  default: (props: PlayerProps) => {
    player.renders += 1;
    player.latest = props;
    return <div data-testid="scene-player">{props.renditionId}</div>;
  },
}));

interface EditorProps {
  onClose: () => void;
  relationships: Record<string, unknown[]>;
  unavailableKinds: string[];
  generation: { playbackPosition?: { renditionId: string; timestampMs: number } };
  onSave: (value: unknown) => void;
}

const editor = vi.hoisted(() => ({ props: [] as unknown[] }));

vi.mock('../CanonicalSceneEditor', () => ({
  default: (props: EditorProps) => {
    editor.props.push(props);
    return (
      <div>
        <button onClick={props.onClose}>Cancel edit</button>
        <p data-testid="editor-playback">
          {JSON.stringify(props.generation.playbackPosition ?? null)}
        </p>
        <p data-testid="editor-unavailable">{props.unavailableKinds.join(',')}</p>
        <button
          type="button"
          onClick={() =>
            props.onSave({
              title: 'Fixture scene 1',
              relationshipIds: { performer: [], studio: [], tag: [], group: [] },
            })
          }
        >
          Save scene
        </button>
      </div>
    );
  },
}));

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

const performer = {
  id: '00000000-0000-4000-8000-000000002000',
  libraryId: LIBRARY_ID,
  kind: 'performer',
  name: 'Performer 1',
  description: '',
  sceneCount: 1,
  artworkState: 'missing',
  artworkUrl: '',
  parentId: null,
  createdAt: '2026-08-11T00:00:00Z',
  updatedAt: '2026-08-11T00:00:00Z',
};

const requestOf = (input: RequestInfo | URL, init?: RequestInit) => {
  const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
  const method = input instanceof Request ? input.method : (init?.method ?? 'GET');
  return { path: url.pathname, method };
};

const RouteProbe = () => <div data-testid="current-path">{useLocation().pathname}</div>;
const renderDetail = (entry: string, playlist = false) => {
  const client = new QueryClient({
    defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
  });
  if (playlist)
    client.setQueryData(queryKeys.playlist('test'), {
      id: 'test',
      items: [{ sceneId: SCENE_ID }, { unavailable: true }, { sceneId: 'next-title' }],
    });
  return render(
    <QueryClientProvider client={client}>
      <SettingsProvider>
        <SurfaceProvider>
          <FavoritesProvider>
            <TanStackRouterTestProvider initialEntries={[entry]}>
              <RouteProbe />
              {playlist && (
                <Link to="/scene/$id" params={{ id: SCENE_ID }} state={{ playingList: 'test' }}>
                  Play All
                </Link>
              )}
              <CanonicalSceneDetail requestedSceneId={SCENE_ID} />
            </TanStackRouterTestProvider>
          </FavoritesProvider>
        </SurfaceProvider>
      </SettingsProvider>
    </QueryClientProvider>
  );
};

describe('CanonicalSceneDetail playback position and edit handoff', () => {
  let writes: string[];
  let failTags: boolean;
  let performerLinkSource: Record<string, unknown> | undefined;
  let tags: Record<string, unknown>[] | undefined;
  let sceneReads: number;
  let film: boolean;

  beforeEach(() => {
    resetVRLayoutRechecks();
    tags = undefined;
    sceneReads = 0;
    film = false;
    window.localStorage.clear();
    window.sessionStorage.clear();
    player.renders = 0;
    player.latest = undefined;
    editor.props = [];
    writes = [];
    failTags = false;
    performerLinkSource = undefined;
    session.user = { id: 'admin-user', authDisabled: true };
    vi.stubGlobal('IntersectionObserver', InertIntersectionObserver);
    appQueryClient.clear();
    appQueryClient.setQueryData(queryKeys.session(), null);
    const network = createFixtureNetwork();
    vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
      const { path, method } = requestOf(input, init);
      const relationshipPrefix = `/api/v1/scenes/${SCENE_ID}/relationships/`;
      if (method === 'GET' && path === `/api/v1/scenes/${SCENE_ID}`) sceneReads += 1;
      if (film && path === `/api/v1/scenes/${SCENE_ID}`) {
        const fixture = await network.fetch(path);
        return Response.json({ ...(await fixture.json()), contentType: 'film' });
      }
      if (method === 'GET' && path === `${relationshipPrefix}tag` && tags) {
        return Response.json({ items: tags });
      }
      if (method !== 'GET' && method !== 'HEAD' && method !== 'POST') {
        writes.push(`${method} ${path}`);
        if (path === `/api/v1/scenes/${SCENE_ID}`) {
          return network.fetch(`/api/v1/scenes/${SCENE_ID}`);
        }
        return new Response(null, { status: 204 });
      }
      if (method === 'GET' && path === `${relationshipPrefix}tag` && failTags) {
        return Response.json({ message: 'unavailable' }, { status: 503 });
      }
      if (method === 'GET' && path === `${relationshipPrefix}performer`) {
        return Response.json({
          items: [
            performerLinkSource ? { ...performer, linkSource: performerLinkSource } : performer,
          ],
        });
      }
      if (path.endsWith('/timed-action-candidates') || path.endsWith('/files')) {
        return Response.json({ items: [] });
      }
      return network.fetch(input, init);
    });
  });

  afterEach(() => {
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('advances only the active Play All video and skips unavailable entries', async () => {
    renderDetail('/', true);
    fireEvent.click(await screen.findByText('Play All'));
    await screen.findByRole('button', { name: 'Next' });
    const video = document.createElement('video');
    (await screen.findByTestId('scene-player')).append(video);
    Object.defineProperty(video, 'ended', { value: true });
    fireEvent.ended(video);
    expect(screen.getByTestId('current-path')).toHaveTextContent(SCENE_ID);
    act(() => player.latest!.onReady?.(video));
    fireEvent.ended(video);
    await waitFor(() =>
      expect(screen.getByTestId('current-path')).toHaveTextContent('/scene/next-title')
    );
  });

  it('stays on a scene whose loop runs to its end, until the loop is cleared', async () => {
    renderDetail('/', true);
    fireEvent.click(await screen.findByText('Play All'));
    await screen.findByRole('button', { name: 'Next' });
    const looping = document.createElement('div');
    looping.toggleAttribute('data-ab-loop', true);
    const video = document.createElement('video');
    looping.append(video);
    (await screen.findByTestId('scene-player')).append(looping);
    Object.defineProperty(video, 'ended', { value: true });
    act(() => player.latest!.onReady?.(video));
    fireEvent.ended(video);
    await act(() => new Promise((resolve) => setTimeout(resolve, 50)));
    expect(screen.getByTestId('current-path')).toHaveTextContent(SCENE_ID);

    looping.toggleAttribute('data-ab-loop', false);
    fireEvent.ended(video);
    await waitFor(() =>
      expect(screen.getByTestId('current-path')).toHaveTextContent('/scene/next-title')
    );
  });

  it.each(['Cancel edit', 'Save scene'])(
    'keeps the film route across player, editor, and %s',
    async (action) => {
      film = true;
      renderDetail(`/film/${SCENE_ID}`);
      await screen.findByTestId('scene-player');
      expect(await screen.findByRole('link', { name: 'Back to films' })).toHaveAttribute(
        'href',
        `/films?library=${LIBRARY_ID}`
      );
      act(() => player.latest!.onCurrentTimeChange?.(12.5));
      fireEvent.click(screen.getByRole('button', { name: 'More title actions' }));
      fireEvent.click(screen.getByRole('button', { name: 'Edit film' }));
      expect(await screen.findByTestId('editor-playback')).toHaveTextContent('12500');
      expect(screen.getByTestId('current-path')).toHaveTextContent(`/film/${SCENE_ID}/edit`);
      fireEvent.click(screen.getByRole('button', { name: action }));
      await screen.findByTestId('scene-player');
      expect(screen.getByTestId('current-path').textContent).toBe(`/film/${SCENE_ID}`);
    }
  );

  it('does not re-render the page on timeupdate and hands the latest position to Edit', async () => {
    renderDetail(`/scene/${SCENE_ID}`);
    await screen.findByTestId('scene-player');
    // Named twice: in the Starring line and on the performer card.
    await screen.findAllByText('Performer 1');
    await waitFor(() => expect(player.latest).toBeDefined());
    const rendersBefore = player.renders;

    act(() => {
      player.latest!.onCurrentTimeChange?.(10);
      player.latest!.onCurrentTimeChange?.(11.25);
      player.latest!.onCurrentTimeChange?.(12.5);
    });

    expect(player.renders).toBe(rendersBefore);

    fireEvent.click(await screen.findByRole('button', { name: 'More title actions' }));
    fireEvent.click(screen.getByRole('button', { name: /^Edit/ }));

    expect(await screen.findByTestId('editor-playback')).toHaveTextContent(
      JSON.stringify({ sceneId: SCENE_ID, renditionId: 'rendition-1', timestampMs: 12500 })
    );
  });

  it('shows no link sources on the scene page and hands them to the editor for administrators', async () => {
    // The server adds linkSource for administrators only.
    performerLinkSource = {
      kind: 'provider',
      providerKey: 'stashdb',
      providerName: 'StashDB',
      noLongerReturned: true,
    };
    renderDetail(`/scene/${SCENE_ID}`);
    // Named twice: in the Starring line and on the performer card.
    await screen.findAllByText('Performer 1');
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 50));
    });
    expect(screen.queryByText(/StashDB/)).not.toBeInTheDocument();
    expect(screen.queryByText(/^From /)).not.toBeInTheDocument();
    cleanup();

    // The edit dialog still shows where each link came from.
    const editorPerformer = async () => {
      await waitFor(() =>
        expect(
          (editor.props.at(-1) as EditorProps).relationships.performer as unknown[]
        ).toHaveLength(1)
      );
      return ((editor.props.at(-1) as EditorProps).relationships.performer as unknown[])[0];
    };
    renderDetail(`/scene/${SCENE_ID}/edit`);
    expect(await editorPerformer()).toMatchObject({ linkSource: performerLinkSource });
    cleanup();

    // A viewer sees no note either.
    session.user = { id: 'viewer', sub: 'viewer', roles: ['user'] };
    renderDetail(`/scene/${SCENE_ID}`);
    // Named twice: in the Starring line and on the performer card.
    await screen.findAllByText('Performer 1');
    expect(screen.queryByText(/StashDB/)).not.toBeInTheDocument();
  });

  it('keeps the relationships handed to the editor stable across unrelated renders', async () => {
    renderDetail(`/scene/${SCENE_ID}/edit`);
    await screen.findByTestId('editor-playback');
    await waitFor(() =>
      expect(
        (editor.props.at(-1) as EditorProps).relationships.performer as unknown[]
      ).toHaveLength(1)
    );
    // Let the remaining editor reads (timed-action candidates, file list) settle.
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 50));
    });
    const settled = editor.props.filter(
      (props) => ((props as EditorProps).relationships.performer as unknown[]).length === 1
    ) as EditorProps[];
    expect(settled.length).toBeGreaterThan(1);
    expect(new Set(settled.map((props) => props.relationships)).size).toBe(1);
  });

  it('does not save an empty replacement for a relationship kind that failed to load', async () => {
    failTags = true;
    renderDetail(`/scene/${SCENE_ID}/edit`);
    await waitFor(() => expect(screen.getByTestId('editor-unavailable')).toHaveTextContent('tag'));
    await waitFor(() =>
      expect(
        (editor.props.at(-1) as EditorProps).relationships.performer as unknown[]
      ).toHaveLength(1)
    );

    fireEvent.click(screen.getByRole('button', { name: 'Save scene' }));

    await waitFor(() =>
      expect(writes).toContain(`PUT /api/v1/scenes/${SCENE_ID}/relationships/performer`)
    );
    expect(writes).not.toContain(`PUT /api/v1/scenes/${SCENE_ID}/relationships/tag`);
  });

  it('reads the scene again after a tag edit, past the remount that saving causes', async () => {
    tags = [
      {
        ...performer,
        id: '00000000-0000-4000-8000-000000003000',
        kind: 'tag',
        name: 'Virtual Reality',
      },
    ];
    renderDetail(`/scene/${SCENE_ID}/edit`);
    await waitFor(() =>
      expect((editor.props.at(-1) as EditorProps).relationships.tag as unknown[]).toHaveLength(1)
    );

    fireEvent.click(screen.getByRole('button', { name: 'Save scene' }));

    await waitFor(() =>
      expect(writes).toContain(`PUT /api/v1/scenes/${SCENE_ID}/relationships/tag`)
    );
    await screen.findByTestId('scene-player');
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 200));
    });
    const afterSave = sceneReads;
    await act(async () => {
      await new Promise((resolve) => setTimeout(resolve, 3_500));
    });
    expect(sceneReads).toBeGreaterThan(afterSave);
  }, 10_000);
});
