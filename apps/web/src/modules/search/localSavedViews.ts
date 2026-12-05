import type {
  CatalogDiscoveryRequest,
  DiscoveryKind,
} from '../../platform/velvet/catalogDiscoverySdk';
import type { SavedSearch, SavedSearchInput } from '../../platform/velvet/savedSearchesSdk';
import { MAXIMUM_SAVED_SEARCH_NAME } from '../browse/savedSearchState';

// Views this browser saved before saved searches lived on the server. They are read only to be
// imported once into the account's saved searches; the server is the source of truth after that.

const STORAGE_KEY = 'velvet.catalog-saved-views';
/** Set once every local view is on the server; never cleared, so the import runs once. */
export const SAVED_VIEW_IMPORT_MARKER = 'velvet.catalog-saved-views.imported';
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
    (query.query === undefined || (typeof query.query === 'string' && query.query.length <= 500)) &&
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

/**
 * The saved search a local view becomes. Saved searches reopen the Scenes or Performers page, so a
 * performers-only view opens Performers and every other view opens Scenes, with its text and
 * library.
 */
export const savedSearchFromLocalView = (view: CatalogSavedView): SavedSearchInput => ({
  name: view.name.trim().slice(0, MAXIMUM_SAVED_SEARCH_NAME),
  page:
    view.query.kinds?.length === 1 && view.query.kinds[0] === 'performer' ? 'performers' : 'scenes',
  query: view.query.query?.trim() ?? '',
  filters: { library: view.libraryId },
});

const importKey = (name: string, query: string | undefined, library: unknown) =>
  `${name.trim().toLowerCase()}\u0000${(query ?? '').trim()}\u0000${typeof library === 'string' ? library : ''}`;

// Another tab importing within this long is left to finish; after this many failed visits the
// import stops, and the views stay in this browser.
const IMPORT_LOCK_MS = 60_000;
const IMPORT_ATTEMPTS = 3;
const SAVED_VIEW_IMPORT_LOCK = `${SAVED_VIEW_IMPORT_MARKER}.lock`;
const SAVED_VIEW_IMPORT_ATTEMPTS = `${SAVED_VIEW_IMPORT_MARKER}.attempts`;

const UUID_PATTERN = /^[0-9a-f]{8}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{4}-[0-9a-f]{12}$/i;

/**
 * The saved-search ID a local view is stored under: its own ID when that is a UUID, otherwise one
 * derived from it. The same view always gets the same ID, so a second import overwrites.
 */
export const savedSearchIdForLocalView = (view: Pick<CatalogSavedView, 'id'>): string => {
  if (UUID_PATTERN.test(view.id)) return view.id.toLowerCase();
  let hex = '';
  for (const seed of [0x811c9dc5, 0x01000193, 0x9e3779b9, 0x85ebca6b]) {
    let hash = seed >>> 0;
    for (let index = 0; index < view.id.length; index += 1) {
      hash = Math.imul(hash ^ view.id.charCodeAt(index), 0x01000193) >>> 0;
    }
    hex += hash.toString(16).padStart(8, '0');
  }
  return `${hex.slice(0, 8)}-${hex.slice(8, 12)}-8${hex.slice(13, 16)}-a${hex.slice(17, 20)}-${hex.slice(20, 32)}`;
};

const readNumber = (storage: Storage, key: string): number => {
  try {
    return Number(storage.getItem(key) ?? 0) || 0;
  } catch {
    return 0;
  }
};

const write = (storage: Storage, key: string, value: string | null) => {
  try {
    if (value === null) storage.removeItem(key);
    else storage.setItem(key, value);
  } catch {
    // Without storage the import runs again on the next visit and overwrites what it saved.
  }
};

export const localSavedViewsImported = (storage: Storage): boolean => {
  try {
    return storage.getItem(SAVED_VIEW_IMPORT_MARKER) !== null;
  } catch {
    return false;
  }
};

export interface LocalSavedViewImport {
  imported: number;
  failed: number;
}

/**
 * Copies this browser's local views into the account's saved searches once. A view whose name, text
 * and library match an existing saved search (or one already copied) is skipped, and each view saves
 * under an ID of its own, so a retry or a second tab never makes duplicates. The marker is set when
 * every view is on the server, or after IMPORT_ATTEMPTS failed visits; the local views stay either way.
 */
export async function importLocalSavedViews({
  storage,
  existing,
  save,
}: {
  storage: Storage;
  existing: Pick<SavedSearch, 'name' | 'query' | 'filters'>[];
  save: (input: SavedSearchInput, id: string) => Promise<unknown>;
}): Promise<LocalSavedViewImport> {
  if (localSavedViewsImported(storage)) return { imported: 0, failed: 0 };
  // One tab at a time; a crashed tab's claim expires.
  if (Date.now() - readNumber(storage, SAVED_VIEW_IMPORT_LOCK) < IMPORT_LOCK_MS) return { imported: 0, failed: 0 };
  write(storage, SAVED_VIEW_IMPORT_LOCK, String(Date.now()));
  const seen = new Set(
    existing.map((search) => importKey(search.name, search.query, search.filters?.library))
  );
  let imported = 0;
  let failed = 0;
  for (const view of loadCatalogSavedViews(storage)) {
    const input = savedSearchFromLocalView(view);
    const key = importKey(input.name, input.query, input.filters?.library);
    if (!input.name || seen.has(key)) continue;
    try {
      await save(input, savedSearchIdForLocalView(view));
      seen.add(key);
      imported += 1;
    } catch {
      failed += 1;
    }
  }
  const attempts = readNumber(storage, SAVED_VIEW_IMPORT_ATTEMPTS) + 1;
  if (failed === 0 || attempts >= IMPORT_ATTEMPTS) {
    write(storage, SAVED_VIEW_IMPORT_MARKER, new Date().toISOString());
    write(storage, SAVED_VIEW_IMPORT_ATTEMPTS, null);
  } else {
    write(storage, SAVED_VIEW_IMPORT_ATTEMPTS, String(attempts));
  }
  write(storage, SAVED_VIEW_IMPORT_LOCK, null);
  return { imported, failed };
}
