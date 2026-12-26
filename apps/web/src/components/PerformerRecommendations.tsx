import { isVerticalScene } from '../modules/browse/verticalVideo';
import { useRecommendationFeedback } from '../modules/recommendations/useRecommendationFeedback';
import RecommendationFeedbackStatus from '../modules/recommendations/RecommendationFeedbackStatus';
import { applyRecommendationFeedback } from '../modules/user-data/recommendationFeedback';
import { filterScenesByExcludedEntities } from '../platform/settings/entityExclusions';
import { useSettings } from '../app/context/SettingsProvider';
import React from 'react';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import CanonicalSceneCard from './CanonicalSceneCard';
import { posterGridClassName, sceneGridClassName } from './sceneGridLayout';
import {
  listEntityRecommendations,
  recommendationReason,
} from '../platform/velvet/recommendationsSdk';
import { queryKeys } from '../platform/query/keys';
import { contentCategoryParameter } from '../utils/contentCategory';
import { saveCanonicalContinuation } from '../modules/playback/continuationStore';

interface PerformerRecommendationsProps {
  libraryId: string;
  performerId: string;
  video?: 'vr' | 'flat';
  imagesAllowed: boolean;
  isAdmin: boolean;
  /** The section's tab already names it; the heading stays for screen readers. */
  headingHidden?: boolean;
}

// One page of Core's ranked performer recommendations; Core never stores the viewer's choices.
const RECOMMENDATION_LIMIT = 24;

const PerformerRecommendations: React.FC<PerformerRecommendationsProps> = ({
  libraryId,
  performerId,
  video,
  imagesAllowed,
  isAdmin,
  headingHidden = false,
}) => {
  const feedback = useRecommendationFeedback();
  const { excludedEntities, contentCategory, vrFilter } = useSettings();
  // Core drops what the content category hides, so the page stays full.
  const category = contentCategoryParameter(contentCategory);
  const query = useQuery({
    queryKey: queryKeys.entityRecommendations(libraryId, performerId, video ?? 'all', category),
    queryFn: ({ signal }) =>
      listEntityRecommendations(
        libraryId,
        performerId,
        {
          limit: RECOMMENDATION_LIMIT,
          ...(video ? { video } : {}),
          ...(category ? { category } : {}),
        },
        signal
      ),
    staleTime: 60_000,
  });
  // Account exclusions and recommendation feedback stay in the browser.
  const scenes = applyRecommendationFeedback(
    filterScenesByExcludedEntities(
      (query.data?.items ?? [])
        .filter((item) => vrFilter !== 'clips' || isVerticalScene(item.scene))
        .map((item) => ({
          ...item.scene,
          studio: item.scene.studios[0],
          recommendationReason: recommendationReason(item, 'performer'),
        })),
      excludedEntities
    ),
    feedback.items
  );
  return (
    <>
      <h2 className={headingHidden ? 'sr-only' : 'text-xl font-semibold text-pearl-100'}>
        {t`Recommended`}
      </h2>
      <p className="mt-2 text-sm leading-6 text-pearl-400">{t`Discover scenes with shared co-stars, studios, or tags.`}</p>
      <RecommendationFeedbackStatus feedback={feedback} />
      {query.isPending ? (
        <p role="status" className="mt-5 text-sm text-pearl-500">{t`Loading…`}</p>
      ) : query.isError ? (
        <div className="mt-5">
          <p
            role="alert"
            className="text-sm text-pearl-400"
          >{t`Recommendations could not be loaded.`}</p>
          <button
            type="button"
            onClick={() => void query.refetch()}
            className="mt-2 min-h-[44px] rounded-md px-3 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
          >{t`Try again`}</button>
        </div>
      ) : scenes.length === 0 ? (
        <p className="mt-5 text-sm text-pearl-500">{t`No related recommendations are available yet.`}</p>
      ) : (
        <ul className={`mt-5 ${vrFilter === 'clips' ? posterGridClassName : sceneGridClassName}`}>
          {scenes.map((scene) => (
            <li key={scene.id} className="min-w-0">
              <CanonicalSceneCard
                verticalPoster={vrFilter === 'clips'}
                scene={scene}
                compactPoster
                feedReason={scene.recommendationReason}
                recommendationFeedback={feedback.items.find(
                  (row) =>
                    row.kind === 'scene' && row.id === scene.id && row.libraryId === scene.libraryId
                )}
                onRecommendationFeedback={
                  feedback.canChoose ? (command) => void feedback.update(command) : undefined
                }
                imagesAllowed={imagesAllowed}
                showUnorganizedStatus={isAdmin && scene.organized === false}
                onOpen={() =>
                  saveCanonicalContinuation(
                    scenes.map((item) => ({
                      canonicalSceneId: item.id,
                      availability: 'available',
                    })),
                    scene.id
                  )
                }
              />
            </li>
          ))}
        </ul>
      )}
    </>
  );
};

export default PerformerRecommendations;
