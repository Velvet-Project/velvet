import { useSyncExternalStore } from 'react';
import { useSharedMediaQuery } from './useSharedMediaQuery';

const key = 'velvet.filmLayout';
type Layout = 'auto' | 'wide' | 'poster';
const listeners = new Set<() => void>();
function read(): Layout {
  try {
    const value = localStorage.getItem(key);
    if (value === 'auto' || value === 'wide' || value === 'poster') return value;
  } catch {
    /* Storage may be disabled. */
  }
  return 'wide';
}
let layout = read();
function subscribe(listener: () => void) {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
}
export function setFilmLayout(value: string) {
  if (value !== 'auto' && value !== 'wide' && value !== 'poster') return;
  layout = value;
  try {
    localStorage.setItem(key, value);
  } catch {
    /* Keep the session choice. */
  }
  listeners.forEach((listener) => listener());
}
export function useFilmLayout() {
  const choice = useSyncExternalStore(subscribe, () => layout);
  const desktop = useSharedMediaQuery('(min-width: 768px)');
  return { choice, wide: choice === 'auto' ? desktop : choice === 'wide' };
}
