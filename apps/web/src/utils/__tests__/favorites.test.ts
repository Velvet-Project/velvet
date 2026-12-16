import { describe, it, expect, vi, beforeEach } from 'vitest';

// ─── Module mocks (must precede imports) ──────────────────────────────────────

vi.mock('../userPreferences', () => ({
  getUserPreferences: vi.fn(() => ({
    recommendationMode: 'local',
    dataRetention: 'session',
    analyticsOptIn: false,
    createdAt: 0,
    updatedAt: 0,
  })),
}));

const isSessionAuthenticated = vi.fn(async () => false);
const coreHasUserData = vi.fn(async (): Promise<boolean | null> => true);

vi.mock('../../platform/query/sessionAuthQueryOptions', () => ({
  isSessionAuthenticated: (...args: unknown[]) => isSessionAuthenticated(...args),
  getAuthenticatedSessionUser: async () =>
    (await isSessionAuthenticated()) ? { id: 'alice', sub: 'alice-sub' } : null,
}));

vi.mock('../../platform/velvet/userDataCapability', () => ({
  readUserDataCapability: () => coreHasUserData(),
}));

vi.mock(
  '../../platform/velvet/accountCollectionsSdk',
  () => import('../../test/accountCollectionsFake')
);

const listAccountFavorites = vi.fn(async () => ({ items: [], nextCursor: null }));
const putSceneFavorite = vi.fn(async () => undefined);
const deleteSceneFavorite = vi.fn(async () => undefined);

vi.mock('../../platform/velvet/accountStateSdk', () => ({
  listAccountFavorites: (...args: unknown[]) => listAccountFavorites(...args),
  putSceneFavorite: (...args: unknown[]) => putSceneFavorite(...args),
  deleteSceneFavorite: (...args: unknown[]) => deleteSceneFavorite(...args),
}));

vi.mock('../../platform/velvet/catalogViewModels', () => ({
  getDefaultVelvetLibraryId: vi.fn(async () => 'library-default'),
}));

import {
  getAllFavorites,
  getFavorites,
  getFavoritesSync,
  addToFavorites,
  addToFavoritesGeneric,
  addPerformerToFavorites,
  addStudioToFavorites,
  addTagToFavorites,
  removeFromFavorites,
  removePerformerFromFavorites,
  removeStudioFromFavorites,
  removeTagFromFavorites,
  isFavorited,
  isPerformerFavorited,
  isStudioFavorited,
  isTagFavorited,
  getFavoritePerformers,
  getFavoriteStudios,
  clearFavoritesCache,
  clearFavorites,
  moveBrowserFavoritesToCore,
} from '../favorites';

import { getUserPreferences } from '../userPreferences';
import * as core from '../../test/accountCollectionsFake';
import {
  accountStorageKey,
  resolveAccountDigest,
  resolveCurrentAccountBucket,
} from '../../modules/user-data/accountBuckets';
import { observeOfflineAccount, retireOfflineAccount } from '../../modules/user-data/accountSync';
import { accountSubject } from '../../platform/query/accountSubject';
import { resetUserDataHome } from '../../modules/user-data/userDataHome';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import { getDefaultVelvetLibraryId } from '../../platform/velvet/catalogViewModels';

// ─── Storage mock ────────────────────────────────────────────────────────────

const createStorageMock = () => {
  const store: Record<string, string> = {};
  return {
    getItem: vi.fn((key: string) => store[key] ?? null),
    setItem: vi.fn((key: string, value: string) => {
      store[key] = value;
    }),
    removeItem: vi.fn((key: string) => {
      delete store[key];
    }),
    clear: vi.fn(() => {
      Object.keys(store).forEach((k) => delete store[k]);
    }),
    get length() {
      return Object.keys(store).length;
    },
    key: vi.fn((i: number) => Object.keys(store)[i] ?? null),
  };
};

// ─── Helpers ─────────────────────────────────────────────────────────────────

const makeScene = (id: string, libraryId = 'library-1') => ({
  id,
  libraryId,
  title: `Scene ${id}`,
  studio: { id: 's1', name: 'Studio One' },
  performers: [{ id: 'p1', name: 'Alice' }],
  tags: [{ id: 't1', name: 'tag' }],
});

