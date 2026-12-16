import { useFilmLayout } from '../hooks/useFilmLayout';
import React, { useState } from 'react';
import { Link } from '@tanstack/react-router';
import {
  listCanonicalScenes,
  type CanonicalSceneListItem,
  type CanonicalSceneListOptions,
} from '../platform/velvet/canonicalScenesSdk';
import { isVerticalScene } from '../modules/browse/verticalVideo';
import { canonicalVideoFilter } from '../utils/canonicalVideoFilter';
import { contentCategoryParameter } from '../utils/browseFilters';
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
const ROW_LIMIT = 4;
type Credit = { id: string; name: string };

function useCreditScenes(libraryId: string, kind: 'performer' | 'studio', id?: string) {
  const { vrFilter, contentCategory } = useSettings();
  const options: CanonicalSceneListOptions = {
    contentType: 'scene',
    countMode: 'page',
    limit: GRID_LIMIT,
    video: canonicalVideoFilter(vrFilter),
    ...(vrFilter === 'clips' ? { orientation: 'portrait' as const } : {}),
    category: contentCategoryParameter(contentCategory),
    ...(kind === 'performer' ? { performerId: [id ?? ''] } : { studioId: [id ?? ''] }),
  };
  return useQuery({
    queryKey: queryKeys.canonicalScenes(libraryId, undefined, { ...options, scope: 'credit' }),
    queryFn: ({ signal }) =>
      listCanonicalScenes(libraryId, null, undefined, signal, options, { priority: 'low' }),
    enabled: !!id,
    staleTime: 60_000,
    retry: false,
  });
}

function RelatedSceneRecommendations({
  libraryId,
  sceneId,
  imagesAllowed,
  isFilm = false,
  performers = [],
  studio,
}: {
  isFilm?: boolean;
  performers?: readonly Credit[];
  studio?: Credit;
  libraryId: string;
  sceneId: string;
  imagesAllowed: boolean;
}) {
  const { wide } = useFilmLayout();
  const feedback = useRecommendationFeedback();
  const { excludedEntities, vrFilter } = useSettings();
  const [selectedId, select] = useState<string>();
  const performer = isFilm
    ? undefined
    : (performers.find((person) => person.id === selectedId) ?? performers[0]);
  const byPerformer = useCreditScenes(libraryId, 'performer', performer?.id);
  const byStudio = useCreditScenes(libraryId, 'studio', isFilm ? undefined : studio?.id);
  // Core interleaves both types in rank order. Look at one bounded page for both grids.
  const limit = isFilm ? 100 : GRID_LIMIT;
  const query = useQuery({
    queryKey: queryKeys.relatedScenes(libraryId, sceneId, limit),
    queryFn: ({ signal }) => listRelatedScenes(libraryId, sceneId, { limit }, signal),
    staleTime: 60_000,
  });
  // Reserve only cards actually shown, in display order. Recompute when a chip changes.
  const shown = new Set([sceneId]);
  function take(candidates: CanonicalSceneListItem[], limit: number) {
    const visible = applyRecommendationFeedback(
      filterScenesByExcludedEntities(candidates, excludedEntities),
      feedback.items
    );
    const result = [];
    for (const scene of visible) {
      if (!isFilm && vrFilter === 'clips' && !isVerticalScene(scene)) continue;
      if (scene.libraryId !== libraryId || shown.has(scene.id)) continue;
      shown.add(scene.id);
      result.push(scene);
      if (result.length === limit) break;
    }
    return result;
  }
  const sceneOnly = (item: CanonicalSceneListItem) => (item.contentType ?? 'scene') === 'scene';
  const castScenes = take(
    (byPerformer.data?.items ?? []).filter(
      (scene) => sceneOnly(scene) && scene.performers.some((person) => person.id === performer?.id)
    ),
    ROW_LIMIT
  );
  const studioScenes = take(
    (byStudio.data?.items ?? []).filter(
      (scene) => sceneOnly(scene) && scene.studios.some((company) => company.id === studio?.id)
    ),
    ROW_LIMIT
  );
  const related = (query.data?.items ?? []).filter(
    (item) =>
      !isFilm ||
      item.reasons.some(({ code, entities }) => code.startsWith('shared_') && entities.length > 0)
  );
  const reasons = new Map(related.map((item) => [item.scene.id, recommendationReason(item)]));
  const candidates = related.map((item) => item.scene);
  const films = isFilm
    ? take(
        candidates.filter((scene) => scene.contentType === 'film'),
        GRID_LIMIT
      )
    : [];
  const scenes = take(candidates.filter(sceneOnly), GRID_LIMIT);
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
        {items.map((scene) => (
          <li key={scene.id} className="min-w-0">
            <CanonicalSceneCard
              scene={scene}
              compactPoster
              showProgress={!poster}
              imagesAllowed={imagesAllowed}
              feedReason={reasons.get(scene.id)}
              recommendationFeedback={feedback.items.find(
                (row) =>
                  row.kind === 'scene' && row.id === scene.id && row.libraryId === scene.libraryId
              )}
              onRecommendationFeedback={
                feedback.canChoose ? (command) => void feedback.update(command) : undefined
              }
            />
          </li>
        ))}
      </ul>
    );
  function creditRow(
    credit: Credit,
    kind: 'performers' | 'studios',
    titles: CanonicalSceneListItem[]
  ) {
    const cast = kind === 'performers';
    const canSwitch = cast && performers.length > 1;
    if (!titles.length && !canSwitch) return null;
    const name = credit.name;
    const title = cast ? t`More with ${name}` : t`More from ${name}`;
    return (
      <section aria-label={title} className="pt-2">
        <div className="flex items-center justify-between gap-3">
          <h2 className="min-w-0 break-words text-xl font-semibold text-pearl-50 sm:text-2xl">
            {canSwitch ? (
              <select
                aria-label={t`Performers`}
                value={credit.id}
                onChange={(event) => select(event.currentTarget.value)}
                className="min-h-11 max-w-full truncate rounded-md bg-noir-950 text-inherit hover:text-crimson-300 focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {performers.map(({ id, name }) => (
                  <option key={id} value={id}>{t`More with ${name}`}</option>
                ))}
              </select>
            ) : (
              title
            )}
          </h2>
          <Link
            to="/scenes"
            search={{ library: libraryId, [kind]: credit.id }}
            className="inline-flex min-h-11 shrink-0 items-center text-sm font-medium text-crimson-300 hover:underline"
          >{t`View All`}</Link>
        </div>
        {canSwitch && !titles.length && (
          <p role="status" className="text-sm text-pearl-400">
            {byPerformer.isFetching
              ? t`Loading…`
              : byPerformer.isError
                ? t`Unable to load scenes.`
                : t`No other scenes found.`}
          </p>
        )}
        {grid(titles, false)}
      </section>
    );
  }
  const heading = showFilmsFirst ? t`Related films` : t`Related scenes`;
  return (
    <>
      {performer && creditRow(performer, 'performers', castScenes)}
      {!isFilm && studio && creditRow(studio, 'studios', studioScenes)}
      {(isFilm || primary.length > 0 || query.isPending || query.isError) && (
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
      )}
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
