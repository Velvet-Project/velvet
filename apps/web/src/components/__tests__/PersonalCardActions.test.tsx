import { i18n } from '@lingui/core';
import { msg } from '@lingui/core/macro';
import { act, fireEvent, render, screen, waitFor } from '@testing-library/react';
import { QueryClient, QueryClientProvider } from '@tanstack/react-query';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { observeOfflineAccount } from '../../modules/user-data/accountState';
import {
  addPlaylistItem,
  createPlaylistWithItem,
  listPlaylistFolders,
} from '../../platform/query/playlistQueryOptions';
import type { CanonicalSceneListItem } from '../../platform/velvet/canonicalScenesSdk';
import { isSceneWatched } from '../../platform/velvet/accountCollectionsSdk';
import { markUnwatched } from '../../modules/user-data/viewingHistory';
import PersonalCardActions from '../PersonalCardActions';

const state = vi.hoisted(() => ({ mode: 'local', marks: false as boolean | undefined }));
vi.mock('../../platform/velvet/userDataCapability', () => ({
  userDataStatusQueryOptions: () => ({
    queryKey: ['status'],
    queryFn: async () => ({ available: true, watchedFilterAvailable: state.marks }),
  }),
}));
vi.mock('../../modules/user-data/viewingHistory', () => ({ markUnwatched: vi.fn() }));
vi.mock('../../platform/velvet/accountCollectionsSdk', () => ({ isSceneWatched: vi.fn() }));
vi.mock('../../app/context/SettingsProvider', () => ({
  useSettings: () => ({ sessionMode: state.mode }),
}));
vi.mock('../../hooks/useSessionHistory', () => ({
  useSessionHistory: () => ({
    history: [
      { id: 'other', viewedAt: 1, playCount: 12 },
      { id: 'film', viewedAt: 1700000000000, playCount: 3 },
    ],
  }),
}));
vi.mock('../../platform/query/playlistQueryOptions', () => ({
  listPlaylistFolders: vi.fn(async () => []),
  addPlaylistItem: vi.fn(),
  createPlaylistWithItem: vi.fn(async () => 'created'),
  invalidatePlaylistCaches: vi.fn(),
}));
const scene = { id: 'film', libraryId: 'library', contentType: 'film' } as CanonicalSceneListItem;
const open = (shown = scene) => {
  const close = vi.fn();
  render(
    <QueryClientProvider
      client={new QueryClient({ defaultOptions: { queries: { retry: false } } })}
    >
      <PersonalCardActions scene={shown} close={close} />
    </QueryClientProvider>
  );
  return close;
};

