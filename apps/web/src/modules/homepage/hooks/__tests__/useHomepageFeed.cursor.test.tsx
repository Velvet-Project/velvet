import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, cleanup, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useHomepageFeed } from '../useHomepageFeed';
import { SessionAuthProvider } from '../../../../app/context/SessionAuthProvider';
import { SettingsProvider } from '../../../../app/context/SettingsProvider';

const makeScene = (id: string) => ({
  id,
  libraryId: 'library-1',
  title: id,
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
  previewState: 'missing',
  previewUrl: '',
});

let delayedFilms: Promise<Response> | undefined;
let accountCandidates = false;
let candidatePaths: string[] = [];
let headMoved = false;
let blockOldPage = false;
let resolveOldPage: ((response: Response) => void) | null = null;
let sceneCursors: Array<string | null> = [];
let catalogSinglePage = false;
let candidatePages: Record<string, { ids: string[]; nextCursor: string | null }> | null = null;

describe('useHomepageFeed load-more cursor', () => {
  let client: QueryClient;

  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    delayedFilms = undefined;
    headMoved = false;
    accountCandidates = false;
    candidatePaths = [];
    blockOldPage = false;
    resolveOldPage = null;
    sceneCursors = [];
    catalogSinglePage = false;
    candidatePages = null;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: Request | string | URL) => {
        const url = new URL(
          input instanceof Request ? input.url : String(input),
          'http://localhost'
        );
        const path = url.pathname;
        let value: unknown = { authenticated: false };
        if (accountCandidates && path === '/auth/user')
          return Response.json({
            authenticated: true,
            user: { id: 'alice', sub: 'alice', issuer: 'https://auth.test', name: 'Alice' },
          });
        if (path === '/api/v1/system/info')
          return Response.json({ userData: { available: accountCandidates, enabled: true } });
        if (accountCandidates && path === '/api/v1/libraries/library-1/account-recommendations') {
          candidatePaths.push(path + url.search);
          return Response.json({
            items: [
              {
                scene: makeScene('favorite-candidate'),
                score: 0.5,
                reasons: [],
                sources: ['favorites'],
              },
            ],
            nextCursor: null,
            revision: 'account',
            algorithmVersion: 'catalog-v1',
            diagnostics: {},
          });
        }
        if (
          accountCandidates &&
          (path.startsWith('/api/v1/favorites') ||
            path === '/api/v1/history' ||
            path === '/api/v1/continue')
        )
          return Response.json({ items: [], nextCursor: null });
        if (accountCandidates && path.startsWith('/api/v1/user-settings/'))
          return new Response(null, { status: 404 });
        if (candidatePages && path === '/api/v1/libraries/library-1/recommendations') {
          candidatePaths.push(path + url.search);
          const page = candidatePages[url.searchParams.get('cursor') ?? ''];
          return Response.json({
            items: page.ids.map((id) => ({
              scene: makeScene(id),
              score: 0.5,
              reasons: [],
              sources: ['recent'],
            })),
            nextCursor: page.nextCursor,
            revision: 'catalog',
            algorithmVersion: 'catalog-v1',
            diagnostics: {},
          });
        }
        if (path === '/api/v1/libraries') {
          value = { items: [{ id: 'library-1', name: 'Main' }], nextCursor: null };
        } else if (path === '/api/v1/libraries/library-1/scenes') {
          if (delayedFilms) {
            if (url.searchParams.get('contentType') === 'film') return delayedFilms;
            return Response.json({
              items: [{ ...makeScene('ready'), contentType: 'scene' }],
              nextCursor: null,
              total: 1,
            });
          }
          const cursor = url.searchParams.get('cursor');
          sceneCursors.push(cursor);
          if (blockOldPage && cursor === 'page-2' && url.searchParams.get('video') !== 'vr')
            return new Promise<Response>((resolve) => {
              resolveOldPage = resolve;
            });
          if (url.searchParams.get('video') === 'vr')
            return Response.json({
              items: [makeScene(cursor === 'vr-page-2' ? 'vr-2' : 'vr-1')],
              nextCursor: cursor === 'vr-page-2' ? null : 'vr-page-2',
              total: 2,
            });
          if (cursor === 'page-2') {
            value = { items: [makeScene('scene-2')], nextCursor: 'page-3', total: 4 };
          } else if (cursor === 'page-3') {
            value = { items: [makeScene('scene-3')], nextCursor: null, total: 4 };
          } else if (headMoved) {
            // A new scene arrived at the head, so the first page (and its cursor) shifted.
            value = { items: [makeScene('scene-0')], nextCursor: 'page-2-shifted', total: 5 };
          } else if (catalogSinglePage) {
            value = { items: [makeScene('scene-1')], nextCursor: null, total: 1 };
          } else {
            value = { items: [makeScene('scene-1')], nextCursor: 'page-2', total: 4 };
          }
        } else if (path.endsWith('/entities')) {
          value = { items: [], nextCursor: null };
        }
        return new Response(JSON.stringify(value));
      })
    );
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  });

  afterEach(() => {
    cleanup();
    client.clear();
    vi.unstubAllGlobals();
  });

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={client}>
      <SessionAuthProvider>
        <SettingsProvider>{children}</SettingsProvider>
      </SessionAuthProvider>
    </QueryClientProvider>
  );

  it('loads more from the first render that shows page 1', async () => {
    const renders: Array<ReturnType<typeof useHomepageFeed>> = [];
    const { result } = renderHook(
      () => {
        const feed = useHomepageFeed({
          history: [],
          contentCategory: 'all',
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
        });
        renders.push(feed);
        return feed;
      },
      { wrapper }
    );
    await waitFor(() => expect(result.current.newContentPool).toHaveLength(1));
    // An infinite-scroll sentinel can ask for more as soon as page 1 is on screen.
    const firstPage = renders.find((feed) => feed.newContentPool.length === 1)!;
    expect(firstPage.serverExhausted).toBe(false);
    let loaded: Array<{ id: string }> = [];
    await act(async () => {
      loaded = await firstPage.fetchMoreFromServer();
    });
    expect(loaded.map((scene) => scene.id)).toEqual(['scene-2']);
    expect(sceneCursors).toEqual([null, 'page-2']);
  });
  const renderFeed = () => {
    const renders: Array<ReturnType<typeof useHomepageFeed>> = [];
    const view = renderHook(
      () => {
        const feed = useHomepageFeed({
          history: [],
          contentCategory: 'all',
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
        });
        renders.push(feed);
        return feed;
      },
      { wrapper }
    );
    const firstRenderWith = (ids: string[]) =>
      renders.find((feed) => ids.every((id) => feed.newContentPool.some((s) => s.id === id)))!;
    return { ...view, firstRenderWith };
  };
  it('keeps ready scene data available while the film request is pending', async () => {
    let finish!: (response: Response) => void;
    delayedFilms = new Promise((resolve) => {
      finish = resolve;
    });
    const { result } = renderFeed();
    await waitFor(() => expect(result.current.filmsPending).toBe(true));
    await waitFor(() => expect(result.current.discoveryPending).toBe(false));
    expect(result.current.newContentPool.map((scene) => scene.id)).toContain('ready');
    finish(Response.json({ items: [], nextCursor: null, total: 0 }));
    await waitFor(() => expect(result.current.filmsPending).toBe(false));
  });
  it('keeps loading recommendations after the catalog runs out', async () => {
    catalogSinglePage = true;
    candidatePages = {
      '': { ids: ['candidate-1'], nextCursor: 'candidates-2' },
      'candidates-2': { ids: ['candidate-2'], nextCursor: null },
    };
    const { result, firstRenderWith } = renderFeed();
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id).sort()).toEqual([
        'candidate-1',
        'scene-1',
      ])
    );
    const firstPages = firstRenderWith(['candidate-1', 'scene-1']);
    expect(firstPages.serverExhausted).toBe(false);
    expect(result.current.serverExhausted).toBe(false);
    let loaded: Array<{ id: string }> = [];
    await act(async () => {
      loaded = await firstPages.fetchMoreFromServer();
    });
    expect(loaded.map((scene) => scene.id)).toEqual(['candidate-2']);
    expect(
      candidatePaths.map((path) => new URL(path, location.origin).searchParams.get('limit'))
    ).toEqual(['48', '100']);
    expect(result.current.serverExhausted).toBe(true);
  });
  it('keeps loading the catalog after the recommendations run out', async () => {
    candidatePages = { '': { ids: ['candidate-1'], nextCursor: null } };
    const { result, firstRenderWith } = renderFeed();
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id).sort()).toEqual([
        'candidate-1',
        'scene-1',
      ])
    );
    const firstPages = firstRenderWith(['candidate-1', 'scene-1']);
    expect(firstPages.serverExhausted).toBe(false);
    let loaded: Array<{ id: string }> = [];
    await act(async () => {
      loaded = await firstPages.fetchMoreFromServer();
    });
    expect(loaded.map((scene) => scene.id)).toEqual(['scene-2']);
    expect(result.current.serverExhausted).toBe(false);
  });
  it('keeps the load-more cursor when the first page refetches after extra pages loaded', async () => {
    const { result } = renderHook(
      () =>
        useHomepageFeed({
          history: [],
          contentCategory: 'all',
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
        }),
      { wrapper }
    );

    await waitFor(() => expect(result.current.newContentPool).toHaveLength(1));

    await act(async () => {
      await result.current.fetchMoreFromServer();
    });
    expect(result.current.newContentPool.map((scene) => scene.id)).toContain('scene-2');

    headMoved = true;
    await act(async () => {
      await client.refetchQueries({ queryKey: ['velvet', 'homepage-scenes'] });
    });
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id)).toContain('scene-0')
    );
    expect(result.current.serverExhausted).toBe(false);

    sceneCursors = [];
    await act(async () => {
      await result.current.fetchMoreFromServer();
    });
    expect(sceneCursors).toEqual(['page-3']);
    expect(result.current.newContentPool.map((scene) => scene.id)).toContain('scene-3');
    expect(result.current.serverExhausted).toBe(true);
  });
  it('abandons old paging after the candidate scope changes', async () => {
    const { result, rerender } = renderHook(
      ({ vrFilter }) =>
        useHomepageFeed({
          history: [],
          contentCategory: 'all',
          vrFilter,
          watchedSceneVisibility: 'show',
        }),
      { wrapper, initialProps: { vrFilter: 'all' as 'all' | 'vr' } }
    );
    await waitFor(() => expect(result.current.newContentPool).toHaveLength(1));
    blockOldPage = true;
    let pending: Promise<unknown>;
    act(() => {
      pending = result.current.fetchMoreFromServer();
    });
    await waitFor(() => expect(resolveOldPage).not.toBeNull());
    rerender({ vrFilter: 'vr' });
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id)).toContain('vr-1')
    );
    await act(async () => {
      resolveOldPage!(
        Response.json({ items: [makeScene('old-page')], nextCursor: 'page-3', total: 4 })
      );
      await pending!;
    });
    sceneCursors = [];
    await act(async () => {
      await result.current.fetchMoreFromServer();
    });
    expect(sceneCursors).toEqual(['vr-page-2']);
    expect(result.current.newContentPool.map((scene) => scene.id)).not.toContain('old-page');
    expect(result.current.newContentPool.map((scene) => scene.id)).toContain('vr-2');
  });
  it('uses the actor-derived account candidate endpoint only after storage authority is available', async () => {
    accountCandidates = true;
    const { result } = renderHook(
      () =>
        useHomepageFeed({
          recommendationMode: 'account',
          history: [],
          contentCategory: 'all',
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
        }),
      { wrapper }
    );
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id)).toContain('favorite-candidate')
    );
    expect(candidatePaths).toHaveLength(1);
    const url = new URL(candidatePaths[0], 'https://velvet.test');
    expect([...url.searchParams.keys()].sort()).toEqual(['limit', 'seed']);
    expect(url.searchParams.get('limit')).toBe('48');
  });
});
