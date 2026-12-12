import React from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import type { Scene } from '../../../utils/recommendations';
import type { RecommendationFeedback } from '../../../platform/velvet/recommendationFeedbackSdk';
import { applyRecommendationFeedback } from '../../recommendations/feedbackOrder';
import SceneCard from '../../../components/SceneCard';
import {
  getHomepageGridClasses,
  homepageRailWidth,
  HOMEPAGE_SECTION_ACTION_CLASS,
} from '../../../app/pages/homepageRail';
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
    ? getHomepageGridClasses(thumbnailSize)
    : thumbnailSize === 'large'
      ? 'md:grid-cols-2 lg:grid-cols-4'
      : 'md:grid-cols-4';
  const cardWidth = wide ? homepageRailWidth(thumbnailSize) : 'w-[clamp(112px,36%,180px)]';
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
      <ul
        className={`flex snap-x snap-proximity gap-x-3 gap-y-5 overflow-x-auto sm:gap-x-4 md:grid md:overflow-visible ${columns}`}
      >
        {films.map((scene) => (
          <li key={scene.id} className={`min-w-0 shrink-0 snap-start md:w-auto ${cardWidth}`}>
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
