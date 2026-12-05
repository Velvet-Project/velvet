// @vitest-environment node
import { describe, expect, it, vi } from 'vitest';

import {
  importLocalSavedViews,
  loadCatalogSavedViews,
  localSavedViewsImported,
  SAVED_VIEW_CONTRACT_VERSION,
  SAVED_VIEW_IMPORT_MARKER,
  savedSearchFromLocalView,
  savedSearchIdForLocalView,
  type CatalogSavedView,
} from '../localSavedViews';
import type { SavedSearchInput } from '../../../platform/velvet/savedSearchesSdk';

const memoryStorage = (): Storage => {
  const values = new Map<string, string>();
  return {
    get length() {
      return values.size;
    },
    clear: () => values.clear(),
    getItem: (key) => values.get(key) ?? null,
    key: (index) => [...values.keys()][index] ?? null,
    removeItem: (key) => values.delete(key),
    setItem: (key, value) => values.set(key, value),
  };
};

const view: CatalogSavedView = {
  id: 'view-1',
  name: 'Scenes',
  libraryId: 'library-1',
  isDefault: true,
  query: { query: 'noir', kinds: ['scene'], sort: 'name', direction: 'asc' },
};

const storeViews = (storage: Storage, views: CatalogSavedView[]) =>
  storage.setItem(
    'velvet.catalog-saved-views',
    JSON.stringify({ version: SAVED_VIEW_CONTRACT_VERSION, views })
  );

const performersView: CatalogSavedView = {
  id: 'view-2',
  name: 'Performers',
  libraryId: 'library-1',
  isDefault: false,
  query: { query: 'alex', kinds: ['performer'] },
};

describe('local catalog saved views', () => {
  it('reads views this browser saved', () => {
    const storage = memoryStorage();
    storeViews(storage, [view]);
    expect(loadCatalogSavedViews(storage)).toEqual([view]);
  });

  it('rejects incompatible and malformed contracts safely', () => {
    const storage = memoryStorage();
    storage.setItem(
      'velvet.catalog-saved-views',
      JSON.stringify({
        version: SAVED_VIEW_CONTRACT_VERSION + 1,
        views: [view],
      })
    );
    expect(loadCatalogSavedViews(storage)).toEqual([]);
    storage.setItem(
      'velvet.catalog-saved-views',
      JSON.stringify({
        version: SAVED_VIEW_CONTRACT_VERSION,
        views: [{ ...view, query: { targetId: 'not-a-uuid', kinds: ['scene'] } }],
      })
    );
    expect(loadCatalogSavedViews(storage)).toEqual([]);
    storage.setItem('velvet.catalog-saved-views', '{not-json');
    expect(loadCatalogSavedViews(storage)).toEqual([]);
    storage.setItem(
      'velvet.catalog-saved-views',
      JSON.stringify({
        version: SAVED_VIEW_CONTRACT_VERSION,
        views: [{ ...view, query: { query: { unsafe: true }, queryMode: 'regex' } }],
      })
    );
    expect(loadCatalogSavedViews(storage)).toEqual([]);
  });
});

