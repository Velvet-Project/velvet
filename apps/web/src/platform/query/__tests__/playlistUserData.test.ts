import { beforeEach, describe, expect, it, vi } from 'vitest';

const session = vi.hoisted(() => ({ user: null as { id: string; sub: string } | null }));

vi.mock('../sessionAuthQueryOptions', () => ({
  getAuthenticatedSessionUser: async () => session.user,
}));
vi.mock('../../velvet/userDataCapability', () => ({
  readUserDataCapability: async () => true,
}));
vi.mock('../../velvet/accountCollectionsSdk', () => import('../../../test/accountCollectionsFake'));

import * as core from '../../../test/accountCollectionsFake';
import { observeOfflineAccount } from '../../../modules/user-data/accountState';
import { loadPlaylistScene } from '../playlistScene';
import { accountSubject } from '../accountSubject';
import { accountStorageKey } from '../../../modules/user-data/accountBuckets';
import { resetUserDataHome } from '../../../modules/user-data/userDataHome';
import { getCanonicalScene } from '../../velvet/canonicalScenesSdk';
import {
  addPlaylistItem,
  createPlaylist,
  createPlaylistWithItem,
  deletePlaylist,
  moveBrowserPlaylistsToCore,
  playlistQueryOptions,
  playlistsQueryOptions,
  removePlaylistItem,
  reorderPlaylistItems,
  updatePlaylist,
} from '../playlistQueryOptions';

const signInAs = (user: typeof session.user) => {
  session.user = user;
  observeOfflineAccount(accountSubject(user));
};

const storedKeys = (): string[] =>
  Array.from({ length: localStorage.length }, (_, index) => localStorage.key(index) ?? '');

vi.mock('../../velvet/canonicalScenesSdk', () => ({
  getCanonicalScene: vi.fn(),
}));

const canonicalScene = (id: string, title: string) => ({
  id,
  title,
  createdAt: '2026-08-12T12:00:00Z',
  releaseDate: '2024-03-01',
  library: { id: 'library-1', name: 'Library' },
  artworkUrl: `/artwork/${id}`,
  editions: [
    {
      presentations: [
        {
          kind: 'vr180',
          projection: 'equirectangular_180',
          stereoLayout: 'side_by_side',
          renditions: [{ durationMs: 90_000, width: 3840, height: 1920 }],
        },
      ],
    },
  ],
});