const coreFavoriteItem = (sceneId: string, libraryId = 'library-1') => ({
  createdAt: '2026-09-11T12:00:00.000Z',
  scene: {
    id: sceneId,
    libraryId,
    title: `Scene ${sceneId}`,
    description: '',
    performers: [{ id: 'p1', name: 'Alice' }],
    studios: [{ id: 's1', name: 'Studio One' }],
    tags: [{ id: 't1', name: 'tag' }],
    durationMs: 90_000,
    width: 1920,
    height: 1080,
    isVr: false,
    interactive: false,
    createdAt: '2026-09-01T00:00:00.000Z',
    updatedAt: '2026-09-11T12:00:00.000Z',
    artworkState: 'ready' as const,
    artworkUrl: '',
  },
});

const makePerformer = (id: string) => ({ id, name: `Performer ${id}`, scene_count: 5 });
const makeStudio = (id: string) => ({ id, name: `Studio ${id}`, scene_count: 10 });
const makeTag = (id: string) => ({ id, name: `Tag ${id}`, scene_count: 3 });

const fullFavorites = () => ({
  scenes: [{ id: 'scene1', title: 'Scene 1', addedAt: 1 }],
  performers: [{ id: 'perf1', name: 'Alice', addedAt: 2 }],
  studios: [{ id: 'studio1', name: 'Studio A', addedAt: 3 }],
  tags: [{ id: 'tag1', name: 'Tag X', addedAt: 4 }],
});

let localStorageMock: ReturnType<typeof createStorageMock>;
let sessionStorageMock: ReturnType<typeof createStorageMock>;
const dispatchEventSpy = vi.fn();

beforeEach(async () => {
  vi.clearAllMocks();

  localStorageMock = createStorageMock();
  sessionStorageMock = createStorageMock();
  vi.stubGlobal('localStorage', localStorageMock);
  vi.stubGlobal('sessionStorage', sessionStorageMock);
  vi.stubGlobal('window', { dispatchEvent: dispatchEventSpy });

  // Reset to safe defaults: non-OIDC, local mode, no cloud data
  vi.mocked(getUserPreferences).mockReturnValue({
    recommendationMode: 'local',
    dataRetention: 'session',
    analyticsOptIn: false,
    createdAt: 0,
    updatedAt: 0,
  });
  core.coreCollections.reset();
  resetUserDataHome();
  coreHasUserData.mockResolvedValue(true);
  isSessionAuthenticated.mockResolvedValue(false);
  listAccountFavorites.mockResolvedValue({ items: [], nextCursor: null });
  putSceneFavorite.mockResolvedValue(undefined);
  deleteSceneFavorite.mockResolvedValue(undefined);

  // Each test starts signed out, so synchronous readers use the signed-out bucket.
  retireOfflineAccount();
  observeOfflineAccount(null);
  await resolveAccountDigest();
  dispatchEventSpy.mockClear();
});

const signIn = async () => {
  isSessionAuthenticated.mockResolvedValue(true);
  observeOfflineAccount(accountSubject({ id: 'alice', sub: 'alice-sub' }));
  await resolveAccountDigest();
  dispatchEventSpy.mockClear();
};
// The account signed in now, as a clear of it captures it.
const currentBucket = () => resolveCurrentAccountBucket();

const EMPTY = { scenes: [], performers: [], studios: [], tags: [] };
const storeLocal = (value: unknown) =>
  localStorageMock.getItem.mockReturnValue(
    typeof value === 'string' ? value : JSON.stringify(value)
  );
const cacheInSession = (value: unknown) =>
  sessionStorageMock.getItem.mockReturnValue(JSON.stringify({ ...EMPTY, ...(value as object) }));
const setMode = (recommendationMode: string) =>
  vi.mocked(getUserPreferences).mockReturnValue({ recommendationMode } as any);
const lastWrite = () => JSON.parse(localStorageMock.setItem.mock.calls[0][1]);
const expectFavoritesUpdated = () =>
  expect((dispatchEventSpy.mock.calls[0][0] as Event).type).toBe('favoritesUpdated');

