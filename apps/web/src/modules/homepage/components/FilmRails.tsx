import React from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import { ChevronRightIcon } from '@heroicons/react/24/outline';
import type { FeedItem, Scene } from '../../../utils/recommendations';
import type { RecommendationFeedback } from '../../../platform/velvet/recommendationFeedbackSdk';
import { applyRecommendationFeedback } from '../../recommendations/feedbackOrder';
import SceneCard from '../../../components/SceneCard';
import { homeCardLayout, HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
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
  films: (Scene & Pick<Partial<FeedItem>, 'feedReason'>)[],
  library: string,
  thumbnailSize: string,
  onRecommendationFeedback?: React.ComponentProps<typeof SceneCard>['onRecommendationFeedback'],
  wide = false,
  votes: readonly RecommendationFeedback[] = []
) {
  if (!films.length) return null;
  const layout = wide
    ? homeCardLayout(thumbnailSize)
    : 'grid-cols-2 gap-x-3 gap-y-5 min-[360px]:grid-cols-3 sm:gap-x-4 lg:grid-cols-4';
  return homeSection({
    title,
    action: (
      <Link
        to="/films"
        search={{ library }}
        className={HOMEPAGE_SECTION_ACTION_CLASS}
        aria-label={t`View All` + ' · ' + title}
      >
        {t`View All`}
        <ChevronRightIcon className="h-3.5 w-3.5 rtl:-scale-x-100" aria-hidden="true" />
      </Link>
    ),
    children: (
      <ul className={`grid ${layout}`}>
        {films.map((scene) => (
          <li key={scene.id} className="min-w-0">
            <SceneCard
              scene={scene}
              feedReason={scene.feedReason}
              recommendationFeedback={votes.find(
                (row) =>
                  row.kind === 'scene' && row.id === scene.id && row.libraryId === scene.libraryId
              )}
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

export function distributeFilmPicks(feed: FeedItem[], picks: FeedItem[], columns: number) {
  if (!feed.length || !picks.length || picks.length >= columns) return { feed, picks };
  const mixed = feed.slice();
  picks.forEach((pick, i) => {
    const at = Math.min((i + 1) * 5 + i, mixed.length);
    mixed.splice(at, 0, pick);
    for (let j = at - 1; j >= 0; j--) {
      if (mixed[j].sectionBreak || j === 0) {
        mixed[j] = { ...mixed[j], sectionBreak: true, sectionLabel: 'You Might Like' };
        break;
      }
    }
  });
  return { feed: mixed, picks: [] };
}
