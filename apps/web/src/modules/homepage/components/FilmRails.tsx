import React from 'react';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import { ChevronRightIcon } from '@heroicons/react/24/outline';
import type { FeedItem, Scene } from '../../../utils/recommendations';
import type { RecommendationFeedback } from '../../../platform/velvet/recommendationFeedbackSdk';
import SceneCard from '../../../components/SceneCard';
import { homeCardLayout, HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
import { homepageRecentPool } from '../homeFeedCore';
import { homeSection } from './HomeSection';

export function selectTitleRails({
  pageSize = 12,
  filmSize = pageSize,
  recommendations,
  candidates = [],
  excluded,
  continuing,
}: {
  pageSize?: number;
  filmSize?: number;
  recommendations: Scene[];
  candidates?: Scene[];
  excluded: ReadonlySet<string>;
  continuing: readonly { id: string }[];
}) {
  const railIds = new Set(excluded);
  for (const scene of continuing) railIds.add(scene.id);
  const recent = homepageRecentPool(candidates).sort((a, b) =>
    (b.created_at ?? '').localeCompare(a.created_at ?? '')
  );
  function select(type: 'film' | 'scene', limit: number) {
    const take = (pool: Scene[]) => {
      const items = new Map<string, Scene>();
      for (const scene of pool) {
        if ((scene.contentType ?? 'scene') !== type || railIds.has(scene.id)) continue;
        items.set(scene.id, scene);
        if (items.size === limit) break;
      }
      return [...items.values()];
    };
    const picks = take(recommendations);
    const columns = Math.ceil(limit / 3);
    const newest = picks.length < columns ? take(recent) : [];
    // Prefer a full new row over a stranded pick. Keep the pick in a small library.
    const useNew = !picks.length || newest.length >= columns;
    for (const item of useNew ? newest : picks) railIds.add(item.id);
    return useNew ? { picks: [], newest } : { picks, newest: [] };
  }
  const films = select('film', filmSize);
  const scenes = select('scene', pageSize);
  return {
    recommended: films.picks,
    scenes: scenes.picks,
    railIds,
    newFilms: films.newest,
    newScenes: scenes.newest,
  };
}

export function titleRail(
  title: string,
  items: (Scene & Pick<Partial<FeedItem>, 'feedReason'>)[],
  library: string,
  thumbnailSize: string,
  onRecommendationFeedback?: React.ComponentProps<typeof SceneCard>['onRecommendationFeedback'],
  wide = false,
  votes: readonly RecommendationFeedback[] = [],
  leading = 0
) {
  if (!items.length) return null;
  const layout = wide
    ? homeCardLayout(thumbnailSize)
    : 'grid-cols-2 gap-x-3 gap-y-5 min-[360px]:grid-cols-3 sm:gap-x-4 lg:grid-cols-4';
  return homeSection({
    title,
    action: (
      <Link
        to={items[0].contentType === 'film' ? '/films' : '/scenes'}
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
        {items.map((scene, index) => (
          <li key={scene.id} className="min-w-0">
            <SceneCard
              scene={scene}
              priority={index < leading ? 'high' : undefined}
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
