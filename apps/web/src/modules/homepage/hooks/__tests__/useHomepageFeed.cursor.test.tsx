import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { act, cleanup, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { retireOfflineAccount } from '../../../user-data/accountState';
import { queryClient } from '../../../../platform/query/client';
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

let paged = false;
let delayedFilms: Promise<Response> | undefined;
let delayedLibraries: Promise<Response> | undefined;
let resolvedLibrary = 'library-1';
const pin = 'b'.repeat(64);
let accountCandidates = false;
let candidatePaths: string[] = [];
describe('useHomepageFeed dashboard inputs', () => {
  let client: QueryClient;

  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    paged = false;
    delayedFilms = undefined;
    delayedLibraries = undefined;
    resolvedLibrary = 'library-1';

    accountCandidates = false;
    candidatePaths = [];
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
            user: {
              id: 'alice',
              sub: 'alice',
              issuer: 'https://auth.test',
              name: 'Alice',
              accountPin: delayedLibraries ? pin : undefined,
            },
          });
        if (path === '/api/v1/system/info')
          return Response.json({ userData: { available: accountCandidates, enabled: true } });
        if (accountCandidates && path.endsWith('/account-recommendations')) {
          const early = path.includes('/default/');
          candidatePaths.push(path + url.search);
          return Response.json(
            {
              libraryId: early ? resolvedLibrary : 'library-1',
              items: [
                {
                  scene: early
                    ? { ...makeScene('early'), libraryId: resolvedLibrary }
                    : makeScene(url.searchParams.get('cursor') ?? 'favorite-candidate'),
                  score: 0.5,
                  reasons: [],
                  sources: ['favorites'],
                },
              ],
              nextCursor: paged ? 'next-pick' : null,
              revision: 'account',
              algorithmVersion: 'catalog-v1',
              diagnostics: {},
            },
            { headers: delayedLibraries ? { 'Velvet-Account': pin } : {} }
          );
        }
        if (
          accountCandidates &&
          (path.startsWith('/api/v1/favorites') ||
            path === '/api/v1/history' ||
            path === '/api/v1/continue')
        )
          return Response.json(
            { items: [], nextCursor: null },
            { headers: delayedLibraries ? { 'Velvet-Account': pin } : {} }
          );
        if (accountCandidates && path.startsWith('/api/v1/user-settings/'))
          return new Response(null, {
            status: 404,
            headers: delayedLibraries ? { 'Velvet-Account': pin } : {},
          });
        if (path === '/api/v1/libraries') {
          if (delayedLibraries) return delayedLibraries;
          value = { items: [{ id: 'library-1', name: 'Main' }], nextCursor: null };
        } else if (path === '/api/v1/libraries/library-1/scenes') {
          if (paged) {
            const kind = url.searchParams.get('contentType');
            const cursor = url.searchParams.get('cursor');
            return Response.json({
              items: [makeScene(cursor ?? kind!)],
              nextCursor: cursor ? null : 'next-' + kind,
            });
          }
          if (delayedFilms) {
            if (url.searchParams.get('contentType') === 'film') return delayedFilms;
            return Response.json({
              items: [{ ...makeScene('ready'), contentType: 'scene' }],
              nextCursor: null,
              total: 1,
            });
          }
          value = { items: [], nextCursor: null };
        } else if (path.endsWith('/entities')) {
          value = { items: [], nextCursor: null };
        }
        return new Response(JSON.stringify(value), {
          headers: delayedLibraries ? { 'Velvet-Account': pin } : {},
        });
      })
    );
    client = new QueryClient({ defaultOptions: { queries: { retry: false } } });
  });

  afterEach(() => {
    cleanup();
    client.clear();
    retireOfflineAccount();
    queryClient.clear();
    vi.unstubAllGlobals();
  });

  const wrapper = ({ children }: { children: React.ReactNode }) => (
    <QueryClientProvider client={client}>
      <SessionAuthProvider>
        <SettingsProvider>{children}</SettingsProvider>
      </SessionAuthProvider>
    </QueryClientProvider>
  );

  const renderFeed = () =>
    renderHook(
      () =>
        useHomepageFeed({
          history: [],
          contentCategory: 'all',
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
        }),
      { wrapper }
    );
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
    expect([...url.searchParams.keys()].sort()).toEqual(['limit', 'seed', 'view']);
    expect(url.searchParams.get('limit')).toBe('48');
    expect(url.searchParams.get('view')).toBe('card');
  });
  it.each(['library-1', 'other'])(
    'overlaps library discovery and checks the resolved library %s',
    async (id) => {
      const pending = Promise.withResolvers<Response>();
      delayedLibraries = pending.promise;
      resolvedLibrary = id;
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
      await waitFor(() => expect(candidatePaths[0]).toContain('/default/account-recommendations'));
      expect(result.current.newContentPool).toHaveLength(0);
      pending.resolve(
        Response.json({ items: [{ id: 'library-1', name: 'Main Library' }], nextCursor: null })
      );
      await waitFor(() =>
        expect(result.current.newContentPool.map((scene) => scene.id)).toEqual([
          id === 'library-1' ? 'early' : 'favorite-candidate',
        ])
      );
      expect(candidatePaths).toHaveLength(id === 'library-1' ? 1 : 2);
    }
  );

  it('keeps catalog cursors until picks finish and stops on repeated cursors', async () => {
    paged = accountCandidates = true;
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
      expect(result.current.newContentPool.some((item) => item.id === 'favorite-candidate')).toBe(
        true
      )
    );
    expect(result.current.extraPages).toEqual([]);
    const opening = result.current.newContentPool;
    await act(async () => result.current.loadMore());
    await waitFor(() =>
      expect(result.current.extraPages[0]?.map((x) => x.id)).toEqual(['next-pick'])
    );
    expect(result.current.hasMore).toBe(true);
    await act(async () => result.current.loadMore());
    await waitFor(() =>
      expect(result.current.extraPages[1]?.map((x) => x.id)).toEqual(['next-scene', 'next-film'])
    );
    expect(result.current.hasMore).toBe(false);
    expect(result.current.newContentPool).toEqual(opening);
    expect(candidatePaths).toHaveLength(2);
  });
});
