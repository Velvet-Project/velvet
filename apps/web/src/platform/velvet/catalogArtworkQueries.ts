import { queryOptions, type QueryClient } from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import { getCatalogArtwork, type ArtworkTarget } from './generatedAssetsSdk';

// The artwork reads every viewer's scene page makes, apart from the admin generation queries so
// the scene page does not ship those.

export const ACTIVE_ASSET_STATUSES = new Set<string>(['pending', 'running']);
export const ACTIVE_POLL_INTERVAL_MS = 1000;

/** Polls while the target's artwork is still generating. */
export const catalogArtworkQuery = (target: ArtworkTarget | null) =>
  queryOptions({
    queryKey: target
      ? queryKeys.catalogArtwork(target)
      : [...queryKeys.catalogArtworkRoot(), 'idle'],
    queryFn: ({ signal }) => getCatalogArtwork(target!, signal),
    enabled: Boolean(target),
    refetchInterval: (query) =>
      ACTIVE_ASSET_STATUSES.has(query.state.data?.status ?? '') ||
      query.state.data?.candidates?.some((candidate) => ACTIVE_ASSET_STATUSES.has(candidate.status))
        ? ACTIVE_POLL_INTERVAL_MS
        : false,
  });

export const sceneCoverTarget = (libraryId: string, sceneId: string): ArtworkTarget => ({
  libraryId,
  targetKind: 'scene',
  targetId: sceneId,
  role: 'cover',
});

/**
 * A scene cover change shows on the scene page, every scene card (Scenes grid, home rail) and
 * the artwork editors, so all of them refetch.
 */
export const refreshSceneArtwork = (
  client: QueryClient,
  libraryId: string,
  sceneId: string
): Promise<unknown> =>
  Promise.all([
    client.invalidateQueries({
      queryKey: queryKeys.catalogArtwork(sceneCoverTarget(libraryId, sceneId)),
    }),
    client.invalidateQueries({ queryKey: queryKeys.canonicalSceneArtwork(sceneId) }),
    client.invalidateQueries({ queryKey: queryKeys.canonicalScene(sceneId) }),
    client.invalidateQueries({ queryKey: queryKeys.canonicalScenesRoot() }),
    client.invalidateQueries({ queryKey: queryKeys.homepageScenesRoot() }),
    client.invalidateQueries({ queryKey: queryKeys.historySceneSummariesRoot() }),
  ]);
