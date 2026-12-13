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
  const take = (pool: Scene[], type: 'film' | 'scene' = 'film') => {
    const items: Scene[] = [];
    for (const scene of pool) {
      if ((scene.contentType ?? 'scene') !== type || railIds.has(scene.id)) continue;
      items.push(scene);
      railIds.add(scene.id);
      if (items.length === (type === 'film' ? filmSize : pageSize)) break;
    }
    return items;
  };
  const recommended = take(recommendations);
  const scenes = take(recommendations, 'scene');
  const recent =
    recommended.length && scenes.length
      ? []
      : homepageRecentPool(candidates).sort((a, b) =>
          (b.created_at ?? '').localeCompare(a.created_at ?? '')
        );
  return {
    recommended,
    scenes,
    railIds,
    newFilms: recommended.length ? [] : take(recent),
    newScenes: scenes.length ? [] : take(recent, 'scene'),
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
  leading = 0,
  sparse = false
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
        {sparse && (
          <li className="flex items-center justify-center">
            <Link
              to={items[0].contentType === 'film' ? '/films' : '/scenes'}
              search={{ library, sort: 'created_at', dir: 'desc' }}
              className="inline-flex min-h-[44px] items-center gap-1 text-sm text-crimson-300 hover:underline"
            >
              {items[0].contentType === 'film' ? t`New Films` : t`New Scenes`}
              <ChevronRightIcon aria-hidden="true" className="h-4 w-4 rtl:-scale-x-100" />
            </Link>
          </li>
        )}
      </ul>
    ),
  });
}
