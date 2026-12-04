import { getFormattingLocale } from '../../i18n/formattingLocale';
import RelatedSceneRecommendations from '../../components/RelatedSceneRecommendations';
import React, { useCallback, useEffect, useMemo, useRef, useState } from 'react';
import { plural, t } from '@lingui/core/macro';
import { Link, useLocation, useNavigate, useParams, useSearch } from '@tanstack/react-router';
import { useMutation, useQueries, useQuery, useQueryClient } from '@tanstack/react-query';
import {
  ArrowDownTrayIcon,
  CheckCircleIcon,
  ChevronLeftIcon,
  ChevronRightIcon,
  ExclamationTriangleIcon,
  GlobeAltIcon,
  PencilSquareIcon,
} from '@heroicons/react/24/outline';

import { useSessionAuth } from '../context/SessionAuthProvider';
import { useSurface } from '../context/SurfaceProvider';
import { useAppLocale } from '../../i18n/LinguiAppProvider';
import { useMediaQuery } from '../../hooks/useMediaQuery';
import CanonicalPlaybackPlayer from '../../components/CanonicalPlaybackPlayer';
import { AUTO_VERSION } from '../../components/sceneVersionOptions';
import BackLink from '../../components/BackLink';
import { useBackOriginTitle } from '../../platform/router/backOriginTitles';
import ExternalPlaybackActions from '../../components/ExternalPlaybackActions';
import LoadErrorState from '../../components/LoadErrorState';
import PolicyImage from '../../components/PolicyImage';
import StudioArtwork from '../../components/StudioArtwork';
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
  listSceneFileLocations,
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
import {
  deleteRenditionTimedAction,
  listTimedActionCandidates,
  setRenditionTimedAction,
  type RenditionTimedAction,
  type TimedActionAxis,
  type TimedActionCandidate,
} from '../../platform/velvet/timedActionsSdk';
import { deriveSceneSpecs, hasInteractiveScript } from './sceneSpecs';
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
import { useSceneMiniPlayerHandoff } from './useSceneMiniPlayerHandoff';
import { useScenePlayerScrollDock } from './useScenePlayerScrollDock';
import ScenePlayerDock from '../../components/ScenePlayerDock';
import {
  clipRangeFromLoop,
  clipRangeFromSearch,
  loopFromClip,
  validateSceneRouteSearch,
  type ClipRange,
  type LoopRange,
  type LoopRequest,
} from '../../modules/clips/clipRange';
import { useClipsAvailable } from '../../platform/query/clipQueryOptions';
import type { Clip } from '../../platform/velvet/clipsSdk';
import { useScenePlayback } from '../../modules/playback/useScenePlayback';
import type { CoreResumeProtection } from '../../modules/playback/coreResumeProtection';
import { seekToChosenPosition } from '../../utils/playbackTrust';
import { resolveSavedCanonicalContinuation } from '../../modules/playback/continuationStore';
import { queryKeys } from '../../platform/query/keys';
import {
  catalogArtworkQuery,
  refreshSceneArtwork,
  sceneCoverTarget,
} from '../../platform/admin/generatedAssetsQueries';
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
import { useSceneCoverDisplay } from '../../platform/velvet/sceneCoverDisplay';

// Admin editing code (the editor, metadata refresh, artwork and generation panels) loads only
// on the edit route, so viewers do not download it with the scene page.
const CanonicalSceneEditor = React.lazy(() => import('./CanonicalSceneEditor'));
// Saved clips load only for a person whose server stores them.
const SceneClips = React.lazy(() => import('../../components/SceneClips'));
const SaveClipDialog = React.lazy(() => import('../../components/SaveClipDialog'));
// One empty list, so the memoized credits section keeps its props.
const NO_CREDITS: NonNullable<CanonicalScene['credits']> = [];

interface CanonicalSceneDetailProps {
  requestedSceneId?: string;
}

