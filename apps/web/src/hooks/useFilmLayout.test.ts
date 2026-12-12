import { renderHook } from '@testing-library/react';
import { afterEach, expect, it, vi } from 'vitest';

vi.mock('./useSharedMediaQuery', () => ({ useSharedMediaQuery: () => false }));

afterEach(() => {
  localStorage.removeItem('velvet.filmLayout');
  vi.resetModules();
});

it.each([
  [null, 'wide', true],
  ['wide', 'wide', true],
  ['poster', 'poster', false],
  ['auto', 'auto', false],
  ['unknown', 'wide', true],
] as const)('restores %s on compact screens', async (stored, choice, wide) => {
  if (stored) localStorage.setItem('velvet.filmLayout', stored);
  const { useFilmLayout } = await import('./useFilmLayout');
  const { result } = renderHook(() => useFilmLayout());
  expect(result.current).toEqual({ choice, wide });
});
