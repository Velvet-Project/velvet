import { useQuery } from '@tanstack/react-query';
import { useClientPolicy } from '../../../app/context/ClientPolicyProvider';
import { catalogArtworkQuery } from '../../../platform/velvet/catalogArtworkQueries';
import PolicyImage from '../../../components/PolicyImage';
import React from 'react';
import { Link } from '@tanstack/react-router';
import { ChevronRightIcon } from '@heroicons/react/24/outline';
import SceneCard from '../../../components/SceneCard';
import { getProxyPath } from '../../../utils/media';
import { homeCardLayout, HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
import { homeSection } from './HomeSection';
import HomepageScrollRail from './HomepageScrollRail';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import { t } from '@lingui/core/macro';

function Portrait({ name, path }: { name: string; path?: string }) {
  const [failed, setFailed] = React.useState<string>();
  if (path && path !== failed)
    return (
      <PolicyImage
        src={getProxyPath(path) || ''}
        alt={name}
        onError={() => setFailed(path)}
        className="h-full w-full object-cover"
        loading="lazy"
        decoding="async"
      />
    );
  const parts = name.trim().split(/\s+/u);
  const initials = [parts[0], parts.length > 1 ? parts.at(-1) : '']
    .map((part) => Array.from(part ?? '')[0])
    .join('')
    .toUpperCase();
  return (
    <span
      aria-hidden="true"
      className="flex h-full w-full items-center justify-center bg-crimson-500/15 text-base font-medium text-crimson-200"
    >
      {initials}
    </span>
  );
}

function WatchedPortrait({ id, name, libraryId }: { id: string; name: string; libraryId: string }) {
  const ref = React.useRef<HTMLSpanElement>(null);
  const [visible, setVisible] = React.useState(false);
  const { imagesAllowed } = useClientPolicy();
  React.useEffect(() => {
    if (!window.IntersectionObserver) {
      setVisible(true);
      return;
    }
    const observer = new IntersectionObserver((entries) => {
      if (entries.some((entry) => entry.isIntersecting)) {
        setVisible(true);
        observer.disconnect();
      }
    });
    observer.observe(ref.current!);
    return () => observer.disconnect();
  }, []);
  const { data } = useQuery({
    ...catalogArtworkQuery(
      { libraryId, targetKind: 'performer', targetId: id, role: 'portrait' },
      'low'
    ),
    enabled: visible && imagesAllowed,
    staleTime: 300000,
    retry: false,
    refetchInterval: false,
  });
  return (
    <span className="block h-full w-full" ref={ref}>
      <Portrait name={name} path={data?.status === 'ready' ? data.url : undefined} />
    </span>
  );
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
  children?: React.ReactNode;
  recommendationMode: string;
  performerList: any[];
  featuredPerformer: any;
  featuredPerformerHeading: string;
  performerRailScenes: any[];
  thumbnailSize: string;
}> = ({
  children,
  recommendationMode,
  performerList,
  featuredPerformer,
  featuredPerformerHeading,
  performerRailScenes,
  thumbnailSize,
}) => {
  const { locale } = useAppLocale();
  const performerHeading = React.useMemo(
    () =>
      recommendationMode !== 'off' && performerList[0]?.reason
        ? t`Recommended Performers`
        : t`New Performers`,
    [locale, recommendationMode, performerList] // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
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
                      {performer.portraitLibraryId ? (
                        <WatchedPortrait
                          id={performer.id}
                          name={performer.name}
                          libraryId={performer.portraitLibraryId}
                        />
                      ) : (
                        <Portrait name={performer.name} path={performer.image_path} />
                      )}
                    </div>
                    <span className="text-xs text-pearl-400 group-hover:text-pearl-200 transition-colors truncate block max-w-[80px]">
                      <bdi>{performer.name}</bdi>
                    </span>
                  </Link>
                </div>
              ))}
            </HomepageScrollRail>
          ),
        })}

      {children}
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
            <div className={`grid ${homeCardLayout(thumbnailSize)}`}>
              {performerRailScenes.map((scene) => (
                <SceneCard
                  compactPoster
                  landscape={scene.contentType === 'film'}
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
