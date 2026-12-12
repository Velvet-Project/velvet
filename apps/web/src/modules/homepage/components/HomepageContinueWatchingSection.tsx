import React from 'react';
import { Link } from '@tanstack/react-router';
import { Menu, MenuButton, MenuItem, MenuItems } from '@headlessui/react';
import { ChevronRightIcon, EllipsisHorizontalIcon } from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';

import { HOMEPAGE_SECTION_ACTION_CLASS } from '../../../app/pages/homepageRail';
import SceneCard from '../../../components/SceneCard';
import type { SceneCardScene } from '../../../components/sceneCardScene';
import type { CanonicalSceneListItem } from '../../../platform/velvet/canonicalScenesSdk';
import {
  DEFAULT_EXCLUDED_ENTITIES,
  filterScenesByExcludedEntities,
  type ExcludedEntities,
} from '../../../platform/settings/entityExclusions';
import type { ContentFilter, VRFilter } from '../../../types/filters';
import { filterContent, filterVRContent } from '../../../utils/contentCategory';
import { useAppLocale } from '../../../i18n/LinguiAppProvider';
import { HOME_CONTINUE_LIMIT } from '../../../platform/query/continueWatchingQueryOptions';
import { isPlaybackCompleted } from '../../playback/playbackProgressReporting';
import { SESSION_MODES } from '../../user-data/sessionMode';
import type { ViewingHistory } from '../../user-data/viewingHistory';
import { useHistorySceneSummaries } from '../../user-data/useHistorySceneSummaries';
import type { SceneWithPlaybackProgress } from '../homeFeed';
import { useContinueWatchingRemoval } from '../hooks/useContinueWatchingRemoval';
import { homeSection } from './HomeSection';
import HomepageScrollRail from './HomepageScrollRail';

const UserDataUnavailableNotice = React.lazy(() => import('./UserDataUnavailableNotice'));
const EMPTY_HISTORY: readonly ViewingHistory[] = [];
const EMPTY_IDS: ReadonlySet<string> = new Set();
const WATCH_AGAIN_LIMIT = 20;

function hasFinished(entry: ViewingHistory, historyStoredOnCore: boolean): boolean {
  const position = entry.watchDuration ?? 0;
  const duration = entry.totalDuration ?? entry.files?.[0]?.duration ?? 0;
  // History has no completed flag. Use the furthest recorded position with the corresponding
  // Continue rule: the user-data plugin drops points under 5 seconds from the end, and Web's
  // browser progress marks completion at 90%. Play count alone says nothing about completion.
  return historyStoredOnCore
    ? Number.isFinite(duration) &&
        duration > 0 &&
        Number.isFinite(position) &&
        position > 0 &&
        duration - position < 5
    : isPlaybackCompleted(position, duration);
}

function sceneRail<Scene extends SceneCardScene | CanonicalSceneListItem>(
  title: string,
  scenes: readonly Scene[],
  thumbnailSize: string,
  showProgress: boolean,
  actions?: (scene: Scene) => React.ReactNode
) {
  if (scenes.length === 0) return null;
  const width =
    thumbnailSize === 'small'
      ? 'basis-1/3 sm:basis-1/4 lg:basis-1/6'
      : thumbnailSize === 'large'
        ? 'basis-4/5 sm:basis-1/2 lg:basis-1/3'
        : 'basis-3/5 sm:basis-1/3 lg:basis-1/4';

  return homeSection({
    title,
    action: (
      <Link to="/collection" search={{ tab: 'history' }} className={HOMEPAGE_SECTION_ACTION_CLASS}>
        {t`View All`}
        <ChevronRightIcon className="h-3.5 w-3.5 rtl:-scale-x-100" aria-hidden="true" />
      </Link>
    ),
    children: (
      <HomepageScrollRail className="gap-3 sm:gap-4">
        {scenes.map((scene) => (
          <div key={scene.id} className={`min-w-0 shrink-0 snap-start ${width}`}>
            <SceneCard scene={scene} showProgress={showProgress} actions={actions?.(scene)} />
          </div>
        ))}
      </HomepageScrollRail>
    ),
  });
}

function ContinueWatchingMenu({
  title,
  pending,
  onRemove,
}: {
  title: string;
  pending: boolean;
  onRemove: () => void;
}) {
  return (
    <Menu as="div" className="relative">
      <MenuButton
        aria-label={t`Actions for ${title}`}
        disabled={pending}
        className="inline-flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md border border-noir-600 bg-noir-900/90 text-pearl-200 hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
      >
        <EllipsisHorizontalIcon className="h-5 w-5" aria-hidden="true" />
      </MenuButton>
      <MenuItems
        anchor="bottom end"
        className="z-50 w-max max-w-[calc(100vw-1rem)] rounded-md border border-noir-600 bg-noir-900 p-1 shadow-lg [--anchor-gap:4px] focus:outline-none"
      >
        <MenuItem>
          <button
            type="button"
            onClick={onRemove}
            className="block min-h-[44px] w-full rounded px-3 text-start text-sm text-pearl-100 data-[focus]:bg-noir-800"
          >
            {t`Remove from Continue Watching`}
          </button>
        </MenuItem>
      </MenuItems>
    </Menu>
  );
}

