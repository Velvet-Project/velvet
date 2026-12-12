import { queryOptions, type QueryClient } from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import {
  getCanonicalScene,
  listSceneRelationships,
  resolveCanonicalSceneAlias,
  type CanonicalSceneListItem,
} from './canonicalScenesSdk';

// The scene page and its route loader read a scene through these options, so a preload fills
// exactly the cache entries the page renders from.

const CANONICAL_SCENE_ID_PATTERN =
  /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/** True when a scene route id is already a canonical scene id rather than a Stash alias. */
export const isCanonicalSceneId = (id: string): boolean => CANONICAL_SCENE_ID_PATTERN.test(id);

export const sceneRelationshipKinds = ['performer', 'studio', 'tag', 'group'] as const;
export type SceneRelationshipKind = (typeof sceneRelationshipKinds)[number];

/** Resolves a legacy Stash scene id to its canonical id. */
export const sceneIdentityQueryOptions = (requestedId: string) =>
  queryOptions({
    queryKey: queryKeys.sceneIdentity(requestedId),
    queryFn: ({ signal }) =>
      isCanonicalSceneId(requestedId)
        ? Promise.resolve(requestedId)
        : resolveCanonicalSceneAlias('stash', requestedId, signal),
  });

export const canonicalSceneQueryOptions = (sceneId: string) =>
  queryOptions({
    queryKey: queryKeys.canonicalScene(sceneId),
    queryFn: ({ signal }) => getCanonicalScene(sceneId, signal),
  });

export const sceneRelationshipsQueryOptions = (sceneId: string, kind: SceneRelationshipKind) =>
  queryOptions({
    queryKey: queryKeys.canonicalSceneRelationships(sceneId, kind),
    queryFn: ({ signal }) => listSceneRelationships(sceneId, kind, signal),
  });

const isSceneListItem = (value: unknown, sceneId: string): value is CanonicalSceneListItem => {
  if (typeof value !== 'object' || value === null) return false;
  const item = value as Partial<CanonicalSceneListItem>;
  return (
    item.id === sceneId && typeof item.libraryId === 'string' && typeof item.artworkUrl === 'string'
  );
};

const findInPage = (data: unknown, sceneId: string): CanonicalSceneListItem | undefined => {
  if (!data || typeof data !== 'object') return;
  if ('items' in data && Array.isArray(data.items))
    return data.items.find((item): item is CanonicalSceneListItem =>
      isSceneListItem(item, sceneId)
    );
  if ('pages' in data && Array.isArray(data.pages)) {
    for (const page of data.pages) {
      const item = findInPage(page, sceneId);
      if (item) return item;
    }
  }
};

/**
 * The scene as a list the viewer already loaded shows it (a browse grid, a related-scenes
 * rail), so the scene page can show its artwork and read its resume position before the
 * full scene arrives.
 */
export const findCachedSceneListItem = (
  queryClient: QueryClient,
  sceneId: string
): CanonicalSceneListItem | undefined => {
  if (!sceneId) return undefined;
  const [root] = queryKeys.velvetRoot();
  for (const query of queryClient.getQueryCache().getAll()) {
    if (query.queryKey[0] !== root) continue;
    const item = findInPage(query.state.data, sceneId);
    if (item) return item;
  }
  return undefined;
};
