import React from 'react';
import { catalogArtworkQuery, sceneCoverTarget } from '../../platform/velvet/catalogArtworkQueries';
import { act, renderHook } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, describe, expect, it, vi } from 'vitest';
import { CANONICAL_ARTWORK_MAX_POLLS, useCanonicalSceneArtwork } from '../useCanonicalSceneArtwork';

const getCatalogArtwork = vi.hoisted(() => vi.fn());
vi.mock('../../platform/velvet/generatedAssetsSdk', () => ({ getCatalogArtwork }));
const scene = { id: 'scene', libraryId: 'library', artworkUrl: '' };
const client = new QueryClient();
const wrapper = ({ children }: { children: React.ReactNode }) => (
  <QueryClientProvider client={client}>{children}</QueryClientProvider>
);
const advance = (ms: number) => act(() => vi.advanceTimersByTimeAsync(ms));
afterEach(() => {
  client.clear();
  getCatalogArtwork.mockReset();
  vi.useRealTimers();
});

describe('useCanonicalSceneArtwork', () => {
  it('uses the ready cover directly and never polls missing art', () => {
    const { result, rerender } = renderHook(
      (url: string) =>
        useCanonicalSceneArtwork({
          ...scene,
          artworkUrl: url,
          artworkState: url ? 'ready' : 'missing',
        }),
      { wrapper, initialProps: '/authorized/cover' }
    );
    expect(result.current).toBe('/authorized/cover');
    rerender('');
    expect(result.current).toBe('');
    expect(getCatalogArtwork).not.toHaveBeenCalled();
  });
  it('uses low priority for speculative covers and shares their cache with details', async () => {
    const target = sceneCoverTarget('library', 'scene');
    const art = { status: 'ready', url: '/authorized/art.jpg' };
    getCatalogArtwork.mockResolvedValueOnce(art);
    await client.fetchQuery(catalogArtworkQuery(target, 'low'));
    expect(getCatalogArtwork).toHaveBeenCalledWith(target, expect.anything(), 'low');
    expect(client.getQueryData(catalogArtworkQuery(target).queryKey)).toEqual(art);
  });

  it('polls only the selected library cover until ready', async () => {
    vi.useFakeTimers();
    getCatalogArtwork
      .mockResolvedValueOnce({ status: 'running', url: '' })
      .mockResolvedValueOnce({ status: 'ready', url: '/authorized/art.jpg' });
    const { result } = renderHook(
      () => useCanonicalSceneArtwork({ ...scene, artworkState: 'pending' }),
      { wrapper }
    );
    await advance(999);
    expect(getCatalogArtwork).toHaveBeenCalledTimes(1);
    expect(getCatalogArtwork).toHaveBeenCalledWith(
      { libraryId: 'library', targetKind: 'scene', targetId: 'scene', role: 'cover' },
      expect.anything(),
      undefined
    );
    await advance(5001);
    expect(result.current).toBe('/authorized/art.jpg');
    expect(getCatalogArtwork).toHaveBeenCalledTimes(2);
  });
  it('stops on failure without displaying a stale cover or retrying', async () => {
    vi.useFakeTimers();
    getCatalogArtwork
      .mockResolvedValueOnce({ status: 'running', url: '/old' })
      .mockRejectedValue(new Error('offline'));
    const { result } = renderHook(
      () => useCanonicalSceneArtwork({ ...scene, artworkState: 'running' }),
      { wrapper }
    );
    await advance(5000);
    expect(getCatalogArtwork).toHaveBeenCalledTimes(2);
    expect(result.current).toBe('');
  });
  it('stops polling a stuck job and starts fresh for the next scene', async () => {
    vi.useFakeTimers();
    getCatalogArtwork.mockResolvedValue({ status: 'pending', url: '' });
    const { rerender } = renderHook(
      (id: string) => useCanonicalSceneArtwork({ ...scene, id, artworkState: 'running' }),
      { wrapper, initialProps: 'first' }
    );
    await advance((CANONICAL_ARTWORK_MAX_POLLS + 2) * 1000);
    expect(getCatalogArtwork).toHaveBeenCalledTimes(CANONICAL_ARTWORK_MAX_POLLS);
    rerender('second');
    await advance(1100);
    expect(getCatalogArtwork).toHaveBeenCalledTimes(CANONICAL_ARTWORK_MAX_POLLS + 2);
  });
});