function WatchAgainRail({
  history,
  continuing,
  thumbnailSize,
  contentCategory,
  vrFilter,
  excludedEntities,
}: {
  history: readonly ViewingHistory[];
  continuing: ReadonlySet<string>;
  thumbnailSize: string;
  contentCategory: ContentFilter;
  vrFilter: VRFilter;
  excludedEntities: ExcludedEntities;
}) {
  const { summaries, loading } = useHistorySceneSummaries(history);
  if (loading) return null;

  const scenes: (ViewingHistory | CanonicalSceneListItem)[] = [];
  const displayed = new Set(continuing);
  for (const entry of history) {
    const scene = summaries ? summaries.get(entry.id) : entry;
    if (!scene || displayed.has(scene.id)) continue;
    displayed.add(scene.id);
    scenes.push(scene);
  }
  const visible = filterScenesByExcludedEntities(
    filterVRContent(filterContent(scenes, contentCategory), vrFilter),
    excludedEntities
  );
  return sceneRail(t`Watch again`, visible.slice(0, WATCH_AGAIN_LIMIT), thumbnailSize, false);
}

const HomepageContinueWatchingSection: React.FC<{
  recommendationMode: string;
  sessionMode: string;
  continueWatchingScenes: readonly SceneWithPlaybackProgress[];
  continueHide?: boolean;
  /** Every unfinished resume, including scenes below Continue's display threshold or past its cap. */
  resumingSceneIds?: ReadonlySet<string>;
  /** The account's available history, newest first. */
  personalHistory?: readonly ViewingHistory[];
  historyStoredOnCore?: boolean;
  thumbnailSize?: string;
  contentCategory?: ContentFilter;
  vrFilter?: VRFilter;
  excludedEntities?: ExcludedEntities;
  /** The server holds no Continue list for this sign-in. Browser history can still be present. */
  userDataUnavailable?: boolean;
  isAdmin?: boolean;
}> = ({
  recommendationMode,
  sessionMode,
  continueWatchingScenes,
  continueHide = false,
  resumingSceneIds = EMPTY_IDS,
  personalHistory = EMPTY_HISTORY,
  historyStoredOnCore = false,
  thumbnailSize = 'medium',
  contentCategory = 'all',
  vrFilter = 'all',
  excludedEntities = DEFAULT_EXCLUDED_ENTITIES,
  userDataUnavailable = false,
  isAdmin = false,
}) => {
  useAppLocale();
  const removal = useContinueWatchingRemoval();
  // A removed card takes its focused menu with it, so focus waits in the status area for Undo.
  const statusRef = React.useRef<HTMLDivElement>(null);
  const undoRef = React.useRef<HTMLButtonElement>(null);
  const [focusUndo, setFocusUndo] = React.useState(false);
  React.useEffect(() => {
    if (!focusUndo) return;
    if (removal.canUndo) undoRef.current?.focus();
    if (removal.canUndo || removal.error) setFocusUndo(false);
  }, [focusUndo, removal.canUndo, removal.error]);
  const eligible = recommendationMode !== 'off' && sessionMode !== SESSION_MODES.GHOST;
  const continuing = React.useMemo(
    () => new Set([...resumingSceneIds, ...continueWatchingScenes.map((scene) => scene.id)]),
    [continueWatchingScenes, resumingSceneIds]
  );
  const watchAgainScenes = React.useMemo(() => {
    if (!eligible || personalHistory.length === 0) return EMPTY_HISTORY;
    return personalHistory.filter(
      (entry) =>
        !entry.unavailable && !continuing.has(entry.id) && hasFinished(entry, historyStoredOnCore)
    );
  }, [eligible, personalHistory, continuing, historyStoredOnCore]);
  if (!eligible) return null;

  const actions = ({ title, libraryId, _playbackProgress }: SceneWithPlaybackProgress) =>
    continueHide && libraryId ? (
      <ContinueWatchingMenu
        title={title}
        pending={removal.pending}
        onRemove={() => {
          statusRef.current?.focus();
          setFocusUndo(true);
          void removal.remove(_playbackProgress.sceneId, libraryId);
        }}
      />
    ) : null;
  return (
    <>
      {continueHide && (
        <div
          ref={statusRef}
          tabIndex={-1}
          className="flex flex-wrap items-center gap-x-2 text-sm text-pearl-400 focus:outline-none"
        >
          <span role="status">{removal.canUndo && t`Removed from Continue Watching`}</span>
          {removal.canUndo && (
            <button
              ref={undoRef}
              type="button"
              onClick={() => void removal.undo()}
              disabled={removal.pending}
              className="min-h-[44px] px-2 text-pearl-100 underline underline-offset-4 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50"
            >
              {t`Undo`}
            </button>
          )}
          {removal.error && (
            <p role="alert" className="mb-3">
              {removal.error === 'remove'
                ? t`Could not remove this scene from Continue Watching.`
                : t`Could not restore this scene to Continue Watching.`}
            </p>
          )}
        </div>
      )}
      {userDataUnavailable ? (
        <React.Suspense fallback={null}>
          <UserDataUnavailableNotice isAdmin={isAdmin} />
        </React.Suspense>
      ) : null}
      {sceneRail(
        t`Continue watching`,
        continueWatchingScenes
          .slice(0, HOME_CONTINUE_LIMIT)
          .filter((scene) => scene.contentType !== 'film'),
        thumbnailSize,
        true,
        actions
      )}
      {sceneRail(
        t`Continue watching films`,
        continueWatchingScenes
          .slice(0, HOME_CONTINUE_LIMIT)
          .filter((scene) => scene.contentType === 'film'),
        thumbnailSize,
        true,
        actions
      )}
      {watchAgainScenes.length > 0 && (
        <WatchAgainRail
          history={watchAgainScenes}
          continuing={continuing}
          thumbnailSize={thumbnailSize}
          contentCategory={contentCategory}
          vrFilter={vrFilter}
          excludedEntities={excludedEntities}
        />
      )}
    </>
  );
};

export default HomepageContinueWatchingSection;
