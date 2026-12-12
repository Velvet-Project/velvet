import EntityCardActions from '../../../components/EntityCardActions';
import PolicyImage from '../../../components/PolicyImage';
import React from 'react';
import { Link } from '@tanstack/react-router';
import { ChevronRightIcon } from '@heroicons/react/24/outline';
import SceneCard from '../../../components/SceneCard';
import { getProxyPath } from '../../../utils/media';
import { HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
import { homeSection } from './HomeSection';
import HomepageScrollRail from './HomepageScrollRail';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import { t } from '@lingui/core/macro';

function getHomepageGridClasses(thumbnailSize: string) {
  if (thumbnailSize === 'small') return 'grid-cols-2 md:grid-cols-4 lg:grid-cols-6';
  if (thumbnailSize === 'large') return 'grid-cols-1 md:grid-cols-2 lg:grid-cols-3';
  return 'grid-cols-2 md:grid-cols-3 lg:grid-cols-4';
}

const translateFeaturedPerformerHeading = (heading: string): string => {
  const dynamicPrefixes: Array<[prefix: string, translatedPrefix: string]> = [
    ['Because you liked ', t`Because you liked`],
    ['Because you watch ', t`Because you watch`],
  ];

  for (const [prefix, translatedPrefix] of dynamicPrefixes) {
    if (heading.startsWith(prefix)) {
      return `${translatedPrefix} ${heading.slice(prefix.length)}`;
    }
  }

  return heading;
};

const HomepageRecommendationRail: React.FC<{
  libraryId?: string;
  recommendationMode: string;
  performerList: any[];
  featuredPerformer: any;
  featuredPerformerHeading: string;
  performerRailScenes: any[];
  thumbnailSize: string;
}> = ({
  libraryId,
  recommendationMode,
  performerList,
  featuredPerformer,
  featuredPerformerHeading,
  performerRailScenes,
  thumbnailSize,
}) => {
  const { locale } = useAppLocale();
  const performerHeading = React.useMemo(
    () => (recommendationMode !== 'off' ? t`Recommended Performers` : t`New Performers`),
    [locale, recommendationMode] // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  );
  const localizedFeaturedPerformerHeading = React.useMemo(
    () => translateFeaturedPerformerHeading(featuredPerformerHeading),
    [featuredPerformerHeading, locale] // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  );
  const viewAllLabel = React.useMemo(() => t`View All`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  const featuredPerformerName: string = featuredPerformer?.name ?? '';
  // One stable reason per rail keeps the memoized scene cards from re-rendering with the parent.
  const performerRailReason = React.useMemo(
    () => ({ type: 'performer_pick' as const, performerName: featuredPerformerName }),
    [featuredPerformerName]
  );
  const viewPerformerLabel = React.useMemo(() => t`View Performer`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.

  return (
    <>
      {performerList.length > 0 &&
        homeSection({
          title: performerHeading,
          action: (
            <Link to="/performers" className={HOMEPAGE_SECTION_ACTION_CLASS}>
              {viewAllLabel}
              <ChevronRightIcon className="h-3.5 w-3.5 rtl:-scale-x-100" aria-hidden="true" />
            </Link>
          ),
          children: (
            <HomepageScrollRail className="gap-4 [scrollbar-width:none]">
              {performerList.map((performer: any) => (
                <div
                  key={performer.id}
                  className="group relative flex-shrink-0 snap-start text-center"
                >
                  <Link to="/performer/$id" params={{ id: performer.id }} className="block">
                    <div className="w-16 h-16 sm:w-20 sm:h-20 rounded-full overflow-hidden border-2 border-transparent group-hover:border-pearl-400 transition-colors duration-150 mx-auto mb-2">
                      {performer.image_path ? (
                        <PolicyImage
                          src={getProxyPath(performer.image_path) || ''}
                          alt={performer.name}
                          className="w-full h-full object-cover"
                          loading="lazy"
                          decoding="async"
                        />
                      ) : (
                        <div className="w-full h-full bg-noir-800 flex items-center justify-center text-pearl-500 text-lg">
                          {performer.name?.charAt(0)}
                        </div>
                      )}
                    </div>
                    <span className="text-xs text-pearl-400 group-hover:text-pearl-200 transition-colors truncate block max-w-[80px]">
                      <bdi>{performer.name}</bdi>
                    </span>
                  </Link>
                  <EntityCardActions
                    kind="performer"
                    id={performer.id}
                    name={performer.name}
                    artwork={performer.image_path}
                    libraryId={performer.libraryId || libraryId}
                  />
                </div>
              ))}
            </HomepageScrollRail>
          ),
        })}

      {featuredPerformer &&
        performerRailScenes.length > 0 &&
        homeSection({
          title: localizedFeaturedPerformerHeading,
          action: (
            <Link
              to="/performer/$id"
              params={{ id: featuredPerformer.id }}
              className={HOMEPAGE_SECTION_ACTION_CLASS}
            >
              {viewPerformerLabel}
              <ChevronRightIcon className="h-3.5 w-3.5 rtl:-scale-x-100" aria-hidden="true" />
            </Link>
          ),
          children: (
            <div className={`grid gap-3 sm:gap-4 ${getHomepageGridClasses(thumbnailSize)}`}>
              {performerRailScenes.map((scene) => (
                <SceneCard
                  compactPoster
                  key={`performer-rail-${scene.id}`}
                  scene={scene}
                  feedReason={performerRailReason}
                />
              ))}
            </div>
          ),
        })}
    </>
  );
};

export default HomepageRecommendationRail;
