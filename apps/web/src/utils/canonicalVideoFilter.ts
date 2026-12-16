import type { VRFilter } from '../types/filters';

// Kept apart from contentCategory.ts: the scenes route loader (in the app shell) needs only
// this mapping, and importing it from contentCategory pulled that whole module into the shell.

/** Maps the viewer's VR filter setting to the Velvet Core `video` browse parameter. */
export const canonicalVideoFilter = (vrFilter: VRFilter): 'vr' | 'flat' | undefined => {
  switch (vrFilter) {
    case 'vr-only':
      return 'vr';
    case 'clips':
    case 'no-vr':
      return 'flat';
    case 'all':
      return undefined;
    default: {
      const unreachable: never = vrFilter;
      return unreachable;
    }
  }
};
