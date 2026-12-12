import { useFilmLayout } from '../hooks/useFilmLayout';
import { useSharedMediaQuery } from '../hooks/useSharedMediaQuery';

/** The columns the scene or film grid lays out at the current width. */
export const useSceneGridColumnCount = (posters = false): number => {
  const xl = useSharedMediaQuery('(min-width: 1280px)');
  const lg = useSharedMediaQuery('(min-width: 1024px)');
  const md = useSharedMediaQuery('(min-width: 768px)');
  const sm = useSharedMediaQuery('(min-width: 640px)');
  const widePhone = useSharedMediaQuery('(min-width: 480px)');
  const { wide } = useFilmLayout();
  if (posters && wide) return lg ? 4 : md ? 3 : 2;
  if (posters) return xl ? 7 : lg ? 6 : md ? 5 : sm ? 4 : widePhone ? 3 : 2;
  return xl ? 5 : lg ? 4 : md ? 3 : 2;
};

export interface GridMemory {
  rowHeight: number;
  margin: number;
}

// Cards have a fixed height at a given width, so every row does too. Remembering it per list and
// column count lets a return lay the rows out at their real height before any is measured, and
// the router's restored scroll position lands on the row that was left.
const gridMemory = new Map<string, GridMemory>();
const GRID_MEMORY_LIMIT = 24;

export const recalledGridLayout = (key: string): GridMemory | undefined => gridMemory.get(key);

export const rememberGridLayout = (key: string, memory: GridMemory) => {
  gridMemory.delete(key);
  gridMemory.set(key, memory);
  if (gridMemory.size > GRID_MEMORY_LIMIT) {
    const oldest = gridMemory.keys().next().value;
    if (oldest !== undefined) gridMemory.delete(oldest);
  }
};

/** Forgets the remembered row layouts (tests). */
export const resetGridLayoutMemory = () => gridMemory.clear();