// ─── Signed-out readers ───────────────────────────────────────────────────────

describe('getAllFavorites', () => {
  it('hides unavailable scene favorites without logging an outage', async () => {
    const { VelvetSdkError } = await import('../../platform/velvet/sdkTransport');
    await signIn();
    listAccountFavorites.mockRejectedValueOnce(
      new VelvetSdkError('Unavailable', 'user_data_unavailable', { status: 503, method: 'GET' })
    );
    const error = vi.spyOn(console, 'error');
    expect((await getAllFavorites()).scenes).toEqual([]);
    expect(error).not.toHaveBeenCalledWith('Error loading Core favorites:', expect.anything());
  });

  it.each(['off', 'local'])(
    'reads saved collections from localStorage (recommendations %s)',
    async (mode) => {
      setMode(mode);
      storeLocal(fullFavorites());
      expect(await getAllFavorites()).toEqual(fullFavorites());
    }
  );

  it.each([
    ['empty', null],
    ['corrupt', 'CORRUPT{{JSON'],
  ])('returns an empty structure when localStorage is %s', async (_label, stored) => {
    if (stored) storeLocal(stored);
    expect(await getAllFavorites()).toEqual(EMPTY);
  });

  it('handles legacy localStorage format (plain scenes array)', async () => {
    storeLocal([{ id: 's1', title: 'Scene One', addedAt: 1 }]);
    const result = await getAllFavorites();
    expect(result.scenes).toHaveLength(1);
    expect({ ...result, scenes: [] }).toEqual(EMPTY);
  });

  it('loads a signed-in account’s scene favorites from rails and the rest from Core collections', async () => {
    await signIn();
    listAccountFavorites.mockResolvedValue({
      items: [coreFavoriteItem('scene-core')],
      nextCursor: null,
    });
    await core.putEntityFavorite('performers', 'perf1', { name: 'Alice', imageUrl: '/alice.jpg' });
    await core.putEntityFavorite('tags', 'tag1', { name: 'Outdoor' });

    isSessionAuthenticated.mockClear();
    const result = await getAllFavorites();
    expect(isSessionAuthenticated).toHaveBeenCalledTimes(2);

    expect(result.scenes.map((scene) => scene.id)).toEqual(['scene-core']);
    expect(result.performers).toEqual([
      expect.objectContaining({ id: 'perf1', name: 'Alice', image_path: '/alice.jpg' }),
    ]);
    expect(result.tags.map((tag) => tag.id)).toEqual(['tag1']);
    expect(result.studios).toEqual([]);
  });

  it('discards all favorites when the cookie changes during the shared read', async () => {
    await signIn();
    listAccountFavorites.mockImplementationOnce(async () => {
      isSessionAuthenticated.mockResolvedValue(false);
      return { items: [coreFavoriteItem('scene-core')], nextCursor: null };
    });
    expect(await getAllFavorites()).toEqual(EMPTY);
  });

  it('caches a signed-in account’s favorites per account in sessionStorage', async () => {
    await signIn();
    listAccountFavorites.mockResolvedValue({
      items: [coreFavoriteItem('scene-core')],
      nextCursor: null,
    });

    await getAllFavorites();

    expect(sessionStorageMock.setItem).toHaveBeenCalledWith(
      accountStorageKey('favoritesCache'),
      expect.stringContaining('scene-core')
    );
    expect(accountStorageKey('favoritesCache')).not.toBe('favoritesCache');
  });

  it('keeps Core scene favorites when the collections read fails', async () => {
    await signIn();
    listAccountFavorites.mockResolvedValue({
      items: [coreFavoriteItem('scene-core')],
      nextCursor: null,
    });
    core.listEntityFavorites.mockRejectedValueOnce(
      new Error('Velvet Server could not be reached.')
    );

    const result = await getAllFavorites();

    expect(result.scenes.map((scene) => scene.id)).toEqual(['scene-core']);
    expect(result.performers).toEqual([]);
  });

  it('reads the account’s browser bucket when Core holds no user data for it', async () => {
    await signIn();
    coreHasUserData.mockResolvedValue(false);
    listAccountFavorites.mockRejectedValue(
      new VelvetSdkError('Unavailable', 'user_data_unavailable', { status: 503, method: 'GET' })
    );
    localStorage.setItem('favorites', JSON.stringify(fullFavorites()));
    localStorage.setItem(
      accountStorageKey('favorites'),
      JSON.stringify({
        scenes: [{ id: 'alice-scene', title: 'A', addedAt: 1 }],
        performers: [{ id: 'alice-performer', name: 'P', addedAt: 1 }],
        studios: [],
        tags: [],
      })
    );

    const result = await getAllFavorites();

    expect(result.scenes.map((scene) => scene.id)).toEqual(['alice-scene']);
    expect(result.performers.map((performer) => performer.id)).toEqual(['alice-performer']);
    expect(core.listEntityFavorites).not.toHaveBeenCalled();
  });
});

