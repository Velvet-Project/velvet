import React, { useState } from 'react';
import { useMutation, useQuery, useQueryClient } from '@tanstack/react-query';
import { useParams, useNavigate, Link } from '@tanstack/react-router';
import {
  PlayIcon,
  PencilIcon,
  TrashIcon,
  ChevronLeftIcon,
  Bars3Icon,
  XMarkIcon,
} from '@heroicons/react/24/outline';
import { useAccountKey } from '../../platform/query/accountQueries';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { posterGridClassName } from '../../components/sceneGridLayout';
import SceneCard from '../../components/SceneCard';
import { useSettings } from '../context/SettingsProvider';
import { useFocusTrap } from '../../hooks/useFocusTrap';
import {
  deletePlaylist as deletePlaylistRequest,
  invalidatePlaylistCaches,
  PlaylistMissingError,
  playlistQueryOptions,
  reorderPlaylistItems,
  removePlaylistItem,
  updatePlaylist,
  type PlaylistDetail as PlaylistQueryData,
} from '../../platform/query/playlistQueryOptions';
import { queryKeys } from '../../platform/query/keys';
import { resolveCanonicalSceneAlias } from '../../platform/velvet/canonicalScenesSdk';
import { saveCanonicalContinuation } from '../../modules/playback/continuationStore';
import { resolvePlaylistContinuationItems } from '../../modules/playback/playlistContinuation';

import { plural, t } from '@lingui/core/macro';

const ClipViewer = React.lazy(() => import('./ClipViewer'));

interface PlaylistItem {
  id: string;
  sceneId?: string;
  unavailable?: boolean;
  position: number;
  addedAt: number;
  scene: {
    id: string;
    title: string;
    unavailable?: boolean;
    date: string;
    paths: {
      screenshot?: string;
      stream?: string;
    };
    files?: Array<{ duration: number }>;
    studio?: {
      id: string;
      name: string;
    };
    performers?: Array<{
      id: string;
      name: string;
    }>;
  };
}

interface Playlist {
  id: string;
  name: string;
  description: string | null;
  itemCount: number;
  createdAt: number;
  updatedAt: number;
  items: PlaylistItem[];
}

// Titles that Core did not give are named here, in the page's language.
const titledScene = (scene: PlaylistItem['scene']): PlaylistItem['scene'] =>
  scene.unavailable || !scene.title
    ? { ...scene, title: scene.unavailable ? t`Unavailable scene` : t`Untitled` }
    : scene;

// The message sits above the list; a change can fail far below it.
const revealMessage = (box: HTMLElement | null) => box?.scrollIntoView?.({ block: 'nearest' });

const DeleteConfirmDialog: React.FC<{
  isOpen: boolean;
  playlistName: string;
  onDelete: () => void;
  onClose: () => void;
}> = ({ isOpen, playlistName, onDelete, onClose }) => {
  const { containerRef } = useFocusTrap(isOpen, onClose);

  if (!isOpen) return null;

  return (
    <div className="dialog-enter-backdrop animate-fade-in fixed inset-0 bg-noir-950/80 flex items-center justify-center z-50 p-4">
      <div
        ref={containerRef}
        role="alertdialog"
        aria-modal="true"
        aria-label={t`Delete list confirmation`}
        className="dialog-enter-surface animate-fade-in bg-noir-800 rounded-lg p-6 w-full max-w-md"
      >
        <h2 className="text-xl font-bold text-pearl-50 mb-4">{t`Delete List`}</h2>
        <p className="text-pearl-300 mb-6">
          {t`Are you sure you want to delete “`}
          {playlistName}
          {t`”? This action cannot be undone.`}
        </p>
        <div className="flex justify-end gap-3">
          <button
            onClick={onClose}
            className="px-4 py-2 text-pearl-400 hover:text-pearl-50 transition-colors"
          >
            {t`Cancel`}
          </button>
          <button
            onClick={onDelete}
            className="px-4 py-2 bg-crimson-600 hover:bg-crimson-700 text-pearl-50 rounded transition-colors"
          >
            {t`Delete`}
          </button>
        </div>
      </div>
    </div>
  );
};