describe('playlist user-data boundary', () => {
  beforeEach(() => {
    localStorage.clear();
    signInAs(null);
    core.coreCollections.reset();
    resetUserDataHome();
    vi.clearAllMocks();
    vi.mocked(getCanonicalScene).mockImplementation(
      async (id) => canonicalScene(id, `Scene ${id}`) as never
    );
  });

  it('keeps only ready, library-scoped card assets paired to the correct version', async () => {
    const scene = canonicalScene('mixed', 'Scene');
    const base = scene.editions[0].presentations[0];
    const preview = '/api/v1/libraries/library-1/generated-assets/preview/content';
    const scrubber = '/api/v1/libraries/library-1/generated-assets/timeline/content';
    vi.mocked(getCanonicalScene).mockResolvedValueOnce({
      ...scene,
      editions: [
        {
          presentations: [
            {
              ...base,
              renditions: [
                {
                  ...base.renditions[0],
                  seekAssets: [
                    {
                      type: 'preview',
                      status: 'ready',
                      url: preview.replace('library-1', 'library-2'),
                    },
                    { type: 'vtt', status: 'pending', url: preview },
                    { type: 'vtt', status: 'ready', url: scrubber },
                  ],
                },
              ],
            },
            {
              ...base,
              stereoLayout: 'top_bottom',
              renditions: [
                {
                  ...base.renditions[0],
                  seekAssets: [{ type: 'preview', status: 'ready', url: preview }],
                },
              ],
            },
          ],
        },
      ],
    } as never);
    expect(await loadPlaylistScene('mixed')).toMatchObject({
      paths: { preview, scrubber },
      vrPreview: {
        previewSource: { stereoLayout: 'top_bottom' },
        scrubberSource: { stereoLayout: 'side_by_side' },
      },
    });
  });

  it('creates a watchlist and its first item together without looking up artwork', async () => {
    signInAs({ id: 'alice', sub: 'alice-sub' });
    const id = await createPlaylistWithItem('Watchlist', 'film-a');
    expect(core.putPlaylist).toHaveBeenCalledTimes(1);
    expect(core.coreCollections.state.playlists).toMatchObject([
      { id, name: 'Watchlist', items: [{ sceneId: 'film-a' }] },
    ]);
    expect(getCanonicalScene).not.toHaveBeenCalled();
  });

  it('keeps ordered playlists usable in browser storage without the extension', async () => {
    const playlist = await createPlaylist({ name: 'Local list' });
    await addPlaylistItem(playlist.id, 'scene-a');
    await addPlaylistItem(playlist.id, 'scene-b');
    const detail = await playlistQueryOptions(playlist.id).queryFn!({} as never);

    expect(detail.items.map((item) => item.sceneId)).toEqual(['scene-a', 'scene-b']);
    await reorderPlaylistItems(playlist.id, [detail.items[1].id, detail.items[0].id]);
    const reordered = await playlistQueryOptions(playlist.id).queryFn!({} as never);
    expect(reordered.items.map((item) => item.sceneId)).toEqual(['scene-b', 'scene-a']);
    expect(reordered.items[0].scene.title).toBe('Scene scene-b');
    expect(reordered.items[0].scene).toMatchObject({
      paths: { screenshot: '/artwork/scene-b' },
      releaseDate: '2024-03-01',
      isVr: true,
      projections: ['equirectangular_180'],
      files: [{ duration: 90, width: 3840, height: 1920 }],
    });
  });

  it('drops an edit when its account changes while reading the playlist', async () => {
    signInAs({ id: 'alice', sub: 'alice-sub' });
    try {
      const playlist = await createPlaylist({ name: 'Alice’s list' });
      const original = await core.getPlaylist(playlist.id);
      const gate = Promise.withResolvers<typeof original>();
      core.getPlaylist.mockImplementationOnce(() => gate.promise);
      core.getPlaylist.mockClear();
      core.putPlaylist.mockClear();

      const update = updatePlaylist(playlist.id, { name: 'Renamed', description: null });
      const outcome = update.catch((error: unknown) => error);
      await vi.waitFor(() => expect(core.getPlaylist).toHaveBeenCalledTimes(1));
      signInAs({ id: 'bob', sub: 'bob-sub' });
      gate.resolve(original);

      expect(await outcome).toMatchObject({ name: 'AccountChangedError' });
      expect(core.putPlaylist).not.toHaveBeenCalled();
    } finally {
      signInAs(null);
    }
  });

  it('keeps a signed-in account’s lists only in Velvet Core when Core holds user data', async () => {
    signInAs({ id: 'alice', sub: 'alice-sub' });

    const playlist = await createPlaylist({ name: 'Synced list', description: 'Evening' });
    await addPlaylistItem(playlist.id, 'scene-a');
    await addPlaylistItem(playlist.id, 'scene-b');
    await addPlaylistItem(playlist.id, 'scene-a');
    await updatePlaylist(playlist.id, { name: 'Renamed', description: null });
    const detail = await playlistQueryOptions(playlist.id).queryFn!({} as never);
    await reorderPlaylistItems(playlist.id, [detail.items[1].id, detail.items[0].id]);
    await removePlaylistItem(playlist.id, detail.items[0].id);

    expect(core.coreCollections.state.playlists).toMatchObject([
      { id: playlist.id, name: 'Renamed', description: null, items: [{ sceneId: 'scene-b' }] },
    ]);
    const summaries = await playlistsQueryOptions().queryFn!({} as never);
    expect(summaries).toMatchObject([
      { name: 'Renamed', itemCount: 1, firstScene: { title: 'Scene scene-b' } },
    ]);
    expect(storedKeys().some((key) => key.startsWith('velvet.userData.playlists'))).toBe(false);

    await deletePlaylist(playlist.id);
    expect(core.coreCollections.state.playlists).toEqual([]);
    await expect(deletePlaylist(playlist.id)).rejects.toThrow('doesn’t exist');
  });

  it('keeps Unavailable Entries in place, unhydrated and counted, through every edit', async () => {
    signInAs({ id: 'alice', sub: 'alice-sub' });
    const at = '2026-11-07T12:00:00.000Z';
    core.coreCollections.state.hiddenScenes = new Set(['scene-secret']);
    core.coreCollections.state.playlists = [
      {
        id: 'mixed',
        name: 'Mixed',
        description: null,
        createdAt: at,
        updatedAt: at,
        items: [
          { id: 'hidden', sceneId: 'scene-secret', addedAt: at },
          { id: 'a', sceneId: 'scene-a', addedAt: at },
          { id: 'b', sceneId: 'scene-b', addedAt: at },
        ],
      },
    ];
    const storedScenes = () =>
      core.coreCollections.state.playlists[0].items.map((item) => item.sceneId);

    const detail = await playlistQueryOptions('mixed').queryFn!({} as never);
    expect(detail.itemCount).toBe(3);
    expect(detail.items.map((item) => item.id)).toEqual(['hidden', 'a', 'b']);
    expect(detail.items[0]).toMatchObject({
      unavailable: true,
      scene: { title: 'Unavailable scene' },
    });
    expect(detail.items[0].sceneId).toBeUndefined();
    expect(detail.items[0].scene.paths).toEqual({});
    expect(vi.mocked(getCanonicalScene).mock.calls.map(([id]) => id)).toEqual([
      'scene-a',
      'scene-b',
    ]);

    const summaries = await playlistsQueryOptions().queryFn!({} as never);
    expect(summaries).toMatchObject([{ id: 'mixed', itemCount: 3 }]);
    expect(summaries[0].firstScene).toBeUndefined();

    await reorderPlaylistItems('mixed', ['b', 'hidden', 'a']);
    expect(vi.mocked(core.putPlaylist).mock.lastCall?.[1].items).toEqual([
      { id: 'b', sceneId: 'scene-b' },
      { id: 'hidden' },
      { id: 'a', sceneId: 'scene-a' },
    ]);
    expect(storedScenes()).toEqual(['scene-b', 'scene-secret', 'scene-a']);

    await updatePlaylist('mixed', { name: 'Renamed', description: null });
    await removePlaylistItem('mixed', 'a');
    await addPlaylistItem('mixed', 'scene-c');
    expect(storedScenes()).toEqual(['scene-b', 'scene-secret', 'scene-c']);
    const edited = await playlistQueryOptions('mixed').queryFn!({} as never);
    expect(edited.items.map((item) => item.unavailable === true)).toEqual([false, true, false]);
  });

  it('keeps each account’s lists apart in this browser when Core holds no user data', async () => {
    core.coreCollections.failWith('user_data_unavailable');
    await createPlaylist({ name: 'Signed-out list' });
    signInAs({ id: 'alice', sub: 'alice-sub' });
    await createPlaylist({ name: 'Alice list' });

    expect((await playlistsQueryOptions().queryFn!({} as never)).map((p) => p.name)).toEqual([
      'Alice list',
    ]);
    expect(localStorage.getItem(accountStorageKey('velvet.userData.playlists.v1'))).toContain(
      'Alice list'
    );
    signInAs(null);
    expect((await playlistsQueryOptions().queryFn!({} as never)).map((p) => p.name)).toEqual([
      'Signed-out list',
    ]);
  });

  it('moves an account’s browser lists into Core once Core holds user data', async () => {
    signInAs({ id: 'alice', sub: 'alice-sub' });
    core.coreCollections.failWith('user_data_unavailable');
    const playlist = await createPlaylist({ name: 'Offline list' });
    await addPlaylistItem(playlist.id, 'scene-a');

    core.coreCollections.failWith(null);
    resetUserDataHome();
    expect(await moveBrowserPlaylistsToCore()).toBe(true);

    expect(core.coreCollections.state.playlists).toMatchObject([
      { id: playlist.id, name: 'Offline list', items: [{ sceneId: 'scene-a' }] },
    ]);
    expect(localStorage.getItem(accountStorageKey('velvet.userData.playlists.v1'))).toBeNull();
    expect(await moveBrowserPlaylistsToCore()).toBe(false);
  });

  const corePlaylist = (index: number) => ({
    id: `core-${index}`,
    name: `Core list ${index}`,
    description: null,
    createdAt: '2026-10-01T00:00:00.000Z',
    updatedAt: '2026-10-01T00:00:00.000Z',
    items: [],
  });

  const browserListNames = (): string[] =>
    JSON.parse(localStorage.getItem(accountStorageKey('velvet.userData.playlists.v1')) ?? '[]').map(
      (playlist: { name: string }) => playlist.name
    );

  const createBrowserLists = async (...names: string[]) => {
    signInAs({ id: 'alice', sub: 'alice-sub' });
    core.coreCollections.failWith('user_data_unavailable');
    for (const name of names) await createPlaylist({ name });
    core.coreCollections.failWith(null);
    resetUserDataHome();
  };

  it('keeps browser lists that Core has no room for', async () => {
    await createBrowserLists('Offline list');
    core.coreCollections.state.playlists = Array.from({ length: 100 }, (_, i) => corePlaylist(i));

    expect(await moveBrowserPlaylistsToCore()).toBe(false);

    expect(browserListNames()).toEqual(['Offline list']);
    expect(core.coreCollections.state.playlists).toHaveLength(100);
  });

  it('moves only as many lists as Core has room for and keeps the rest', async () => {
    await createBrowserLists('First', 'Second', 'Third');
    core.coreCollections.state.playlists = Array.from({ length: 99 }, (_, i) => corePlaylist(i));

    expect(await moveBrowserPlaylistsToCore()).toBe(true);

    expect(core.coreCollections.state.playlists.map((playlist) => playlist.name)).toContain(
      'First'
    );
    expect(core.coreCollections.state.playlists).toHaveLength(100);
    expect(browserListNames()).toEqual(['Second', 'Third']);
  });

  it('keeps every list not yet written when a write fails mid-way', async () => {
    await createBrowserLists('First', 'Second', 'Third');
    const write = vi.mocked(core.putPlaylist);
    const succeed = write.getMockImplementation()!;
    write
      .mockImplementationOnce(succeed)
      .mockImplementationOnce(() => Promise.reject(new Error('network down')));

    await expect(moveBrowserPlaylistsToCore()).rejects.toThrow('network down');

    expect(core.coreCollections.state.playlists.map((playlist) => playlist.name)).toEqual([
      'First',
    ]);
    expect(browserListNames()).toEqual(['Second', 'Third']);

    expect(await moveBrowserPlaylistsToCore()).toBe(true);
    expect(core.coreCollections.state.playlists.map((playlist) => playlist.name)).toEqual([
      'First',
      'Second',
      'Third',
    ]);
    expect(localStorage.getItem(accountStorageKey('velvet.userData.playlists.v1'))).toBeNull();
  });
});
