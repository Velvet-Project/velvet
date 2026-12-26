import type {
  RecommendationFeedback,
  RecommendationFeedbackCommand,
} from '../modules/user-data/recommendationFeedback';
import React from 'react';
import { VerticalPlayback } from '../modules/homepage/verticalPlayback';
import { isVerticalScene } from '../modules/browse/verticalVideo';
import { useClientPolicy } from '../app/context/ClientPolicyProvider';
import { useCollectionsAvailability } from '../app/context/CollectionsProvider';
import type { FeedReason } from '../utils/recommendations';
import { useFavorites } from '../hooks/useFavorites';
import type { FavoriteScene } from '../utils/favorites';
import CanonicalSceneCard from './CanonicalSceneCard';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import { summaryCardMedia } from '../platform/velvet/sceneCardMedia';
import { toCanonicalScene, type SceneCardScene } from './sceneCardScene';

interface SceneCardProps {
  scene: SceneCardScene | CanonicalSceneListItem;
  priority?: 'high' | 'low' | 'auto';
  showProgress?: boolean;
  landscape?: boolean;
  compactPoster?: boolean;
  verticalPoster?: boolean;
  feedReason?: FeedReason;
  onRecommendationFeedback?: (command: RecommendationFeedbackCommand) => void;
  recommendationFeedback?: RecommendationFeedback;
  onOpen?: (sceneId: string) => void;
  onWarmDetail?: React.ComponentProps<typeof CanonicalSceneCard>['onWarmDetail'];
  removeResume?: () => void;
}

const SceneCard: React.FC<SceneCardProps> = ({
  scene,
  priority = 'low',
  showProgress = true,
  landscape = false,
  compactPoster = false,
  verticalPoster,
  feedReason,
  onRecommendationFeedback,
  recommendationFeedback,
  onOpen,
  onWarmDetail,
  removeResume,
}) => {
  const playVertical = React.useContext(VerticalPlayback);
  const { imagesAllowed } = useClientPolicy();
  const { isSceneFavorited, addSceneFavorite, removeSceneFavorite } = useFavorites();
  const { available: collectionsEnabled } = useCollectionsAvailability();
  const favorited = collectionsEnabled && isSceneFavorited(scene.id);
  const canonicalScene = React.useMemo(
    () => ('artworkUrl' in scene ? scene : toCanonicalScene(scene)),
    [scene]
  );
  const handleFavoriteClick = React.useCallback(
    async (event: React.MouseEvent<HTMLButtonElement>) => {
      if ('artworkUrl' in scene) return;
      event.preventDefault();
      event.stopPropagation();

      if (favorited) {
        await removeSceneFavorite(scene.id);
        return;
      }

      const favoriteScene: Partial<FavoriteScene> = {
        id: scene.id,
        libraryId: scene.libraryId,
        title: scene.title || 'Untitled Scene',
        studio: scene.studio,
        releaseDate: scene.releaseDate,
        isVr: scene.isVr,
        projections: scene.projections,
        cardRendition: scene.cardRendition,
        width: scene.width,
        height: scene.height,
        performers: scene.performers,
        tags: scene.tags,
        ...summaryCardMedia(canonicalScene),
        files: scene.files
          ?.filter((file) => typeof file.duration === 'number')
          .map((file) => ({
            duration: file.duration as number,
            width: file.width,
            height: file.height,
          })),
      };

      await addSceneFavorite(favoriteScene);
    },
    [addSceneFavorite, canonicalScene, favorited, removeSceneFavorite, scene]
  );

  return (
    <CanonicalSceneCard
      scene={canonicalScene}
      onWarmDetail={onWarmDetail}
      onPlayVertical={
        playVertical && isVerticalScene(canonicalScene)
          ? () => playVertical(canonicalScene)
          : undefined
      }
      imagesAllowed={imagesAllowed}
      imagePriority={priority}
      feedReason={feedReason}
      onRecommendationFeedback={onRecommendationFeedback}
      recommendationFeedback={recommendationFeedback}
      showProgress={showProgress}
      landscape={landscape}
      compactPoster={compactPoster}
      verticalPoster={verticalPoster}
      favorited={favorited}
      collectionsEnabled={collectionsEnabled}
      onFavoriteClick={'artworkUrl' in scene ? undefined : handleFavoriteClick}
      onOpen={onOpen}
      removeResume={removeResume}
    />
  );
};

export default React.memo(SceneCard);
