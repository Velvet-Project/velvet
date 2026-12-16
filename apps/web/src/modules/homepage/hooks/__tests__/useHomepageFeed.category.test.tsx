import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, renderHook, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useHomepageFeed } from '../useHomepageFeed';
import { SessionAuthProvider } from '../../../../app/context/SessionAuthProvider';
import { SettingsProvider } from '../../../../app/context/SettingsProvider';
import type { ContentFilter } from '../../../../types/filters';

const makeScene = (id: string, tags: string[] = []) => ({
  id,
  libraryId: 'library-1',
  title: id,
  description: '',
  performers: [],
  studios: [],
  tags: tags.map((name, index) => ({ id: `${id}-tag-${index}`, name })),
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

let requests: URL[] = [];

const search = (path: string) =>
  requests.filter((url) => url.pathname === path).map((url) => url.searchParams);

describe('useHomepageFeed content category', () => {
  let client: QueryClient;

  beforeEach(() => {
    localStorage.clear();
    sessionStorage.clear();
    requests = [];
    vi.stubGlobal(
      'fetch',
      vi.fn(async (input: Request | string | URL) => {
        const url = new URL(
          input instanceof Request ? input.url : String(input),
          'http://localhost'
        );
        requests.push(url);
        const path = url.pathname;
        if (path === '/api/v1/system/info')
          return Response.json({ userData: { available: false, enabled: true } });
        if (path === '/api/v1/libraries')
          return Response.json({ items: [{ id: 'library-1', name: 'Main' }], nextCursor: null });
        if (path === '/api/v1/libraries/library-1/scenes') {
          const second = url.searchParams.get('cursor') === 'page-2';
          // Core already applied the category; "Big Tits" only matches "ts" as a substring.
          return Response.json({
            items: [second ? makeScene('scene-2') : makeScene('big-tits', ['Big Tits'])],
            nextCursor: second ? null : 'page-2',
            total: 2,
          });
        }
        if (path === '/api/v1/libraries/library-1/recommendations') {
          const second = url.searchParams.get('cursor') === 'candidates-2';
          return Response.json({
            items: [
              {
                scene: second ? makeScene('candidate-2') : makeScene('cumming', ['Cumming']),
                score: 0.5,
                reasons: [],
                sources: ['recent'],
              },
            ],
            nextCursor: second ? null : 'candidates-2',
            revision: 'catalog',
            algorithmVersion: 'catalog-v1',
            diagnostics: {},
          });
        }
        if (path === '/api/v1/libraries/library-1/entity-directory/summary')
          return Response.json({ items: [], total: 0 });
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

  const renderFeed = (contentCategory: ContentFilter) =>
    renderHook(
      () =>
        useHomepageFeed({
          history: [],
          contentCategory,
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
        }),
      { wrapper }
    );

  it('sends the category to every Core list and keeps what Core returns', async () => {
    const { result } = renderFeed('straight');
    await waitFor(() =>
      expect(result.current.newContentPool.map((scene) => scene.id).sort()).toEqual([
        'big-tits',
        'cumming',
      ])
    );
    await waitFor(() =>
      expect(search('/api/v1/libraries/library-1/entity-directory/summary')).toHaveLength(1)
    );
    expect(search('/api/v1/libraries/library-1/scenes')[0].get('category')).toBe('straight');
    expect(search('/api/v1/libraries/library-1/recommendations')[0].get('category')).toBe(
      'straight'
    );
    const directory = search('/api/v1/libraries/library-1/entity-directory/summary')[0];
    expect(directory.get('kind')).toBe('performer');
    expect(directory.get('category')).toBe('straight');

    const candidatePages = search('/api/v1/libraries/library-1/recommendations');
    const scenePages = search('/api/v1/libraries/library-1/scenes');
    expect(candidatePages.map((page) => page.get('cursor'))).toEqual([null]);
    expect(scenePages.map((page) => page.get('cursor'))).toEqual([null, null]);
    for (const page of [...candidatePages, ...scenePages]) {
      expect(page.get('category')).toBe('straight');
    }
    // A full Core page is a full page: nothing is over-fetched or dropped in the browser.
    expect(
      scenePages.every(
        (page) => page.get('limit') === (page.get('contentType') === 'film' ? '24' : '48')
      )
    ).toBe(true);
  });

  it('sends no category for All', async () => {
    const { result } = renderFeed('all');
    await waitFor(() => expect(result.current.newContentPool).toHaveLength(2));
    await waitFor(() =>
      expect(search('/api/v1/libraries/library-1/entity-directory/summary')).toHaveLength(1)
    );
    for (const url of requests) expect(url.searchParams.has('category')).toBe(false);
  });
});
