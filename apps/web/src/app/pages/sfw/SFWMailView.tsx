// src/pages/sfw/SFWMailView.tsx
import React from 'react';
import { useParams } from '@tanstack/react-router';
import { useQuery } from '@tanstack/react-query';
import EmailReadingPane from '../../../components/sfw/EmailReadingPane';
import { getSceneView } from '../../../platform/velvet/catalogViewModels';
import { queryKeys } from '../../../platform/query/keys';
import { useFavorites } from '../../../hooks/useFavorites';
import { t } from '@lingui/core/macro';

const SFWMailView: React.FC = () => {
  const { id = '' } = useParams({ strict: false });
  const { isSceneFavorited, addSceneFavorite, removeSceneFavorite } = useFavorites();
  const { data: scene, isLoading: loading } = useQuery({
    queryKey: queryKeys.scene({ id, view: 'sfw-mail' }),
    queryFn: ({ signal }) => getSceneView(id, signal),
    enabled: !!id,
  });

  if (loading) {
    return (
      <div className="flex items-center justify-center h-full text-gray-400 text-sm">
        {t`Loading...`}
      </div>
    );
  }

  if (!scene) {
    return (
      <div className="flex items-center justify-center h-full text-gray-400 text-sm">
        {t`Message not found`}
      </div>
    );
  }

  const starred = isSceneFavorited(scene.id);
  const handleToggleStar = () => {
    if (starred) {
      void removeSceneFavorite(scene.id).catch(() => console.warn('Star change failed'));
    } else {
      void addSceneFavorite({
        id: scene.id,
        libraryId: scene.libraryId,
        title: scene.title,
        studio: scene.studio,
        performers: scene.performers,
        tags: scene.tags,
        paths: scene.artworkUrl ? { screenshot: scene.artworkUrl } : undefined,
        files: [{ duration: scene.durationSeconds }],
      }).catch(() => console.warn('Star change failed'));
    }
  };

  return (
    <EmailReadingPane
      key={scene.id}
      scene={scene}
      isStarred={starred}
      onToggleStar={handleToggleStar}
    />
  );
};

export default SFWMailView;
