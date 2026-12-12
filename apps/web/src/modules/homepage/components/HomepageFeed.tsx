import type {
  RecommendationFeedback,
  RecommendationFeedbackCommand,
} from '../../user-data/recommendationFeedback';
import React from 'react';
import SceneCard from '../../../components/SceneCard';
import { feedSectionLabel } from '../../recommendations/feed';
import type { FeedItem } from '../../../utils/recommendations';
import { homeSection } from './HomeSection';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import LoadErrorState from '../../../components/LoadErrorState';
import { t } from '@lingui/core/macro';
import { homeCardLayout } from '../../../app/pages/homepageRail';

/** Cards in the widest first row; only these are likely above the fold on first paint. */
function getLeadingRowSize(thumbnailSize: string) {
  if (thumbnailSize === 'small') return 6;
  if (thumbnailSize === 'large') return 3;
  return 4;
}

const SKELETON_CARD_COUNT = 8;

interface FeedSection {
  key: string;
  label?: string;
  items: Array<{ item: FeedItem; index: number }>;
}

/** The feed split at its section breaks, each card keeping its place in the whole feed. */
const groupFeedSections = (feed: readonly FeedItem[]): FeedSection[] => {
  const sections: FeedSection[] = [];
  feed.forEach((item, index) => {
    if (item.sectionBreak || sections.length === 0) {
      sections.push({
        key: `section-${item.id}`,
        label: item.sectionBreak ? item.sectionLabel : undefined,
        items: [],
      });
    }
    sections[sections.length - 1].items.push({ item, index });
  });
  const shown = new Set<string>();
  for (const section of sections) {
    if (!section.label) continue;
    if (section.items.some(({ item }) => feedSectionLabel(item.feedReason) !== section.label))
      section.label = 'You Might Like';
    if (shown.has(section.label)) section.label = undefined;
    else shown.add(section.label);
  }
  return sections;
};

const translateSectionLabel = (label: string | undefined): string | undefined => {
  if (!label) return label;

  const staticLabels: Record<string, string> = {
    'Just Added': t`Just Added`,
    'Fresh Releases': t`Fresh Releases`,
    'Recently Released': t`Recently Released`,
    'New This Week': t`New This Week`,
    'Latest Drops': t`Latest Drops`,
    'Based on What You Watched': t`Based on What You Watched`,
    'Picked for You': t`Picked for You`,
    'You Might Enjoy': t`You Might Enjoy`,
    'You Might Like': t`You Might Like`,
    'Worth a Look': t`Worth a Look`,
    'Something Different': t`Something Different`,
    Explore: t`Explore`,
    'Trending Now': t`Trending Now`,
  };

  if (staticLabels[label]) return staticLabels[label];

  const dynamicPrefixes: Array<[prefix: string, translatedPrefix: string]> = [
    ['Fresh from ', t`Fresh from`],
    ['Latest from ', t`Latest from`],
    ['More from ', t`More from`],
    ['Just dropped by ', t`Just dropped by`],
    ['Because you follow ', t`Because you follow`],
    ['More with ', t`More with`],
    ['Featuring ', t`Featuring`],
    ['Because you watch ', t`Because you watch`],
  ];

  for (const [prefix, translatedPrefix] of dynamicPrefixes) {
    if (label.startsWith(prefix)) {
      return `${translatedPrefix} ${label.slice(prefix.length)}`;
    }
  }

  return label;
};

