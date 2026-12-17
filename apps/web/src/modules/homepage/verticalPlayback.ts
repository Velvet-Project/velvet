import { createContext } from 'react';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';

export const VerticalPlayback = createContext<
  ((scene: CanonicalSceneListItem) => void) | undefined
>(undefined);