describe('local saved view import', () => {
  it('maps views onto the page they reopen', () => {
    expect(savedSearchFromLocalView(view)).toEqual({
      name: 'Scenes',
      page: 'scenes',
      query: 'noir',
      filters: { library: 'library-1' },
    });
    expect(savedSearchFromLocalView(performersView)).toMatchObject({
      page: 'performers',
      query: 'alex',
    });
  });

  it('copies every view once and then marks the import done', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view, performersView]);
    const save = vi.fn<(input: SavedSearchInput) => Promise<void>>(async () => undefined);

    await expect(importLocalSavedViews({ storage, existing: [], save })).resolves.toEqual({
      imported: 2,
      failed: 0,
    });
    expect(save.mock.calls.map(([input]) => input.name)).toEqual(['Scenes', 'Performers']);
    expect(localSavedViewsImported(storage)).toBe(true);
    // The local views stay; the marker alone stops a second import.
    expect(loadCatalogSavedViews(storage)).toHaveLength(2);

    await expect(importLocalSavedViews({ storage, existing: [], save })).resolves.toEqual({
      imported: 0,
      failed: 0,
    });
    expect(save).toHaveBeenCalledTimes(2);
  });

  it('skips views already saved by name and text, and duplicates among the local views', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view, { ...view, id: 'view-3', name: ' scenes ' }, performersView]);
    const save = vi.fn<(input: SavedSearchInput) => Promise<void>>(async () => undefined);

    await importLocalSavedViews({
      storage,
      existing: [{ name: 'Performers', query: 'alex', filters: { library: performersView.libraryId } }],
      save,
    });
    expect(save.mock.calls.map(([input]) => input.name)).toEqual(['Scenes']);
  });

  it('keeps the local views and retries only what failed on the next run', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view, performersView]);
    const saved: SavedSearchInput[] = [];
    const flaky = vi.fn(async (input: SavedSearchInput) => {
      if (input.page === 'performers') throw new Error('offline');
      saved.push(input);
    });

    await expect(importLocalSavedViews({ storage, existing: [], save: flaky })).resolves.toEqual({
      imported: 1,
      failed: 1,
    });
    expect(localSavedViewsImported(storage)).toBe(false);
    expect(loadCatalogSavedViews(storage)).toHaveLength(2);

    const save = vi.fn(async (input: SavedSearchInput) => {
      saved.push(input);
    });
    await expect(
      importLocalSavedViews({
        storage,
        existing: saved.map((input) => ({
          name: input.name,
          query: input.query ?? '',
          filters: input.filters,
        })),
        save,
      })
    ).resolves.toEqual({ imported: 1, failed: 0 });
    expect(save.mock.calls.map(([input]) => input.name)).toEqual(['Performers']);
    expect(saved.map((input) => input.name)).toEqual(['Scenes', 'Performers']);
    expect(localSavedViewsImported(storage)).toBe(true);
  });

  it('saves each view under the same ID every time', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view, { ...view, id: '6F1C2A34-0B9E-4C55-9D2A-1B3C4D5E6F70', name: 'Other' }]);
    const save = vi.fn<(input: SavedSearchInput, id: string) => Promise<void>>(async () => undefined);
    await importLocalSavedViews({ storage, existing: [], save });
    const ids = save.mock.calls.map(([, id]) => id);
    expect(ids[0]).toBe(savedSearchIdForLocalView(view));
    expect(ids[0]).toMatch(/^[0-9a-f]{8}-[0-9a-f]{4}-8[0-9a-f]{3}-a[0-9a-f]{3}-[0-9a-f]{12}$/);
    expect(ids[1]).toBe('6f1c2a34-0b9e-4c55-9d2a-1b3c4d5e6f70');
  });

  it('leaves the import to another tab that is running it', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view]);
    storage.setItem(`${SAVED_VIEW_IMPORT_MARKER}.lock`, String(Date.now()));
    const save = vi.fn(async () => undefined);
    await expect(importLocalSavedViews({ storage, existing: [], save })).resolves.toEqual({
      imported: 0,
      failed: 0,
    });
    expect(save).not.toHaveBeenCalled();
  });

  it('keeps views of the same name in different libraries apart', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view, { ...view, id: 'view-9', libraryId: 'library-2' }]);
    const save = vi.fn(async () => undefined);
    await expect(importLocalSavedViews({ storage, existing: [], save })).resolves.toEqual({
      imported: 2,
      failed: 0,
    });
  });

  it('stops after three failed visits and keeps the views here', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view]);
    const save = vi.fn(async () => {
      throw new Error('rejected');
    });
    for (let visit = 0; visit < 3; visit += 1) {
      await importLocalSavedViews({ storage, existing: [], save });
    }
    expect(localSavedViewsImported(storage)).toBe(true);
    expect(loadCatalogSavedViews(storage)).toHaveLength(1);
    await importLocalSavedViews({ storage, existing: [], save });
    expect(save).toHaveBeenCalledTimes(3);
  });

  it('survives storage that refuses the marker', async () => {
    const storage = memoryStorage();
    storeViews(storage, [view]);
    storage.setItem = () => {
      throw new DOMException('quota');
    };
    const save = vi.fn(async () => undefined);
    await expect(importLocalSavedViews({ storage, existing: [], save })).resolves.toEqual({
      imported: 1,
      failed: 0,
    });
    expect(storage.getItem(SAVED_VIEW_IMPORT_MARKER)).toBeNull();
  });
});
