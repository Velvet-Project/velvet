import { useFilmLayout } from '../hooks/useFilmLayout';
import React from 'react';
import { useSettings } from '../app/context/SettingsProvider';
import { filterScenesByExcludedEntities } from '../platform/settings/entityExclusions';
import { useRecommendationFeedback } from '../modules/recommendations/useRecommendationFeedback';
import RecommendationFeedbackStatus from '../modules/recommendations/RecommendationFeedbackStatus';
import { applyRecommendationFeedback } from '../modules/user-data/recommendationFeedback';
import { queryKeys } from '../platform/query/keys';
import { useQuery } from '@tanstack/react-query';
import { t } from '@lingui/core/macro';
import { listRelatedScenes, recommendationReason } from '../platform/velvet/recommendationsSdk';
import CanonicalSceneCard from './CanonicalSceneCard';

const GRID_LIMIT = 12;

// Memoized: its props are ids and a flag, and the scene page re-renders on each of its reads.
function RelatedSceneRecommendations({
  libraryId,
  sceneId,
  imagesAllowed,
  isFilm = false,
}: {
  isFilm?: boolean;
  libraryId: string;
  sceneId: string;
  imagesAllowed: boolean;
}) {
  const { wide } = useFilmLayout();
  const feedback = useRecommendationFeedback();
  const { excludedEntities } = useSettings();
  // Core interleaves both types in rank order. Look at one bounded page for both grids.
  const limit = isFilm ? 100 : GRID_LIMIT;
  const query = useQuery({
    queryKey: queryKeys.relatedScenes(libraryId, sceneId, limit),
    queryFn: ({ signal }) => listRelatedScenes(libraryId, sceneId, { limit }, signal),
    staleTime: 60_000,
  });
  const items = applyRecommendationFeedback(
    filterScenesByExcludedEntities(
      (query.data?.items ?? []).map((item) => ({
        ...item.scene,
        studio: item.scene.studios[0],
        recommendationItem: item,
      })),
      excludedEntities
    ),
    feedback.items
  );
  // A recent or discovery fallback alone is not evidence of a connection to a film.
  const related = isFilm
    ? items.filter(({ recommendationItem }) =>
        recommendationItem.reasons.some(
          ({ code, entities }) => code.startsWith('shared_') && entities.length > 0
        )
      )
    : items;
  const films = isFilm
    ? related.filter(({ contentType }) => contentType === 'film').slice(0, GRID_LIMIT)
    : [];
  const scenes = related
    .filter(({ contentType }) => (contentType ?? 'scene') === 'scene')
    .slice(0, GRID_LIMIT);
  const showFilmsFirst = isFilm && (films.length > 0 || scenes.length === 0);
  const primary = showFilmsFirst ? films : scenes;
  const grid = (items: typeof primary, poster: boolean) =>
    items.length > 0 && (
      <ul
        className={
          poster && !wide
            ? 'mt-4 grid grid-cols-3 gap-x-3 gap-y-5 sm:grid-cols-4 sm:gap-x-4 md:grid-cols-3'
            : 'mt-4 grid grid-cols-2 gap-x-3 gap-y-6 sm:gap-x-4 lg:grid-cols-3 xl:grid-cols-4'
        }
      >
        {items.map(({ recommendationItem: item }) => (
          <li key={item.scene.id} className="min-w-0">
            <CanonicalSceneCard
              scene={item.scene}
              compactPoster={poster}
              showProgress={!poster}
              imagesAllowed={imagesAllowed}
              feedReason={recommendationReason(item)}
              recommendationFeedback={feedback.items.find(
                (row) =>
                  row.kind === 'scene' &&
                  row.id === item.scene.id &&
                  row.libraryId === item.scene.libraryId
              )}
              onRecommendationFeedback={
                feedback.canChoose ? (command) => void feedback.update(command) : undefined
              }
            />
          </li>
        ))}
      </ul>
    );
  const heading = showFilmsFirst ? t`Related films` : t`Related scenes`;
  return (
    <>
      <section aria-label={heading} className="pt-2">
        <h2 className="text-xl font-semibold text-pearl-50 sm:text-2xl">{heading}</h2>
        <RecommendationFeedbackStatus feedback={feedback} />
        {query.isPending ? (
          <p role="status" className="mt-4 text-sm text-pearl-400">{t`Loading…`}</p>
        ) : query.isError ? (
          <div role="alert" className="mt-4 text-sm text-pearl-400">
            <p>{t`Recommendations could not be loaded.`}</p>
            <button
              type="button"
              className="mt-2 min-h-[44px] rounded-md px-3 text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400"
              onClick={() => void query.refetch()}
            >{t`Try again`}</button>
          </div>
        ) : (
          grid(primary, showFilmsFirst)
        )}
        {query.isSuccess && primary.length === 0 && (
          <p className="mt-4 text-sm text-pearl-400">{t`No related recommendations are available yet.`}</p>
        )}
      </section>
      {query.isSuccess && films.length > 0 && scenes.length > 0 && (
        <section aria-label={t`Related scenes`} className="pt-2">
          <h2 className="text-xl font-semibold text-pearl-50 sm:text-2xl">{t`Related scenes`}</h2>
          {grid(scenes, false)}
        </section>
      )}
    </>
  );
}

export default React.memo(RelatedSceneRecommendations);