describe('scene list readers', () => {
  it('getFavorites returns the stored scenes, or none', async () => {
    expect(await getFavorites()).toEqual([]);
    storeLocal(fullFavorites());
    expect(await getFavorites()).toEqual(fullFavorites().scenes);
  });

  it.each(['off', 'local'])('getFavoritesSync reads stored scenes (recommendations %s)', (mode) => {
    setMode(mode);
    storeLocal(fullFavorites());
    expect(getFavoritesSync()).toEqual(fullFavorites().scenes);
  });

  it.each([
    ['empty', null],
    ['corrupt', 'BAD_JSON{{'],
  ])('getFavoritesSync returns [] when localStorage is %s', (_label, stored) => {
    if (stored) storeLocal(stored);
    expect(getFavoritesSync()).toEqual([]);
  });

  it('getFavoritesSync handles the legacy array format', () => {
    storeLocal([{ id: 's1', title: 'T', addedAt: 1 }]);
    expect(getFavoritesSync().map((scene) => scene.id)).toEqual(['s1']);
  });

  it('getFavoritesSync uses the sessionStorage cache when mode is "account"', () => {
    setMode('account');
    cacheInSession({ scenes: [{ id: 'cs', title: 'Cached', addedAt: 0 }] });
    expect(getFavoritesSync().map((scene) => scene.id)).toEqual(['cs']);
    expect(localStorageMock.getItem).not.toHaveBeenCalled();
  });
});

describe('favorite checks', () => {
  it.each([
    ['scene', isFavorited, 'scene1'],
    ['performer', isPerformerFavorited, 'perf1'],
    ['studio', isStudioFavorited, 'studio1'],
    ['tag', isTagFavorited, 'tag1'],
  ] as const)('reports a stored %s only', (_kind, check, storedId) => {
    expect(check(storedId)).toBe(false);
    storeLocal(fullFavorites());
    for (const mode of ['local', 'off']) {
      setMode(mode);
      expect(check(storedId)).toBe(true);
      expect(check('missing-999')).toBe(false);
    }
  });

  it('checks the sessionStorage cache when mode is "account"', () => {
    setMode('account');
    cacheInSession({ performers: [{ id: 'perf-cached', name: 'Cached', addedAt: 0 }] });
    expect(isPerformerFavorited('perf-cached')).toBe(true);
    expect(isPerformerFavorited('perf-missing')).toBe(false);
  });
});

describe('entity list readers', () => {
  it.each([
    ['getFavoritePerformers', getFavoritePerformers, 'performers'],
    ['getFavoriteStudios', getFavoriteStudios, 'studios'],
  ] as const)('%s reads stored items in every recommendation mode', (_name, read, key) => {
    expect(read()).toEqual([]);
    storeLocal(fullFavorites());
    for (const mode of ['local', 'off']) {
      setMode(mode);
      expect(read()).toEqual(fullFavorites()[key]);
    }
  });

  it('getFavoritePerformers reads the sessionStorage cache when mode is "account"', () => {
    setMode('account');
    cacheInSession({ performers: [{ id: 'cp', name: 'Cached Performer', addedAt: 0 }] });
    expect(getFavoritePerformers().map((performer) => performer.id)).toEqual(['cp']);
  });
});

// ─── Signed-out writers ───────────────────────────────────────────────────────