const HomepageFeed: React.FC<{
  onRecommendationFeedback?: (command: RecommendationFeedbackCommand) => void;
  recommendationFeedback?: readonly RecommendationFeedback[];
  thumbnailSize: string;
  hasFilmRails?: boolean;
  visibleFeed: FeedItem[];
  hasMoreFeed: boolean;
  sentinelRef: React.Ref<HTMLDivElement>;
  isLoading: boolean;
  /** The libraries read failed; this is not the same as an empty filter result. */
  loadError?: boolean;
  onRetry?: () => void;
  /** The server has no libraries yet. */
  noLibraries?: boolean;
  isAdmin?: boolean;
}> = ({
  thumbnailSize,
  hasFilmRails = false,
  visibleFeed,
  hasMoreFeed,
  sentinelRef,
  isLoading,
  loadError = false,
  onRetry,
  noLibraries = false,
  isAdmin = false,
  onRecommendationFeedback,
  recommendationFeedback = [],
}) => {
  const { locale } = useAppLocale();
  const translateLabel = React.useCallback(
    (label: string | undefined) => translateSectionLabel(label),
    [locale] // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  );
  const emptyTitle = React.useMemo(() => t`Nothing matches your current filters`, [locale]); // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  const emptyBody = React.useMemo(
    () => t`Try a different filter or content type.`,
    [locale] // eslint-disable-line react-hooks/exhaustive-deps -- locale refreshes Lingui macro output.
  );

  const gridClassName = `grid ${homeCardLayout(thumbnailSize)}`;

  if (loadError) {
    return (
      <LoadErrorState
        title={t`Your libraries could not be loaded.`}
        description={t`Check your connection and try again.`}
        retryLabel={t`Try again`}
        onRetry={() => onRetry?.()}
      />
    );
  }

  // Rows from an earlier filter or library never stand in for the active result.
  if (isLoading) {
    return (
      <div aria-busy="true" data-testid="homepage-feed-skeleton">
        <p role="status" className="sr-only">{t`Loading…`}</p>
        <div aria-hidden="true" className="motion-allowed:animate-pulse">
          <div className="pb-2">
            <div className="h-6 w-40 rounded bg-noir-800" />
          </div>
          <div className={gridClassName}>
            {Array.from({ length: SKELETON_CARD_COUNT }, (_, slot) => (
              <div key={slot}>
                <div className="aspect-video rounded-lg bg-noir-850" />
                <div className="mt-2 h-4 w-3/4 rounded bg-noir-850" />
              </div>
            ))}
          </div>
        </div>
      </div>
    );
  }

  if (noLibraries) {
    return (
      <div className="text-center py-24 text-pearl-400">
        <p className="text-lg">{t`No libraries yet`}</p>
        {isAdmin ? (
          <p className="text-sm mt-2">
            {t`Add a library in`}{' '}
            <a
              href="/admin#libraries"
              className="text-pearl-100 underline underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >
              {t`Administration → Libraries`}
            </a>
          </p>
        ) : (
          <p className="text-sm mt-2">{t`Scenes will appear here once a library is set up.`}</p>
        )}
      </div>
    );
  }

  const leadingRowSize = getLeadingRowSize(thumbnailSize);
  const firstSectionEnd = visibleFeed.findIndex((item, index) => index > 0 && item.sectionBreak);
  const leadingCount =
    firstSectionEnd === -1 ? leadingRowSize : Math.min(leadingRowSize, firstSectionEnd);
  // Each section break starts a Home row with its own header; cards before the
  // first break form a row without one.
  const sections = groupFeedSections(visibleFeed);

  return (
    <>
      {sections.map((section) =>
        homeSection({
          key: section.key,
          title: translateLabel(section.label),
          children: (
            <div className={gridClassName}>
              {section.items.map(({ item, index }) => (
                <SceneCard
                  compactPoster
                  key={`feed-${item.id}`}
                  landscape={item.contentType === 'film'}
                  scene={item}
                  priority={index < leadingCount ? 'high' : undefined}
                  feedReason={item.feedReason}
                  onRecommendationFeedback={onRecommendationFeedback}
                  recommendationFeedback={recommendationFeedback.find(
                    (row) =>
                      row.kind === 'scene' && row.id === item.id && row.libraryId === item.libraryId
                  )}
                />
              ))}
            </div>
          ),
        })
      )}

      {hasMoreFeed && (
        <div ref={sentinelRef} className="flex justify-center py-8">
          <p role="status" className="sr-only">{t`Loading…`}</p>
          <div
            aria-hidden="true"
            className="animate-spin rounded-full h-8 w-8 border-b-2 border-crimson-500"
          />
        </div>
      )}

      {!hasFilmRails && visibleFeed.length === 0 && (
        <div className="text-center py-24 text-pearl-400">
          <p className="text-lg">{emptyTitle}</p>
          <p className="text-sm mt-2">{emptyBody}</p>
        </div>
      )}
    </>
  );
};

export default HomepageFeed;