const PlaylistDetail: React.FC = () => {
  const { id = '' } = useParams({ strict: false });
  const { isAuthenticated, isLoading: authLoading } = useSessionAuth();
  const account = useAccountKey();
  const { thumbnailSize } = useSettings();
  const navigate = useNavigate();

  const queryClient = useQueryClient();
  const {
    data: queryPlaylist,
    error: playlistError,
    isLoading: loading,
  } = useQuery({
    ...playlistQueryOptions(id || '', account),
    enabled: Boolean(id && isAuthenticated && !authLoading),
  });
  const playlist = queryPlaylist as Playlist | undefined;
  // Unavailable Entries keep their place in the list but name no scene to play.
  const playableItems = React.useMemo(
    () =>
      (playlist?.items ?? []).flatMap((item) =>
        item.sceneId ? [{ ...item, sceneId: item.sceneId }] : []
      ),
    [playlist?.items]
  );
  const [clipList, setClipList] = useState<string>();
  const clips = React.useMemo(
    () =>
      queryPlaylist?.items.flatMap(({ sceneId, scene }) =>
        sceneId && scene.hasVerticalClip && scene.libraryId
          ? [{ id: sceneId, libraryId: scene.libraryId, title: scene.title }]
          : []
      ) ?? [],
    [queryPlaylist]
  );
  const playlistContinuationQuery = useQuery({
    queryKey: queryKeys.playlistContinuation(
      account,
      playlist?.id,
      playableItems.map((item) => item.sceneId)
    ),
    queryFn: () => resolvePlaylistContinuationItems(playableItems, resolveCanonicalSceneAlias),
    enabled: playableItems.length > 0,
  });
  const [actionError, setActionError] = useState<string | null>(null);

  // Edit mode
  const [isEditing, setIsEditing] = useState(false);
  const [editName, setEditName] = useState('');
  const [editDescription, setEditDescription] = useState('');

  // Drag and drop reordering
  const [draggedItem, setDraggedItem] = useState<string | null>(null);
  const [dragOverItem, setDragOverItem] = useState<string | null>(null);

  // Delete confirmation
  const [showDeleteConfirm, setShowDeleteConfirm] = useState(false);
  const [itemToRemove, setItemToRemove] = useState<string | null>(null);

  const updatePlaylistMutation = useMutation({
    mutationFn: ({
      playlistId,
      name,
      description,
    }: {
      playlistId: string;
      name: string;
      description: string | null;
    }) => updatePlaylist(playlistId, { name, description }),
    onMutate: () => setActionError(null),
    onSuccess: async (_, variables) => {
      setIsEditing(false);
      await invalidatePlaylistCaches(queryClient, variables.playlistId);
    },
    onError: (error) => {
      setActionError(t`Couldn’t save your changes — try again`);
      console.error('Error updating playlist:', error);
    },
  });

  const deletePlaylistMutation = useMutation({
    mutationFn: deletePlaylistRequest,
    onMutate: () => setActionError(null),
    onSuccess: async (__, playlistId) => {
      await invalidatePlaylistCaches(queryClient, playlistId);
      navigate({ to: '/playlists' });
    },
    onError: (error) => {
      setShowDeleteConfirm(false);
      setActionError(t`Couldn’t delete this list — try again`);
      console.error('Error deleting playlist:', error);
    },
  });

  const removeItemMutation = useMutation({
    mutationFn: ({ playlistId, itemId }: { playlistId: string; itemId: string }) =>
      removePlaylistItem(playlistId, itemId),
    onMutate: () => setActionError(null),
    onSuccess: async (_, variables) => {
      setItemToRemove(null);
      await invalidatePlaylistCaches(queryClient, variables.playlistId);
    },
    onError: (error) => {
      setActionError(t`Couldn’t remove this scene — try again`);
      console.error('Error removing item:', error);
    },
  });

  const reorderPlaylistMutation = useMutation({
    mutationFn: ({ playlistId, itemIds }: { playlistId: string; itemIds: string[] }) =>
      reorderPlaylistItems(playlistId, itemIds),
    onMutate: () => setActionError(null),
    onSuccess: async (_, variables) => {
      await invalidatePlaylistCaches(queryClient, variables.playlistId);
    },
    onError: async (error, variables) => {
      setActionError(t`Couldn’t save the new order — try again`);
      console.error('Error reordering items:', error);
      await invalidatePlaylistCaches(queryClient, variables.playlistId);
    },
  });

  const savePlaylist = () => {
    const name = editName.trim();
    if (playlist && name) {
      updatePlaylistMutation.mutate({
        playlistId: playlist.id,
        name,
        description: editDescription.trim() || null,
      });
    }
  };

  const startEditing = () => {
    if (!playlist) return;

    setEditName(playlist.name);
    setEditDescription(playlist.description || '');
    setIsEditing(true);
  };

  const deletePlaylist = () => {
    if (playlist) deletePlaylistMutation.mutate(playlist.id);
  };

  const removeItem = (itemId: string) => {
    if (playlist) removeItemMutation.mutate({ playlistId: playlist.id, itemId });
  };

  const missing = playlistError instanceof PlaylistMissingError;
  const loadError = playlistError && !missing ? t`Couldn’t load this list — try refreshing` : null;
  const saving = updatePlaylistMutation.isPending;

  const handleDragStart = (e: React.DragEvent, itemId: string) => {
    setDraggedItem(itemId);
    e.dataTransfer.effectAllowed = 'move';
  };

  const handleDragOver = (e: React.DragEvent, itemId: string) => {
    e.preventDefault();
    setDragOverItem(itemId);
  };

  const handleDragEnd = async () => {
    if (!playlist || !draggedItem || !dragOverItem || draggedItem === dragOverItem) {
      setDraggedItem(null);
      setDragOverItem(null);
      return;
    }

    // Calculate new order
    const items = [...playlist.items];
    const draggedIndex = items.findIndex((item) => item.id === draggedItem);
    const dropIndex = items.findIndex((item) => item.id === dragOverItem);

    if (draggedIndex === -1 || dropIndex === -1) {
      setDraggedItem(null);
      setDragOverItem(null);
      return;
    }

    // Reorder items
    const [removed] = items.splice(draggedIndex, 1);
    items.splice(dropIndex, 0, removed);

    // Keep every consumer responsive while the mutation is in flight.
    queryClient.setQueryData<PlaylistQueryData>(
      queryKeys.playlist(playlist.id, account),
      (current) =>
        current
          ? {
              ...current,
              items: items.map((item, index) => ({ ...item, position: index })),
            }
          : current
    );

    setDraggedItem(null);
    setDragOverItem(null);

    reorderPlaylistMutation.mutate({
      playlistId: playlist.id,
      itemIds: items.map((item) => item.id),
    });
  };

  const verticalList = clips.length > 0 && clips.length === playableItems.length;
  const getGridClasses = () => {
    if (verticalList) return posterGridClassName;
    switch (thumbnailSize) {
      case 'small':
        return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 xl:grid-cols-5 gap-3';
      case 'large':
        return 'grid grid-cols-1 md:grid-cols-2 lg:grid-cols-3 gap-3';
      default:
        return 'grid grid-cols-2 md:grid-cols-3 lg:grid-cols-4 gap-3';
    }
  };

  if (!isAuthenticated) {
    return (
      <div className="min-h-screen bg-noir-950 flex items-center justify-center">
        <div className="text-center">
          <h1 className="text-2xl font-bold text-pearl-50 mb-2">{t`Sign in required`}</h1>
          <p className="text-pearl-400">{t`Please sign in to view lists`}</p>
        </div>
      </div>
    );
  }

  if (loading) {
    return (
      <div className="min-h-screen bg-noir-950 flex justify-center items-center">
        <div className="animate-spin rounded-full h-12 w-12 border-b-2 border-crimson-500"></div>
      </div>
    );
  }

  if (loadError || missing || !playlist) {
    return (
      <div className="min-h-screen bg-noir-950">
        <div className="max-w-7xl mx-auto px-4 sm:px-6 lg:px-8 py-8">
          <Link
            to="/playlists"
            className="inline-flex items-center text-pearl-400 hover:text-pearl-50 mb-6"
          >
            <ChevronLeftIcon className="rtl:-scale-x-100 h-5 w-5 me-1" />
            {t`Back to Lists`}
          </Link>
          <div className="text-center py-16">
            <h1 className="text-2xl font-bold text-pearl-50 mb-2">
              {loadError || t`List not found`}
            </h1>
            {!loadError && (
              <p className="text-pearl-400">
                {t`The list you're looking for doesn't exist or has been deleted.`}
              </p>
            )}
          </div>
        </div>
      </div>
    );
  }

  return (
    <div className="min-h-screen bg-noir-950">
      <div className="max-w-7xl mx-auto px-4 sm:px-6 lg:px-8 py-8">
        {clipList === playlist.id && clips.length > 0 && (
          <React.Suspense fallback={<p role="status">{t`Loading player…`}</p>}>
            <ClipViewer items={clips} onClose={() => setClipList(undefined)} />
          </React.Suspense>
        )}
        {/* Back link */}
        <Link
          to="/playlists"
          className="inline-flex items-center text-pearl-400 hover:text-pearl-50 mb-6"
        >
          <ChevronLeftIcon className="rtl:-scale-x-100 h-5 w-5 me-1" />
          {t`Back to Lists`}
        </Link>

        {/* Delete Confirmation Modal */}
        <DeleteConfirmDialog
          isOpen={showDeleteConfirm}
          playlistName={playlist.name}
          onDelete={deletePlaylist}
          onClose={() => setShowDeleteConfirm(false)}
        />

        {/* Header */}
        <div className="mb-8">
          {isEditing ? (
            <div className="space-y-4">
              <input
                type="text"
                value={editName}
                onChange={(e) => setEditName(e.target.value)}
                className="w-full bg-noir-800 border border-noir-600 rounded px-4 py-2 text-2xl font-bold text-pearl-50 focus:outline-none focus:border-crimson-500"
                autoFocus
              />

              <textarea
                value={editDescription}
                onChange={(e) => setEditDescription(e.target.value)}
                placeholder={t`Add a description...`}
                rows={2}
                className="w-full bg-noir-800 border border-noir-600 rounded px-4 py-2 text-pearl-300 focus:outline-none focus:border-crimson-500 resize-none"
              />

              <div className="flex gap-3">
                <button
                  onClick={savePlaylist}
                  disabled={!editName.trim() || saving}
                  className="px-4 py-2 bg-crimson-600 hover:bg-crimson-700 disabled:bg-noir-600 disabled:cursor-not-allowed text-pearl-50 rounded transition-colors"
                >
                  {saving ? t`Saving…` : t`Save`}
                </button>
                <button
                  onClick={() => {
                    setActionError(null);
                    setIsEditing(false);
                    setEditName(playlist.name);
                    setEditDescription(playlist.description || '');
                  }}
                  className="px-4 py-2 text-pearl-400 hover:text-pearl-50 transition-colors"
                >
                  {t`Cancel`}
                </button>
              </div>
            </div>
          ) : (
            <div className="flex flex-wrap items-start justify-between gap-3">
              <div>
                <h1 className="text-3xl font-bold text-pearl-50 mb-2">{playlist.name}</h1>
                {playlist.description && (
                  <p className="text-pearl-400 mb-2">{playlist.description}</p>
                )}
                <p className="text-pearl-500 text-sm">
                  {plural(playlist.itemCount, { one: '# scene', other: '# scenes' })}
                </p>
              </div>

              <div className="flex flex-wrap items-center gap-2">
                {clips.length > 0 && (
                  <button
                    type="button"
                    onClick={() => setClipList(playlist.id)}
                    className="min-h-11 rounded-lg border border-noir-600 px-4 text-pearl-100 hover:bg-noir-800"
                  >
                    {t`Play verticals`}
                  </button>
                )}
                {playableItems.length > 0 && (
                  <Link
                    to="/scene/$id"
                    params={{ id: playableItems[0].sceneId }}
                    state={{ playingList: playlist.id }}
                    className="flex items-center gap-2 px-4 py-2 bg-crimson-600 hover:bg-crimson-700 text-pearl-50 rounded-lg transition-colors"
                  >
                    <PlayIcon className="h-5 w-5" />
                    {t`Play All`}
                  </Link>
                )}
                <button
                  onClick={startEditing}
                  className="p-2 text-pearl-400 hover:text-pearl-50 transition-colors"
                  title={t`Edit list`}
                >
                  <PencilIcon className="h-5 w-5" />
                </button>
                <button
                  onClick={() => setShowDeleteConfirm(true)}
                  className="p-2 text-pearl-400 hover:text-crimson-400 transition-colors"
                  title={t`Delete list`}
                >
                  <TrashIcon className="h-5 w-5" />
                </button>
              </div>
            </div>
          )}
        </div>

        {/* Error Message */}
        {actionError && (
          <div
            ref={revealMessage}
            role="alert"
            className="scroll-mt-24 bg-crimson-900/30 border border-crimson-700 rounded-lg p-4 mb-6 text-crimson-300"
          >
            {actionError}
          </div>
        )}

        {/* Empty State */}
        {playlist.items.length === 0 ? (
          <div className="text-center py-16 bg-noir-900/30 rounded-lg">
            <PlayIcon className="h-16 w-16 text-pearl-600 mx-auto mb-4" />
            <h2 className="text-xl font-bold text-pearl-50 mb-2">{t`No scenes yet`}</h2>
            <p className="text-pearl-400">{t`Add scenes to this list from any scene page`}</p>
          </div>
        ) : (
          /* Playlist Items */
          <div className={getGridClasses()}>
            {playlist.items.map((item) => (
              <div
                key={item.id}
                draggable
                onDragStart={(e) => handleDragStart(e, item.id)}
                onDragOver={(e) => handleDragOver(e, item.id)}
                onDragEnd={handleDragEnd}
                className={`relative group ${draggedItem === item.id ? 'opacity-50' : ''} ${
                  dragOverItem === item.id ? 'ring-2 ring-crimson-500' : ''
                }`}
              >
                {/* Drag handle */}
                <div className="absolute top-2 start-2 z-20 cursor-grab opacity-100 transition-opacity active:cursor-grabbing md:opacity-0 md:group-hover:opacity-100">
                  <div className="bg-noir-950/80 rounded-md p-1">
                    <Bars3Icon className="h-5 w-5 text-pearl-50" />
                  </div>
                </div>

                {/* Remove button */}
                {itemToRemove === item.id ? (
                  <div className="absolute top-2 end-2 z-20 flex items-center gap-1 bg-noir-950/80 rounded p-1">
                    <button
                      onClick={() => removeItem(item.id)}
                      className="px-2 py-1 bg-crimson-600 hover:bg-crimson-700 text-pearl-50 text-xs rounded"
                    >
                      {t`Remove`}
                    </button>
                    <button
                      onClick={() => setItemToRemove(null)}
                      className="p-1 text-pearl-400 hover:text-pearl-50"
                    >
                      <XMarkIcon className="h-4 w-4" />
                    </button>
                  </div>
                ) : (
                  <button
                    onClick={() => setItemToRemove(item.id)}
                    className="absolute top-2 end-2 z-20 rounded-md bg-noir-950/80 p-1 opacity-100 transition-opacity md:opacity-0 md:group-hover:opacity-100 md:focus-visible:opacity-100"
                    aria-label={t`Remove scene from list`}
                  >
                    <TrashIcon className="h-4 w-4 text-pearl-400 hover:text-crimson-400" />
                  </button>
                )}

                {item.sceneId ? (
                  <SceneCard
                    scene={titledScene(item.scene)}
                    verticalPoster={verticalList}
                    onOpen={() => {
                      const continuation = playlistContinuationQuery.data;
                      const current = continuation?.find(
                        (candidate) => candidate.sourceSceneId === item.sceneId
                      );
                      if (!continuation || !current) return;
                      saveCanonicalContinuation(continuation, current.canonicalSceneId);
                    }}
                  />
                ) : (
                  // An Unavailable Entry: the same unavailable card, but nothing to open.
                  <div inert>
                    <SceneCard scene={titledScene(item.scene)} showProgress={false} />
                  </div>
                )}
              </div>
            ))}
          </div>
        )}
      </div>
    </div>
  );
};

export default PlaylistDetail;
