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
  mobile = false,
  recent,
  recommendations,
  excluded,
  continuing,
  feedback,
}: {
  mobile?: boolean;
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
      if (items.length === (mobile ? 6 : 8)) break;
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
  onRecommendationFeedback?: React.ComponentProps<typeof SceneCard>['onRecommendationFeedback'],
  wide = false
) {
  if (!films.length) return null;
  const columns = wide
    ? 'grid-cols-2 md:grid-cols-4'
    : thumbnailSize === 'small'
      ? 'grid-cols-2 min-[360px]:grid-cols-3 sm:grid-cols-6 md:grid-cols-4'
      : thumbnailSize === 'large'
        ? 'grid-cols-2 sm:grid-cols-3 md:grid-cols-2 lg:grid-cols-4'
        : 'grid-cols-2 min-[360px]:grid-cols-3 md:grid-cols-4';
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
      <ul className={`grid gap-x-3 gap-y-5 sm:gap-x-4 ${columns}`}>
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