declare module '@tanstack/react-router' {
  interface HistoryState {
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

const SceneSiteLink: React.FC<{ href: string }> = ({ href }) => {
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
      aria-label={host}
      className="inline-flex min-h-11 min-w-11 max-w-full items-center justify-center gap-2 rounded-sm text-crimson-300 underline-offset-4 hover:underline focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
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
        <>
          <GlobeAltIcon className="h-4 w-4 shrink-0" aria-hidden="true" />
          <span className="truncate">{host}</span>
        </>
      )}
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

const presentationLabel = (kind: string, projection: string): string => {
  if (kind === 'vr180' || projection === 'equirectangular_180') return 'VR180';
  if (
    kind === 'vr360' ||
    kind === 'vr' ||
    projection === 'equirectangular_360' ||
    projection === 'cubemap' ||
    projection === 'cubemap_360'
  )
    return 'VR360';
  return '2D';
};

const formatFileSize = (bytes: number): string => {
  if (!Number.isFinite(bytes) || bytes < 0) return '';
  if (bytes < 1024) return `${Math.round(bytes)} B`;
  const units = ['KB', 'MB', 'GB', 'TB'];
  let value = bytes / 1024;
  let unitIndex = 0;
  while (value >= 1024 && unitIndex < units.length - 1) {
    value /= 1024;
    unitIndex += 1;
  }
  const digits = value >= 10 ? 1 : 2;
  return `${value.toFixed(digits)} ${units[unitIndex]}`;
};

const containerLabel = (value: string): string => {
  const formats = value
    .toLowerCase()
    .split(',')
    .map((format) => format.trim());
  if (formats.includes('mp4') && formats.includes('mov')) return 'MP4 / QuickTime';
  if (formats.includes('matroska') && formats.includes('webm')) return 'Matroska / WebM';
  return value ? formats.map((format) => format.toUpperCase()).join(' / ') : t`Container unknown`;
};

const frameRateLabel = (value?: string): string => {
  const parts = (value ?? '').split('/');
  const denominator = parts.length === 2 ? Number(parts[1]) : 1;
  const rate = Number(parts[0]) / denominator;
  return parts.length <= 2 && denominator > 0 && Number.isFinite(rate) && rate > 0
    ? `${Number(rate.toFixed(2))} fps`
    : t`Frame rate unknown`;
};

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
  entity: CatalogEntity;
  imagesAllowed: boolean;
}

