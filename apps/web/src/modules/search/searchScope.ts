import { useMemo } from 'react';

import { useSettings } from '../../app/context/SettingsProvider';
import {
  EXCLUDED_ENTITY_LIMITS,
  type ExcludedEntities,
  type ExcludedEntityType,
} from '../../platform/settings/entityExclusions';
import type { CatalogDiscoveryRequest } from '../../platform/velvet/catalogDiscoverySdk';
import type { ContentFilter } from '../../types/filters';
import { contentCategoryParameter } from '../../utils/browseFilters';

/** The viewer's content category and blocked entities, sent with every search. */
export type SearchScope = Pick<
  CatalogDiscoveryRequest,
  'category' | 'excludeSceneId' | 'excludePerformerId' | 'excludeStudioId' | 'excludeTagId'
>;

const ids = (excluded: Partial<ExcludedEntities> | undefined, type: ExcludedEntityType): string[] =>
  (excluded?.[type] ?? []).slice(0, EXCLUDED_ENTITY_LIMITS[type]).map((item) => item.id);

/** The same category and exclusions the scene browse lists send. */
export const searchScope = (
  contentCategory: ContentFilter | undefined,
  excluded: Partial<ExcludedEntities> | undefined
): SearchScope => {
  const scope: SearchScope = {};
  const category = contentCategoryParameter(contentCategory);
  if (category) scope.category = category;
  const scenes = ids(excluded, 'scenes');
  const performers = ids(excluded, 'performers');
  const studios = ids(excluded, 'studios');
  const tags = ids(excluded, 'tags');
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
