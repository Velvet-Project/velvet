import { act, renderHook } from '@testing-library/react';
import { expect, it, vi } from 'vitest';
import { useAlbumFavorites } from './useAlbumFavorites';
const state = vi.hoisted(() => ({ key: 'a' }));
vi.mock('../../../platform/query/accountQueries', () => ({
  useAccountKey: () => ({ settled: true, subject: state.key }),
}));
vi.mock('../../../modules/user-data/accountState', () => ({
  accountSettingsCacheKey: () => state.key,
}));
it('scopes tab favorites to library, policy and account generation', () => {
  sessionStorage.clear();
  const hook = renderHook(({ library, enabled }) => useAlbumFavorites(library, enabled), {
    initialProps: { library: 'one', enabled: true },
  });
  act(() => hook.result.current.toggle('g'));
  expect(hook.result.current.has('g')).toBe(true);
  hook.rerender({ library: 'two', enabled: true });
  expect(hook.result.current.has('g')).toBe(false);
  hook.rerender({ library: 'one', enabled: false });
  expect(hook.result.current.available).toBe(false);
  state.key = 'b';
  hook.rerender({ library: 'one', enabled: true });
  expect(hook.result.current.has('g')).toBe(false);
});
