import React from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import type { Scene } from '../../../utils/recommendations';
import type { RecommendationFeedback } from '../../../platform/velvet/recommendationFeedbackSdk';
import { applyRecommendationFeedback } from '../../recommendations/feedbackOrder';
import SceneCard from '../../../components/SceneCard';
import { HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
import { homeSection } from './HomeSection';
import HomepageScrollRail from './HomepageScrollRail';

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

export function filmRail(title: string, films: Scene[], library: string, thumbnailSize: string) {
  if (!films.length) return null;
  const width =
    thumbnailSize === 'small'
      ? 'basis-1/3 sm:basis-1/4 lg:basis-1/6'
      : thumbnailSize === 'large'
        ? 'basis-4/5 sm:basis-1/2 lg:basis-1/3'
        : 'basis-3/5 sm:basis-1/3 lg:basis-1/4';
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
      <HomepageScrollRail className="gap-3 sm:gap-4">
        {films.map((scene) => (
          <div key={scene.id} className={`min-w-0 shrink-0 snap-start ${width}`}>
            <SceneCard scene={scene} />
          </div>
        ))}
      </HomepageScrollRail>
    ),
  });
}
