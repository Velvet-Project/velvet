import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useHomepageFeed } from '../useHomepageFeed';
import { SessionAuthProvider } from '../../../../app/context/SessionAuthProvider';
import { SettingsProvider } from '../../../../app/context/SettingsProvider';
import { queryKeys } from '../../../../platform/query/keys';
import type { VRFilter } from '../../../../types/filters';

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

const performer = (id: string) => ({
  id,
  libraryId: 'library-1',
  kind: 'performer',
  name: id,
  description: '',
  sceneCount: 1,
  artworkState: 'missing',
  artworkUrl: '',
  parentId: null,
  createdAt: '2026-11-12T00:00:00Z',
  updatedAt: '2026-11-12T00:00:00Z',
});

interface Seen {
  url: URL;
  signal: AbortSignal;
}

let requests: Seen[] = [];
// The library's content categories are still being sorted (Core's contentCategoriesPending).
let sorting = false;
// A video choice whose responses wait until released, as a slow first read would.
let held: Record<string, Array<() => void>> = {};

const of = (path: string) => requests.filter((seen) => seen.url.pathname === path);
const videoOf = (seen: Seen) => seen.url.searchParams.get('video') ?? 'all';

// Home under a VR or flat choice: the performer row follows the choice like the scene
// rails, a switch keeps the previous page on screen until the new one arrives and drops the
// superseded read, and once Home settles the other VR choices for the same category load quietly
// in the background, so the next switch is instant.
describe('useHomepageFeed VR choice', () => {
  let client: QueryClient;

  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    requests = [];
    held = {};
    sorting = false;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: Request | string | URL) => {
        const request = input instanceof Request ? input : new Request(String(input));
        const url = new URL(request.url, 'http://localhost');
        requests.push({ url, signal: request.signal });
        const path = url.pathname;
        const video = url.searchParams.get('video') ?? 'all';
        if (held[video]) {
          await new Promise<void>((resolve, reject) => {
            held[video].push(resolve);
            request.signal.addEventListener('abort', () =>
              reject(new DOMException('aborted', 'AbortError'))
            );
          });
        }
        if (path === '/api/v1/system/info')
          return Response.json({ userData: { available: false, enabled: true } });
        if (path === '/api/v1/libraries')
          return Response.json({
            items: [
              { id: 'other', name: 'Archive' },
              { id: 'library-1', name: 'Main Library' },
            ],
            nextCursor: null,
          });
        if (path === '/api/v1/libraries/library-1/scenes')
          return Response.json({
            items:
              url.searchParams.get('orientation') === 'portrait'
                ? [{ ...makeScene('portrait'), contentType: 'scene', width: 1080, height: 1920 }]
                : [makeScene(`scene-${video}`)],
            nextCursor: null,
            total: 1,
            ...(sorting ? { contentCategoriesPending: true } : {}),
          });
        if (path === '/api/v1/libraries/library-1/recommendations')
          return Response.json({
            items: [],
            nextCursor: null,
            revision: 'catalog',
            algorithmVersion: 'catalog-v1',
            diagnostics: {},
          });
        if (path === '/api/v1/libraries/library-1/entity-directory/summary')
          return Response.json({
            items: [performer(`performer-${video}`)],
            total: 1,
            ...(sorting ? { contentCategoriesPending: true } : {}),
          });
        return Response.json({ authenticated: false });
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

  const render = (vrFilter: VRFilter) =>
    renderHook(
      ({ vrFilter: choice }) =>
        useHomepageFeed({
          history: [],
          contentCategory: 'gay',
          vrFilter: choice,
          watchedSceneVisibility: 'show',
        }),
      { wrapper, initialProps: { vrFilter } }
    );

  const performerIds = (result: { current: ReturnType<typeof useHomepageFeed> }) =>
    result.current.performersData.findPerformers.performers.map((item) => item.id);

  it('loads portrait scenes directly for Clips without a film or recommendation request', async () => {
    const { result, rerender } = render('clips');
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    expect(result.current.newContentPool.map((scene) => scene.id)).toEqual(['portrait']);
    const pages = of('/api/v1/libraries/library-1/scenes');
    expect(pages).toHaveLength(1);
    expect(pages[0].url.searchParams.get('orientation')).toBe('portrait');
    expect(videoOf(pages[0])).toBe('flat');
    expect(of('/api/v1/libraries/library-1/recommendations')).toHaveLength(0);
    rerender({ vrFilter: 'no-vr' });
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id)).toEqual(['scene-flat'])
    );
    rerender({ vrFilter: 'clips' });
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id)).toEqual(['portrait'])
    );
  });

  it('asks for the performers of the VR choice and keys the row by it', async () => {
    const { result } = render('vr-only');
    await waitFor(() => expect(performerIds(result)).toEqual(['performer-vr']));
    expect(of('/api/v1/libraries')).toHaveLength(1);
    const directory = of('/api/v1/libraries/library-1/entity-directory/summary');
    expect(directory[0].url.searchParams.get('video')).toBe('vr');
    expect(directory[0].url.searchParams.get('category')).toBe('gay');
    expect(
      client.getQueryData(queryKeys.homepagePerformers('created_at', 'gay', 'vr', 'library-1'))
    ).toBeTruthy();
    expect(
      client.getQueryData(queryKeys.homepagePerformers('created_at', 'gay', 'all', 'library-1'))
    ).toBe(undefined);
  });

  it('keeps the previous page while a new choice loads, and drops the superseded read', async () => {
    const { result, rerender } = render('all');
    await waitFor(() => expect(performerIds(result)).toEqual(['performer-all']));
    // Performers can arrive before the independent scene and recommendation reads.
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    held = { vr: [], flat: [] };

    rerender({ vrFilter: 'vr-only' });
    await waitFor(() =>
      expect(of('/api/v1/libraries/library-1/entity-directory/summary').map(videoOf)).toContain(
        'vr'
      )
    );
    // Still the previous choice's page, and not a blank, loading Home.
    expect(performerIds(result)).toEqual(['performer-all']);
    expect(result.current.newContentPool.map((scene) => scene.id)).toEqual(['scene-all']);
    expect(result.current.isLoading).toBe(false);

    rerender({ vrFilter: 'no-vr' });
    await waitFor(() =>
      expect(of('/api/v1/libraries/library-1/scenes').map(videoOf)).toContain('flat')
    );
    const superseded = requests.filter(
      (seen) =>
        videoOf(seen) === 'vr' && seen.url.pathname.startsWith('/api/v1/libraries/library-1/')
    );
    expect(superseded.length).toBeGreaterThan(0);
    await waitFor(() => expect(superseded.every((seen) => seen.signal.aborted)).toBe(true));

    held.flat.forEach((release) => release());
    held = {};
    await waitFor(() => expect(performerIds(result)).toEqual(['performer-flat']));
    expect(result.current.newContentPool.map((scene) => scene.id)).toEqual(['scene-flat']);
  });

  it('cancels speculative grid and video reads when Home unmounts during startup', async () => {
    const idle = vi.fn();
    vi.stubGlobal('requestIdleCallback', idle);
    const { result, unmount } = render('all');
    await waitFor(() => expect(performerIds(result)).toEqual(['performer-all']));
    await waitFor(() => expect(result.current.isLoading).toBe(false));
    unmount();
    await new Promise((resolve) => setTimeout(resolve, 1600));
    expect(idle).not.toHaveBeenCalled();
    expect(of('/api/v1/libraries/library-1/scenes').map(videoOf)).toEqual(['all', 'all']);
  });

  it('only loads the active VR choice for the same category once Home settles', async () => {
    const { result } = render('all');
    await waitFor(() => expect(performerIds(result)).toEqual(['performer-all']));
    // Not while Home is still showing its first page.
    expect(of('/api/v1/libraries/library-1/scenes').map(videoOf)).toEqual(['all', 'all']);
    for (const seen of of('/api/v1/libraries/library-1/scenes'))
      expect(seen.url.searchParams.get('countMode')).toBe('page');
    for (const seen of of('/api/v1/libraries/library-1/entity-directory/summary'))
      expect(seen.url.searchParams.get('category')).toBe('gay');
  });

  // While Core is still sorting the library into categories, a list under a choice can be short:
  // Home says so, and reads again soon instead of a minute later.
  it('says while the library is being sorted into categories, and stops once it is', async () => {
    sorting = true;
    const { result } = render('vr-only');
    await waitFor(() => expect(result.current.contentCategoriesPending).toBe(true));
    const reads = of('/api/v1/libraries/library-1/scenes').length;
    sorting = false;
    await waitFor(() => expect(result.current.contentCategoriesPending).toBe(false), {
      timeout: 8000,
    });
    expect(of('/api/v1/libraries/library-1/scenes').length).toBeGreaterThan(reads);
  }, 10_000);
});
