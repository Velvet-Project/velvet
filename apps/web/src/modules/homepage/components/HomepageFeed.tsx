import InternalLink from '../../../platform/router/InternalLink';
import type {
  RecommendationFeedback,
  RecommendationFeedbackCommand,
} from '../../user-data/recommendationFeedback';
import React from 'react';
import SceneCard from '../../../components/SceneCard';

import type { FeedItem } from '../../../utils/recommendations';
import { homeSection } from './HomeSection';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import LoadErrorState from '../../../components/LoadErrorState';
import { t } from '@lingui/core/macro';
import HomepageFeedSkeleton from './HomepageFeedSkeleton';
import { homeCardLayout } from '../../../app/pages/homepageRail';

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
  return sections;
};

const translateSectionLabel = (label: string | undefined): string | undefined => {
  if (!label) return label;

  const staticLabels: Record<string, string> = {
    'Watch again': t`Watch again`,
    'Performers You Might Like': t`Performers You Might Like`,
    'Hidden Gems': t`Hidden Gems`,
    Films: t`Films`,
    'Recently Added': t`Recently Added`,
    'Because You Watched': t`Because You Watched`,
    'More From Your Favorite Studios': t`More From Your Favorite Studios`,
    'Discover Something New': t`Discover Something New`,
  };
  return staticLabels[label] ?? label;
};

const administrationSection = (administration: string, section: string): string =>
  t`${administration} → ${section}`;

const HomepageFeed: React.FC<{
  onRecommendationFeedback?: (command: RecommendationFeedbackCommand) => void;
  recommendationFeedback?: readonly RecommendationFeedback[];
  thumbnailSize: string;
  columns?: number;
  prioritizeArtwork?: boolean;
  hasFilmRails?: boolean;
  visibleFeed: FeedItem[];
  isLoading: boolean;
  /** The libraries read failed; this is not the same as an empty filter result. */
  loadError?: boolean;
  onRetry?: () => void;
  /** The server has no libraries yet. */
  noLibraries?: boolean;
  isAdmin?: boolean;
}> = ({
  thumbnailSize,
  columns = 4,
  prioritizeArtwork = true,
  hasFilmRails = false,
  visibleFeed,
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
        title={t`The library could not be loaded.`}
        description={t`Check your connection and try again.`}
        retryLabel={t`Try again`}
        onRetry={() => onRetry?.()}
      />
    );
  }

  // Rows from an earlier filter or library never stand in for the active result.
  if (isLoading) {
    return <HomepageFeedSkeleton columns={columns} thumbnailSize={thumbnailSize} />;
  }

  if (noLibraries) {
    return (
      <div className="text-center py-24 text-pearl-400">
        <p className="text-lg">{t`No scenes yet`}</p>
        {isAdmin ? (
          <p className="text-sm mt-2">
            {t`Add a library in`}{' '}
            <InternalLink
              href="/admin#libraries"
              className="text-pearl-100 underline underline-offset-4 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >
              {administrationSection(t`Administration`, t`Library`)}
            </InternalLink>
          </p>
        ) : (
          <p className="text-sm mt-2">{t`Scenes will appear here once a library is set up.`}</p>
        )}
      </div>
    );
  }

  const leadingRowSize = prioritizeArtwork ? columns : 0;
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