describe('Personal card actions', () => {
  beforeEach(() => {
    observeOfflineAccount('alice');
    state.mode = 'local';
    state.marks = false;
    vi.clearAllMocks();
  });
  afterEach(() => {
    observeOfflineAccount(null);
  });

  it('shows only this title’s play summary and never fetches lists for history', async () => {
    const close = open();
    fireEvent.click(screen.getByText('View play history'));
    expect(await screen.findByText('Plays: 3')).toBeTruthy();
    expect(screen.queryByText('Plays: 12')).toBeNull();
    expect(listPlaylistFolders).not.toHaveBeenCalled();
    expect(close).not.toHaveBeenCalled();
  });

  it('offers Mark as unwatched only once the plugin keeps marks', async () => {
    state.marks = undefined;
    open();
    await act(async () => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(screen.queryByText('Mark as unwatched')).toBeNull();
  });

  it('marks a scene of the history as unwatched, and closes', async () => {
    state.marks = true;
    const close = open();
    fireEvent.click(await screen.findByText('Mark as unwatched'));
    await waitFor(() => expect(close).toHaveBeenCalledOnce());
    expect(markUnwatched).toHaveBeenCalledWith('film');
  });

  it('offers it for a scene that left the history long ago, until it is unwatched', async () => {
    state.marks = true;
    vi.mocked(isSceneWatched).mockResolvedValueOnce(true).mockResolvedValue(false);
    open({ ...scene, id: 'long ago' });
    fireEvent.click(await screen.findByText('Mark as unwatched'));
    await waitFor(() => expect(screen.queryByText('Mark as unwatched')).toBeNull());
    expect(markUnwatched).toHaveBeenCalledWith('long ago');
    expect(isSceneWatched).toHaveBeenCalledTimes(2);
  });

  it.each([
    ['never watched', 'local', async () => false, 1],
    ['unknown to a failing plugin', 'local', async () => Promise.reject(new Error('503')), 1],
    ['in a private session', 'ghost', async () => true, 0],
  ])('does not offer it for a scene %s', async (_name, mode, answer, asked) => {
    state.marks = true;
    state.mode = mode;
    vi.mocked(isSceneWatched).mockReset().mockImplementation(answer);
    open({ ...scene, id: 'other scene' });
    await act(async () => new Promise((resolve) => setTimeout(resolve, 20)));
    expect(screen.queryByText('Mark as unwatched')).toBeNull();
    expect(isSceneWatched).toHaveBeenCalledTimes(asked);
  });

  it('hides history in ghost mode and hides lists when signed out', () => {
    state.mode = 'ghost';
    observeOfflineAccount(null);
    open();
    expect(screen.queryByText('View play history')).toBeNull();
    expect(screen.queryByText('Add to list')).toBeNull();
  });

  it('offers explicit single-write creation only after choosing Add to list', async () => {
    const close = open();
    expect(listPlaylistFolders).not.toHaveBeenCalled();
    fireEvent.click(screen.getByText('Add to list'));
    fireEvent.click(await screen.findByText('Create Watchlist and add'));
    await waitFor(() => expect(close).toHaveBeenCalledOnce());
    expect(createPlaylistWithItem).toHaveBeenCalledWith('Watchlist', 'film');
    expect(addPlaylistItem).not.toHaveBeenCalled();
  });

  it('hides a stale menu and does not add to a new account after switching', async () => {
    open();
    const button = screen.getByText('Add to list').closest('button')!;
    fireEvent.click(button);
    expect(button.getAttribute('aria-expanded')).toBe('true');
    const create = await screen.findByText('Create Watchlist and add');
    act(() => {
      fireEvent.click(create);
      observeOfflineAccount('bob');
    });
    await waitFor(() => expect(screen.queryByText('Add to list')).toBeNull());
    expect(createPlaylistWithItem).not.toHaveBeenCalled();
  });

  it.each(['Watchlist', 'Merkliste', 'À regarder', '後で見る'])(
    'finds a Watchlist created in another language (%s)',
    async (name) => {
      vi.mocked(listPlaylistFolders).mockResolvedValueOnce([
        { id: 'existing', name, description: null, itemCount: 2 },
      ]);
      i18n.load('fr', { ...i18n.messages, [msg`Watchlist`.id!]: 'À regarder' });
      const locale = i18n.locale;
      act(() => i18n.activate('fr'));
      try {
        open();
        fireEvent.click(screen.getByText('Add to list'));
        expect(await screen.findByText(name)).toBeTruthy();
        expect(screen.queryByText('Create Watchlist and add')).toBeNull();
      } finally {
        act(() => i18n.activate(locale));
      }
    }
  );

  it('still offers to create it beside other lists', async () => {
    vi.mocked(listPlaylistFolders).mockResolvedValueOnce([
      { id: 'other', name: 'My Watchlist 2', description: null, itemCount: 2 },
    ]);
    open();
    fireEvent.click(screen.getByText('Add to list'));
    expect(await screen.findByText('Create Watchlist and add')).toBeTruthy();
  });

  it('adds to an existing list by id without creating a duplicate', async () => {
    vi.mocked(listPlaylistFolders).mockResolvedValueOnce([
      { id: 'existing', name: 'watchlist', description: null, itemCount: 2 },
    ]);
    const close = open();
    fireEvent.click(screen.getByText('Add to list'));
    fireEvent.click(await screen.findByText('watchlist'));
    expect(screen.queryByText('Create Watchlist and add')).toBeNull();
    await waitFor(() => expect(close).toHaveBeenCalledOnce());
    expect(addPlaylistItem).toHaveBeenCalledWith('existing', 'film');
    expect(createPlaylistWithItem).not.toHaveBeenCalled();
  });
});
