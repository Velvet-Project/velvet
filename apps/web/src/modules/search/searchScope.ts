import { useMemo } from 'react';

import { useSettings } from '../../app/context/SettingsProvider';
import type { ExcludedEntities } from '../../platform/settings/entityExclusions';
import type { CatalogDiscoveryRequest } from '../../platform/velvet/catalogDiscoverySdk';
import type { ContentFilter } from '../../types/filters';
import { contentCategoryParameter } from '../../utils/contentCategory';

/** The viewer's content category and blocked entities, sent with every search. */
export type SearchScope = Pick<
  CatalogDiscoveryRequest,
  'category' | 'excludeSceneId' | 'excludePerformerId' | 'excludeStudioId' | 'excludeTagId'
>;

// Server bounds per list (the scene list takes the most).
const MAX_EXCLUDED_SCENES = 200;
const MAX_EXCLUDED_ENTITIES = 50;

const ids = (list: { id: string }[] | undefined, max: number): string[] =>
  (list ?? []).slice(0, max).map((item) => item.id);

/** The same category and exclusions the scene browse lists send. */
export const searchScope = (
  contentCategory: ContentFilter | undefined,
  excluded: Partial<ExcludedEntities> | undefined
): SearchScope => {
  const scope: SearchScope = {};
  const category = contentCategoryParameter(contentCategory);
  if (category) scope.category = category;
  const scenes = ids(excluded?.scenes, MAX_EXCLUDED_SCENES);
  const performers = ids(excluded?.performers, MAX_EXCLUDED_ENTITIES);
  const studios = ids(excluded?.studios, MAX_EXCLUDED_ENTITIES);
  const tags = ids(excluded?.tags, MAX_EXCLUDED_ENTITIES);
  if (scenes.length) scope.excludeSceneId = scenes;
  if (performers.length) scope.excludePerformerId = performers;
  if (studios.length) scope.excludeStudioId = studios;
  if (tags.length) scope.excludeTagId = tags;
  return scope;
};

/** The signed-in viewer's search scope, stable until a setting changes. */
export const useSearchScope = (): SearchScope => {
  const { contentCategory, excludedEntities } = useSettings();
  return useMemo(
    () => searchScope(contentCategory, excludedEntities),
    [contentCategory, excludedEntities]
  );
};