describe('addToFavorites', () => {
  it('reports a failed bookmark without rereading the collection', async () => {
    setMode('account');
    await signIn();
    listAccountFavorites.mockClear();
    putSceneFavorite.mockRejectedValueOnce(new Error('write refused'));
    await expect(addToFavoritesGeneric(makeScene('s1'), 'scenes', EMPTY)).rejects.toThrow(
      'write refused'
    );
    expect(listAccountFavorites).not.toHaveBeenCalled();
  });
  it('saves an explicit scene favorite when recommendations are off', async () => {
    setMode('off');
    await signIn();
    await addToFavorites(makeScene('s1'));
    expect(putSceneFavorite).toHaveBeenCalledWith('library-1', 's1', expect.anything());
  });

  it('stores the scene with an addedAt timestamp and announces the change', async () => {
    const before = Date.now();
    await addToFavorites(makeScene('s1'));

    expect(localStorageMock.setItem).toHaveBeenCalledWith(
      'favorites',
      expect.stringContaining('"id":"s1"')
    );
    expect(lastWrite().scenes[0].addedAt).toBeGreaterThanOrEqual(before);
    expect(dispatchEventSpy).toHaveBeenCalledWith(expect.any(Event));
    expectFavoritesUpdated();
  });

  it('does not add duplicate scenes', async () => {
    storeLocal({ ...EMPTY, scenes: [{ id: 's1', title: 'Scene 1', addedAt: 1 }] });
    await addToFavorites(makeScene('s1'));
    expect(localStorageMock.setItem).not.toHaveBeenCalled();
  });

  it('defaults title to "Untitled Scene" when missing', async () => {
    await addToFavorites({ id: 'sx' });
    expect(lastWrite().scenes[0].title).toBe('Untitled Scene');
  });
});

describe('entity writers', () => {
  it.each([
    ['performers', addPerformerToFavorites, makePerformer('p1'), 'Unknown Performer'],
    ['studios', addStudioToFavorites, makeStudio('p1'), 'Unknown Studio'],
    ['tags', addTagToFavorites, makeTag('p1'), 'Unknown Tag'],
  ] as const)(
    'stores %s, announces the change, and names unnamed ones',
    async (key, add, item, fallback) => {
      await add(item);
      expect(lastWrite()[key].map((entry: { id: string }) => entry.id)).toEqual(['p1']);
      expectFavoritesUpdated();

      localStorageMock.setItem.mockClear();
      await add({ id: 'px' });
      expect(lastWrite()[key].find((entry: { id: string }) => entry.id === 'px').name).toBe(
        fallback
      );
    }
  );

  it('does not add duplicate performers', async () => {
    storeLocal({ ...EMPTY, performers: [{ id: 'p1', name: 'Alice', addedAt: 1 }] });
    await addPerformerToFavorites(makePerformer('p1'));
    expect(localStorageMock.setItem).not.toHaveBeenCalled();
  });

  it.each([
    ['scenes', removeFromFavorites, 'scene1'],
    ['performers', removePerformerFromFavorites, 'perf1'],
    ['studios', removeStudioFromFavorites, 'studio1'],
    ['tags', removeTagFromFavorites, 'tag1'],
  ] as const)('removes %s only and announces the change', async (key, remove, id) => {
    storeLocal(fullFavorites());
    await remove(id);
    expect(lastWrite()).toEqual({ ...fullFavorites(), [key]: [] });
    expectFavoritesUpdated();
  });

  it('removes an explicit scene favorite when recommendations are off', async () => {
    setMode('off');
    await signIn();
    listAccountFavorites.mockResolvedValueOnce({
      items: [coreFavoriteItem('scene1')],
      nextCursor: null,
    });
    await removeFromFavorites('scene1');
    expect(deleteSceneFavorite).toHaveBeenCalledWith('library-1', 'scene1', expect.anything());
  });

  it('does not throw when removing a scene ID that does not exist', async () => {
    storeLocal(fullFavorites());
    await expect(removeFromFavorites('nonexistent')).resolves.not.toThrow();
  });
});

