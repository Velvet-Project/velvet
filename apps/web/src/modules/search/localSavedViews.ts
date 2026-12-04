import type {
  CatalogDiscoveryRequest,
  DiscoveryKind,
} from '../../platform/velvet/catalogDiscoverySdk';

const STORAGE_KEY = 'velvet.catalog-saved-views';
export const SAVED_VIEW_CONTRACT_VERSION = 1;

export interface CatalogSavedView {
  id: string;
  name: string;
  libraryId: string;
  isDefault: boolean;
  query: CatalogDiscoveryRequest;
}

interface StoredSavedViews {
  version: number;
  views: CatalogSavedView[];
}

const validKinds = new Set<DiscoveryKind>([
  'scene',
  'image',
  'gallery',
  'performer',
  'studio',
  'tag',
  'group',
  'marker',
  'file',
  'folder',
]);
const queryModes = new Set(['contains', 'prefix', 'equals']);
const descriptionStates = new Set(['any', 'present', 'missing']);
const sorts = new Set(['name', 'created_at', 'updated_at']);
const directions = new Set(['asc', 'desc']);

const isSavedView = (value: unknown): value is CatalogSavedView => {
  if (!value || typeof value !== 'object') return false;
  const view = value as Partial<CatalogSavedView>;
  const query = view.query as CatalogDiscoveryRequest | undefined;
  return Boolean(
    typeof view.id === 'string' &&
      view.id &&
      typeof view.name === 'string' &&
      view.name.trim() &&
      typeof view.libraryId === 'string' &&
      view.libraryId &&
      typeof view.isDefault === 'boolean' &&
      query &&
      typeof query === 'object' &&
      (query.query === undefined ||
        (typeof query.query === 'string' && query.query.length <= 500)) &&
      (query.targetId === undefined ||
        (typeof query.targetId === 'string' &&
          /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[89ab][0-9a-f]{3}-[0-9a-f]{12}$/i.test(
            query.targetId
          ))) &&
      (query.queryMode === undefined || queryModes.has(query.queryMode)) &&
      (query.description === undefined || descriptionStates.has(query.description)) &&
      (query.sort === undefined || sorts.has(query.sort)) &&
      (query.direction === undefined || directions.has(query.direction)) &&
      (query.parentId === undefined || typeof query.parentId === 'string') &&
      (query.includeDescendants === undefined || typeof query.includeDescendants === 'boolean') &&
      (query.cursor === undefined || query.cursor === null || typeof query.cursor === 'string') &&
      (!query.kinds ||
        (Array.isArray(query.kinds) &&
          query.kinds.length <= validKinds.size &&
          query.kinds.every((kind) => validKinds.has(kind))))
  );
};

export const loadCatalogSavedViews = (
  storage: Storage = window.localStorage
): CatalogSavedView[] => {
  try {
    const raw = storage.getItem(STORAGE_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw) as Partial<StoredSavedViews>;
    if (parsed.version !== SAVED_VIEW_CONTRACT_VERSION || !Array.isArray(parsed.views)) return [];
    return parsed.views.filter(isSavedView);
  } catch {
    return [];
  }
};

export const saveCatalogSavedViews = (
  views: CatalogSavedView[],
  storage: Storage = window.localStorage
): boolean => {
  const normalized = views.filter(isSavedView).map((view) => ({
    ...view,
    name: view.name.trim().slice(0, 120),
  }));
  try {
    storage.setItem(
      STORAGE_KEY,
      JSON.stringify({ version: SAVED_VIEW_CONTRACT_VERSION, views: normalized })
    );
    return true;
  } catch {
    return false;
  }
};

export const upsertCatalogSavedView = (
  existing: CatalogSavedView[],
  next: CatalogSavedView
): CatalogSavedView[] => {
  const without = existing
    .filter((view) => view.id !== next.id)
    .map((view) =>
      next.isDefault && view.libraryId === next.libraryId ? { ...view, isDefault: false } : view
    );
  return [...without, next];
};
