import { getFormattingLocale } from '../../i18n/formattingLocale';
import React, { useCallback, useEffect, useMemo, useReducer, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';
import { Link, useLocation, useNavigate, useParams, useSearch } from '@tanstack/react-router';
import {
  skipToken,
  useMutation,
  useQueries,
  useQuery,
  useQueryClient,
} from '@tanstack/react-query';
import {
  ListBulletIcon,
  ArrowDownTrayIcon,
  BookmarkIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  ExclamationTriangleIcon,
  EllipsisHorizontalIcon,
  GlobeAltIcon,
  PencilSquareIcon,
} from '@heroicons/react/24/outline';

import { BookmarkIcon as SavedIcon } from '@heroicons/react/24/solid';
import { useCollectionsAvailability } from '../context/CollectionsProvider';
import { useFavorites } from '../../hooks/useFavorites';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { useSurface } from '../context/SurfaceProvider';
import { useAppLocale } from '../../i18n/LinguiAppProvider';
import { useMediaQuery } from '../../hooks/useMediaQuery';
import CanonicalPlaybackPlayer from '../../components/CanonicalPlaybackPlayer';
import { AUTO_VERSION } from '../../components/sceneVersionOptions';
import BackLink from '../../components/BackLink';
import { useBackOriginTitle } from '../../platform/router/backOriginTitles';
import PlayInVRHubLink from '../../modules/webxr/components/PlayInVRHubLink';
import { useVRHubEligible } from '../../modules/webxr/hooks/useVRHubApp';
import LoadErrorState from '../../components/LoadErrorState';
import PolicyImage from '../../components/PolicyImage';
import type { SceneEditValue } from '../../components/SceneEditDialog';
import PrivateRoute from '../../components/PrivateRoute';
import { useScopedClientPolicy } from '../context/ClientPolicyProvider';
import { hasAdminAccess, hasMediaDownloadAccess } from '../../platform/admin/access';
import { useReducedMotion } from '../../platform/velvet/webMotionPolicy';
import { resolveWebPresentationPolicy } from '../../platform/velvet/webPresentationPolicy';
import { useAccountKey } from '../../platform/query/accountQueries';
import {
  canonicalPlaybackOptions,
  externalPlaybackXRMode,
  isFlatPlaybackPresentation,
  readySeekThumbnailUrl,
  sceneUsesEquirectangularViewer,
  sceneVRView,
  selectCanonicalPlayback,
} from '../../platform/velvet/canonicalPlaybackSelection';
import {
  setSceneRelationships,
  updateCanonicalScene,
  type CanonicalScene,
  type CatalogEntity,
  type PlaybackPlan,
} from '../../platform/velvet/canonicalScenesSdk';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import {
  hoverPreviewAssetWaiting,
  stereoPreviewMayWait,
  useScrubberPriorityOnOpen,
} from '../../modules/scrubber-priority/useScrubberPriority';
import { getSessionMode, SESSION_MODES } from '../../modules/user-data/sessionMode';
import { userDataStatusQueryOptions } from '../../platform/velvet/userDataCapability';
import { listTimedActionCandidates } from '../../platform/velvet/timedActionsSdk';
import {
  deriveSceneSpecs,
  sceneResolutions,
  hasInteractiveScript,
  presentationLabel,
} from './sceneSpecs';
import {
  nextSectionStart,
  positionSections,
  scenePositions,
  sectionsPassed,
  type PositionGroup,
} from './scenePositions';
import { openSceneVersionPicker } from './sceneVersionPicker';
import {
  forgetVRLayoutRecheck,
  markVRLayoutRecheck,
  vrLayoutRecheckInterval,
} from './vrLayoutRecheck';
import {
  ClampedDescription,
  SceneCredits,
  SceneFeatureBadges,
  SceneSpecGrid,
  StarringLine,
} from './sceneDetailSections';
import { showsDirectorField } from './sceneCredits';
import { detailCardMedia } from '../../platform/velvet/detailCardMedia';
import { useSceneMiniPlayerHandoff } from './useSceneMiniPlayerHandoff';
import { useScenePlayerScrollDock } from './useScenePlayerScrollDock';
import ScenePlayerDock from '../../components/ScenePlayerDock';
import RelatedScenesLoader from '../../components/RelatedScenesLoader';
import {
  loadRelatedSceneRecommendations,
  peekRelatedSceneRecommendations,
} from '../../components/relatedScenesChunk';
import {
  clipRangeFromLoop,
  clipRangeFromSearch,
  loopFromClip,
  validateSceneRouteSearch,
  type ClipRange,
  type LoopRange,
  type LoopRequest,
} from '../../modules/clips/clipRange';
import { useClipsAvailable } from '../../platform/query/clipAvailability';
import type { Clip } from '../../platform/velvet/clipsSdk';
import { useScenePlayback } from '../../modules/playback/useScenePlayback';
import type { CoreResumeProtection } from '../../modules/playback/coreResumeProtection';
import { seekToChosenPosition } from '../../utils/playbackTrust';
import { resolveSavedCanonicalContinuation } from '../../modules/playback/continuationStore';
import type { PlaylistDetail } from '../../platform/query/playlistQueryOptions';
import { queryKeys } from '../../platform/query/keys';
import { titleRoute, titleEditRoute } from '../../platform/router/titleRoute';
import {
  catalogArtworkQuery,
  refreshSceneArtwork,
  sceneCoverTarget,
} from '../../platform/velvet/catalogArtworkQueries';
import {
  canonicalSceneQueryOptions,
  findCachedSceneListItem,
  isCanonicalSceneId,
  sceneIdentityQueryOptions,
  sceneRelationshipKinds,
  sceneRelationshipsQueryOptions,
} from '../../platform/velvet/canonicalSceneQueries';
import { usePersistentMiniPlayer } from '../context/PersistentMiniPlayerProvider';
import { useAppReadyWhen, useCompleteJourneyWhen } from '../../platform/performance/useJourney';
import { GENERATED_CONTENT_URL } from '../../platform/velvet/generatedAssetContent';
import { filmBackdrop, useSceneCoverDisplay } from '../../platform/velvet/sceneCoverDisplay';

// Admin editing code (the editor, metadata refresh, artwork and generation panels) loads only
// on the edit route, so viewers do not download it with the scene page.
const loadSceneMediaDetails = () => import('./SceneMediaDetails');
const CanonicalSceneEditor = React.lazy(() => {
  // Fetched in parallel, so the editor's Info tab does not wait for it.
  loadSceneMediaDetails().catch(() => undefined);
  return import('./CanonicalSceneEditor');
});
// Code that fails to load says so in the Info tab and leaves the rest of the editor working.
const SceneMediaDetails = React.lazy(() =>
  loadSceneMediaDetails().catch(() => ({ default: SceneMediaDetailsUnavailable }))
);
// Related scenes load beside the page rather than with it, starting as the page opens.
loadRelatedSceneRecommendations().catch(() => undefined);
// Saved clips load only for a person whose server stores them.
const ExternalPlaybackActions = React.lazy(
  () => import('../../components/ExternalPlaybackActions')
);
const SceneClips = React.lazy(() => import('../../components/SceneClips'));
const SaveClipDialog = React.lazy(() => import('../../components/SaveClipDialog'));
function SceneMediaDetailsUnavailable() {
  return (
    <p role="alert" className="text-sm text-crimson-300">{t`File details could not be loaded.`}</p>
  );
}
type PlaybackOption = ReturnType<typeof canonicalPlaybackOptions>[number];

/** The version the page shows: an Auto plan's while one plays the scene on Auto. */
const playedVersion = (
  plan: PlaybackPlan | null,
  sceneId: string,
  selectedRenditionId: string | undefined,
  selected: PlaybackOption | undefined
) => {
  const autoPlan = !selectedRenditionId && plan?.sceneId === sceneId ? plan : undefined;
  return {
    autoPlan,
    rendition: autoPlan?.rendition ?? selected?.rendition,
    presentation: autoPlan?.presentation ?? selected?.presentation,
  };
};

/** Everything the page reads from the played version, to tell plans that change it apart. */
const playedVersionKey = ({ rendition, presentation }: ReturnType<typeof playedVersion>) =>
  JSON.stringify([
    rendition?.id,
    rendition?.label,
    rendition?.durationMs,
    presentation?.kind,
    presentation?.projection,
    presentation?.stereoLayout,
    presentation?.horizontalFov,
  ]);

// One empty list, so the memoized credits section keeps its props.
const NO_CREDITS: NonNullable<CanonicalScene['credits']> = [];

interface CanonicalSceneDetailProps {
  requestedSceneId?: string;
}

declare module '@tanstack/react-router' {
  interface HistoryState {
    playingList?: string;
    sceneEditorPlayback?: { sceneId: string; renditionId: string; timestampMs: number };
  }
}

const sceneSiteIcons: Record<string, string> = {
  'ftvgirls.com': '/site-icons/ftvgirls.jpg',
  'indexxx.com': '/site-icons/indexxx.png',
  'thenude.com': '/site-icons/thenude.png',
  'theporndb.net': '/site-icons/theporndb.net.ico',
  'data18.com': '/site-icons/data18.com.ico',
  'tuxly.com': '/site-icons/tuxly.com.ico',
  'lovehairy.com': '/site-icons/lovehairy.com.png',
};

const ListChoices = React.lazy(() =>
  import('../../components/PersonalCardActions').then((m) => ({ default: m.ListChoices }))
);
const HistoryActions = React.lazy(() =>
  import('../../components/PersonalCardActions').then((m) => ({ default: m.HistoryActions }))
);
const ListDialog = React.lazy(() => import('../../components/ModalDialogShell'));
const SceneLists = React.memo(function SceneLists({ scene }: { scene: CanonicalScene }) {
  const [open, setOpen] = useState(false);
  const close = () => setOpen(false);
  return (
    <>
      <button
        type="button"
        className="inline-flex min-h-11 min-w-11 items-center justify-center gap-2 rounded-md px-2 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 sm:px-3"
        aria-label={t`Add to list`}
        title={t`Add to list`}
        onClick={() => setOpen(true)}
      >
        <ListBulletIcon className="h-5 w-5" />
        <span className="hidden sm:inline">{t`Add to list`}</span>
      </button>
      {open && (
        <React.Suspense fallback={<span role="status">{t`Loading…`}</span>}>
          <ListDialog
            isOpen
            title={t`Add to list`}
            subtitle={scene.title}
            closeLabel={t`Close`}
            onClose={close}
            closeOnBackdropClick
            maxWidthClass="max-w-md"
          >
            <ListChoices scene={{ id: scene.id, libraryId: scene.library.id }} close={close} />
          </ListDialog>
        </React.Suspense>
      )}
    </>
  );
});
const SceneBookmark = React.memo(function SceneBookmark({ scene }: { scene: CanonicalScene }) {
  const { isSceneFavorited, addSceneFavorite, removeSceneFavorite, isLoading } = useFavorites();
  const saved = isSceneFavorited(scene.id);
  const toggle = useMutation({
    mutationFn: () =>
      saved
        ? removeSceneFavorite(scene.id)
        : addSceneFavorite({
            id: scene.id,
            libraryId: scene.library.id,
            title: scene.title,
            releaseDate: scene.releaseDate,
            ...detailCardMedia(scene),
          }),
  });
  const label = saved ? t`Remove from collection` : t`Save to collection`;
  const Icon = saved ? SavedIcon : BookmarkIcon;
  return (
    <>
      <button
        type="button"
        aria-label={label}
        title={label}
        aria-pressed={saved}
        disabled={isLoading || toggle.isPending}
        onClick={() => toggle.mutate()}
        className="inline-flex min-h-11 min-w-11 items-center justify-center gap-2 rounded-md px-2 text-sm text-pearl-200 hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400 disabled:opacity-50 sm:px-3"
      >
        <Icon className={saved ? 'h-5 w-5 text-crimson-400' : 'h-5 w-5'} />
        <span className="hidden sm:inline">{saved ? t`Saved` : label}</span>
      </button>
      {toggle.isError && (
        <span
          role="alert"
          className="text-sm"
        >{t`Could not complete this action. Try again.`}</span>
      )}
    </>
  );
});

function sceneSiteLinks(urls: string[]) {
  const groups = new Map<string, Set<string>>();
  for (const raw of urls) {
    try {
      const url = new URL(raw);
      if (!['http:', 'https:'].includes(url.protocol)) continue;
      const host = url.hostname.replace(/^www\./, '');
      const group = groups.get(host) ?? new Set<string>();
      group.add(url.href);
      groups.set(host, group);
    } catch {
      continue;
    }
  }
  return Array.from(groups.values(), (group) => {
    const paths = Array.from(group, (href) => new URL(href).pathname.split('/').filter(Boolean)[0]);
    const distinct = paths.every(Boolean) && new Set(paths).size === group.size;
    return Array.from(group, (href, index) => ({
      href,
      suffix: group.size === 1 ? '' : distinct ? '/' + paths[index] : ' (' + (index + 1) + ')',
    }));
  }).flat();
}

const SceneSiteLink: React.FC<{ href: string; suffix: string }> = ({ href, suffix }) => {
  const [iconFailed, setIconFailed] = useState(false);
  const host = new URL(href).hostname.replace(/^www\./, '');
  const iconHost = Object.keys(sceneSiteIcons).find(
    (domain) => host === domain || host.endsWith(`.${domain}`)
  );
  const icon = iconHost ? sceneSiteIcons[iconHost] : undefined;
  return (
    <a
      href={href}
      target="_blank"
      rel="noopener noreferrer"
      title={href}
      aria-label={host + suffix}
      className="scene-site-link inline-flex min-h-11 min-w-11 max-w-full items-center justify-center gap-2 rounded-sm text-crimson-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
    >
      {icon && !iconFailed ? (
        <img
          src={icon}
          alt=""
          width={16}
          height={16}
          loading="lazy"
          className="h-4 w-4 shrink-0 object-contain"
          onError={() => setIconFailed(true)}
        />
      ) : (
        <GlobeAltIcon className="h-4 w-4 shrink-0" aria-hidden="true" />
      )}
      <span className="truncate">{host + suffix}</span>
    </a>
  );
};
const relationshipKinds = sceneRelationshipKinds;
const sceneEditableRelationshipKinds = ['performer', 'studio', 'tag', 'group'] as const;
type RelationshipKind = (typeof relationshipKinds)[number];

interface RelationshipReadState {
  isLoading: boolean;
  isError: boolean;
  /** Only a completed read may be replaced on save; a loading or failed kind is left untouched. */
  isSuccess: boolean;
  refetch: () => Promise<unknown>;
}

interface RelationshipReads {
  relationships: Record<RelationshipKind, CatalogEntity[]>;
  relationshipState: Record<RelationshipKind, RelationshipReadState>;
}

// Module-level so useQueries keeps one structurally shared result across renders.
const combineRelationshipReads = (
  results: Array<{
    data?: CatalogEntity[];
    isLoading: boolean;
    isError: boolean;
    isSuccess: boolean;
    refetch: () => Promise<unknown>;
  }>
): RelationshipReads => ({
  relationships: Object.fromEntries(
    relationshipKinds.map((kind, index) => [kind, results[index]?.data ?? []])
  ) as Record<RelationshipKind, CatalogEntity[]>,
  relationshipState: Object.fromEntries(
    relationshipKinds.map((kind, index) => {
      const result = results[index];
      return [
        kind,
        {
          isLoading: result?.isLoading ?? true,
          isError: result?.isError ?? false,
          isSuccess: result?.isSuccess ?? false,
          refetch: result?.refetch ?? (() => Promise.resolve()),
        },
      ];
    })
  ) as Record<RelationshipKind, RelationshipReadState>,
});

const sceneQueryDate = (value?: string): Date | null => {
  if (!value) return null;
  const date = new Date(value);
  return Number.isNaN(date.getTime()) ? null : date;
};

// Seeks the scene's player and plays it when paused or not yet started. The seek is
// a chosen position, so playback trust does not move it back to a resume point it is still
// waiting to apply. Play is best-effort: a browser that refuses it leaves the player paused at
// the section, where the player's own play control still works.
const playFrom = (video: HTMLVideoElement, seconds: number) => {
  seekToChosenPosition(video, seconds);
  if (video.paused) void video.play().catch(() => undefined);
};

const withoutLinkSources = (
  relationships: Record<RelationshipKind, CatalogEntity[]>
): Record<RelationshipKind, CatalogEntity[]> =>
  Object.fromEntries(
    Object.entries(relationships).map(([kind, entities]) => [
      kind,
      entities.map((entity) => ({ ...entity, linkSource: undefined })),
    ])
  ) as Record<RelationshipKind, CatalogEntity[]>;

interface RelationshipLinkProps {
  filmLibraryId?: string;
  entity: CatalogEntity;
  imagesAllowed: boolean;
}

const RelationshipLink: React.FC<RelationshipLinkProps> = ({
  entity,
  imagesAllowed,
  filmLibraryId,
}) => {
  const content = (
    <>
      {entity.kind === 'performer' ? (
        entity.artworkState === 'ready' && entity.artworkUrl ? (
          <PolicyImage
            src={entity.artworkUrl}
            allowed={imagesAllowed}
            alt=""
            loading="lazy"
            className="h-24 w-20 rounded-md bg-noir-900 object-cover"
          />
        ) : (
          <span
            aria-hidden="true"
            className="flex h-24 w-20 shrink-0 items-center justify-center rounded-md bg-noir-800 text-sm font-medium text-pearl-500"
          >
            {entity.name.slice(0, 1).toUpperCase()}
          </span>
        )
      ) : null}
      <span
        className={
          entity.kind === 'performer'
            ? 'line-clamp-2 max-w-24 text-center leading-tight'
            : 'min-w-0 truncate'
        }
      >
        <bdi>{entity.name}</bdi>
      </span>
    </>
  );
  const className =
    entity.kind === 'performer'
      ? 'flex w-20 flex-col items-center gap-2 text-sm text-pearl-100 transition-opacity hover:opacity-80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400'
      : entity.kind === 'tag'
        ? 'inline-flex min-h-9 max-w-full items-center rounded-md border border-noir-600 px-3 text-sm text-pearl-200 transition-colors hover:border-pearl-400 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400'
        : 'inline-flex min-h-9 items-center gap-2 text-sm font-medium text-crimson-400 transition-colors hover:text-crimson-300 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400';

  if (entity.kind === 'performer') {
    return (
      <Link to="/performer/$id" params={{ id: entity.id }} search={{}} className={className}>
        {content}
      </Link>
    );
  }
  if (entity.kind === 'studio') {
    return (
      <Link to="/studio/$id" params={{ id: entity.id }} search={{}} className={className}>
        {content}
      </Link>
    );
  }
  if (entity.kind === 'tag') {
    return (
      <Link
        to={filmLibraryId ? '/films' : '/scenes'}
        search={{ tags: entity.id, library: filmLibraryId }}
        className={className}
      >
        {content}
      </Link>
    );
  }
  return <span className={className}>{content}</span>;
};

const CanonicalSceneDetailContent: React.FC<CanonicalSceneDetailProps & { editing: boolean }> = ({
  requestedSceneId,
  editing,
}) => {
  const navigate = useNavigate();
  // Chosen once, so the section never remounts when its code arrives.
  const [RelatedSceneRecommendations] = useState(
    () => peekRelatedSceneRecommendations()?.default ?? RelatedScenesLoader
  );
  const filmRoute = useLocation({ select: (location) => location.pathname.startsWith('/film/') });
  const editorPlayback = useLocation({ select: (location) => location.state.sceneEditorPlayback });
  const params = useParams({ strict: false }) as { id?: string };
  const requestedId = requestedSceneId || params.id || '';
  const { user } = useSessionAuth();
  // Desktop renders mount no VR Hub component at all.
  const vrHubEligible = useVRHubEligible();
  const { surfaceMode } = useSurface();
  const { locale } = useAppLocale();
  const reducedMotion = useReducedMotion();
  const highContrast = useMediaQuery('(prefers-contrast: more)');
  const coarsePointer = useMediaQuery('(pointer: coarse)');
  const inputMode = surfaceMode === 'vr' ? 'controller' : coarsePointer ? 'touch' : 'pointer';
  const presentationPolicy = useMemo(
    () =>
      resolveWebPresentationPolicy({
        surfaceMode,
        locale,
        reducedMotion,
        highContrast,
        inputMode,
      }),
    [highContrast, inputMode, locale, reducedMotion, surfaceMode]
  );
  const isAdmin = hasAdminAccess(user);
  const canDownloadMedia = hasMediaDownloadAccess(user);
  const queryClient = useQueryClient();
  // Auto until the viewer picks a version by hand; a new scene starts on Auto again.
  const [versionPin, setVersionPin] = useState<{ sceneId: string; renditionId: string }>();
  const [autoSelection, setAutoSelection] = useState<{ key: string; option: PlaybackOption }>();
  const { epoch: accountEpoch, subject, settled } = useAccountKey();
  // Known since the app started; this page asks nothing itself before playback.
  const { data: userData } = useQuery({ ...userDataStatusQueryOptions(), enabled: false });
  // A private session has no history to show, and the menu must not open empty.
  const hasHistoryMenu =
    settled &&
    !!subject &&
    !!userData?.watchedFilterAvailable &&
    getSessionMode() !== SESSION_MODES.GHOST;
  const titleMenu = useRef<HTMLDetailsElement>(null);
  const [titleMenuOpen, setTitleMenuOpen] = useState(false);
  const { available: collectionsAvailable } = useCollectionsAvailability();
  // The player's latest plan, read while rendering. Most plans play the Auto choice already shown,
  // so a plan re-renders the page only when it changes the version the page shows.
  const playbackPlanRef = useRef<PlaybackPlan | null>(null);
  const [, showPlaybackPlan] = useReducer((count: number) => count + 1, 0);
  const playedVersionInputs = useRef<{
    sceneId: string;
    selectedRenditionId?: string;
    selected?: PlaybackOption;
  }>({ sceneId: '' });
  const handlePlanChange = useCallback((plan: PlaybackPlan | null) => {
    const { sceneId, selectedRenditionId, selected } = playedVersionInputs.current;
    const shown = (next: PlaybackPlan | null) =>
      playedVersionKey(playedVersion(next, sceneId, selectedRenditionId, selected));
    const changed = shown(plan) !== shown(playbackPlanRef.current);
    playbackPlanRef.current = plan;
    if (changed) showPlaybackPlan();
  }, []);
  // Read only when Edit opens; timeupdate fires several times a second and must not re-render.
  const playbackPositionRef = useRef<{ renditionId: string; timestampMs: number }>(undefined);
  // The Resolution row opens the version picker inside this frame. It is also the player's slot,
  // which scroll docking watches.
  const playerFrameRef = useRef<HTMLElement>(null);
  const [playerSlot, setPlayerSlot] = useState<HTMLElement | null>(null);
  const setPlayerFrame = useCallback((element: HTMLElement | null) => {
    playerFrameRef.current = element;
    setPlayerSlot(element);
  }, []);

  // A canonical route id is the scene id; only a Stash alias needs resolving first.
  const routeIdIsCanonical = isCanonicalSceneId(requestedId);
  const identityQuery = useQuery({
    ...sceneIdentityQueryOptions(requestedId),
    enabled: Boolean(requestedId) && !routeIdIsCanonical,
  });
  const sceneId = routeIdIsCanonical ? requestedId : identityQuery.data || '';
  const selectedRenditionId = versionPin?.sceneId === sceneId ? versionPin.renditionId : undefined;
  useEffect(() => setVersionPin(undefined), [sceneId]);
  const sceneQuery = useQuery({
    ...canonicalSceneQueryOptions(sceneId),
    enabled: Boolean(sceneId),
    refetchInterval: (query) => {
      const recheck = vrLayoutRecheckInterval(sceneId);
      if (recheck) return recheck;
      return query.state.data?.editions.some((edition) =>
        edition.presentations.some((presentation) =>
          presentation.renditions.some((rendition) =>
            rendition.seekAssets.some(
              (asset) =>
                (asset.type === 'sprite' || asset.type === 'vtt') &&
                (asset.status === 'pending' || asset.status === 'running')
            )
          )
        )
      )
        ? 10_000
        : false;
    },
  });
  // The next page's back link names this scene.
  useBackOriginTitle(sceneQuery.data?.title);
  // A scene's VR layout re-read window is dropped once it passed and its page goes away.
  useEffect(() => () => forgetVRLayoutRecheck(sceneId), [sceneId]);
  // What a list the viewer already loaded knows about the scene, used until it arrives.
  const cachedScene = useMemo(
    () => (sceneQuery.data ? undefined : findCachedSceneListItem(queryClient, sceneId)),
    [queryClient, sceneId, sceneQuery.data]
  );
  const contentType =
    sceneQuery.data?.contentType ?? cachedScene?.contentType ?? (filmRoute ? 'film' : 'scene');
  // Play All keeps only the list id in history. Reuse the account's loaded list
  // without hydrating every title again or resuming a queue after a reload.
  const playingList = useLocation({ select: (location) => location.state.playingList });
  const { data: list } = useQuery<PlaylistDetail>({
    queryKey: queryKeys.playlist(playingList ?? '', { subject, epoch: accountEpoch }),
    queryFn: skipToken,
  });
  const queue = useMemo(
    () => list?.items.flatMap((item) => (item.sceneId ? [item.sceneId] : [])) ?? [],
    [list]
  );
  const indexInList = queue.indexOf(sceneId);
  const nextInList = indexInList >= 0 ? queue[indexInList + 1] : undefined;
  const openNeighbor = (id: string, replace = false) =>
    navigate({
      to: titleRoute(findCachedSceneListItem(queryClient, id)?.contentType ?? contentType),
      params: { id },
      state: { playingList },
      replace,
    });
  const isFilm = contentType === 'film';
  const sceneLibraryId = sceneQuery.data?.library.id ?? cachedScene?.libraryId ?? '';
  const sceneDisplayDate = useMemo(() => {
    const value = sceneQueryDate(sceneQuery.data?.releaseDate);
    if (!value) return '';
    return new Intl.DateTimeFormat(getFormattingLocale(locale), {
      month: 'short',
      day: 'numeric',
      year: 'numeric',
      timeZone: 'UTC',
    }).format(value);
  }, [locale, sceneQuery.data?.releaseDate]);
  const clientPolicy = useScopedClientPolicy(sceneLibraryId);
  const artworkTarget = useMemo(
    () =>
      sceneLibraryId && sceneId && clientPolicy.imagesAllowed
        ? sceneCoverTarget(sceneLibraryId, sceneId)
        : null,
    [sceneLibraryId, sceneId, clientPolicy.imagesAllowed]
  );
  // Metadata can finish before its cover candidates. Watch their processing
  // even when the previous selected cover is still ready, then refresh every
  // scene surface when the server promotes the replacement.
  const artworkQuery = useQuery({ ...catalogArtworkQuery(artworkTarget), retry: false });
  const lastArtworkRefresh = useRef('');
  useEffect(() => {
    const artwork = artworkQuery.data;
    const scene = sceneQuery.data;
    if (
      !artwork ||
      !scene ||
      !artworkTarget ||
      (artwork.url === scene.artworkUrl && artwork.status === scene.artworkState)
    )
      return;
    const revision = JSON.stringify([sceneId, artwork.assetId, artwork.status, artwork.url]);
    if (lastArtworkRefresh.current === revision) return;
    lastArtworkRefresh.current = revision;
    void refreshSceneArtwork(queryClient, sceneLibraryId, sceneId);
  }, [artworkQuery.data, sceneQuery.data, artworkTarget, queryClient, sceneLibraryId, sceneId]);
  const relationshipReads = useQueries({
    queries: relationshipKinds.map((kind) => ({
      ...sceneRelationshipsQueryOptions(sceneId, kind),
      enabled: Boolean(sceneId),
    })),
    combine: combineRelationshipReads,
  });
  const { relationships, relationshipState } = relationshipReads;
  // Link provenance is shown to administrators only, and only in the edit dialog: the
  // scene page lists links without it. The server sends it only to administrators,
  // and a tab whose account or role changed may still hold an earlier answer.
  const editorRelationships = useMemo(
    () => (isAdmin ? relationships : withoutLinkSources(relationships)),
    [isAdmin, relationships]
  );
  const sceneEditMutation = useMutation({
    mutationFn: async ({ relationshipIds, ...metadata }: SceneEditValue) => {
      const updated = await updateCanonicalScene(sceneId, metadata);
      const changedKinds = sceneEditableRelationshipKinds
        .filter((kind) => relationshipState[kind].isSuccess)
        .filter((kind) => {
          const currentIds = relationships[kind].map((entity) => entity.id);
          return (
            currentIds.length !== relationshipIds[kind].length ||
            currentIds.some((id) => !relationshipIds[kind].includes(id))
          );
        });
      await Promise.all(
        changedKinds.map((kind) => setSceneRelationships(sceneId, kind, relationshipIds[kind]))
      );
      if (changedKinds.includes('tag')) markVRLayoutRecheck(sceneId);
      return updated;
    },
    onSuccess: async (updated) => {
      if (updated.contentType !== sceneQuery.data?.contentType) {
        for (const queryKey of [
          queryKeys.canonicalScenesRoot(),
          queryKeys.homepageScenesRoot(),
          queryKeys.sourceConflicts(updated.library.id),
          queryKeys.recommendationCandidatesRoot(),
          queryKeys.historySceneSummariesRoot(),
        ]) {
          void queryClient.invalidateQueries({ queryKey });
        }
      }
      queryClient.setQueryData(queryKeys.canonicalScene(sceneId), updated);
      await queryClient.invalidateQueries({
        queryKey: queryKeys.canonicalScene(sceneId),
        exact: true,
      });
      await Promise.all(
        sceneEditableRelationshipKinds.map((kind) =>
          queryClient.invalidateQueries({
            queryKey: queryKeys.canonicalSceneRelationships(sceneId, kind),
          })
        )
      );
      await navigate({
        to: titleRoute(updated.contentType ?? contentType),
        params: { id: sceneId },
        replace: true,
        ignoreBlocker: true,
      });
    },
  });

  const presentations = useMemo(
    () => sceneQuery.data?.editions.flatMap((edition) => edition.presentations) ?? [],
    [sceneQuery.data]
  );
  const playbackOptions = useMemo(
    () => canonicalPlaybackOptions(sceneQuery.data),
    [sceneQuery.data]
  );
  const playbackPreference = surfaceMode === 'vr' ? 'immersive' : 'flat';
  const autoSelectionKey = `${sceneId}:${playbackPreference}:${accountEpoch}`;
  const frozenAutoSelection =
    !selectedRenditionId && autoSelection?.key === autoSelectionKey
      ? autoSelection.option
      : undefined;
  const selectedPlayback =
    frozenAutoSelection ??
    selectCanonicalPlayback(playbackOptions, selectedRenditionId, playbackPreference);
  const playerAvailable = Boolean(
    selectedPlayback?.rendition.availability.some((location) => location.available)
  );
  const selectedCatalogRendition = playbackOptions.find(
    (option) => option.rendition.id === selectedPlayback?.rendition.id
  )?.rendition;
  playedVersionInputs.current = { sceneId, selectedRenditionId, selected: selectedPlayback };
  const {
    autoPlan,
    rendition: playedRendition,
    presentation: playedPresentation,
  } = playedVersion(playbackPlanRef.current, sceneId, selectedRenditionId, selectedPlayback);
  const catalogRendition = autoPlan
    ? playbackOptions.find((option) => option.rendition.id === autoPlan.rendition.id)?.rendition
    : selectedCatalogRendition;
  const seekThumbnailUrl = readySeekThumbnailUrl(catalogRendition?.seekAssets);
  const playbackDuration = playedRendition ? playedRendition.durationMs / 1000 : undefined;
  // An opened scene whose timeline or hover preview (flat or VR) is still being generated asks for
  // them to go first. The edit route shows neither, so it asks for nothing.
  const selectedSeekAssets = catalogRendition?.seekAssets;
  const timelineWaiting =
    !seekThumbnailUrl &&
    !selectedSeekAssets?.some((asset) => asset.type === 'vtt' && asset.status === 'failed');
  const knownWaiting = timelineWaiting || hoverPreviewAssetWaiting(selectedSeekAssets);
  // The VR preview's state is not reported here: that ask is only a guess, so it leaves the
  // scene's card free to ask once the work is actually queued.
  const stereoMayWait = stereoPreviewMayWait(presentations);
  useScrubberPriorityOnOpen(
    sceneQuery.data?.library.id,
    sceneQuery.data?.id,
    !editing &&
      clientPolicy.imagesAllowed &&
      (playbackDuration ?? 0) > 0 &&
      (knownWaiting || stereoMayWait),
    !knownWaiting
  );
  const vrPlayback = playbackOptions.find(
    (option) =>
      option.rendition.availability.some((location) => location.available) &&
      !isFlatPlaybackPresentation(option.presentation)
  );
  const versionChoices = playbackOptions.filter((option) =>
    option.rendition.availability.some((location) => location.available)
  );
  const selectVersion = (index: number) => {
    miniPlayerHandoff.discardHandoff();
    if (index === AUTO_VERSION) {
      setVersionPin(undefined);
      return;
    }
    const choice = versionChoices[index];
    if (!choice) return;
    setVersionPin({ sceneId, renditionId: choice.rendition.id });
  };
  const versionOptions = [
    { label: t`Auto`, value: AUTO_VERSION, auto: true },
    ...versionChoices.map((option, index) => ({
      label: `${option.rendition.label} · ${option.edition.name} · ${presentationLabel(option.presentation.kind, option.presentation.projection)}`,
      value: index,
    })),
  ];
  const activeVersionIndex = selectedRenditionId
    ? versionChoices.findIndex((option) => option.rendition.id === selectedRenditionId)
    : AUTO_VERSION;
  const versionPinned = activeVersionIndex >= 0;
  const selectedPlaybackRenditionId = selectedPlayback?.rendition.id;
  // The player's video element, from its onReady, so position chips can seek it, and a
  // jump chosen before the player is ready.
  const playerVideoRef = useRef<HTMLVideoElement | null>(null);
  const pendingJumpRef = useRef<number | undefined>(undefined);
  // Saved clips. A clip opened from My Collection arrives as the route's range; one
  // picked from this scene's list replaces the loop in place. Either way the player loops it and
  // plays from its start. The URL carries only the range, never a clip's name.
  const routeSearch = useSearch({ strict: false }) as Record<string, unknown>;
  const { loopStart: routeLoopStart, loopEnd: routeLoopEnd } =
    validateSceneRouteSearch(routeSearch);
  const routeLoop = useMemo((): LoopRequest | undefined => {
    const range = clipRangeFromSearch({ loopStart: routeLoopStart, loopEnd: routeLoopEnd });
    return range
      ? { key: `route:${range.startMs}-${range.endMs}`, ...loopFromClip(range) }
      : undefined;
  }, [routeLoopEnd, routeLoopStart]);
  // A clip picked on this page belongs to its scene, so it never follows the page to another one.
  const [pickedLoop, setPickedLoop] = useState<{ sceneId: string; request: LoopRequest }>();
  const loopRequest = pickedLoop?.sceneId === sceneId ? pickedLoop.request : routeLoop;
  const pickedLoopCount = useRef(0);
  const clipsAvailable = useClipsAvailable();
  const [savingClip, setSavingClip] = useState<ClipRange | null>(null);
  // Plays from a loop's start now, or once the player is ready.
  const seekLoopStart = useCallback((seconds: number) => {
    if (playerVideoRef.current && !playerVideoRef.current.isConnected)
      playerVideoRef.current = null;
    const video = playerVideoRef.current;
    if (video) playFrom(video, seconds);
    else pendingJumpRef.current = seconds;
  }, []);
  // A new range in the route while the page is open (another clip of this scene opened from My
  // Collection) replaces a picked one. The first range is the player's start position instead.
  const routeLoopKey = routeLoop?.key ?? '';
  const shownRouteLoopKey = useRef(routeLoopKey);
  useEffect(() => {
    if (routeLoopKey === shownRouteLoopKey.current) return;
    shownRouteLoopKey.current = routeLoopKey;
    setPickedLoop(undefined);
    if (routeLoop) seekLoopStart(routeLoop.startSeconds);
  }, [routeLoop, routeLoopKey, seekLoopStart]);
  const onSaveLoop = useCallback((range: LoopRange) => {
    const clip = clipRangeFromLoop(range);
    if (clip) setSavingClip(clip);
  }, []);
  // A new scene or rendition starts from its own position, never the previous source's.
  useEffect(() => {
    playbackPositionRef.current = undefined;
    playerVideoRef.current = null;
    pendingJumpRef.current = undefined;
  }, [sceneId, selectedPlaybackRenditionId]);
  const currentPlaybackPosition = () => {
    const position = playbackPositionRef.current;
    return position && position.renditionId === selectedPlaybackRenditionId ? position : undefined;
  };
  // The cover, or while it is held the backup still; a backup still that fails to
  // load gives way to the placeholder in every poster here, the player's too.
  const posterScene = sceneQuery.data ?? cachedScene;
  const { display: posterCover, onError: onPosterError } = useSceneCoverDisplay(posterScene ?? {});
  const [failedBackdrop, setFailedBackdrop] = useState('');
  const backdrop =
    posterCover.kind === 'cover' &&
    artworkQuery.data?.libraryId === sceneLibraryId &&
    artworkQuery.data.targetId === posterScene?.id &&
    artworkQuery.data.url === posterCover.url
      ? filmBackdrop(posterScene?.contentType, artworkQuery.data)
      : '';
  const showWideImage =
    GENERATED_CONTENT_URL.test(backdrop) &&
    backdrop.startsWith(`/api/v1/libraries/${sceneLibraryId}/generated-assets/`) &&
    backdrop !== failedBackdrop;
  const posterUrl = showWideImage
    ? backdrop
    : posterCover.kind === 'placeholder'
      ? ''
      : posterCover.url;
  const onPosterImageError = showWideImage
    ? () => setFailedBackdrop(backdrop)
    : posterCover.kind === 'backup'
      ? onPosterError
      : undefined;
  const scenePoster =
    presentationPolicy.content.imageTreatment !== 'placeholder' &&
    clientPolicy.imagesAllowed &&
    posterScene
      ? posterUrl || undefined
      : undefined;
  // Presentation follows the playing version, independently of which feed opened it.
  // Reserve room for the app header, Back, the tab bar and the title.
  const portraitRatio =
    contentType === 'scene' &&
    playedPresentation &&
    isFlatPlaybackPresentation(playedPresentation) &&
    playedPresentation.stereoLayout === 'mono' &&
    catalogRendition &&
    catalogRendition.width > 0 &&
    catalogRendition.height > catalogRendition.width
      ? catalogRendition.width / catalogRendition.height
      : undefined;
  // An alias resolves to the same playback identity. The editor has no page
  // player and must never take ownership of a floating session.
  const miniPlayerHandoff = useSceneMiniPlayerHandoff(
    !editing && sceneQuery.data && selectedPlayback && sceneId === sceneQuery.data.id
      ? {
          sceneId: sceneQuery.data.id,
          portraitRatio,
          contentType,
          libraryId: sceneQuery.data.library.id,
          editionId: selectedPlayback.edition.id,
          presentationId: selectedPlayback.presentation.id,
          renditionId: versionPinned ? selectedPlayback.rendition.id : undefined,
          title: sceneQuery.data.title,
          poster: scenePoster,
          duration: playbackDuration ?? 0,
          vttPath: seekThumbnailUrl,
          ...sceneVRView(playbackOptions, selectedPlayback),
        }
      : null
  );
  // With the library known from a cached list, read the resume position alongside the scene,
  // unless the mini player holds this scene and will hand its own position back.
  const { session: miniPlayerSession, restoreState: miniPlayerRestore } = usePersistentMiniPlayer();
  const handoffSceneId =
    !editing && sceneQuery.data && selectedPlayback && sceneId === sceneQuery.data.id
      ? sceneQuery.data.id
      : '';
  const scrollDock = useScenePlayerScrollDock({
    sceneId: handoffSceneId,
    slot: playerSlot,
  });
  const readResumeEarly =
    Boolean(cachedScene) &&
    miniPlayerSession?.sceneId !== sceneId &&
    miniPlayerRestore?.sceneId !== sceneId;
  const scenePlayback = useScenePlayback({
    sceneId: sceneQuery.data?.id ?? (readResumeEarly ? sceneId : undefined),
    editionId: selectedPlayback?.edition.id,
    libraryId:
      sceneQuery.data?.library.id ?? (readResumeEarly ? cachedScene?.libraryId : undefined),
    // Resume follows the catalog version the player mounted with, not a later plan.
    durationSeconds: selectedPlayback ? selectedPlayback.rendition.durationMs / 1000 : undefined,
    handoffSeconds: miniPlayerHandoff.initialPosition,
    handoffKeepsSavedResume: miniPlayerHandoff.keepSavedResume,
    handoffAccountEpoch: miniPlayerHandoff.resumeAccountEpoch,
    surface: 'flat',
  });
  // Keep the player's request stable while refetches update the catalog. Set while rendering, so
  // freezing the choice already shown costs no extra commit.
  if (editing || selectedRenditionId || !scenePlayback.ready) {
    if (autoSelection) setAutoSelection(undefined);
  } else if (!frozenAutoSelection && playerAvailable && selectedPlayback) {
    setAutoSelection({ key: autoSelectionKey, option: selectedPlayback });
  }
  // Position chips jump to the sections in the chapters the player already shows: the same
  // markers query and the selected edition's timings, so late sections update both.
  const { chapters: sceneChapters, startSeconds } = scenePlayback;
  const sectionStarts = useMemo(() => positionSections(sceneChapters), [sceneChapters]);
  // Where the chips' next jump is counted from. It follows playback but changes only when
  // playback passes a section start, so time updates do not re-render the page.
  const [jumpFrom, setJumpFrom] = useState<{ renditionId: string; seconds: number }>();
  const jumpFromRef = useRef(jumpFrom);
  const followPlayhead = useCallback(
    (position: number) => {
      if (!selectedPlaybackRenditionId) return;
      const shown =
        jumpFromRef.current?.renditionId === selectedPlaybackRenditionId
          ? jumpFromRef.current.seconds
          : (startSeconds ?? 0);
      if (sectionsPassed(sectionStarts, position) === sectionsPassed(sectionStarts, shown)) return;
      jumpFromRef.current = { renditionId: selectedPlaybackRenditionId, seconds: position };
      setJumpFrom(jumpFromRef.current);
    },
    [sectionStarts, selectedPlaybackRenditionId, startSeconds]
  );
  // Time updates (playing, and the one a seek ends with, paused or not) move it on.
  const onPlayerCurrentTimeChange = useCallback(
    (position: number) => {
      if (!selectedPlaybackRenditionId) return;
      playbackPositionRef.current = {
        renditionId: selectedPlaybackRenditionId,
        timestampMs: Math.max(0, Math.round(position * 1000)),
      };
      followPlayhead(position);
    },
    [followPlayhead, selectedPlaybackRenditionId]
  );
  // New sections (late markers) or a new start are counted against where playback is now, since
  // the playhead may have moved while there were no sections to pass and so nothing was recorded.
  useEffect(() => {
    const position = playbackPositionRef.current;
    if (position && position.renditionId === selectedPlaybackRenditionId)
      followPlayhead(position.timestampMs / 1000);
  }, [followPlayhead, selectedPlaybackRenditionId]);
  const { onReady: reportHandoffReady } = miniPlayerHandoff;
  const onPlayerReady = useCallback(
    (video: HTMLVideoElement) => {
      playerVideoRef.current = video;
      reportHandoffReady(video);
      const pending = pendingJumpRef.current;
      pendingJumpRef.current = undefined;
      if (pending !== undefined) playFrom(video, pending);
    },
    [reportHandoffReady]
  );
  const { onPlaybackStateChange: reportHandoffPlaybackState } = miniPlayerHandoff;
  const { keepSavedResume, resumeAccountEpoch } = scenePlayback;
  // The mini player carries this page's resume rule on with the playback.
  const onPlayerPlaybackStateChange = useCallback(
    (isPlaying: boolean, resumeProtection?: CoreResumeProtection, position?: number) =>
      reportHandoffPlaybackState(
        isPlaying,
        keepSavedResume,
        resumeAccountEpoch,
        resumeProtection,
        position
      ),
    [keepSavedResume, reportHandoffPlaybackState, resumeAccountEpoch]
  );
  const candidateQuery = useQuery({
    queryKey: queryKeys.timedActionCandidates(sceneQuery.data?.library.id),
    queryFn: ({ signal }) => listTimedActionCandidates(sceneQuery.data!.library.id, signal),
    enabled: isAdmin && editing && Boolean(sceneQuery.data?.library.id),
  });
  // The scene summary's callbacks keep one identity across this page's re-renders (it re-renders
  // as each of its reads answers) and run the handler of the latest render, so the memoized
  // summary components do not re-render with it. Assigned below, once the handlers exist.
  const latestJumpToPosition = useRef<(group: PositionGroup) => void>(() => undefined);
  const latestChooseVersion = useRef<() => void>(() => undefined);
  const jumpToPositionStable = useCallback(
    (group: PositionGroup) => latestJumpToPosition.current(group),
    []
  );
  const chooseVersionStable = useCallback(() => latestChooseVersion.current(), []);
  const sceneRendered = Boolean(sceneQuery.data) && !identityQuery.isLoading;
  useCompleteJourneyWhen('scene_open', sceneRendered, sceneQuery.data);
  useAppReadyWhen(sceneRendered);

  // The back link sits above the player, as on the performer and studio pages. The
  // player's width keeps the frame inside the viewport below it.
  const backRow = (library?: string) => (
    <div className="player-toolbar mx-auto mb-1 flex w-full items-center">
      <BackLink
        fallbackTo={isFilm ? '/films' : '/scenes'}
        fallbackLibrary={library}
        fallbackLabel={isFilm ? t`Back to films` : t`Back to scenes`}
        className="inline-flex min-h-[44px] min-w-0 items-center gap-2 text-sm text-pearl-300 [&>svg]:shrink-0 transition-colors hover:text-pearl-200"
      />
    </div>
  );
  if (identityQuery.isLoading || sceneQuery.isLoading)
    return scenePoster ? (
      <div className="inline-playback mx-auto min-h-full max-w-[1800px] px-4 pt-1 sm:px-6 sm:pt-2 lg:px-8">
        {backRow(sceneLibraryId || undefined)}
        <div
          className="mx-auto w-full max-w-[calc(var(--inline-player-height)*16/9)] overflow-hidden rounded-xl bg-black shadow-2xl shadow-black/40"
          aria-busy="true"
        >
          {/* The scene poster is the page's largest image: fetch it first. */}
          <img
            src={scenePoster}
            alt=""
            fetchPriority="high"
            onError={onPosterImageError}
            className="aspect-video w-full object-contain"
          />
        </div>
        <div role="status" className="py-6 text-center text-sm text-pearl-500">
          {isFilm ? t`Loading film…` : t`Loading scene…`}
        </div>
      </div>
    ) : (
      <div role="status" className="px-4 py-12 text-center text-sm text-pearl-500">
        {isFilm ? t`Loading film…` : t`Loading scene…`}
      </div>
    );
  const error = identityQuery.error || sceneQuery.error;
  // A failed background refresh keeps the scene already on screen. Server text never reaches
  // the viewer; retry runs only when they ask.
  if (error && !sceneQuery.data) {
    const backToCatalog = (
      <BackLink
        fallbackTo={isFilm ? '/films' : '/scenes'}
        fallbackLibrary={sceneLibraryId || undefined}
        fallbackLabel={isFilm ? t`Back to films` : t`Back to scenes`}
        showIcon={false}
        className="inline-flex min-h-11 items-center rounded-lg bg-noir-800 px-4 py-2 text-sm font-medium text-pearl-100 transition-colors duration-150 hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
      />
    );
    const status = error instanceof VelvetSdkError ? error.status : undefined;
    if (status === 403 || status === 404)
      return (
        <div
          role="alert"
          className="mx-auto flex w-full max-w-xl flex-col items-center gap-4 px-4 py-12 text-center"
        >
          <p className="text-crimson-400">
            {isFilm ? t`This film is unavailable.` : t`This scene is unavailable.`}
          </p>
          <p className="text-sm text-pearl-400">
            {t`It may have been removed, or you may not have access to it.`}
          </p>
          {backToCatalog}
        </div>
      );
    return (
      <div className="mx-auto w-full max-w-xl px-4">
        <LoadErrorState
          title={isFilm ? t`This film could not be loaded.` : t`This scene could not be loaded.`}
          onRetry={() => {
            if (identityQuery.error) void identityQuery.refetch();
            else void sceneQuery.refetch();
          }}
          secondaryAction={backToCatalog}
        />
      </div>
    );
  }
  const scene = sceneQuery.data;
  if (!scene) return null;
  const sceneLinks = sceneSiteLinks(scene.urls ?? []);
  const showDirector = showsDirectorField(scene.director, scene.credits);

  const sceneLabel = isFilm ? t`Film` : (presentationPolicy.content.labels.scene ?? t`Scene`);
  const visibleRelationshipKinds = relationshipKinds.filter((kind) => {
    const field = kind === 'performer' ? 'performers' : kind === 'tag' ? 'tags' : kind;
    return presentationPolicy.content.visibleFields.includes(field);
  });
  const studios = visibleRelationshipKinds.includes('studio') ? relationships.studio : [];
  const hasSceneFacts = Boolean(
    studios.length || scene.studioCode || showDirector || sceneLinks.length
  );
  const relationshipSectionLabel = (kind: RelationshipKind): string => {
    if (kind === 'performer') return t`Performers`;
    if (kind === 'tag') return t`Tags`;
    if (kind === 'group') return t`Related collections`;
    return t`Studios`;
  };
  const relationshipPlural = (kind: RelationshipKind): string => {
    if (kind === 'performer') return t`performers`;
    if (kind === 'studio') return t`studios`;
    if (kind === 'tag') return t`tags`;
    return t`groups`;
  };

  // Tags read first, as chips under the description; performer cards follow.
  const detailRelationshipKinds = (['tag', 'performer', 'group'] as const).filter((kind) =>
    visibleRelationshipKinds.includes(kind)
  );
  const sceneSpecs = deriveSceneSpecs({
    selected:
      playedPresentation && playedRendition
        ? {
            presentation: playedPresentation,
            rendition: {
              durationMs: playedRendition.durationMs,
              frameRate: catalogRendition?.frameRate ?? '',
            },
          }
        : undefined,
    versions: playbackOptions,
    releaseDate: sceneDisplayDate,
  });
  const showInteractiveBadge = hasInteractiveScript(versionChoices);
  const positions = visibleRelationshipKinds.includes('tag')
    ? scenePositions(relationships.tag)
    : [];
  const hasSceneSummary = sceneSpecs.length > 0 || showInteractiveBadge || positions.length > 0;
  const jumpPosition =
    jumpFrom && jumpFrom.renditionId === selectedPlayback?.rendition.id
      ? jumpFrom.seconds
      : (startSeconds ?? 0);
  const jumpTargets: Partial<Record<PositionGroup, number>> = {};
  if (playerAvailable) {
    for (const { group } of positions) {
      const target = nextSectionStart(sectionStarts.get(group) ?? [], jumpPosition);
      if (target !== undefined) jumpTargets[group] = target;
    }
  }
  const jumpToPosition = (group: PositionGroup) => {
    // A video the player has unmounted (Try again clears the plan until the stream is prepared
    // again) is not ready: the jump waits for the next player's onReady.
    if (playerVideoRef.current && !playerVideoRef.current.isConnected)
      playerVideoRef.current = null;
    const video = playerVideoRef.current;
    const recorded = currentPlaybackPosition();
    const target = nextSectionStart(
      sectionStarts.get(group) ?? [],
      video ? video.currentTime : recorded ? recorded.timestampMs / 1000 : jumpPosition
    );
    if (target === undefined) return;
    playerFrameRef.current?.scrollIntoView?.({
      block: 'nearest',
      behavior: reducedMotion ? 'auto' : 'smooth',
    });
    if (video) playFrom(video, target);
    else pendingJumpRef.current = target;
  };
  latestJumpToPosition.current = jumpToPosition;
  // A clip from this scene's list loops in the player above, from its start.
  const playClip = (clip: Clip) => {
    pickedLoopCount.current += 1;
    setPickedLoop({
      sceneId,
      request: { key: `picked:${pickedLoopCount.current}`, ...loopFromClip(clip) },
    });
    playerFrameRef.current?.scrollIntoView?.({
      block: 'nearest',
      behavior: reducedMotion ? 'auto' : 'smooth',
    });
    seekLoopStart(clip.startMs / 1000);
  };
  latestChooseVersion.current = () => openSceneVersionPicker(playerFrameRef.current);
  const sceneCredits = scene.credits ?? NO_CREDITS;
  const hasSceneCredits = sceneCredits.length > 0;
  const jumpTags = new Set(
    positions.flatMap(({ group, tags }) => (jumpTargets[group] === undefined ? [] : tags))
  );
  const detailRelationships = {
    ...relationships,
    tag: relationships.tag.filter((tag) => !jumpTags.has(tag.name)),
  };
  const relationshipContentAvailable = detailRelationshipKinds.some(
    (kind) => relationshipState[kind].isError || detailRelationships[kind].length > 0
  );
  const selectedRenditionCanDownload = Boolean(
    selectedCatalogRendition?.availability.some((location) => location.available) &&
    canDownloadMedia &&
    clientPolicy.downloadsAllowed &&
    selectedCatalogRendition.blob.sizeBytes <= (clientPolicy.policy?.rules.maxDownloadBytes ?? 0)
  );

  if (editing)
    return (
      <React.Suspense
        fallback={
          <div role="status" className="px-4 py-12 text-center text-sm text-pearl-500">
            {t`Loading editor…`}
          </div>
        }
      >
        <CanonicalSceneEditor
          key={scene.id}
          sceneTitle={scene.title}
          poster={
            clientPolicy.imagesAllowed &&
            presentationPolicy.content.imageTreatment !== 'placeholder'
              ? scene.artworkUrl
              : undefined
          }
          sceneMetadata={scene}
          externalAliases={scene.externalAliases}
          libraryId={scene.library.id}
          relationships={editorRelationships}
          visibleKinds={sceneEditableRelationshipKinds.filter((kind) =>
            visibleRelationshipKinds.includes(kind)
          )}
          unavailableKinds={sceneEditableRelationshipKinds.filter(
            (kind) => !relationshipState[kind].isSuccess
          )}
          maintenance={{
            libraryId: scene.library.id,
            entityId: scene.id,
            entityName: scene.title,
            entityKind: 'scene',
            isFilm: scene.contentType === 'film',
            externalAliases: scene.externalAliases,
            studioNames: relationships.studio.map((studio) => studio.name),
            imagesAllowed: clientPolicy.imagesAllowed,
          }}
          artwork={{
            isFilm: scene.contentType === 'film',
            libraryId: scene.library.id,
            sceneId: scene.id,
            imagesAllowed: clientPolicy.imagesAllowed,
          }}
          mediaDetails={
            <React.Suspense
              fallback={
                <p role="status" className="text-sm text-pearl-500">{t`Loading file details…`}</p>
              }
            >
              <SceneMediaDetails
                scene={scene}
                isAdmin={isAdmin}
                candidates={candidateQuery.data ?? []}
                onTimedActionsChanged={() =>
                  queryClient.invalidateQueries({ queryKey: queryKeys.canonicalScene(sceneId) })
                }
              />
            </React.Suspense>
          }
          generation={{
            scene,
            activeRenditionId:
              editorPlayback?.sceneId === scene.id
                ? editorPlayback.renditionId
                : selectedPlayback?.rendition.id,
            playbackPosition: editorPlayback?.sceneId === scene.id ? editorPlayback : undefined,
          }}
          isSaving={sceneEditMutation.isPending}
          error={sceneEditMutation.error}
          onClose={() => {
            if (!sceneEditMutation.isPending)
              void navigate({ to: titleRoute(contentType), params: { id: scene.id } });
          }}
          onSave={(value) => sceneEditMutation.mutate(value)}
        />
      </React.Suspense>
    );

  return (
    <article
      data-portrait={Boolean(portraitRatio)}
      className="inline-playback relative isolate mx-auto min-h-full max-w-[1800px] px-4 pt-1 pb-6 sm:px-6 sm:pt-2 lg:px-8 lg:pb-8"
      data-presentation-contrast={presentationPolicy.accessibility.contrast}
      data-presentation-focus={presentationPolicy.accessibility.focus}
      data-presentation-input={presentationPolicy.accessibility.inputMode}
      data-presentation-reduced-motion={presentationPolicy.accessibility.reducedMotion}
      style={{ fontSize: presentationPolicy.accessibility.fontSize }}
      aria-label={
        isFilm && surfaceMode !== 'sfw'
          ? t`Film details`
          : presentationPolicy.accessibility.ariaLabel
      }
    >
      {showWideImage && scenePoster === backdrop && (
        <div
          aria-hidden="true"
          className="pointer-events-none absolute inset-x-0 top-0 -z-10 overflow-hidden"
          style={{
            height: 'min(100dvh, 75vw)',
            maskImage: 'linear-gradient(black 45%, transparent)',
          }}
        >
          <PolicyImage
            src={scenePoster}
            alt=""
            allowed={clientPolicy.imagesAllowed}
            onError={onPosterImageError}
            className="h-full w-full scale-110 object-cover opacity-30 blur-xl"
          />
        </div>
      )}
      {backRow(scene.library.id)}
      <div
        className={portraitRatio ? 'md:grid md:items-start md:gap-6' : 'player-content mx-auto'}
        style={
          portraitRatio
            ? {
                gridTemplateColumns: `min(55%, calc(100% - 22rem), max(16rem, calc(var(--inline-player-height) * ${portraitRatio}))) minmax(0,1fr)`,
              }
            : undefined
        }
      >
        <section
          ref={setPlayerFrame}
          onEndedCapture={(event) => {
            // A loop up to the end of the scene starts over instead.
            if (
              nextInList &&
              !document.hidden &&
              event.target === playerVideoRef.current &&
              playerVideoRef.current?.ended &&
              !playerVideoRef.current.closest('[data-ab-loop]')
            )
              void openNeighbor(nextInList, true);
          }}
          tabIndex={-1}
          aria-label={t`Playback`}
          data-testid="scene-detail-player-frame"
          style={
            portraitRatio
              ? ({
                  maxWidth: `max(16rem, calc(var(--inline-player-height) * ${portraitRatio}))`,
                  '--portrait': portraitRatio,
                } as React.CSSProperties)
              : undefined
          }
          className={`${portraitRatio ? 'portrait-player ' : ''}relative mx-auto w-full focus:outline-none max-w-[calc(var(--inline-player-height)*16/9)] overflow-hidden rounded-xl bg-black shadow-2xl shadow-black/40`}
        >
          {selectedPlayback && playerAvailable ? (
            !scenePlayback.ready ? (
              <div className="aspect-video rounded-lg bg-noir-900" aria-busy="true">
                {scenePoster && (
                  <img
                    src={scenePoster}
                    alt=""
                    fetchPriority="high"
                    onError={onPosterImageError}
                    className="h-full w-full object-contain"
                  />
                )}
              </div>
            ) : (
              <ScenePlayerDock
                portraitRatio={portraitRatio}
                docked={scrollDock.docked}
                sceneId={scene.id}
                title={scene.title}
                dockCorner={miniPlayerSession?.dockCorner ?? 'bottom-right'}
                dockSize={miniPlayerSession?.dockSize}
                slot={playerSlot}
                onReturn={() => {
                  playerSlot?.scrollIntoView?.({
                    block: 'center',
                    behavior: reducedMotion ? 'auto' : 'smooth',
                  });
                  // The dock's buttons go away with it: keep focus on the player, not the page.
                  playerSlot?.focus({ preventScroll: true });
                }}
                onClose={() => {
                  scrollDock.close(playerVideoRef.current);
                  playerSlot?.focus({ preventScroll: true });
                }}
              >
                <CanonicalPlaybackPlayer
                  // Another version swaps sources on the same player at the playhead.
                  key={`${scene.id}:${resumeAccountEpoch}`}
                  sceneId={scene.id}
                  libraryId={scene.library.id}
                  keepSavedResume={keepSavedResume}
                  coreResumeProtection={miniPlayerHandoff.coreResumeProtection}
                  resumeAccountEpoch={resumeAccountEpoch}
                  editionId={selectedPlayback.edition.id}
                  presentationId={selectedPlayback.presentation.id}
                  renditionId={selectedPlayback.rendition.id}
                  versionPinned={versionPinned}
                  probeSource={selectedPlayback}
                  useVRViewer={sceneUsesEquirectangularViewer(playbackOptions, selectedPlayback)}
                  title={`${scene.title} — ${playedRendition?.label ?? selectedPlayback.rendition.label}`}
                  poster={scenePoster}
                  posterContent={
                    presentationPolicy.content.imageTreatment === 'placeholder' ||
                    !clientPolicy.imagesAllowed ||
                    !posterUrl ? (
                      <div
                        role="img"
                        aria-label={
                          presentationPolicy.content.imageTreatment === 'placeholder' ||
                          !clientPolicy.imagesAllowed
                            ? t`${scene.title} artwork hidden`
                            : t`${scene.title} artwork unavailable`
                        }
                        className="flex h-full w-full items-center justify-center bg-noir-850 text-sm text-pearl-500"
                      >
                        {t`Artwork hidden`}
                      </div>
                    ) : (
                      <PolicyImage
                        src={posterUrl}
                        alt={
                          posterCover.kind === 'cover'
                            ? t`${scene.title} cover`
                            : t`${scene.title} still`
                        }
                        fetchPriority="high"
                        onError={onPosterImageError}
                        className={
                          portraitRatio
                            ? 'h-full w-full object-contain'
                            : 'h-full w-full object-cover opacity-70 motion-safe:transition-transform motion-safe:duration-300 motion-safe:group-hover:scale-[1.01]'
                        }
                        allowed={clientPolicy.imagesAllowed}
                      />
                    )
                  }
                  castingAllowed={clientPolicy.castingAllowed}
                  interactiveDevicesAllowed={clientPolicy.interactiveDevicesAllowed}
                  vttPath={seekThumbnailUrl}
                  onPlanChange={handlePlanChange}
                  prominent
                  versionOptions={versionChoices.length > 1 ? versionOptions : undefined}
                  activeVersionIndex={activeVersionIndex}
                  onSelectVersion={selectVersion}
                  chapters={scenePlayback.chapters}
                  initialPosition={routeLoop ? routeLoop.startSeconds : scenePlayback.startSeconds}
                  loopRequest={loopRequest}
                  onSaveLoop={clipsAvailable ? onSaveLoop : undefined}
                  autoPlay={miniPlayerHandoff.autoPlay}
                  onReady={onPlayerReady}
                  onPlaybackStateChange={onPlayerPlaybackStateChange}
                  onCurrentTimeChange={onPlayerCurrentTimeChange}
                  docked={scrollDock.docked}
                />
              </ScenePlayerDock>
            )
          ) : (
            <div className="flex aspect-video items-center justify-center rounded-lg bg-noir-900 px-6 text-center">
              <div>
                <ExclamationTriangleIcon className="mx-auto h-7 w-7 text-pearl-600" />
                <p className="mt-3 text-sm font-medium text-pearl-200">{t`Playback unavailable`}</p>
                <p className="mt-1 text-sm text-pearl-500">
                  {isFilm
                    ? t`No available rendition is currently connected to this film.`
                    : t`No available rendition is currently connected to this scene.`}
                </p>
              </div>
            </div>
          )}
        </section>

        <header className={portraitRatio ? 'mt-2 min-w-0 md:mt-0' : 'mt-4'}>
          {scene.contentType === 'film' && (
            <Link
              to="/films"
              search={{ library: scene.library.id }}
              className="mb-1 inline-flex min-h-6 items-center rounded-sm text-sm font-medium text-crimson-300 hover:underline focus-visible:underline"
            >{t`Film`}</Link>
          )}
          {isAdmin && scene.contentType === 'conflict' && (
            <p className="mb-2 text-sm text-amber-300">{t`The locations disagree on this title’s type. Choose Scene or Film in the editor.`}</p>
          )}
          <div className="flex flex-wrap items-start gap-x-6 gap-y-3">
            <div className="min-w-0 flex-[1_1_20rem]">
              <h1 className="break-words text-xl font-semibold leading-snug text-pearl-50 sm:text-2xl">
                <bdi>{scene.title}</bdi>
              </h1>
              {visibleRelationshipKinds.includes('performer') && (
                <StarringLine
                  key={scene.id}
                  performers={relationships.performer}
                  film={scene.contentType === 'film'}
                />
              )}
            </div>
            <div
              role="group"
              aria-label={t`Title actions`}
              className="relative flex min-w-40 max-w-full flex-wrap items-center gap-1"
            >
              {(['previous', 'next'] as const).map((direction) => {
                const neighbor = playingList
                  ? direction === 'previous'
                    ? queue[indexInList - 1]
                    : nextInList
                  : resolveSavedCanonicalContinuation(scene.id, direction).canonicalSceneId;
                if (!neighbor) return null;
                const label = direction === 'previous' ? t`Previous` : t`Next`;
                return (
                  <button
                    key={direction}
                    type="button"
                    aria-label={label}
                    title={label}
                    onClick={() => openNeighbor(neighbor)}
                    className="inline-flex min-h-[44px] min-w-[44px] items-center justify-center rounded-md text-pearl-300 transition-colors hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                  >
                    {direction === 'previous' ? (
                      <ChevronLeftIcon className="rtl:-scale-x-100 h-5 w-5" />
                    ) : (
                      <ChevronRightIcon className="rtl:-scale-x-100 h-5 w-5" />
                    )}
                  </button>
                );
              })}
              {isFilm && versionChoices.length > 1 && playerAvailable && (
                <label className="flex min-h-11 min-w-0 max-w-full items-center gap-2 px-2 text-sm text-pearl-300">
                  {t`Version`}
                  <select
                    className="min-h-11 min-w-0 max-w-48 rounded-md bg-noir-800 px-2 text-pearl-100"
                    value={activeVersionIndex}
                    onChange={(event) => selectVersion(Number(event.target.value))}
                  >
                    <option value={AUTO_VERSION}>{t`Auto`}</option>
                    {versionChoices.map((choice, i) => {
                      const quality = sceneResolutions([choice])[0] || choice.rendition.label;
                      return (
                        <option key={choice.rendition.id} value={i}>
                          {quality} · {choice.edition.name} · {i + 1}
                        </option>
                      );
                    })}
                  </select>
                </label>
              )}
              {collectionsAvailable && (
                <SceneBookmark key={accountEpoch + scene.id} scene={scene} />
              )}
              {settled && subject && (
                <SceneLists key={'lists' + accountEpoch + scene.id} scene={scene} />
              )}
              {(isAdmin ||
                hasHistoryMenu ||
                (selectedRenditionCanDownload && selectedPlayback)) && (
                <details
                  ref={titleMenu}
                  onToggle={(event) => setTitleMenuOpen(event.currentTarget.open)}
                  className="group/actions"
                  onBlur={(event) => {
                    if (event.relatedTarget && !event.currentTarget.contains(event.relatedTarget))
                      event.currentTarget.open = false;
                  }}
                  onKeyDown={(event) => {
                    if (event.key === 'Escape' && event.currentTarget.open) {
                      event.stopPropagation();
                      event.currentTarget.open = false;
                      event.currentTarget.querySelector('summary')?.focus();
                    }
                  }}
                >
                  <summary
                    role="button"
                    aria-label={t`More title actions`}
                    className="flex size-11 cursor-pointer list-none group-open/actions:before:fixed group-open/actions:before:inset-0 group-open/actions:before:z-40 items-center justify-center rounded-md text-pearl-200 [&::-webkit-details-marker]:hidden hover:bg-noir-800 focus-visible:ring-2 focus-visible:ring-crimson-400"
                  >
                    <EllipsisHorizontalIcon className="size-6" />
                  </summary>
                  <div
                    onClick={(event) => {
                      event.currentTarget.closest('details')?.removeAttribute('open');
                    }}
                    className="absolute end-0 top-full z-50 mt-1 grid min-w-40 max-w-[90vw] rounded-lg border border-noir-700 bg-noir-850 p-1 shadow-lg"
                  >
                    {selectedRenditionCanDownload && selectedPlayback && (
                      <a
                        href={`/api/v1/scenes/${scene.id}/renditions/${selectedPlayback.rendition.id}/original`}
                        aria-label={t`Download original`}
                        title={t`Download original`}
                        className="inline-flex min-h-[44px] items-center gap-2 rounded-md px-2 text-sm text-pearl-200 transition-colors hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 sm:px-3"
                      >
                        <ArrowDownTrayIcon className="h-5 w-5" />
                        <span>{t`Download`}</span>
                      </a>
                    )}
                    {isAdmin && (
                      <button
                        type="button"
                        onClick={() => {
                          const playbackPosition = currentPlaybackPosition();
                          void navigate({
                            to: titleEditRoute(contentType),
                            params: { id: scene.id },
                            state: {
                              sceneEditorPlayback: playbackPosition
                                ? { sceneId: scene.id, ...playbackPosition }
                                : undefined,
                            },
                          });
                        }}
                        aria-label={`${t`Edit`} ${sceneLabel.toLowerCase()}`}
                        className="inline-flex min-h-[44px] items-center gap-2 rounded-md px-2 text-sm text-pearl-200 transition-colors hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 sm:px-3"
                      >
                        <PencilSquareIcon className="h-5 w-5" />
                        <span>{t`Edit`}</span>
                      </button>
                    )}
                    {titleMenuOpen && hasHistoryMenu && (
                      <React.Suspense fallback={null}>
                        <HistoryActions
                          key={accountEpoch + scene.id}
                          id={scene.id}
                          close={() => titleMenu.current?.removeAttribute('open')}
                        />
                      </React.Suspense>
                    )}
                  </div>
                </details>
              )}
            </div>
          </div>

          {clientPolicy.externalPlaybackAllowed && selectedPlayback && user && (
            <React.Suspense fallback={null}>
              <ExternalPlaybackActions
                key={`${user.id}:${scene.id}:${selectedPlayback.rendition.id}`}
                viewerId={user.id}
                sceneId={scene.id}
                selection={{
                  editionId: selectedPlayback.edition.id,
                  presentationId: selectedPlayback.presentation.id,
                  renditionId: selectedPlayback.rendition.id,
                  xrMode: externalPlaybackXRMode(selectedPlayback.presentation),
                }}
                vrSelection={
                  vrPlayback && vrPlayback.rendition.id !== selectedPlayback.rendition.id
                    ? {
                        editionId: vrPlayback.edition.id,
                        presentationId: vrPlayback.presentation.id,
                        renditionId: vrPlayback.rendition.id,
                        xrMode: externalPlaybackXRMode(vrPlayback.presentation),
                      }
                    : undefined
                }
              />
            </React.Suspense>
          )}

          {vrHubEligible && user && versionChoices.length > 0 && (
            <PlayInVRHubLink sceneId={scene.id} />
          )}

          {relationshipState.studio.isError && (
            <p role="alert" className="mt-3 text-sm text-crimson-300">
              {t`Could not load studios.`}
            </p>
          )}

          {(scene.description ||
            relationshipContentAvailable ||
            hasSceneCredits ||
            hasSceneFacts ||
            hasSceneSummary) && (
            <div
              className={`mt-5 grid gap-6 ${!portraitRatio && hasSceneFacts && (scene.description || relationshipContentAvailable || hasSceneCredits || hasSceneSummary) ? 'md:grid-cols-[minmax(0,1fr)_15rem] md:items-start' : ''}`}
            >
              <div className="min-w-0 space-y-4">
                {scene.description && <ClampedDescription text={scene.description} />}
                <SceneSpecGrid
                  isFilm={isFilm}
                  specs={sceneSpecs}
                  onChooseVersion={versionChoices.length > 1 ? chooseVersionStable : undefined}
                />
                <SceneFeatureBadges
                  interactive={showInteractiveBadge}
                  positions={positions}
                  jumpTargets={jumpTargets}
                  onJump={jumpToPositionStable}
                />
                {hasSceneCredits && <SceneCredits credits={sceneCredits} />}
                {relationshipContentAvailable && (
                  <section
                    className="space-y-6"
                    aria-label={isFilm ? t`About this film` : t`About this scene`}
                  >
                    {detailRelationshipKinds.map((kind) => {
                      const query = relationshipState[kind];
                      if (
                        query.isLoading ||
                        (!query.isError && detailRelationships[kind].length === 0)
                      )
                        return null;
                      return (
                        <div key={kind} className="space-y-2">
                          <h3 className="text-sm font-medium text-pearl-50">
                            {relationshipSectionLabel(kind)}
                          </h3>
                          {query.isError ? (
                            <div>
                              <p role="alert" className="text-sm text-crimson-300">
                                {t`Could not load ${relationshipPlural(kind)}.`}
                              </p>
                              <button
                                type="button"
                                onClick={() => query.refetch()}
                                className="mt-2 min-h-[44px] text-sm text-pearl-300 underline"
                              >
                                {t`Retry`}
                              </button>
                            </div>
                          ) : (
                            <ul
                              className={`flex flex-wrap ${kind === 'performer' ? 'gap-4' : 'gap-2'}`}
                            >
                              {detailRelationships[kind].map((entity) => (
                                <li key={entity.id}>
                                  <RelationshipLink
                                    entity={entity}
                                    filmLibraryId={
                                      scene.contentType === 'film' ? scene.library.id : undefined
                                    }
                                    imagesAllowed={clientPolicy.imagesAllowed}
                                  />
                                </li>
                              ))}
                            </ul>
                          )}
                        </div>
                      );
                    })}
                  </section>
                )}
              </div>
              {hasSceneFacts && (
                <dl className="grid min-w-0 content-start gap-2 rounded-lg border border-noir-800 bg-noir-900 p-4 text-sm [overflow-wrap:anywhere]">
                  {studios.length > 0 && (
                    <div>
                      <dt className="text-xs text-pearl-500">
                        {studios.length === 1 ? t`Studio` : t`Studios`}
                      </dt>
                      <dd className="flex flex-wrap gap-x-3">
                        {studios.map((studio) => (
                          <RelationshipLink
                            key={studio.id}
                            entity={studio}
                            imagesAllowed={clientPolicy.imagesAllowed}
                          />
                        ))}
                      </dd>
                    </div>
                  )}
                  {scene.studioCode && (
                    <div>
                      <dt className="text-xs text-pearl-500">{t`Studio code`}</dt>
                      <dd className="mt-1 text-pearl-100">{scene.studioCode}</dd>
                    </div>
                  )}
                  {showDirector && (
                    <div>
                      <dt className="text-xs text-pearl-500">{t`Director`}</dt>
                      <dd className="mt-1 text-pearl-100">{scene.director}</dd>
                    </div>
                  )}
                  {sceneLinks.length > 0 && (
                    <div>
                      <dt className="text-xs text-pearl-500">{t`Links`}</dt>
                      <dd className="flex min-w-0 flex-col items-start">
                        {sceneLinks.map(({ href, suffix }) => (
                          <SceneSiteLink key={href} href={href} suffix={suffix} />
                        ))}
                      </dd>
                    </div>
                  )}
                </dl>
              )}
            </div>
          )}
        </header>
      </div>
      <div className="mt-6 space-y-4 sm:space-y-6">
        {!editing && playerAvailable && clipsAvailable && (
          <React.Suspense fallback={null}>
            <SceneClips sceneId={scene.id} onPlay={playClip} />
          </React.Suspense>
        )}

        {!editing && sceneQuery.data && (
          <RelatedSceneRecommendations
            key={sceneId}
            performers={relationships.performer}
            studio={relationships.studio[0]}
            isFilm={sceneQuery.data.contentType === 'film'}
            libraryId={sceneQuery.data.library.id}
            sceneId={sceneId}
            imagesAllowed={clientPolicy.imagesAllowed}
          />
        )}
      </div>

      {presentations.length === 0 && (
        <p className="mt-8 text-sm text-pearl-500">
          {t`No playable presentations have been cataloged.`}
        </p>
      )}
      {savingClip && (
        <React.Suspense fallback={null}>
          <SaveClipDialog
            sceneId={scene.id}
            sceneTitle={scene.title}
            range={savingClip}
            onClose={() => setSavingClip(null)}
          />
        </React.Suspense>
      )}
    </article>
  );
};

const CanonicalSceneDetail: React.FC<CanonicalSceneDetailProps> = (props) => {
  const editing = useLocation({ select: (location) => location.pathname.endsWith('/edit') });
  const content = <CanonicalSceneDetailContent {...props} editing={editing} />;
  return editing ? <PrivateRoute requireAdmin>{content}</PrivateRoute> : content;
};

export default CanonicalSceneDetail;
