import React from 'react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { cleanup, render, renderHook, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useHomepageFeed } from '../useHomepageFeed';
import HomepageRecommendationRail from '../../components/HomepageRecommendationRail';
import { homepagePerformerList } from '../../homeFeed';
import { SessionAuthProvider } from '../../../../app/context/SessionAuthProvider';
import { SettingsProvider } from '../../../../app/context/SettingsProvider';

vi.mock('@tanstack/react-router', async (importOriginal) => ({
  ...(await importOriginal<typeof import('@tanstack/react-router')>()),
  Link: ({
    to,
    ...props
  }: React.AnchorHTMLAttributes<HTMLAnchorElement> & { to: string; params?: unknown }) => {
    delete props.params;
    return <a href={to} {...props} />;
  },
}));

const performer = (id: string, name: string, createdAt: string) => ({
  id,
  libraryId: 'library-1',
  kind: 'performer',
  name,
  description: '',
  sceneCount: 3,
  artworkState: 'missing',
  artworkUrl: '',
  parentId: null,
  createdAt,
  updatedAt: createdAt,
});

let requests: URL[] = [];

const search = (path: string) =>
  requests.filter((url) => url.pathname === path).map((url) => url.searchParams);

// The "New Performers" row asks Core for the newest page instead of the whole directory:
// 26k performers took 2.4 s to read and hydrate.
describe('useHomepageFeed performer row', () => {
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
        if (path === '/api/v1/libraries/library-1/scenes')
          return Response.json({ items: [], nextCursor: null, total: 0 });
        if (path === '/api/v1/libraries/library-1/recommendations')
          return Response.json({
            items: [],
            nextCursor: null,
            revision: 'catalog',
            algorithmVersion: 'catalog-v1',
            diagnostics: {},
          });
        if (path === '/api/v1/libraries/library-1/entity-directory/summary')
          // Core sorted and limited the page; the browser must keep its order as is.
          return Response.json({
            items: [
              performer('newest', 'Zoe Newest', '2026-11-12T00:00:00Z'),
              performer('newer', 'Aida Newer', '2026-11-11T00:00:00Z'),
            ],
            total: 26335,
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

  it('requests the newest 100 performers and renders the row from the returned page', async () => {
    const { result } = renderHook(
      () =>
        useHomepageFeed({
          history: [],
          contentCategory: 'straight',
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
        }),
      { wrapper }
    );
    await waitFor(() =>
      expect(result.current.performersData.findPerformers.performers).toHaveLength(2)
    );
    const directory = search('/api/v1/libraries/library-1/entity-directory/summary');
    expect(directory).toHaveLength(1);
    expect(directory[0].get('kind')).toBe('performer');
    expect(directory[0].get('sort')).toBe('created_at');
    expect(directory[0].get('direction')).toBe('desc');
    expect(directory[0].get('limit')).toBe('100');
    expect(directory[0].get('category')).toBe('straight');

    const performerList = homepagePerformerList({
      personalHistory: [],
      directory: result.current.performersData.findPerformers.performers,
      recommendationMode: 'off',
      now: Date.now(),
    });
    render(
      <HomepageRecommendationRail
        recommendationMode="off"
        performerList={performerList}
        featuredPerformer={null}
        featuredPerformerHeading=""
        performerRailScenes={[]}
        thumbnailSize="medium"
      />
    );
    expect(screen.getByText('New Performers')).toBeTruthy();
    expect(
      screen.getAllByRole('link', { name: /Newe/ }).map((link) => link.textContent?.trim())
    ).toEqual(['ZNZoe Newest', 'ANAida Newer']);
  });

  it('leaves blocked performers out of the shared page, without another request', async () => {
    const { result, rerender } = renderHook(
      ({ blocked }: { blocked: string[] }) =>
        useHomepageFeed({
          history: [],
          contentCategory: 'straight',
          vrFilter: 'all',
          watchedSceneVisibility: 'show',
          excludedEntities: {
            scenes: [],
            studios: [],
            tags: [],
            performers: blocked.map((id) => ({ id, name: id })),
          },
        }),
      { wrapper, initialProps: { blocked: [] as string[] } }
    );
    const row = () =>
      result.current.performersData.findPerformers.performers.map((performer) => performer.id);
    await waitFor(() => expect(row()).toEqual(['newest', 'newer']));
    rerender({ blocked: ['newest'] });
    expect(row()).toEqual(['newer']);
    const directory = search('/api/v1/libraries/library-1/entity-directory/summary');
    expect(directory).toHaveLength(1);
    expect(directory[0].has('excludeEntityId')).toBe(false);
  });
});