describe('clearing favorites', () => {
  it('clearFavoritesCache drops the session cache and announces the change', () => {
    clearFavoritesCache();
    expect(sessionStorageMock.removeItem).toHaveBeenCalledWith('favoritesCache');
    expectFavoritesUpdated();
  });

  it('clearFavorites drops local favorites and the cache without touching Core when signed out', async () => {
    await clearFavorites(await currentBucket());
    expect(localStorageMock.removeItem).toHaveBeenCalledWith('favorites');
    expect(sessionStorageMock.removeItem).toHaveBeenCalledWith('favoritesCache');
    expectFavoritesUpdated();
    expect(core.clearEntityFavorites).not.toHaveBeenCalled();
    expect(core.eraseUserData).not.toHaveBeenCalled();
  });

  // One request clears every favorite category in Core, with no listing and no
  // removal per favorite.
  const FAVORITE_CATEGORIES = [
    'scene_favorites',
    'entity_favorites.performers',
    'entity_favorites.studios',
    'entity_favorites.tags',
  ];

  it('clears a signed-in account’s performer, studio, and tag favorites in Core', async () => {
    await signIn();
    await core.putEntityFavorite('studios', 'studio-1', { name: 'Studio' });

    await clearFavorites(await currentBucket());

    expect(core.eraseUserData).toHaveBeenCalledTimes(1);
    expect(core.eraseUserData).toHaveBeenCalledWith(expect.anything(), FAVORITE_CATEGORIES);
    expect(core.clearEntityFavorites).not.toHaveBeenCalled();
    expect(core.coreCollections.state.favorites.studios).toEqual([]);
  });

  it('clears Core scene favorites for signed-in users in that one request', async () => {
    await signIn();
    listAccountFavorites.mockResolvedValue({
      items: [coreFavoriteItem('scene-a', 'library-1'), coreFavoriteItem('scene-b', 'library-2')],
      nextCursor: null,
    });

    await clearFavorites(await currentBucket());

    expect(core.eraseUserData).toHaveBeenCalledWith(expect.anything(), FAVORITE_CATEGORIES);
    expect(listAccountFavorites).not.toHaveBeenCalled();
    expect(deleteSceneFavorite).not.toHaveBeenCalled();
  });
});

// ─── OIDC path: write to cloud, not localStorage ──────────────────────────────

describe('OIDC integration', () => {
  it('adds a signed-in scene favorite with libraryId via putSceneFavorite', async () => {
    await signIn();

    await addToFavorites(makeScene('oidc-scene', 'library-9'));

    expect(putSceneFavorite).toHaveBeenCalledWith('library-9', 'oidc-scene', expect.anything());
    expect(core.putEntityFavorite).not.toHaveBeenCalled();
    expect(getDefaultVelvetLibraryId).not.toHaveBeenCalled();
  });

  it('skips signed-in scene favorite writes when libraryId is unknown', async () => {
    await signIn();

    await addToFavorites({ id: 'oidc-scene-unknown', title: 'Scene without library' });

    expect(putSceneFavorite).not.toHaveBeenCalled();
    expect(getDefaultVelvetLibraryId).not.toHaveBeenCalled();
  });

  it('resolves signed-in scene favorite libraryId from a known Core scene', async () => {
    await signIn();
    listAccountFavorites.mockResolvedValueOnce({
      items: [coreFavoriteItem('oidc-scene', 'library-9')],
      nextCursor: null,
    });
    await getAllFavorites();
    listAccountFavorites.mockResolvedValue({ items: [], nextCursor: null });

    await addToFavorites({ id: 'oidc-scene', title: 'Scene without library' });

    expect(putSceneFavorite).toHaveBeenCalledWith('library-9', 'oidc-scene', expect.anything());
    expect(getDefaultVelvetLibraryId).not.toHaveBeenCalled();
  });

  it('removes a signed-in scene favorite with libraryId via deleteSceneFavorite', async () => {
    await signIn();
    listAccountFavorites.mockResolvedValue({
      items: [coreFavoriteItem('oidc-scene', 'library-9')],
      nextCursor: null,
    });

    await removeFromFavorites('oidc-scene');

    expect(deleteSceneFavorite).toHaveBeenCalledWith('library-9', 'oidc-scene', expect.anything());
    expect(core.putEntityFavorite).not.toHaveBeenCalled();
    expect(getDefaultVelvetLibraryId).not.toHaveBeenCalled();
  });

  it('skips signed-in scene unfavorite when libraryId is unknown', async () => {
    await signIn();
    listAccountFavorites.mockResolvedValue({ items: [], nextCursor: null });

    await removeFromFavorites('oidc-scene-unfavorite-unknown');

    expect(deleteSceneFavorite).not.toHaveBeenCalled();
    expect(getDefaultVelvetLibraryId).not.toHaveBeenCalled();
  });

  it('does not write to localStorage when OIDC authenticated', async () => {
    await signIn();

    await addToFavorites(makeScene('oidc-scene'));

    expect(localStorageMock.setItem).not.toHaveBeenCalled();
  });

  it('caches Core scene data in sessionStorage when OIDC add succeeds', async () => {
    await signIn();

    await addToFavorites(makeScene('oidc-scene'));

    expect(sessionStorageMock.setItem).toHaveBeenCalledWith(
      accountStorageKey('favoritesCache'),
      expect.stringContaining('oidc-scene')
    );
  });
});

