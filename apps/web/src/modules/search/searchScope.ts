import { useMemo } from 'react';

import { useSettings } from '../../app/context/SettingsProvider';
import {
  sentExclusions,
  type ExcludedEntities,
  type SentExclusions,
} from '../../platform/settings/entityExclusions';
import type { CatalogDiscoveryRequest } from '../../platform/velvet/catalogDiscoverySdk';
import type { ContentFilter } from '../../types/filters';
import { contentCategoryParameter } from '../../utils/browseFilters';

/** The viewer's content category and blocked entities, sent with every search. */
export type SearchScope = Pick<CatalogDiscoveryRequest, 'category'> & SentExclusions;

/** The same category and exclusions the scene browse lists send. */
export const searchScope = (
  contentCategory: ContentFilter | undefined,
  excluded: Partial<ExcludedEntities> | undefined
): SearchScope => {
  const category = contentCategoryParameter(contentCategory);
  return { ...(category ? { category } : {}), ...sentExclusions(excluded) };
};

/** The signed-in viewer's search scope, stable until a setting changes. */
export const useSearchScope = (): SearchScope => {
  const { contentCategory, excludedEntities } = useSettings();
  return useMemo(
    () => searchScope(contentCategory, excludedEntities),
    [contentCategory, excludedEntities]
  );
};
