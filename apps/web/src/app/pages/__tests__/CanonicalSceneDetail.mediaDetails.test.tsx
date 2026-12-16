import React from 'react';
import { act, fireEvent, render, screen, waitFor, within } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

// The editor's media details are a chunk of their own, fetched beside the editor's: the editor
// shows without waiting for them, and code that fails to load fails only the Info tab.

vi.mock('../../context/SessionAuthProvider', () => ({
  useSessionAuth: () => ({
    user: { id: 'admin-user', authDisabled: true },
    isLoading: false,
    isAuthenticated: true,
  }),
}));

vi.mock('../../../components/CanonicalPlaybackPlayer', () => ({
  default: () => <div data-testid="scene-player" />,
}));

// A chunk whose load the test can hold, count and fail.
const gated = () => ({
  loads: 0,
  fail: false,
  gate: Promise.resolve(),
  release: () => undefined as void,
});
const editor = gated();
const details = gated();

const hold = (chunk: typeof details) => {
  chunk.gate = new Promise<void>((resolve) => {
    chunk.release = resolve;
  });
};

// Registered per test (doMock): a module graph evaluates each factory once.
const mockChunks = () => {
  vi.doMock('../CanonicalSceneEditor', async () => {
    editor.loads += 1;
    await editor.gate;
    return {
      default: (props: { mediaDetails: React.ReactNode; onClose: () => void }) => (
        <div data-testid="editor">
          <div data-testid="info-tab">{props.mediaDetails}</div>
          <button type="button" onClick={props.onClose}>
            Close editor
          </button>
        </div>
      ),
    };
  });
  vi.doMock('../SceneMediaDetails', async () => {
    details.loads += 1;
    await details.gate;
    if (details.fail) throw new Error('chunk failed');
    return {
      default: ({ scene }: { scene: { id: string } }) => (
        <p data-testid="media-details">{scene.id}</p>
      ),
    };
  });
};

class InertIntersectionObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

// A fresh module graph per test: React.lazy keeps what it loaded for the module's lifetime.
const loadPage = async () => {
  const [page, router, surface, settings, favorites, client, keys, fixtures, recheck] =
    await Promise.all([
      import('../CanonicalSceneDetail'),
      import('../../../test/TanStackRouterTestProvider'),
      import('../../context/SurfaceProvider'),
      import('../../context/SettingsProvider'),
      import('../../context/FavoritesProvider'),
      import('../../../platform/query/client'),
      import('../../../platform/query/keys'),
      import('../../../perf/fixtureNetwork'),
      import('../vrLayoutRecheck'),
    ]);
  recheck.resetVRLayoutRechecks();
  client.queryClient.clear();
  client.queryClient.setQueryData(keys.queryKeys.session(), null);
  const network = fixtures.createFixtureNetwork();
  vi.spyOn(globalThis, 'fetch').mockImplementation(async (input, init) => {
    const url = new URL(input instanceof Request ? input.url : String(input), 'http://localhost');
    if (url.pathname.endsWith('/timed-action-candidates')) return Response.json({ items: [] });
    return network.fetch(input, init);
  });
  const sceneId = fixtures.SCENE_ID;
  return {
    sceneId,
    render: (entry: string) =>
      render(
        <QueryClientProvider
          client={
            new QueryClient({
              defaultOptions: { queries: { retry: false }, mutations: { retry: false } },
            })
          }
        >
          <settings.SettingsProvider>
            <surface.SurfaceProvider>
              <favorites.FavoritesProvider>
                <router.TanStackRouterTestProvider initialEntries={[entry]}>
                  <page.default requestedSceneId={sceneId} />
                </router.TanStackRouterTestProvider>
              </favorites.FavoritesProvider>
            </surface.SurfaceProvider>
          </settings.SettingsProvider>
        </QueryClientProvider>
      ),
  };
};

describe('CanonicalSceneDetail editor media details', () => {
  beforeEach(() => {
    vi.resetModules();
    mockChunks();
    window.localStorage.clear();
    window.sessionStorage.clear();
    for (const chunk of [editor, details]) Object.assign(chunk, gated());
    vi.stubGlobal('IntersectionObserver', InertIntersectionObserver);
  });

  afterEach(() => {
    editor.release();
    details.release();
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('fetches the media details with the editor, not with the scene page', async () => {
    const page = await loadPage();
    page.render(`/scene/${page.sceneId}`);
    await screen.findByTestId('scene-player');
    expect(details.loads).toBe(0);

    fireEvent.click(await screen.findByRole('button', { name: 'More title actions' }));
    fireEvent.click(await screen.findByRole('button', { name: /^Edit/ }));
    expect(await screen.findByTestId('media-details')).toHaveTextContent(page.sceneId);
    expect(details.loads).toBe(1);
  });

  it('requests the media details while the editor itself still loads', async () => {
    hold(editor);
    const page = await loadPage();
    page.render(`/scene/${page.sceneId}/edit`);
    await waitFor(() => expect(editor.loads).toBe(1));
    expect(details.loads).toBe(1);
    expect(screen.getByRole('status')).toHaveTextContent('Loading editor…');

    await act(async () => editor.release());
    expect(await screen.findByTestId('media-details')).toBeInTheDocument();
  });

  it('shows the editor while its media details still load', async () => {
    hold(details);
    const page = await loadPage();
    page.render(`/scene/${page.sceneId}/edit`);

    const infoTab = await screen.findByTestId('info-tab');
    expect(within(infoTab).getByRole('status')).toHaveTextContent('Loading file details…');

    await act(async () => details.release());
    expect(await within(infoTab).findByTestId('media-details')).toBeInTheDocument();
    expect(screen.getByTestId('editor')).toBeInTheDocument();
  });

  it('says the file details could not load, and keeps the editor, when their code fails', async () => {
    details.fail = true;
    const page = await loadPage();
    page.render(`/scene/${page.sceneId}/edit`);

    const infoTab = await screen.findByTestId('info-tab');
    expect(await within(infoTab).findByRole('alert')).toHaveTextContent(
      'File details could not be loaded.'
    );
    expect(screen.getByRole('button', { name: 'Close editor' })).toBeEnabled();
  });

  it('leaves the scene page alone when the editor closes before its details load', async () => {
    hold(details);
    const errors = vi.spyOn(console, 'error');
    const page = await loadPage();
    page.render(`/scene/${page.sceneId}/edit`);
    fireEvent.click(await screen.findByRole('button', { name: 'Close editor' }));
    await screen.findByTestId('scene-player');
    expect(screen.queryByTestId('editor')).toBeNull();

    await act(async () => details.release());
    await waitFor(() => expect(details.loads).toBe(1));
    expect(screen.queryByTestId('media-details')).toBeNull();
    expect(screen.getByTestId('scene-player')).toBeInTheDocument();
    expect(errors).not.toHaveBeenCalled();
  });
});
