// src/pages/sfw/SFWStarred.tsx
import React, { useMemo } from 'react';
import { useSessionHistory } from '../../../hooks/useSessionHistory';
import { useSFWSearch } from '../../../components/sfw/SFWContext';
import EmailRow from '../../../components/sfw/EmailRow';
import EmailList from '../../../components/sfw/EmailList';
import type { EmailRowScene } from '../../../components/sfw/EmailRow';
import { useFavorites } from '../../../hooks/useFavorites';
import { t } from '@lingui/core/macro';

const SFWStarred: React.FC = () => {
  const { history } = useSessionHistory();
  const { searchQuery } = useSFWSearch();
  const { favorites, addSceneFavorite, removeSceneFavorite } = useFavorites();
  const favoriteScenes = favorites.scenes;
  const favoriteSceneIds = useMemo(
    () => new Set(favoriteScenes.map((scene) => scene.id)),
    [favoriteScenes]
  );

  const scenes: EmailRowScene[] = useMemo(() => {
    const all: EmailRowScene[] = favoriteScenes.map((fav) => ({
      id: fav.id,
      libraryId: fav.libraryId,
      title: fav.title,
      createdAt: String(
        fav.addedAt ? new Date(fav.addedAt).toISOString() : new Date().toISOString()
      ),
      studio: fav.studio,
      performers: fav.performers,
      artworkUrl: fav.paths?.screenshot,
    }));

    if (!searchQuery) return all;
    const q = searchQuery.toLowerCase();
    return all.filter(
      (s) =>
        s.title?.toLowerCase().includes(q) ||
        s.studio?.name?.toLowerCase().includes(q) ||
        s.performers?.some((p) => p.name?.toLowerCase().includes(q))
    );
  }, [favoriteScenes, searchQuery]);

  const historyIds = useMemo(
    () =>
      new Set(
        history.map((h: { sceneId?: string; id?: string }) => h.sceneId || h.id).filter(Boolean)
      ),
    [history]
  );

  const handleToggleStar = (sceneId: string) => {
    const scene = scenes.find((s) => s.id === sceneId);
    if (!scene) return;
    if (favoriteSceneIds.has(sceneId)) {
      void removeSceneFavorite(sceneId).catch(() => console.warn('Star change failed'));
    } else {
      void addSceneFavorite({
        id: scene.id,
        libraryId: scene.libraryId,
        title: scene.title,
        studio: scene.studio ? { id: '', ...scene.studio } : undefined,
      }).catch(() => console.warn('Star change failed'));
    }
  };

  return (
    <EmailList
      totalCount={scenes.length}
      currentPage={1}
      pageSize={scenes.length || 1}
      folderLabel="Starred"
    >
      {scenes.length === 0 ? (
        <div className="flex flex-col items-center justify-center py-12 text-gray-400">
          <span className="text-sm">{t`No starred messages yet`}</span>
        </div>
      ) : (
        scenes.map((scene) => (
          <EmailRow
            key={scene.id}
            scene={scene}
            isRead={historyIds.has(scene.id)}
            isStarred={favoriteSceneIds.has(scene.id)}
            onToggleStar={handleToggleStar}
          />
        ))
      )}
    </EmailList>
  );
};

export default SFWStarred;
