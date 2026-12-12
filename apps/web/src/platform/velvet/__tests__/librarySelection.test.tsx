import React from 'react';
import { QueryClientProvider } from '@tanstack/react-query';
import { renderHook, waitFor } from '@testing-library/react';
import { afterEach, describe, expect, it, vi } from 'vitest';

const listVelvetLibraries = vi.fn();
vi.mock('../canonicalScenesSdk', () => ({
  listVelvetLibraries: (...args: unknown[]) => listVelvetLibraries(...args),
}));

import { queryClient } from '../../query/client';
import {
  browseLibraryId,
  getDefaultLibraryId,
  refreshLibraries,
  resolveLibraryId,
  useLibrarySelection,
} from '../librarySelection';

const library = (id: string) => ({ id, name: id, createdAt: '', updatedAt: '' });
const wrapper = ({ children }: { children: React.ReactNode }) => (
  <QueryClientProvider client={queryClient}>{children}</QueryClientProvider>
);

describe('library selection', () => {
  afterEach(() => {
    queryClient.clear();
    listVelvetLibraries.mockReset();
  });

  it('defaults each browse route to its own library while preserving explicit and single-library choices', () => {
    const libraries = [library('archive'), library('Films'), library('Main Library')];
    expect(browseLibraryId(libraries, 'film')).toBe('Films');
    expect(browseLibraryId(libraries, 'scene')).toBe('Main Library');
    expect(browseLibraryId(libraries, 'film', 'archive')).toBe('archive');
    expect(browseLibraryId([library('only')], 'film')).toBe('only');
  });

  it('prefers the first explicit choice, then the first library', () => {
    const libraries = [library('main'), library('archive')];
    expect(resolveLibraryId(libraries, '', 'archive')).toBe('archive');
    expect(resolveLibraryId(libraries, 'picked', 'archive')).toBe('picked');
    expect(resolveLibraryId(libraries)).toBe('main');
    expect(resolveLibraryId(undefined)).toBe('');
  });

  it('gives every caller one cached library list and the resolved library', async () => {
    listVelvetLibraries.mockResolvedValue([library('main'), library('archive')]);

    const first = renderHook(() => useLibrarySelection(), { wrapper });
    const second = renderHook(() => useLibrarySelection('archive'), { wrapper });

    await waitFor(() => expect(first.result.current.libraryId).toBe('main'));
    expect(second.result.current.libraryId).toBe('archive');
    expect(second.result.current.libraries.map(({ id }) => id)).toEqual(['main', 'archive']);
    expect(listVelvetLibraries).toHaveBeenCalledTimes(1);
  });

  it('stops naming a deleted library as the default once libraries refresh', async () => {
    listVelvetLibraries.mockResolvedValueOnce([library('deleted'), library('main')]);
    await expect(getDefaultLibraryId()).resolves.toBe('deleted');

    listVelvetLibraries.mockResolvedValueOnce([library('main')]);
    await refreshLibraries(queryClient);

    await expect(getDefaultLibraryId()).resolves.toBe('main');
  });

  it('refuses to name a default when there is no library', async () => {
    listVelvetLibraries.mockResolvedValue([]);
    await expect(getDefaultLibraryId()).rejects.toThrow('No Velvet library is available.');
  });
});
