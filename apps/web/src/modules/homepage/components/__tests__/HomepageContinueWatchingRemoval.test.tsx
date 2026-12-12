import { QueryClientProvider, useQuery } from '@tanstack/react-query';
import { act, cleanup, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { useAccountKey } from '../../../../platform/query/accountQueries';
import { accountSubject } from '../../../../platform/query/accountSubject';
import { queryClient } from '../../../../platform/query/client';
import { continueWatchingQueryOptions } from '../../../../platform/query/continueWatchingQueryOptions';
import { queryKeys } from '../../../../platform/query/keys';
import type { ContinueList } from '../../../../platform/velvet/accountStateSdk';
import { userDataStatusQueryOptions } from '../../../../platform/velvet/userDataCapability';
import { TanStackRouterTestProvider } from '../../../../test/TanStackRouterTestProvider';
import { captureAccount, observeOfflineAccount } from '../../../user-data/accountState';
import { learnClearGenerations, resetClearGenerations } from '../../../user-data/clearGenerations';
import HomepageContinueWatchingSection from '../HomepageContinueWatchingSection';

vi.mock('../../../../components/PersonalCardActions', () => ({ default: () => null }));
vi.mock('../../../../components/AdminCardActions', () => ({ default: () => null }));
vi.mock('../../../../components/SceneCardPreview', () => ({
  useSceneCardPreview: () => ({ interactions: {}, preview: null }),
}));

const accountPin = 'a'.repeat(64);
const user = { id: 'alice', issuer: 'https://issuer.example', accountPin };
const headers = { 'Velvet-Account': accountPin, 'Velvet-Clear-Generations': 'resume=7' };
const item = (id: string, title: string): ContinueList['items'][number] => ({
  positionMs: 42_123,
  durationMs: 100_001,
  updatedAt: '2026-12-03T12:00:00Z',
  scene: {
    id,
    libraryId: 'library-1',
    title,
    performers: [],
    studios: [],
    tags: [],
    durationMs: 100_001,
    width: 1920,
    height: 1080,
    isVr: false,
    interactive: false,
    organized: false,
    description: '',
    createdAt: '2026-12-03T11:00:00Z',
    updatedAt: '2026-12-03T12:00:00Z',
    artworkState: 'missing',
    artworkUrl: '',
    previewState: 'missing',
  },
});

function Rails() {
  const account = useAccountKey();
  const { data = [] } = useQuery(continueWatchingQueryOptions({ source: 'core' }, account));
  const capability = useQuery(userDataStatusQueryOptions());
  return (
    <HomepageContinueWatchingSection
      recommendationMode="local"
      sessionMode="local"
      continueHide={capability.data?.continueHide}
      continueWatchingScenes={data.flatMap((progress) =>
        progress.scene
          ? [
              {
                id: progress.scene.id,
                title: progress.scene.title,
                libraryId: progress.scene.libraryId,
                _playbackProgress: progress,
              },
            ]
          : []
      )}
    />
  );
}

const renderRails = () =>
  render(
    <QueryClientProvider client={queryClient}>
      <TanStackRouterTestProvider renderDirect>
        <Rails />
      </TanStackRouterTestProvider>
    </QueryClientProvider>
  );

describe('Remove from Continue Watching', () => {
  beforeEach(() => {
    observeOfflineAccount(accountSubject(user), accountPin);
    queryClient.setQueryData(queryKeys.session(), user);
  });

  afterEach(() => {
    cleanup();
    queryClient.clear();
    observeOfflineAccount(null);
    resetClearGenerations();
    vi.unstubAllGlobals();
  });

  it.each([undefined, false])('omits both card menus with capability %s', async (capability) => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const { pathname } = new URL(request.url);
        if (pathname === '/api/v1/system/info')
          return Response.json({ userData: { available: true, continueHide: capability } });
        if (pathname === '/api/v1/continue')
          return Response.json(
            { items: [item('hero', 'Hero scene'), item('rail', 'Rail scene')] },
            { headers }
          );
        return new Response(null, { status: 404 });
      })
    );
    renderRails();
    expect(await screen.findByRole('heading', { name: 'Hero scene' })).toBeVisible();
    expect(await screen.findByRole('heading', { name: 'Rail scene' })).toBeVisible();
    expect(screen.queryByRole('button', { name: /^Actions for/ })).toBeNull();
  });

  it('removes the rail card before acknowledgement, refreshes the list, then undoes via resume PUT', async () => {
    const hero = item('hero', 'Hero scene');
    const rail = item('rail', 'Rail scene');
    const replacement = item('replacement', 'Refreshed scene');
    let items = [hero, rail];
    let acknowledgeHide!: () => void;
    const hide = new Promise<void>((resolve) => {
      acknowledgeHide = resolve;
    });
    let hideQuery: URLSearchParams | undefined;
    let restored: unknown;
    let undoQuery: URLSearchParams | undefined;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/system/info')
          return Response.json({ userData: { available: true, continueHide: true } });
        if (url.pathname === '/api/v1/continue') return Response.json({ items }, { headers });
        if (
          url.pathname === '/api/v1/libraries/library-1/continue/rail' &&
          request.method === 'DELETE'
        ) {
          hideQuery = url.searchParams;
          await hide;
          items = [hero, replacement];
          return new Response(null, { status: 204, headers });
        }
        if (
          url.pathname === '/api/v1/libraries/library-1/scenes/rail/resume' &&
          request.method === 'PUT'
        ) {
          undoQuery = url.searchParams;
          restored = await request.json();
          items = [rail, hero, replacement];
          return new Response(null, { status: 204, headers });
        }
        return new Response(null, { status: 404 });
      })
    );

    renderRails();
    const heroMenu = await screen.findByRole('button', { name: 'More actions for Hero scene' });
    fireEvent.click(heroMenu);
    expect(
      await screen.findByRole('button', { name: 'Remove from Continue Watching' })
    ).toBeVisible();
    fireEvent.keyDown(screen.getByRole('dialog'), { key: 'Escape' });
    expect(screen.queryByRole('dialog')).toBeNull();
    expect(heroMenu).toHaveFocus();

    fireEvent.click(screen.getByRole('button', { name: 'More actions for Rail scene' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Remove from Continue Watching' }));
    await waitFor(() => expect(screen.queryByRole('heading', { name: 'Rail scene' })).toBeNull());
    await waitFor(() => expect(screen.getByRole('status').parentElement).toHaveFocus());
    expect(screen.queryByRole('heading', { name: 'Refreshed scene' })).toBeNull();
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
    await waitFor(() => expect(hideQuery?.get('clearGeneration')).toBe('7'));
    expect(hideQuery?.get('expectedAccount')).toBe(accountPin);

    await act(async () => acknowledgeHide());
    expect(await screen.findByRole('heading', { name: 'Refreshed scene' })).toBeVisible();
    expect(screen.getByRole('status')).toHaveTextContent('Removed from Continue Watching');
    const undo = screen.getByRole('button', { name: 'Undo' });
    await waitFor(() => expect(undo).toBeEnabled());
    await waitFor(() => expect(undo).toHaveFocus());
    fireEvent.click(undo);

    expect(await screen.findByRole('heading', { name: 'Rail scene' })).toBeVisible();
    expect(restored).toEqual({ positionMs: 42_123, durationMs: 100_001 });
    expect(undoQuery?.get('clearGeneration')).toBe('7');
    expect(undoQuery?.get('expectedAccount')).toBe(accountPin);
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
  });

  it('keeps Undo after a failure that a retry can fix', async () => {
    const rail = item('rail', 'Rail scene');
    let items = [rail];
    let attempts = 0;
    vi.stubGlobal(
      'fetch',
      vi.fn(async (request: Request) => {
        const url = new URL(request.url);
        if (url.pathname === '/api/v1/system/info')
          return Response.json({ userData: { available: true, continueHide: true } });
        if (url.pathname === '/api/v1/continue') return Response.json({ items }, { headers });
        if (
          url.pathname === '/api/v1/libraries/library-1/continue/rail' &&
          request.method === 'DELETE'
        ) {
          items = [];
          return new Response(null, { status: 204, headers });
        }
        if (
          url.pathname === '/api/v1/libraries/library-1/scenes/rail/resume' &&
          request.method === 'PUT'
        ) {
          attempts += 1;
          if (attempts === 1) throw new TypeError('network down');
          items = [rail];
          return new Response(null, { status: 204, headers });
        }
        return new Response(null, { status: 404 });
      })
    );

    renderRails();
    fireEvent.click(await screen.findByRole('button', { name: 'More actions for Rail scene' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Remove from Continue Watching' }));
    const undo = await screen.findByRole('button', { name: 'Undo' });
    await waitFor(() => expect(undo).toBeEnabled());
    fireEvent.click(undo);
    expect(await screen.findByRole('alert')).toHaveTextContent('Could not restore this scene');
    const retry = screen.getByRole('button', { name: 'Undo' });
    await waitFor(() => expect(retry).toBeEnabled());
    fireEvent.click(retry);

    expect(await screen.findByRole('heading', { name: 'Rail scene' })).toBeVisible();
    expect(attempts).toBe(2);
    await waitFor(() => expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull());
  });

  it('does not restore the position if resume was cleared after removal', async () => {
    const rail = item('rail', 'Rail scene');
    let items = [rail];
    const fetchMock = vi.fn(async (request: Request) => {
      const url = new URL(request.url);
      if (url.pathname === '/api/v1/system/info')
        return Response.json({ userData: { available: true, continueHide: true } });
      if (url.pathname === '/api/v1/continue') return Response.json({ items }, { headers });
      if (
        url.pathname === '/api/v1/libraries/library-1/continue/rail' &&
        request.method === 'DELETE'
      ) {
        items = [];
        return new Response(null, { status: 204, headers });
      }
      return new Response(null, { status: 404 });
    });
    vi.stubGlobal('fetch', fetchMock);

    renderRails();
    fireEvent.click(await screen.findByRole('button', { name: 'More actions for Rail scene' }));
    fireEvent.click(await screen.findByRole('button', { name: 'Remove from Continue Watching' }));
    const undo = await screen.findByRole('button', { name: 'Undo' });
    await waitFor(() => expect(undo).toBeEnabled());
    await act(() => learnClearGenerations(captureAccount(), { resume: 8 }));
    fireEvent.click(undo);

    expect(await screen.findByRole('alert')).toHaveTextContent('Could not restore this scene');
    expect(fetchMock.mock.calls.some(([request]) => request.method === 'PUT')).toBe(false);
    expect(screen.queryByRole('button', { name: 'Undo' })).toBeNull();
  });
});
