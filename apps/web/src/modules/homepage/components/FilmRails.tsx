import React from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import type { Scene } from '../../../utils/recommendations';
import type { RecommendationFeedback } from '../../../platform/velvet/recommendationFeedbackSdk';
import { applyRecommendationFeedback } from '../../recommendations/feedbackOrder';
import SceneCard from '../../../components/SceneCard';
import { HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
import { homeSection } from './HomeSection';

export function selectFilmRails({
  recent,
  recommendations,
  excluded,
  continuing,
  feedback,
}: {
  recent: Scene[];
  recommendations: Scene[];
  excluded: ReadonlySet<string>;
  continuing: readonly { id: string }[];
  feedback: readonly RecommendationFeedback[];
}) {
  const railIds = new Set(excluded);
  const resumes = new Set(continuing.map((scene) => scene.id));
  const take = (pool: Scene[]) => {
    const items: Scene[] = [];
    for (const scene of pool) {
      if (scene.contentType !== 'film' || railIds.has(scene.id) || resumes.has(scene.id)) continue;
      items.push(scene);
      railIds.add(scene.id);
      if (items.length === 8) break;
    }
    return items;
  };
  const recommended = take(recommendations);
  const latest = take(
    applyRecommendationFeedback(recent, feedback).sort((a, b) =>
      (b.created_at ?? '').localeCompare(a.created_at ?? '')
    )
  );
  return { recent: latest, recommended, railIds };
}

export function filmRail(
  title: string,
  films: Scene[],
  library: string,
  thumbnailSize: string,
  onRecommendationFeedback?: React.ComponentProps<typeof SceneCard>['onRecommendationFeedback']
) {
  if (!films.length) return null;
  const columns =
    thumbnailSize === 'small'
      ? 'grid-cols-4 sm:grid-cols-6 md:grid-cols-8'
      : thumbnailSize === 'large'
        ? 'grid-cols-2 sm:grid-cols-4 lg:grid-cols-6 xl:grid-cols-8'
        : 'grid-cols-3 sm:grid-cols-4 md:grid-cols-6 lg:grid-cols-8';
  return homeSection({
    title,
    action: (
      <Link
        to="/films"
        search={{ library }}
        className={HOMEPAGE_SECTION_ACTION_CLASS}
      >{t`View all films`}</Link>
    ),
    children: (
      <ul data-film-grid className={`grid gap-x-3 gap-y-5 sm:gap-x-4 ${columns}`}>
        {films.map((scene) => (
          <li key={scene.id} className="min-w-0">
            <SceneCard
              scene={scene}
              onRecommendationFeedback={onRecommendationFeedback}
              compactPoster
              showProgress={false}
            />
          </li>
        ))}
      </ul>
    ),
  });
}