const RelationshipLink: React.FC<RelationshipLinkProps> = ({ entity, imagesAllowed }) => {
  const content = (
    <>
      {entity.kind === 'studio' ? (
        // A 24 px chip: the studio's square mark, else its monogram, never
        // a wide logo cropped to a square.
        <StudioArtwork studio={entity} size={24} allowed={imagesAllowed} loading="lazy" />
      ) : entity.kind === 'performer' ? (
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
      <Link to="/scenes" search={{ tags: entity.id }} className={className}>
        {content}
      </Link>
    );
  }
  return <span className={className}>{content}</span>;
};

const seekAssetLabel = (type: string): string => {
  switch (type) {
    case 'preview':
      return t`Preview video`;
    case 'sprite':
      return t`Seek sprite`;
    case 'vtt':
      return t`WebVTT manifest`;
    case 'perceptual_fingerprint':
      return t`Perceptual fingerprint`;
    case 'heatmap':
      return t`Seek heatmap`;
    default:
      return t`Seek asset`;
  }
};

const seekAssetStatusLabel = (status: string): string => {
  switch (status) {
    case 'missing':
      return t`Missing`;
    case 'pending':
      return t`Pending`;
    case 'running':
      return t`Running`;
    case 'ready':
      return t`Ready`;
    case 'failed':
      return t`Failed`;
    case 'stale':
      return t`Stale`;
    default:
      return t`Unavailable`;
  }
};

const timedActionAxisLabel = (axis: string): string => {
  switch (axis) {
    case 'stroke':
      return t`Stroke`;
    case 'vibrate':
      return t`Vibration`;
    case 'suction':
      return t`Suction`;
    case 'lubricate':
      return t`Lubrication`;
    case 'surge':
      return t`Surge`;
    case 'sway':
      return t`Sway`;
    case 'twist':
      return t`Twist`;
    case 'roll':
      return t`Roll`;
    case 'pitch':
      return t`Pitch`;
    case 'valve':
      return t`Valve`;
    default:
      return t`Interactive axis`;
  }
};

const timedActionAxes: TimedActionAxis[] = [
  'stroke',
  'surge',
  'sway',
  'twist',
  'roll',
  'pitch',
  'vibrate',
  'valve',
  'suction',
  'lubricate',
];

interface RenditionTimedActionsProps {
  libraryId: string;
  renditionId: string;
  tracks: RenditionTimedAction[];
  isAdmin: boolean;
  onChanged: () => Promise<void>;
  candidates: TimedActionCandidate[];
}

const RenditionTimedActions: React.FC<RenditionTimedActionsProps> = ({
  libraryId,
  renditionId,
  tracks,
  isAdmin,
  onChanged,
  candidates,
}) => {
  const { locale } = useAppLocale();
  const summaryNumber = useMemo(
    () => new Intl.NumberFormat(getFormattingLocale(locale), { maximumFractionDigits: 1 }),
    [locale]
  );
  const [offsets, setOffsets] = useState<Record<string, string>>({});
  const [axisOverrides, setAxisOverrides] = useState<Record<string, TimedActionAxis>>({});
  const [candidateId, setCandidateId] = useState('');
  const [candidateAxis, setCandidateAxis] = useState<TimedActionAxis>('stroke');
  const mutation = useMutation({
    mutationFn: async ({
      track,
      remove,
      previousAxis,
    }: {
      track: RenditionTimedAction;
      remove?: boolean;
      previousAxis?: TimedActionAxis;
    }) => {
      if (remove) return deleteRenditionTimedAction(libraryId, renditionId, track.axis);
      const parsedOffset = Number(offsets[previousAxis ?? track.axis] ?? track.bindingOffsetMs);
      if (!Number.isSafeInteger(parsedOffset)) throw new Error(t`Offset must be a whole number.`);
      await setRenditionTimedAction(libraryId, renditionId, {
        assetId: track.assetId,
        axis: track.axis,
        previousAxis,
        bindingOffsetMs: parsedOffset,
        enabled: remove === undefined ? track.enabled : !track.enabled,
      });
    },
    onSuccess: onChanged,
  });

  if (tracks.length === 0 && (!isAdmin || candidates.length === 0)) return null;
  return (
    <div className="mt-3 border-t border-noir-800 pt-3">
      <p className="text-xs font-medium text-pearl-300">{t`Interactive actions`}</p>
      <ul className="mt-2 space-y-2 text-xs text-pearl-500">
        {tracks.map((track) => (
          <li key={track.axis} className="flex flex-wrap items-center gap-2">
            <span className="min-w-20 text-pearl-300">{timedActionAxisLabel(track.axis)}</span>
            <span>
              {plural(track.actionCount, { one: '# action', other: '# actions' })} ·{' '}
              {track.enabled ? t`Enabled` : t`Disabled`}
            </span>
            {track.summary?.version &&
              track.summary.heatmap.length > 0 &&
              (() => {
                const motionSummary = t`Motion summary: average ${summaryNumber.format(track.summary.averageSpeed)} position units per second, peak ${summaryNumber.format(track.summary.peakSpeed)} position units per second, active ${summaryNumber.format(track.summary.activeDurationMs / 1000)} seconds`;
                return (
                  <span
                    className="flex h-2 w-20 overflow-hidden rounded-sm bg-noir-800"
                    title={motionSummary}
                    aria-label={motionSummary}
                    role="img"
                  >
                    {track.summary.heatmap.map((intensity, index) => (
                      <span
                        key={index}
                        aria-hidden="true"
                        className="h-full flex-1 bg-pearl-400"
                        style={{ opacity: 0.12 + intensity * 0.0088 }}
                      />
                    ))}
                  </span>
                );
              })()}
            {isAdmin && (
              <>
                <label className="sr-only" htmlFor={`timed-offset-${renditionId}-${track.axis}`}>
                  {t`Binding offset in milliseconds`}
                </label>
                <input
                  id={`timed-offset-${renditionId}-${track.axis}`}
                  type="number"
                  min={-86400000}
                  max={86400000}
                  value={offsets[track.axis] ?? String(track.bindingOffsetMs)}
                  onChange={(event) =>
                    setOffsets((current) => ({ ...current, [track.axis]: event.target.value }))
                  }
                  className="h-9 w-28 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
                />
                <label className="sr-only" htmlFor={`timed-axis-${renditionId}-${track.axis}`}>
                  {t`Correct interactive axis`}
                </label>
                <select
                  id={`timed-axis-${renditionId}-${track.axis}`}
                  value={axisOverrides[track.axis] ?? track.axis}
                  onChange={(event) =>
                    setAxisOverrides((current) => ({
                      ...current,
                      [track.axis]: event.target.value as TimedActionAxis,
                    }))
                  }
                  className="h-9 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
                >
                  {timedActionAxes.map((axis) => (
                    <option key={axis} value={axis}>
                      {timedActionAxisLabel(axis)}
                    </option>
                  ))}
                </select>
                <button
                  type="button"
                  disabled={mutation.isPending}
                  onClick={() => {
                    const axis = axisOverrides[track.axis] ?? track.axis;
                    mutation.mutate({
                      track: { ...track, axis },
                      previousAxis: axis === track.axis ? undefined : track.axis,
                    });
                  }}
                  className="min-h-9 rounded border border-noir-600 px-3 text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                >
                  {t`Save binding`}
                </button>
                <button
                  type="button"
                  disabled={mutation.isPending}
                  onClick={() => mutation.mutate({ track, remove: false })}
                  className="min-h-9 rounded border border-noir-600 px-3 text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
                >
                  {track.enabled ? t`Disable` : t`Enable`}
                </button>
                <button
                  type="button"
                  disabled={mutation.isPending}
                  onClick={() => mutation.mutate({ track, remove: true })}
                  className="min-h-9 rounded border border-noir-700 px-3 text-pearl-400 hover:text-pearl-100 disabled:opacity-50"
                >
                  {t`Unbind`}
                </button>
              </>
            )}
          </li>
        ))}
      </ul>
      {isAdmin && candidates.length > 0 && (
        <div className="mt-3 flex flex-wrap items-end gap-2 border-t border-noir-800 pt-3">
          <label className="text-xs text-pearl-400" htmlFor={`timed-candidate-${renditionId}`}>
            {t`Unmatched script`}
            <select
              id={`timed-candidate-${renditionId}`}
              value={candidateId}
              onChange={(event) => {
                setCandidateId(event.target.value);
                const candidate = candidates.find((item) => item.assetId === event.target.value);
                if (candidate) setCandidateAxis(candidate.axis);
              }}
              className="mt-1 block min-h-9 max-w-64 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
            >
              <option value="">{t`Select a script`}</option>
              {candidates.map((candidate) => (
                <option key={`${candidate.assetId}-${candidate.axis}`} value={candidate.assetId}>
                  {timedActionAxisLabel(candidate.axis)} · {candidate.diagnosticCode}
                </option>
              ))}
            </select>
          </label>
          <label className="text-xs text-pearl-400" htmlFor={`timed-candidate-axis-${renditionId}`}>
            {t`Axis`}
            <select
              id={`timed-candidate-axis-${renditionId}`}
              value={candidateAxis}
              onChange={(event) => setCandidateAxis(event.target.value as TimedActionAxis)}
              className="mt-1 block min-h-9 rounded border border-noir-600 bg-noir-950 px-2 text-pearl-100"
            >
              {timedActionAxes.map((axis) => (
                <option key={axis} value={axis}>
                  {timedActionAxisLabel(axis)}
                </option>
              ))}
            </select>
          </label>
          <button
            type="button"
            disabled={!candidateId || mutation.isPending}
            onClick={() => {
              const candidate = candidates.find((item) => item.assetId === candidateId);
              if (!candidate) return;
              mutation.mutate({
                track: {
                  assetId: candidate.assetId,
                  axis: candidateAxis,
                  status: 'playable',
                  diagnosticCode: candidate.diagnosticCode,
                  parserVersion: '',
                  detectedVersion: '',
                  actionCount: 0,
                  bindingOffsetMs: 0,
                  enabled: true,
                  confidence: 1,
                  summary: {
                    version: '',
                    heatmap: [],
                    averageSpeed: 0,
                    peakSpeed: 0,
                    activeDurationMs: 0,
                  },
                },
              });
            }}
            className="min-h-9 rounded border border-noir-600 px-3 text-pearl-200 hover:bg-noir-800 disabled:opacity-50"
          >
            {t`Bind to rendition`}
          </button>
        </div>
      )}
      {mutation.isError && (
        <p role="alert" className="mt-2 text-xs text-crimson-300">
          {t`The interactive-action binding could not be updated.`}
        </p>
      )}
    </div>
  );
};

interface SceneMediaDetailsProps {
  scene: CanonicalScene;
  isAdmin: boolean;
  candidates: TimedActionCandidate[];
  onTimedActionsChanged: () => Promise<void>;
}

const SceneMediaDetails: React.FC<SceneMediaDetailsProps> = ({
  scene,
  isAdmin,
  candidates,
  onTimedActionsChanged,
}) => {
  const filesQuery = useQuery({
    queryKey: queryKeys.sceneFiles(scene.id),
    queryFn: ({ signal }) => listSceneFileLocations(scene.id, signal),
    staleTime: 30_000,
  });
  const filesByLocation = new Map(
    filesQuery.data?.map((file) => [`${file.renditionId}:${file.locationId}`, file]) ?? []
  );
  return (
    <div className="space-y-6">
      <header>
        <h2 className="text-base font-medium text-pearl-100">{t`Matched files`}</h2>
        <p className="mt-1 text-sm text-pearl-400">{t`Files attached to this scene and their editions and renditions.`}</p>
        {filesQuery.isLoading && (
          <p role="status" className="mt-2 text-sm text-pearl-500">{t`Loading file details…`}</p>
        )}
        {filesQuery.isError && (
          <p
            role="alert"
            className="mt-2 text-sm text-crimson-300"
          >{t`File details could not be loaded.`}</p>
        )}
      </header>
      {scene.editions.map((edition) => (
        <section key={edition.id}>
          <h3 className="text-sm font-medium text-pearl-100">
            <bdi>{edition.name}</bdi>
          </h3>
          <div className="mt-3 overflow-x-auto">
            <table className="w-full border-collapse text-start text-sm">
              <thead>
                <tr className="border-b border-noir-700 text-xs text-pearl-500">
                  <th scope="col" className="py-2 pe-4 font-medium">{t`Format`}</th>
                  <th scope="col" className="py-2 pe-4 font-medium">{t`Info`}</th>
                  <th scope="col" className="py-2 font-medium">{t`Path`}</th>
                </tr>
              </thead>
              <tbody>
                {edition.presentations.flatMap((presentation) => {
                  const label = presentationLabel(presentation.kind, presentation.projection);
                  const isVR = label !== '2D';
                  return presentation.renditions.flatMap((rendition) => {
                    const locations = rendition.availability.length
                      ? rendition.availability
                      : [undefined];
                    return locations.map((location, index) => {
                      const file = location
                        ? filesByLocation.get(`${rendition.id}:${location.locationId}`)
                        : undefined;
                      const size = file ? formatFileSize(file.sizeBytes) : '';
                      return (
                        <tr
                          key={`${rendition.id}:${location?.locationId ?? index}`}
                          className="border-b border-noir-800 align-top"
                        >
                          <th scope="row" className="py-3 pe-4 font-medium text-pearl-100">
                            {label}
                            {location &&
                              (location.available ? (
                                <CheckCircleIcon
                                  className="ms-2 inline h-4 w-4 text-emerald-400"
                                  aria-label={t`Available`}
                                />
                              ) : (
                                <ExclamationTriangleIcon
                                  className="ms-2 inline h-4 w-4 text-amber-400"
                                  aria-label={t`Unavailable`}
                                />
                              ))}
                          </th>
                          <td className="py-3 pe-4 text-xs text-pearl-400">
                            {index === 0 ? (
                              <p className="font-medium text-pearl-200">{rendition.label}</p>
                            ) : null}
                            <p className="mt-1">
                              {rendition.width}×{rendition.height} ·{' '}
                              {rendition.videoCodec.toUpperCase()} ·{' '}
                              <span title={rendition.container}>
                                {containerLabel(rendition.container)}
                              </span>
                              {' · '}
                              {frameRateLabel(rendition.frameRate)}
                              {' · '}
                              {rendition.bitrate > 0
                                ? `${Number((rendition.bitrate / 1000000).toFixed(2))} Mbps`
                                : t`Bitrate unknown`}
                            </p>
                            <p className="mt-1">
                              {presentation.stereoLayout.replaceAll('_', ' ')}
                              {size ? ` · ${size}` : ''}
                            </p>
                            {location ? (
                              <p className="mt-1">
                                {location.source.name} —{' '}
                                {location.available ? t`available` : t`unavailable`}
                              </p>
                            ) : null}
                            {index === 0 && isVR && presentation.flatViewMode !== 'disabled' ? (
                              <p className="mt-1 text-pearl-500">{t`View in a 2D window`}</p>
                            ) : null}
                          </td>
                          <td className="py-3 break-all font-mono text-xs text-pearl-300">
                            {file?.relativePath || location?.source.name || t`No file path`}
                          </td>
                        </tr>
                      );
                    });
                  });
                })}
              </tbody>
            </table>
          </div>
          <div className="mt-4 space-y-4">
            {edition.presentations.flatMap((presentation) =>
              presentation.renditions.map((rendition) => (
                <div key={rendition.id}>
                  <p className="text-xs font-medium text-pearl-300">{t`Seek assets`}</p>
                  <ul className="mt-2 grid grid-cols-2 gap-x-3 gap-y-1 text-xs text-pearl-500">
                    {rendition.seekAssets.map((asset) => (
                      <li key={asset.type}>
                        {asset.status === 'ready' && asset.url ? (
                          <a
                            className="text-pearl-300 underline hover:text-pearl-100"
                            href={asset.url}
                          >
                            {seekAssetLabel(asset.type)}
                          </a>
                        ) : (
                          <span>
                            {seekAssetLabel(asset.type)} — {seekAssetStatusLabel(asset.status)}
                          </span>
                        )}
                      </li>
                    ))}
                  </ul>
                  <RenditionTimedActions
                    libraryId={scene.library.id}
                    renditionId={rendition.id}
                    tracks={rendition.timedActions ?? []}
                    isAdmin={isAdmin}
                    onChanged={onTimedActionsChanged}
                    candidates={candidates}
                  />
                </div>
              ))
            )}
          </div>
        </section>
      ))}
    </div>
  );
};

const CanonicalSceneDetailContent: React.FC<CanonicalSceneDetailProps & { editing: boolean }> = ({
  requestedSceneId,
  editing,
}) => {
  const navigate = useNavigate();
  const editorPlayback = useLocation({ select: (location) => location.state.sceneEditorPlayback });
  const params = useParams({ strict: false }) as { id?: string };
  const requestedId = requestedSceneId || params.id || '';
  const { user } = useSessionAuth();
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
  const [autoSelection, setAutoSelection] = useState<{
    key: string;
    option: ReturnType<typeof canonicalPlaybackOptions>[number];
  }>();
  const { epoch: accountEpoch } = useAccountKey();
  const [playbackPlan, setPlaybackPlan] = useState<PlaybackPlan | null>(null);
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
  // An immersive or look-around (3D) view never docks.
  const [playerShows3D, setPlayerShows3D] = useState(false);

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
        to: '/scene/$id',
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
  const autoPlan =
    !selectedRenditionId && playbackPlan?.sceneId === sceneId ? playbackPlan : undefined;
  const playedRendition = autoPlan?.rendition ?? selectedPlayback?.rendition;
  const playedPresentation = autoPlan?.presentation ?? selectedPlayback?.presentation;
  const catalogRendition = autoPlan
    ? playbackOptions.find((option) => option.rendition.id === autoPlan.rendition.id)?.rendition
    : selectedCatalogRendition;
  const seekThumbnailUrl = readySeekThumbnailUrl(catalogRendition?.seekAssets);
  const playbackDuration = playedRendition ? playedRendition.durationMs / 1000 : undefined;
  // An opened scene whose timeline or hover preview (flat or VR) is still being generated asks for
  // them to go first.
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
    clientPolicy.imagesAllowed && (playbackDuration ?? 0) > 0 && (knownWaiting || stereoMayWait),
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
  const posterUrl = posterCover.kind === 'placeholder' ? '' : posterCover.url;
  const onPosterImageError = posterCover.kind === 'backup' ? onPosterError : undefined;
  const scenePoster =
    presentationPolicy.content.imageTreatment !== 'placeholder' &&
    clientPolicy.imagesAllowed &&
    posterScene
      ? posterUrl || undefined
      : undefined;
  // Mini-Player Continuity keys sessions by the scene route, so only the canonical route hands off.
  const miniPlayerHandoff = useSceneMiniPlayerHandoff(
    sceneQuery.data && selectedPlayback && requestedId === sceneQuery.data.id
      ? {
          sceneId: sceneQuery.data.id,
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
    sceneQuery.data && selectedPlayback && requestedId === sceneQuery.data.id
      ? sceneQuery.data.id
      : '';
  const scrollDock = useScenePlayerScrollDock({
    sceneId: handoffSceneId,
    slot: playerSlot,
    canDock: !playerShows3D,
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
  useEffect(() => {
    if (editing || selectedRenditionId || !scenePlayback.ready) {
      setAutoSelection(undefined);
      return;
    }
    // Keep the player's request stable while refetches update the catalog.
    if (!frozenAutoSelection && playerAvailable && selectedPlayback) {
      setAutoSelection({ key: autoSelectionKey, option: selectedPlayback });
    }
  }, [
    autoSelectionKey,
    editing,
    frozenAutoSelection,
    playerAvailable,
    scenePlayback.ready,
    selectedPlayback,
    selectedRenditionId,
  ]);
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
    <div className="mx-auto mb-2 w-full max-w-[calc((100dvh-10.25rem)*16/9)]">
      <BackLink
        fallbackTo="/scenes"
        fallbackLibrary={library}
        fallbackLabel={t`Back to scenes`}
        className="inline-flex min-h-[44px] items-center gap-2 text-sm text-pearl-500 transition-colors hover:text-pearl-200"
      />
    </div>
  );
  if (identityQuery.isLoading || sceneQuery.isLoading)
    return scenePoster ? (
      <div className="mx-auto min-h-full max-w-[1800px] px-4 py-6 sm:px-6 sm:py-8 lg:px-8">
        {backRow()}
        <div
          className="mx-auto w-full max-w-[calc((100dvh-10.25rem)*16/9)] overflow-hidden rounded-xl bg-black shadow-2xl shadow-black/40"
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
          {t`Loading scene…`}
        </div>
      </div>
    ) : (
      <div role="status" className="px-4 py-12 text-center text-sm text-pearl-500">
        {t`Loading scene…`}
      </div>
    );
  const error = identityQuery.error || sceneQuery.error;
  // A failed background refresh keeps the scene already on screen. Server text never reaches
  // the viewer; retry runs only when they ask.
  if (error && !sceneQuery.data) {
    const backToScenes = (
      <BackLink
        fallbackTo="/scenes"
        fallbackLabel={t`Back to scenes`}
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
          <p className="text-crimson-400">{t`This scene is unavailable.`}</p>
          <p className="text-sm text-pearl-400">
            {t`It may have been removed, or you may not have access to it.`}
          </p>
          {backToScenes}
        </div>
      );
    return (
      <div className="mx-auto w-full max-w-xl px-4">
        <LoadErrorState
          title={t`This scene could not be loaded.`}
          onRetry={() => {
            if (identityQuery.error) void identityQuery.refetch();
            else void sceneQuery.refetch();
          }}
          secondaryAction={backToScenes}
        />
      </div>
    );
  }
  const scene = sceneQuery.data;
  if (!scene) return null;
  const sceneLinks = [...new Set(scene.urls ?? [])].filter((value) => {
    try {
      return ['http:', 'https:'].includes(new URL(value).protocol);
    } catch {
      return false;
    }
  });
  const showDirector = showsDirectorField(scene.director, scene.credits);
  const hasSceneFacts = Boolean(scene.studioCode || showDirector || sceneLinks.length);

  const sceneLabel = presentationPolicy.content.labels.scene ?? t`Scene`;
  const visibleRelationshipKinds = relationshipKinds.filter((kind) => {
    const field = kind === 'performer' ? 'performers' : kind === 'tag' ? 'tags' : kind;
    return presentationPolicy.content.visibleFields.includes(field);
  });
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
  const relationshipContentAvailable = detailRelationshipKinds.some(
    (kind) => relationshipState[kind].isError || relationships[kind].length > 0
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
            externalAliases: scene.externalAliases,
            studioNames: relationships.studio.map((studio) => studio.name),
            imagesAllowed: clientPolicy.imagesAllowed,
          }}
          artwork={{
            libraryId: scene.library.id,
            sceneId: scene.id,
            imagesAllowed: clientPolicy.imagesAllowed,
          }}
          mediaDetails={
            <>
              <SceneMediaDetails
                scene={scene}
                isAdmin={isAdmin}
                candidates={candidateQuery.data ?? []}
                onTimedActionsChanged={() =>
                  queryClient.invalidateQueries({ queryKey: queryKeys.canonicalScene(sceneId) })
                }
              />
            </>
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
              void navigate({ to: '/scene/$id', params: { id: scene.id } });
          }}
          onSave={(value) => sceneEditMutation.mutate(value)}
        />
      </React.Suspense>
    );

  return (
    <article
      className="mx-auto min-h-full max-w-[1800px] px-4 py-6 sm:px-6 sm:py-8 lg:px-8"
      data-presentation-contrast={presentationPolicy.accessibility.contrast}
      data-presentation-focus={presentationPolicy.accessibility.focus}
      data-presentation-input={presentationPolicy.accessibility.inputMode}
      data-presentation-reduced-motion={presentationPolicy.accessibility.reducedMotion}
      style={{ fontSize: presentationPolicy.accessibility.fontSize }}
      aria-label={presentationPolicy.accessibility.ariaLabel}
    >
      {backRow(scene.library.id)}
      <section
        ref={setPlayerFrame}
        tabIndex={-1}
        aria-label={t`Playback`}
        data-testid="scene-detail-player-frame"
        className="relative mx-auto w-full focus:outline-none max-w-[calc((100dvh-10.25rem)*16/9)] overflow-hidden rounded-xl bg-black shadow-2xl shadow-black/40"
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
                key={`${selectedPlayback.rendition.id}:${versionPinned ? 'pinned' : 'auto'}:${resumeAccountEpoch}`}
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
                      className="h-full w-full object-cover opacity-70 transition-transform duration-300 group-hover:scale-[1.01] motion-reduced:transition-none"
                      allowed={clientPolicy.imagesAllowed}
                    />
                  )
                }
                castingAllowed={clientPolicy.castingAllowed}
                interactiveDevicesAllowed={clientPolicy.interactiveDevicesAllowed}
                vttPath={seekThumbnailUrl}
                onPlanChange={setPlaybackPlan}
                prominent
                versionOptions={versionChoices.length > 1 ? versionOptions : undefined}
                activeVersionIndex={activeVersionIndex}
                onSelectVersion={(index) => {
                  miniPlayerHandoff.discardHandoff();
                  if (index === AUTO_VERSION) {
                    setVersionPin(undefined);
                    return;
                  }
                  const choice = versionChoices[index];
                  if (!choice) return;
                  setVersionPin({ sceneId, renditionId: choice.rendition.id });
                }}
                chapters={scenePlayback.chapters}
                initialPosition={routeLoop ? routeLoop.startSeconds : scenePlayback.startSeconds}
                loopRequest={loopRequest}
                onSaveLoop={clipsAvailable ? onSaveLoop : undefined}
                autoPlay={miniPlayerHandoff.autoPlay}
                onReady={onPlayerReady}
                onPlaybackStateChange={onPlayerPlaybackStateChange}
                onCurrentTimeChange={onPlayerCurrentTimeChange}
                onVRViewChange={setPlayerShows3D}
              />
            </ScenePlayerDock>
          )
        ) : (
          <div className="flex aspect-video items-center justify-center rounded-lg bg-noir-900 px-6 text-center">
            <div>
              <ExclamationTriangleIcon className="mx-auto h-7 w-7 text-pearl-600" />
              <p className="mt-3 text-sm font-medium text-pearl-200">{t`Playback unavailable`}</p>
              <p className="mt-1 text-sm text-pearl-500">
                {t`No available rendition is currently connected to this scene.`}
              </p>
            </div>
          </div>
        )}
      </section>

      <div className="mt-6 space-y-4 sm:space-y-6">
        <header>
          <h1 className="text-xl font-semibold leading-snug text-pearl-50 sm:text-2xl">
            <bdi>{scene.title}</bdi>
          </h1>
          <div className="mt-3 flex flex-wrap items-center justify-between gap-x-4 gap-y-2">
            <div className="flex min-w-0 flex-wrap items-center gap-y-1 text-sm text-pearl-300">
              {relationships.studio.map((studio, index) => (
                <React.Fragment key={studio.id}>
                  {index > 0 && (
                    <span className="mx-2 text-pearl-500" aria-hidden="true">
                      ·
                    </span>
                  )}
                  <RelationshipLink entity={studio} imagesAllowed={clientPolicy.imagesAllowed} />
                </React.Fragment>
              ))}
            </div>
            <div className="flex shrink-0 items-center gap-1">
              {(['previous', 'next'] as const).map((direction) => {
                const continuation = resolveSavedCanonicalContinuation(scene.id, direction);
                if (continuation.kind !== 'ready' || !continuation.canonicalSceneId) return null;
                const label = direction === 'previous' ? t`Previous` : t`Next`;
                return (
                  <button
                    key={direction}
                    type="button"
                    aria-label={label}
                    title={label}
                    onClick={() =>
                      navigate({
                        to: '/scene/$id',
                        params: { id: continuation.canonicalSceneId! },
                      })
                    }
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
              {selectedRenditionCanDownload && selectedPlayback && (
                <a
                  href={`/api/v1/scenes/${scene.id}/renditions/${selectedPlayback.rendition.id}/original`}
                  aria-label={t`Download original`}
                  title={t`Download original`}
                  className="inline-flex min-h-[44px] items-center gap-2 rounded-md px-2 text-sm text-pearl-200 transition-colors hover:bg-noir-800 hover:text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400 sm:px-3"
                >
                  <ArrowDownTrayIcon className="h-5 w-5" />
                  <span className="hidden sm:inline">{t`Download`}</span>
                </a>
              )}
              {isAdmin && (
                <button
                  type="button"
                  onClick={() => {
                    const playbackPosition = currentPlaybackPosition();
                    void navigate({
                      to: '/scene/$id/edit',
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
                  <span className="hidden sm:inline">{t`Edit`}</span>
                </button>
              )}
            </div>
          </div>

          {visibleRelationshipKinds.includes('performer') && (
            <StarringLine performers={relationships.performer} />
          )}

          {clientPolicy.externalPlaybackAllowed && selectedPlayback && user && (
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
              className={`mt-5 grid gap-6 ${hasSceneFacts && (scene.description || relationshipContentAvailable || hasSceneCredits || hasSceneSummary) ? 'md:grid-cols-[minmax(0,1fr)_15rem] md:items-start' : ''}`}
            >
              <div className="min-w-0 space-y-6">
                <SceneSpecGrid
                  specs={sceneSpecs}
                  onChooseVersion={versionChoices.length > 1 ? chooseVersionStable : undefined}
                />
                <SceneFeatureBadges
                  interactive={showInteractiveBadge}
                  positions={positions}
                  jumpTargets={jumpTargets}
                  onJump={jumpToPositionStable}
                />
                {scene.description && <ClampedDescription text={scene.description} />}
                {hasSceneCredits && <SceneCredits credits={sceneCredits} />}
                {relationshipContentAvailable && (
                  <section className="space-y-6" aria-label={t`About this scene`}>
                    {detailRelationshipKinds.map((kind) => {
                      const query = relationshipState[kind];
                      if (query.isLoading || (!query.isError && relationships[kind].length === 0))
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
                              {relationships[kind].map((entity) => (
                                <li key={entity.id}>
                                  <RelationshipLink
                                    entity={entity}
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
                <dl className="grid content-start gap-4 border-t border-noir-800 pt-4 text-sm md:border-s md:border-t-0 md:ps-6 md:pt-0">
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
                      <dt className="text-xs text-pearl-500">{t`URLs`}</dt>
                      <dd className="mt-1 flex flex-wrap items-start gap-x-4">
                        {sceneLinks.map((value) => (
                          <SceneSiteLink key={value} href={value} />
                        ))}
                      </dd>
                    </div>
                  )}
                </dl>
              )}
            </div>
          )}
        </header>

        {!editing && playerAvailable && clipsAvailable && (
          <React.Suspense fallback={null}>
            <SceneClips sceneId={scene.id} onPlay={playClip} />
          </React.Suspense>
        )}

        {!editing && sceneQuery.data && (
          <RelatedSceneRecommendations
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
