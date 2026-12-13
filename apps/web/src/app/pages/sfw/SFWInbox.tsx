// src/pages/sfw/SFWInbox.tsx
import React, { useMemo } from 'react';
import { useQuery } from '@tanstack/react-query';
import { useSessionHistory } from '../../../hooks/useSessionHistory';
import { useSFWSearch } from '../../../components/sfw/SFWContext';
import EmailRow from '../../../components/sfw/EmailRow';
import EmailList from '../../../components/sfw/EmailList';
import type { EmailRowScene } from '../../../components/sfw/EmailRow';
import { listSceneViews } from '../../../platform/velvet/catalogViewModels';
import { queryKeys } from '../../../platform/query/keys';
import { useFavorites } from '../../../hooks/useFavorites';
import { t } from '@lingui/core/macro';

const SFWInbox: React.FC = () => {
  const { history } = useSessionHistory();
  const { searchQuery } = useSFWSearch();
  const { favorites, addSceneFavorite, removeSceneFavorite } = useFavorites();

  const { data, isLoading: loading } = useQuery({
    queryKey: queryKeys.scenes({ sort: 'date', direction: 'DESC', per_page: 50, page: 1 }),
    queryFn: ({ signal }) =>
      listSceneViews(null, undefined, signal).then((page) => ({
        findScenes: { count: page.total, scenes: page.scenes as EmailRowScene[] },
      })),
  });

  const scenes: EmailRowScene[] = useMemo(() => {
    const all: EmailRowScene[] = data?.findScenes?.scenes || [];
    if (!searchQuery) return all;
    const q = searchQuery.toLowerCase();
    return all.filter(
      (s) =>
        s.title?.toLowerCase().includes(q) ||
        s.studio?.name?.toLowerCase().includes(q) ||
        s.performers?.some((p) => p.name?.toLowerCase().includes(q))
    );
  }, [data, searchQuery]);

  const historyIds = useMemo(
    () =>
      new Set(
        history.map((h: { sceneId?: string; id?: string }) => h.sceneId || h.id).filter(Boolean)
      ),
    [history]
  );
  const favoriteSceneIds = useMemo(
    () => new Set(favorites.scenes.map((scene) => scene.id)),
    [favorites.scenes]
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
      totalCount={data?.findScenes?.count || 0}
      currentPage={1}
      pageSize={50}
      folderLabel="Primary"
    >
      {loading ? (
        <div className="flex items-center justify-center py-12 text-gray-400 text-sm">
          {t`Loading messages...`}
        </div>
      ) : scenes.length === 0 ? (
        <div className="flex flex-col items-center justify-center py-12 text-gray-400">
          <span className="text-sm">{t`No messages yet`}</span>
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

export default SFWInbox;
