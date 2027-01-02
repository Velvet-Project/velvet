import React, { useEffect } from 'react';
import { useInfiniteQuery } from '@tanstack/react-query';
import { Link } from '@tanstack/react-router';
import { t } from '@lingui/core/macro';
import { useSettings } from '../../../app/context/SettingsProvider';
import { useScopedClientPolicy } from '../../../app/context/ClientPolicyProvider';
import { HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
import { useOpenClip } from '../../../hooks/useOpenClip';
import { useRefreshUnwatched } from '../../../hooks/useRefreshUnwatched';
import { useSessionHistory } from '../../../hooks/useSessionHistory';
import { useSharedMediaQuery } from '../../../hooks/useSharedMediaQuery';
import CanonicalSceneCard from '../../../components/CanonicalSceneCard';
import {
  canonicalSceneBrowseRequest,
  canonicalScenesQueryOptions,
} from '../../browse/canonicalSceneBrowseQuery';
import { verticalVideoCandidates } from '../../browse/verticalVideo';
import { filterScenesByExcludedEntities } from '../../../platform/settings/entityExclusions';
import type { RecommendationFeedback } from '../../../platform/velvet/recommendationFeedbackSdk';
import { verticalGrid, verticalPlaceholder } from './verticalShelfLayout';
import { homeSection } from './HomeSection';

const ClipViewer = React.lazy(() => import('../../../app/pages/ClipViewer'));

interface Props {
  libraryId: string;
  displayed: ReadonlySet<string>;
  feed: readonly { id: string }[];
  feedback: readonly RecommendationFeedback[];
}

export default function VerticalShelf({ libraryId, feedback, ...shown }: Props) {
  const { contentCategory, watchedSceneVisibility, excludedEntities } = useSettings();
  const { history: watched } = useSessionHistory();
  const { clip, list, openClip, closeClip } = useOpenClip({ ...shown, history: watched });
  const { displayed, feed, history } = list;
  const { imagesAllowed } = useScopedClientPolicy(libraryId);
  const desktop = useSharedMediaQuery('(min-width: 1024px)');
  const request = canonicalSceneBrowseRequest(
    { orientation: 'portrait' },
    {
      isAdmin: false,
      vrFilter: 'clips',
      contentCategory,
      watchedSceneVisibility,
      excludedEntities,
    }
  );
  // What else changes the list, such as a new block, closes the viewer, as on Scenes.
  const scope = JSON.stringify([libraryId, request.sceneOptions]);
  useEffect(closeClip, [scope, closeClip]);
  const options = canonicalScenesQueryOptions(libraryId, request);
  const results = useInfiniteQuery(options);
  useRefreshUnwatched(
    request.sceneOptions.watched !== undefined && options.queryKey,
    clip !== undefined,
    watched.length === 0
  );
  const omit = new Set(displayed);
  for (const scene of feed) omit.add(scene.id);
  for (const row of feedback) {
    if (row.libraryId === libraryId && row.action === 'dismiss' && row.kind === 'scene')
      omit.add(row.id);
  }
  // The request leaves out only as many blocked and watched scenes as a read takes.
  if (watchedSceneVisibility === 'hide') for (const entry of history) omit.add(entry.id);
  const items = verticalVideoCandidates(
    filterScenesByExcludedEntities(
      results.data?.pages.flatMap((page) => page.items) ?? [],
      excludedEntities
    )
  ).filter((scene) => !omit.has(scene.id));
  if (results.isPending && results.isFetching) return verticalPlaceholder;
  if (!items.length) return null;
  return homeSection({
    title: t`Verticals`,
    action: (
      <Link
        to="/scenes"
        search={{ library: libraryId, orientation: 'portrait' }}
        className={HOMEPAGE_SECTION_ACTION_CLASS}
        aria-label={t`View all verticals`}
      >{t`View All`}</Link>
    ),
    children: (
      <>
        <ul className={verticalGrid}>
          {items.slice(0, desktop ? 5 : 4).map((scene) => (
            <li key={scene.id} className="min-w-0">
              <CanonicalSceneCard
                scene={scene}
                imagesAllowed={imagesAllowed}
                compactPoster
                onPlayVertical={(id) => openClip(id, scope)}
              />
            </li>
          ))}
        </ul>
        {clip?.scope === scope && (
          <React.Suspense fallback={<p role="status">{t`Loading player…`}</p>}>
            <ClipViewer
              initialId={clip.id}
              items={items}
              onClose={closeClip}
              pending={results.isFetching}
              hasNext={results.hasNextPage}
              nextFailed={results.isFetchNextPageError}
              loadNext={() => results.fetchNextPage({ cancelRefetch: false })}
            />
          </React.Suspense>
        )}
      </>
    ),
  });
}
