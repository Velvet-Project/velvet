import { useQuery } from '@tanstack/react-query';
import {
  ACTIVE_ASSET_STATUSES,
  ACTIVE_POLL_INTERVAL_MS,
  catalogArtworkQuery,
  sceneCoverTarget,
} from '../platform/velvet/catalogArtworkQueries';
import type { CatalogSceneView } from '../platform/velvet/catalogViewModels';

export const CANONICAL_ARTWORK_MAX_POLLS = 120;

type SceneCover = Pick<CatalogSceneView, 'id' | 'libraryId' | 'artworkState'> & {
  artworkUrl?: string;
};

// The message already has the scene. Only a generating cover needs another read.
export function useCanonicalSceneArtwork(scene: SceneCover): string {
  const target =
    scene.libraryId && ACTIVE_ASSET_STATUSES.has(scene.artworkState ?? '')
      ? sceneCoverTarget(scene.libraryId, scene.id)
      : null;
  const { data } = useQuery({
    ...catalogArtworkQuery(target),
    retry: false,
    refetchInterval: ({ state }) =>
      !state.error &&
      state.dataUpdateCount < CANONICAL_ARTWORK_MAX_POLLS &&
      ACTIVE_ASSET_STATUSES.has(state.data?.status ?? '')
        ? ACTIVE_POLL_INTERVAL_MS
        : false,
  });
  if (!target) return scene.artworkState === 'ready' ? (scene.artworkUrl ?? '') : '';
  return data?.status === 'ready' ? data.url : '';
}