describe('signed-in performer, studio, and tag favorites', () => {
  it('adds and removes them through Core collections, never this browser', async () => {
    await signIn();

    await addPerformerToFavorites({ id: 'perf-1', name: 'Ada', image_path: '/ada.jpg' });
    await addTagToFavorites(makeTag('tag-1'));

    expect(core.coreCollections.state.favorites.performers).toEqual([
      expect.objectContaining({ id: 'perf-1', name: 'Ada', imageUrl: '/ada.jpg' }),
    ]);
    expect(core.coreCollections.state.favorites.tags.map((tag) => tag.id)).toEqual(['tag-1']);
    expect(localStorageMock.setItem).not.toHaveBeenCalled();
    expect(isPerformerFavorited('perf-1')).toBe(true);

    await removePerformerFromFavorites('perf-1');

    expect(core.coreCollections.state.favorites.performers).toEqual([]);
    expect(isPerformerFavorited('perf-1')).toBe(false);
  });

  it('keeps them in the account’s own browser bucket when Core’s plugin must be upgraded', async () => {
    await signIn();
    core.coreCollections.failWith('user_data_upgrade_required');

    await addStudioToFavorites(makeStudio('studio-1'));

    const bucket = JSON.parse(localStorage.getItem(accountStorageKey('favorites')) || '{}');
    expect(bucket.studios.map((studio: { id: string }) => studio.id)).toEqual(['studio-1']);
    expect(localStorage.getItem('favorites')).toBeNull();
  });
});

describe('moveBrowserFavoritesToCore', () => {
  it('moves the account’s own browser favorites into Core and keeps its scene favorites', async () => {
    vi.mocked(getUserPreferences).mockReturnValue({ recommendationMode: 'account' } as any);
    await signIn();
    localStorage.setItem(
      'favorites',
      JSON.stringify({
        ...fullFavorites(),
        performers: [{ id: 'signed-out', name: 'X', addedAt: 1 }],
      })
    );
    localStorage.setItem(
      accountStorageKey('favorites'),
      JSON.stringify({
        scenes: [{ id: 'local-scene', title: 'Local', addedAt: 1 }],
        performers: [{ id: 'performer-1', name: 'Performer', addedAt: 1 }],
        studios: [],
        tags: [],
      })
    );

    await expect(moveBrowserFavoritesToCore()).resolves.toBe(true);

    expect(core.coreCollections.state.favorites.performers.map((item) => item.id)).toEqual([
      'performer-1',
    ]);
    const kept = JSON.parse(localStorage.getItem(accountStorageKey('favorites')) || '{}');
    expect(kept.scenes).toEqual([expect.objectContaining({ id: 'local-scene' })]);
    expect(kept.performers).toEqual([]);
    // Signed-out favorites are never moved into an account.
    expect(JSON.parse(localStorage.getItem('favorites') || '{}').performers).toEqual([
      expect.objectContaining({ id: 'signed-out' }),
    ]);
    await expect(moveBrowserFavoritesToCore()).resolves.toBe(false);
  });
});
