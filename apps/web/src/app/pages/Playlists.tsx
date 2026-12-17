import React, { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { Link, useNavigate } from '@tanstack/react-router';
import { PlusIcon, PlayIcon, TrashIcon, FilmIcon } from '@heroicons/react/24/outline';
import { getFormattingLocale } from '../../i18n/formattingLocale';
import { useAccountKey } from '../../platform/query/accountQueries';
import { useSessionAuth } from '../context/SessionAuthProvider';
import {
  createPlaylist as createPlaylistRequest,
  deletePlaylist as deletePlaylistRequest,
  invalidatePlaylistCaches,
  playlistsQueryOptions,
} from '../../platform/query/playlistQueryOptions';

import { plural, t } from '@lingui/core/macro';
import CollectionNavigation from '../../components/CollectionNavigation';
import { useAppLocale } from '../../i18n/LinguiAppProvider';

interface PlaylistStatCardProps {
  label: string;
  value: number;
}

const PlaylistStatCard: React.FC<PlaylistStatCardProps> = ({ label, value }) => (
  <div className="rounded-lg border border-noir-700 bg-noir-850 px-4 py-3">
    <p className="text-xs text-pearl-400">{label}</p>
    <p className="mt-1 font-display text-lg text-pearl-50">{value}</p>
  </div>
);

const Playlists: React.FC = () => {
  const { locale } = useAppLocale();
  const { isAuthenticated, isLoading: authLoading } = useSessionAuth();
  const account = useAccountKey();
  const navigate = useNavigate();
  const queryClient = useQueryClient();
  const {
    data: playlists = [],
    error: playlistsError,
    isLoading: loading,
  } = useQuery({ ...playlistsQueryOptions(account), enabled: isAuthenticated && !authLoading });
  const [actionError, setActionError] = useState<string | null>(null);

  // New playlist form
  const [showCreateForm, setShowCreateForm] = useState(false);
  const [newPlaylistName, setNewPlaylistName] = useState('');
  const [newPlaylistDescription, setNewPlaylistDescription] = useState('');

  // Delete confirmation
  const [deleteConfirmId, setDeleteConfirmId] = useState<string | null>(null);
  const totalScenes = playlists.reduce((sum, playlist) => sum + playlist.itemCount, 0);

  const createPlaylistMutation = useMutation({
    mutationFn: createPlaylistRequest,
    onMutate: () => setActionError(null),
    onSuccess: async (playlist) => {
      setNewPlaylistName('');
      setNewPlaylistDescription('');
      setShowCreateForm(false);
      await invalidatePlaylistCaches(queryClient);
      navigate({ to: '/playlist/$id', params: { id: playlist.id } });
    },
    onError: (error) => {
      setActionError('Couldn\u2019t create your list — try again');
      console.error('Error creating playlist:', error);
    },
  });

  const deletePlaylistMutation = useMutation({
    mutationFn: deletePlaylistRequest,
    onMutate: () => setActionError(null),
    onSuccess: async (_, playlistId) => {
      setDeleteConfirmId(null);
      await invalidatePlaylistCaches(queryClient, playlistId);
    },
    onError: (error) => {
      setActionError('Couldn\u2019t delete this list — try again');
      console.error('Error deleting playlist:', error);
    },
  });

  const createPlaylist = () => {
    const name = newPlaylistName.trim();
    if (name) {
      createPlaylistMutation.mutate({ name, description: newPlaylistDescription.trim() || null });
    }
  };

  const deletePlaylist = (id: string) => deletePlaylistMutation.mutate(id);

  const error =
    actionError || (playlistsError ? 'Couldn\u2019t load your lists — try refreshing' : null);
  const creating = createPlaylistMutation.isPending;

  const formatDate = (timestamp: number) => {
    return new Date(timestamp * 1000).toLocaleDateString(getFormattingLocale(locale), {
      year: 'numeric',
      month: 'short',
      day: 'numeric',
    });
  };

  if (!isAuthenticated) {
    return (
      <div className="min-h-screen bg-noir-950 flex items-center justify-center px-4">
        <div className="w-full max-w-sm rounded-lg border border-noir-700 bg-noir-850 p-6 text-center">
          <FilmIcon className="mx-auto mb-4 h-10 w-10 text-pearl-500" />
          <h1 className="font-display text-xl text-pearl-50">{t`Sign in to view lists`}</h1>
          <p className="mt-2 text-sm text-pearl-400">
            {t`Your lists are synced with your account across devices.`}
          </p>
        </div>
      </div>
    );
  }

  return (
    <div className="min-h-screen bg-noir-950">
      <div className="max-w-7xl mx-auto px-4 sm:px-6 lg:px-8 py-8 pb-24">
        {/* Header */}
        <div className="mb-8 flex flex-col gap-4 sm:flex-row sm:items-end sm:justify-between">
          <div>
            <h1 className="font-display text-2xl text-pearl-50">{t`Lists`}</h1>
            <p className="mt-1 text-sm text-pearl-400">
              {t`Organize scenes into lists for easy playback.`}
            </p>
          </div>
          {playlists.length > 0 && !showCreateForm && (
            <button
              onClick={() => setShowCreateForm(true)}
              className="inline-flex min-h-[36px] items-center justify-center gap-2 rounded-lg bg-crimson-600 px-4 py-2 text-sm font-medium text-pearl-50 transition-colors duration-150 hover:bg-crimson-500"
            >
              <PlusIcon className="h-4 w-4" />
              {t`Create List`}
            </button>
          )}
        </div>

        <CollectionNavigation active="lists" />

        {!loading && playlists.length > 0 && (
          <div className="mb-8 grid gap-4 sm:grid-cols-2 xl:grid-cols-3">
            <PlaylistStatCard label="Lists" value={playlists.length} />
            <PlaylistStatCard label="Queued scenes" value={totalScenes} />
            <PlaylistStatCard
              label="Average size"
              value={Math.round(totalScenes / Math.max(1, playlists.length))}
            />
          </div>
        )}

        {/* Create Playlist Form */}
        {showCreateForm && (
          <div className="fixed inset-0 z-50 flex items-center justify-center bg-noir-950/85 p-4">
            <div className="w-full max-w-md rounded-lg border border-noir-700 bg-noir-850 p-6 shadow-dropdown">
              <h2 className="font-display text-lg text-pearl-50">{t`Create a list`}</h2>

              <div className="space-y-4">
                <div>
                  <label className="mb-1 block text-sm text-pearl-400">{t`Name`}</label>
                  <input
                    type="text"
                    value={newPlaylistName}
                    onChange={(e) => setNewPlaylistName(e.target.value)}
                    placeholder={t`Weekend picks`}
                    className="w-full rounded-lg border border-noir-700 bg-noir-900 px-3 py-2.5 text-pearl-100 placeholder-pearl-500 focus:border-crimson-600 focus:outline-none transition-colors duration-150"
                    autoFocus
                  />
                </div>

                <div>
                  <label className="mb-1 block text-sm text-pearl-400">
                    {t`Description (optional)`}
                  </label>
                  <textarea
                    value={newPlaylistDescription}
                    onChange={(e) => setNewPlaylistDescription(e.target.value)}
                    placeholder={t`What’s this list for?`}
                    rows={3}
                    className="w-full resize-none rounded-lg border border-noir-700 bg-noir-900 px-3 py-2.5 text-pearl-100 placeholder-pearl-500 focus:border-crimson-600 focus:outline-none transition-colors duration-150"
                  />
                </div>
              </div>

              <div className="flex justify-end gap-3 mt-6">
                <button
                  onClick={() => {
                    setShowCreateForm(false);
                    setNewPlaylistName('');
                    setNewPlaylistDescription('');
                  }}
                  className="rounded-lg px-4 py-2 text-pearl-400 transition-colors duration-150 hover:text-pearl-100"
                >
                  {t`Cancel`}
                </button>
                <button
                  onClick={createPlaylist}
                  disabled={!newPlaylistName.trim() || creating}
                  className="rounded-lg bg-crimson-600 px-4 py-2 text-pearl-50 transition-colors duration-150 hover:bg-crimson-500 disabled:cursor-not-allowed disabled:bg-noir-700 disabled:text-pearl-500"
                >
                  {creating ? 'Creating...' : 'Create'}
                </button>
              </div>
            </div>
          </div>
        )}

        {/* Error Message */}
        {error && (
          <div
            role="alert"
            className="mb-6 rounded-2xl border border-crimson-800/60 bg-crimson-950/30 p-4 text-crimson-200"
          >
            {error}
          </div>
        )}

        {/* Loading State */}
        {loading ? (
          <div className="rounded-lg border border-noir-700 bg-noir-850 px-6 py-16 text-center">
            <div className="mx-auto h-10 w-10 animate-spin rounded-full border-2 border-noir-700 border-t-crimson-500"></div>
            <p className="mt-4 text-sm text-pearl-400">{t`Loading your lists...`}</p>
          </div>
        ) : playlists.length === 0 ? (
          showCreateForm ? null : (
            /* Empty State */
            <div className="rounded-lg border border-noir-700 bg-noir-850 px-6 py-16 text-center">
              <FilmIcon className="mx-auto mb-4 h-12 w-12 text-pearl-500" />
              <h2 className="text-lg font-medium text-pearl-50">
                {t`You haven’t created any lists yet`}
              </h2>
              <p className="mx-auto mt-2 max-w-md text-sm text-pearl-400">
                {t`Create your first list to keep saved scenes in one place.`}
              </p>
              <button
                onClick={() => setShowCreateForm(true)}
                className="mt-4 inline-flex items-center gap-2 rounded-lg bg-crimson-600 px-4 py-2 text-sm text-pearl-50 transition-colors duration-150 hover:bg-crimson-500"
              >
                <PlusIcon className="h-4 w-4" />
                {t`Create your first list`}
              </button>
            </div>
          )
        ) : (
          /* Playlist Grid */
          <div className="grid grid-cols-1 gap-6 md:grid-cols-2 lg:grid-cols-3 xl:grid-cols-4">
            {playlists.map((playlist) => (
              <div
                key={playlist.id}
                className="group overflow-hidden rounded-lg border border-noir-700 bg-noir-850 transition-all duration-150 hover:border-noir-600 hover:shadow-card-hover"
              >
                {/* Thumbnail */}
                <Link to="/playlist/$id" params={{ id: playlist.id }} className="block">
                  <div className="relative aspect-video bg-noir-850">
                    <div className="w-full h-full flex items-center justify-center">
                      <FilmIcon className="h-16 w-16 text-pearl-500" />
                    </div>
                    <div className="absolute inset-0 bg-gradient-to-t from-noir-950 via-noir-950/20 to-transparent" />

                    {/* Play button overlay */}
                    <div className="absolute inset-0 flex items-center justify-center opacity-0 group-hover:opacity-100 group-focus-within:opacity-100 transition-opacity">
                      <div className="rounded-full bg-crimson-600 p-3">
                        <PlayIcon className="h-8 w-8 text-pearl-50" />
                      </div>
                    </div>

                    {/* Item count */}
                    <div className="absolute bottom-3 end-3 rounded-md bg-noir-950/80 px-2.5 py-1 text-xs text-pearl-100">
                      {plural(playlist.itemCount, { one: '# scene', other: '# scenes' })}
                    </div>
                  </div>
                </Link>

                {/* Info */}
                <div className="p-4">
                  <div className="flex items-start justify-between gap-2">
                    <div className="flex-1 min-w-0">
                      <Link to="/playlist/$id" params={{ id: playlist.id }}>
                        <h3 className="mb-1 truncate font-display text-lg text-pearl-50 transition-colors duration-150 hover:text-crimson-300">
                          {playlist.name}
                        </h3>
                      </Link>
                      {playlist.description && (
                        <p className="mb-2 line-clamp-2 text-sm text-pearl-400">
                          {playlist.description}
                        </p>
                      )}
                      <p className="text-xs text-pearl-500">
                        {t`Last updated`} {formatDate(playlist.updatedAt)}
                      </p>
                    </div>

                    {/* Delete button */}
                    {deleteConfirmId === playlist.id ? (
                      <div className="flex items-center gap-1">
                        <button
                          onClick={() => deletePlaylist(playlist.id)}
                          className="rounded-lg bg-crimson-600 px-2 py-1 text-xs text-pearl-50 transition-colors duration-150 hover:bg-crimson-500"
                        >
                          {t`Delete`}
                        </button>
                        <button
                          onClick={() => setDeleteConfirmId(null)}
                          className="rounded-lg bg-noir-700 px-2 py-1 text-xs text-pearl-100 transition-colors duration-150 hover:bg-noir-600"
                        >
                          {t`Cancel`}
                        </button>
                      </div>
                    ) : (
                      <button
                        onClick={() => setDeleteConfirmId(playlist.id)}
                        className="rounded-lg p-2 text-pearl-500 transition-colors duration-150 hover:bg-noir-800 hover:text-crimson-300"
                        title={t`Delete list`}
                      >
                        <TrashIcon className="h-4 w-4" />
                      </button>
                    )}
                  </div>
                </div>
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
};

export default Playlists;
