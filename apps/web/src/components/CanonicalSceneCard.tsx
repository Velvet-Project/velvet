import WideFilmArtwork from './WideFilmArtwork';
import { useCardMenu } from './useCardMenu';
import { useFilmLayout } from '../hooks/useFilmLayout';
import { titleRoute } from '../platform/router/titleRoute';
import type {
  RecommendationFeedback,
  RecommendationFeedbackCommand,
} from '../modules/user-data/recommendationFeedback';
import useCardCast from './useCardCast';
import React, { useCallback, useEffect, useId, useState } from 'react';
import { Link } from '@tanstack/react-router';
import {
  BookmarkIcon as BookmarkOutlineIcon,
  ClockIcon,
  FilmIcon,
  EllipsisHorizontalCircleIcon,
  ExclamationTriangleIcon,
  PhotoIcon,
} from '@heroicons/react/24/outline';
import { BookmarkIcon } from '@heroicons/react/24/solid';
import { t } from '@lingui/core/macro';
import { useAppLocale } from '../i18n/LinguiAppProvider';

import { useSceneCardProgress } from '../app/context/SceneCardProgressProvider';
import { formatShortDate } from '../utils/formatting';
import { resolutionClass } from '../platform/velvet/presentationSpecs';
import { useCollectionsAvailability } from '../app/context/CollectionsProvider';
import { useFavorites } from '../hooks/useFavorites';
import PolicyImage from './PolicyImage';
import FeedReasonChip from './FeedReasonChip';
import { useSceneCardPreview } from './SceneCardPreview';
import { selectScenePreview } from './scenePreviewSelection';
import { packedEye } from '../platform/velvet/stereoEye';
import { useIsVRHeadset } from '../modules/webxr/hooks/useVRHeadsetDetection';
import { GENERATED_CONTENT_URL } from '../platform/velvet/generatedAssetContent';
import { useSceneCoverDisplay } from '../platform/velvet/sceneCoverDisplay';
import SceneCardScrubber from './SceneCardScrubber';
import { formatRemainingTime } from '../hooks/usePlaybackProgress';
import { usePlaybackWarmIntent } from '../hooks/usePlaybackWarmIntent';
import { startJourneyOnLinkActivation } from '../platform/performance/useJourney';
import {
  previewWaiting,
  scrubberWaiting,
  useScrubberPriorityOnView,
} from '../modules/scrubber-priority/useScrubberPriority';
import type { CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import type { FeedReason } from '../utils/recommendations';

const TitleActions = React.lazy(() => import('./TitleActions'));

interface CanonicalSceneCardProps {
  scene: CanonicalSceneListItem;
  imagesAllowed: boolean;
  showUnorganizedStatus?: boolean;
  onOpen?: (sceneId: string) => void;
  removeResume?: () => void;
  imagePriority?: 'high' | 'low' | 'auto';
  feedReason?: FeedReason;
  onRecommendationFeedback?: (command: RecommendationFeedbackCommand) => void;
  recommendationFeedback?: RecommendationFeedback;
  showProgress?: boolean;
  landscape?: boolean;
  compactPoster?: boolean;
  disablePreview?: boolean;
  favorited?: boolean;
  collectionsEnabled?: boolean;
  onFavoriteClick?: (event: React.MouseEvent<HTMLButtonElement>) => void | Promise<void>;
}

const formatDuration = (durationMs: number): string => {
  const totalSeconds = Math.max(0, Math.floor(durationMs / 1000));
  const hours = Math.floor(totalSeconds / 3600);
  const minutes = Math.floor((totalSeconds % 3600) / 60);
  const seconds = totalSeconds % 60;
  return hours > 0
    ? `${hours}:${minutes.toString().padStart(2, '0')}:${seconds.toString().padStart(2, '0')}`
    : `${minutes.toString().padStart(2, '0')}:${seconds.toString().padStart(2, '0')}`;
};

const thumbnailBadge =
  'inline-flex items-center gap-1 rounded bg-noir-950/85 px-1.5 py-0.5 font-mono text-xs text-pearl-100';

function vrAngle(scene: CanonicalSceneListItem): number | undefined {
  if (!scene.isVr) return undefined;
  const sourceProjection = scene.previewSource?.projection ?? scene.scrubberSource?.projection;
  const projections = scene.cardRendition
    ? [scene.cardRendition.projection]
    : (scene.projections ?? (sourceProjection ? [sourceProjection] : []));
  const angles = projections.map((projection) => {
    if (projection === 'equirectangular' || projection === 'cubemap') return 360;
    return Number(/^(?:equirectangular|cubemap|fisheye)_(\d{3})$/.exec(projection)?.[1]) || 0;
  });
  return Math.max(0, ...angles) || undefined;
}

const CanonicalSceneCard: React.FC<CanonicalSceneCardProps> = ({
  scene,
  imagesAllowed,
  showUnorganizedStatus = false,
  onOpen,
  removeResume,
  imagePriority = 'low',
  feedReason,
  onRecommendationFeedback,
  recommendationFeedback,
  showProgress: progressEnabled = true,
  landscape = false,
  compactPoster = false,
  disablePreview = false,
  favorited,
  collectionsEnabled,
  onFavoriteClick,
}) => {
  const { locale } = useAppLocale();
  const { available: collectionsAvailable } = useCollectionsAvailability();
  const { isSceneFavorited, addSceneFavorite, removeSceneFavorite } = useFavorites();
  const saved = favorited ?? isSceneFavorited(scene.id);
  const saveAvailable = collectionsEnabled ?? collectionsAvailable;
  const [bookmark, setBookmark] = useState<'idle' | 'saving' | 'failed'>('idle');
  const toggleFavorite = async (event: React.MouseEvent<HTMLButtonElement>) => {
    event.preventDefault();
    event.stopPropagation();
    if (bookmark === 'saving') return;
    setBookmark('saving');
    try {
      if (onFavoriteClick) {
        await onFavoriteClick(event);
      } else if (saved) {
        await removeSceneFavorite(scene.id);
      } else {
        await addSceneFavorite({
          id: scene.id,
          libraryId: scene.libraryId,
          title: scene.title,
          releaseDate: scene.releaseDate,
          isVr: scene.isVr,
          projections: scene.projections,
          cardRendition: scene.cardRendition,
          width: scene.width,
          height: scene.height,
          files: [{ duration: scene.durationMs / 1000, width: scene.width, height: scene.height }],
          performers: scene.performers,
          tags: scene.tags,
          studio: scene.studios[0],
          paths: { screenshot: scene.artworkUrl },
        });
      }
    } finally {
      setBookmark('idle');
    }
  };
  const menu = useCardMenu();
  const menuId = scene.libraryId + scene.id;
  const [scrubPosition, setScrubPosition] = useState<{ key: string; positionMs: number } | null>(
    null
  );
  const [scrubbedScene, setScrubbedScene] = useState<string | null>(null);
  const scrubberUrl = scene.scrubberState === 'ready' ? scene.scrubberUrl : '';
  const scrubberAllowed =
    scene.durationMs > 0 &&
    !!scrubberUrl &&
    GENERATED_CONTENT_URL.test(scrubberUrl) &&
    scrubberUrl.startsWith(`/api/v1/libraries/${scene.libraryId}/generated-assets/`);
  const scrubKey = `${scene.id}:${scrubberUrl}`;
  const scrubbing = scrubberAllowed && scrubbedScene === scrubKey;
  const studio = scene.studios[0];
  const releaseDate = scene.releaseDate;
  const releaseMonth =
    releaseDate && Number.isFinite(Date.parse(releaseDate))
      ? formatShortDate(releaseDate, locale, { month: 'short', year: 'numeric' })
      : undefined;
  const qualityClass =
    scene.cardRendition?.qualityClass ?? resolutionClass(scene.width, scene.height, scene.isVr);
  const quality =
    qualityClass === '4K' || (!qualityClass && scene.height >= 2160)
      ? t`4K`
      : qualityClass || (scene.height > 0 ? `${scene.height}p` : undefined);
  const viewAngle = vrAngle(scene);
  const reason =
    feedReason?.type === 'recommendation' && !feedReason.because.trim() ? undefined : feedReason;
  const warmIntent = usePlaybackWarmIntent(scene.id);
  const handleOpen = (event: React.MouseEvent<HTMLAnchorElement>) => {
    startJourneyOnLinkActivation('scene_open', event);
    onOpen?.(scene.id);
  };
  // A flat card never shows a VR scene's two eyes side by side. A VR device shows
  // the normal 3D preview: the stereo clip, or the packed preview as it is.
  const vrDevice = useIsVRHeadset();
  const selectedPreview = selectScenePreview(scene, vrDevice ? 'stereo' : 'flat');
  const { interactions, preview, manualPreviewAllowed } = useSceneCardPreview(
    selectedPreview.kind === 'none' ? null : selectedPreview.url,
    imagesAllowed && !disablePreview && menu.active !== menuId,
    scrubbing,
    scrubPosition?.key === scrubKey && scrubberAllowed
      ? {
          sceneId: scene.id,
          timelineUrl: scrubberUrl!,
          positionMs: scrubPosition.positionMs,
          display: vrDevice ? 'stereo' : 'flat',
        }
      : undefined,
    !vrDevice && selectedPreview.kind === 'one-eye' ? selectedPreview.eye : undefined
  );
  // A card that would show a scrubber or hover preview (flat or VR) still being generated asks for
  // them to go first, under the same image rules as the scrubber and
  // preview.
  const scrubberPriorityRef = useScrubberPriorityOnView<HTMLElement>(
    scene.libraryId,
    scene.id,
    manualPreviewAllowed &&
      scene.durationMs > 0 &&
      (scrubberWaiting(scene.scrubberState) ||
        previewWaiting(scene.previewState) ||
        previewWaiting(scene.stereoPreviewState))
  );
  // The scrubber owns live position feedback; the card only receives the final position.
  const commitScrubPosition = useCallback(
    (positionMs: number) => setScrubPosition({ key: scrubKey, positionMs }),
    [scrubKey]
  );
  const changeScrubActive = useCallback(
    (active: boolean) => setScrubbedScene(active ? scrubKey : null),
    [scrubKey]
  );
  useEffect(() => {
    if (!manualPreviewAllowed) {
      setScrubbedScene(null);
      setScrubPosition(null);
    }
  }, [manualPreviewAllowed]);

  // A backup still that fails to load gives way to the placeholder.
  const { display: coverDisplay, onError: onCoverError } = useSceneCoverDisplay(scene, {
    fallbackOnCoverError: true,
  });
  const portrait =
    (!scene.contentType || scene.contentType === 'scene') &&
    !scene.isVr &&
    scene.width > 0 &&
    scene.height > scene.width;
  const image =
    coverDisplay.kind !== 'placeholder' ? (
      <PolicyImage
        key={coverDisplay.url}
        src={coverDisplay.url}
        allowed={imagesAllowed}
        alt={coverDisplay.kind === 'cover' ? t`${scene.title} cover` : t`${scene.title} still`}
        data-cover={coverDisplay.kind}
        loading={imagePriority === 'high' ? 'eager' : 'lazy'}
        fetchPriority={imagePriority}
        decoding="async"
        onError={onCoverError}
        className={
          portrait || (scene.contentType === 'film' && coverDisplay.kind !== 'backup')
            ? 'h-full w-full object-contain'
            : 'h-full w-full object-cover transition-transform duration-200 group-hover:scale-[1.02] motion-reduced:transition-none'
        }
      />
    ) : null;
  const resume = useSceneCardProgress(scene.id);
  const showProgress =
    progressEnabled &&
    !!resume &&
    !resume.completed &&
    Number.isFinite(resume.positionSeconds) &&
    resume.positionSeconds > 0 &&
    Number.isFinite(resume.durationSeconds) &&
    resume.durationSeconds > 0 &&
    resume.positionSeconds < resume.durationSeconds;
  const remainingSeconds = showProgress ? resume.durationSeconds - resume.positionSeconds : 0;
  const progressPercentage = showProgress
    ? (resume.positionSeconds / resume.durationSeconds) * 100
    : 0;
  const progressId = useId();
  const reasonChip = reason && (
    <FeedReasonChip
      isFilm={scene.contentType === 'film'}
      reason={reason}
      vote={
        recommendationFeedback?.action === 'more' || recommendationFeedback?.action === 'dismiss'
          ? recommendationFeedback.action
          : undefined
      }
      onVote={
        onRecommendationFeedback
          ? (action) =>
              onRecommendationFeedback({
                action,
                kind: 'scene',
                id: scene.id,
                libraryId: scene.libraryId,
              })
          : undefined
      }
    />
  );
  const watchedPercent = Math.round(progressPercentage);
  const showBookmark = saveAvailable;
  const remaining =
    showProgress && remainingSeconds > 0 ? formatRemainingTime(remainingSeconds) : null;
  const { wide } = useFilmLayout();
  const cast = useCardCast(scene.performers, compactPoster);
  const wideFilm = scene.contentType === 'film' && (landscape || wide);
  return (
    <article
      ref={scrubberPriorityRef}
      data-recommendation-card={feedReason ? 'true' : undefined}
      data-scene-id={scene.id}
      data-library-id={scene.libraryId}
      {...interactions}
      onPointerLeave={(event) => {
        interactions.onPointerLeave?.();
        if (event.pointerType !== 'touch') {
          setScrubbedScene(null);
          setScrubPosition(null);
        }
      }}
      onBlur={(event) => {
        interactions.onBlur?.(event);
        if (!event.currentTarget.contains(event.relatedTarget)) {
          setScrubbedScene(null);
          setScrubPosition(null);
        }
      }}

      className="group min-w-0 overflow-hidden rounded-lg border border-noir-700/60 bg-noir-850 transition-colors hover:border-noir-600"
    >
      <div className="relative">
        <div
          className={
            scene.contentType === 'film' && !wideFilm
              ? 'relative aspect-[2/3] overflow-hidden rounded-lg bg-noir-900'
              : 'relative aspect-video overflow-hidden bg-noir-900'
          }
        >
          <Link
            to={titleRoute(scene.contentType)}
            params={{ id: scene.id }}
            onClick={handleOpen}
            {...warmIntent}
            aria-label={t`Open ${scene.title}`}
            aria-describedby={showProgress ? progressId : undefined}
            className="block h-full focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
          >
            {scene.contentType === 'film' &&
            imagesAllowed &&
            scene.libraryId &&
            coverDisplay.kind !== 'backup' ? (
              <WideFilmArtwork
                key={scene.id + scene.updatedAt + scene.artworkUrl}
                scene={scene}
                wide={wideFilm}
                failedCover={
                  coverDisplay.kind === 'placeholder' &&
                  scene.artworkState === 'ready' &&
                  !!scene.artworkUrl
                }
              >
                {image ?? (
                  <div className="flex h-full items-center justify-center" aria-hidden="true">
                    <PhotoIcon className="h-7 w-7 text-pearl-600" />
                  </div>
                )}
              </WideFilmArtwork>
            ) : (
              (image ?? (
                <div className="flex h-full items-center justify-center" aria-hidden="true">
                  <PhotoIcon className="h-7 w-7 text-pearl-600" />
                </div>
              ))
            )}
            <div
              data-testid="scene-preview-holder"
              className={`pointer-events-none absolute inset-0 h-full w-full overflow-hidden${wideFilm || portrait ? ' film-preview' : ''}`}
              aria-hidden="true"
            >
              {preview}
            </div>
            {(scene.contentType === 'film' || scene.isVr) && (
              <span
                className={`card-specs pointer-events-none absolute end-2 top-2 motion-safe:transition-opacity ${thumbnailBadge}`}
              >
                {scene.contentType === 'film' && (
                  <>
                    <FilmIcon className="h-3.5 w-3.5" aria-hidden="true" />
                    {t`Film`}
                  </>
                )}
                {scene.isVr && (
                  <span role="img" aria-label={viewAngle ? t`VR ${viewAngle}°` : t`VR`}>
                    {viewAngle ? `${viewAngle}°` : t`VR`}
                  </span>
                )}
              </span>
            )}
            {scene.contentType === 'film' &&
              scene.versionCount !== undefined &&
              scene.versionCount > 1 && (
                <span
                  className={`card-specs pointer-events-none absolute end-2 top-8 motion-safe:transition-opacity ${thumbnailBadge}`}
                >{t`${scene.versionCount} versions`}</span>
              )}
            {(!compactPoster || wideFilm || scene.contentType !== 'film') &&
              (quality || scene.durationMs > 0) && (
                <div className="card-specs pointer-events-none absolute bottom-2 start-2 flex gap-1 motion-safe:transition-opacity">
                  {quality && <span className={thumbnailBadge}>{quality}</span>}
                  {scene.durationMs > 0 && (
                    <span className={thumbnailBadge}>
                      <ClockIcon className="h-3.5 w-3.5" aria-hidden="true" />
                      <bdi className={remaining ? 'card-duration' : undefined}>
                        {formatDuration(scene.durationMs)}
                      </bdi>
                      {remaining && (
                        <bdi aria-hidden="true" className="card-remaining">
                          {remaining}
                        </bdi>
                      )}
                    </span>
                  )}
                </div>
              )}
            {showUnorganizedStatus && (
              <span
                role="img"
                aria-label={t`Unmatched`}
                title={t`No metadata provider information`}
                className={`absolute ${showBookmark ? 'start-14' : 'start-2'} top-2 inline-flex h-7 w-7 items-center justify-center rounded-md border border-amber-400/30 bg-noir-950/90 text-amber-300`}
              >
                <ExclamationTriangleIcon className="h-4 w-4" aria-hidden="true" />
              </span>
            )}
            {(!compactPoster || scene.contentType !== 'film') &&
              !showUnorganizedStatus &&
              scene.organized === false && (
                <span
                  role="img"
                  aria-label={t`Details pending`}
                  title={t`Velvet is still matching this scene's details`}
                  className={`absolute ${showBookmark ? 'start-14' : 'start-2'} top-2 inline-flex h-7 w-7 items-center justify-center rounded-md border border-noir-600 bg-noir-950/90 text-pearl-300`}
                >
                  <EllipsisHorizontalCircleIcon className="h-4 w-4" aria-hidden="true" />
                </span>
              )}
            {showProgress && (
              <div className="absolute inset-x-0 bottom-0 z-20 h-1 bg-noir-700/80">
                <div
                  className="h-full bg-crimson-600 transition-all duration-300 ease-smooth"
                  style={{ width: `${progressPercentage}%` }}
                  aria-hidden="true"
                />
                <span id={progressId} className="sr-only">
                  {t`${watchedPercent}% watched`}
                </span>
              </div>
            )}
          </Link>
          {showBookmark && (
            <button
              type="button"
              disabled={bookmark === 'saving'}
              aria-busy={bookmark === 'saving'}
              onClick={(event) => void toggleFavorite(event).catch(() => setBookmark('failed'))}
              aria-label={saved ? t`Remove from collection` : t`Save to collection`}
              aria-pressed={saved}
              className="scene-card-bookmark absolute start-1.5 top-1.5 z-30 flex min-h-[44px] min-w-[44px] items-center justify-center rounded bg-noir-950/60 p-1.5 transition-opacity duration-150 before:absolute before:inset-[-6px] before:content-[''] hover:bg-noir-950/80 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
            >
              {saved ? (
                <BookmarkIcon
                  className="h-4 w-4 text-crimson-500 drop-shadow-lg"
                  aria-hidden="true"
                />
              ) : (
                <BookmarkOutlineIcon
                  className="h-4 w-4 text-pearl-100 drop-shadow-lg transition-colors hover:text-crimson-400"
                  aria-hidden="true"
                />
              )}
            </button>
          )}
          {bookmark === 'failed' && (
            <span
              className="absolute inset-x-1 bottom-1 z-30 bg-noir-950 p-1 text-xs"
              role="alert"
            >{t`Could not complete this action. Try again.`}</span>
          )}
          {!disablePreview &&
            menu.render(menuId, {
              title: scene.title,
              children: (close) => (
                <TitleActions
                  removeResume={removeResume}
                  scene={scene}
                  close={close}
                  saved={saved}
                  toggle={saveAvailable ? toggleFavorite : undefined}
                  dismiss={
                    onRecommendationFeedback
                      ? () =>
                          onRecommendationFeedback({
                            action: 'dismiss',
                            kind: 'scene',
                            id: scene.id,
                            libraryId: scene.libraryId,
                          })
                      : undefined
                  }
                />
              ),
            })}
        </div>
        {manualPreviewAllowed && scene.durationMs > 0 && (
          <SceneCardScrubber
            key={scrubKey}
            url={scrubberAllowed ? scrubberUrl : undefined}
            durationMs={scene.durationMs}
            active={scrubbing}
            onPositionChange={commitScrubPosition}
            onActiveChange={changeScrubActive}
            // The timeline's own layout: it can come from another version than the preview.
            eye={vrDevice ? undefined : packedEye(scene.scrubberSource)}
          />
        )}
      </div>
      {compactPoster ? (
        <div className="relative min-h-24 px-2.5 py-2">
          {reasonChip}
          <Link
            to={titleRoute(scene.contentType)}
            params={{ id: scene.id }}
            onClick={handleOpen}
            {...warmIntent}
            className="block rounded-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
          >
            <h3
              dir="auto"
              title={scene.title}
              className={`line-clamp-2 break-words font-medium group-hover:text-crimson-300 text-sm leading-5 text-pearl-100 ${reason ? 'pe-7' : ''}`}
            >
              {scene.title}
            </h3>
          </Link>
          <div
            className={`flex h-5 items-baseline gap-1 overflow-hidden text-xs leading-5 text-pearl-400`}
          >
            {releaseDate && releaseMonth && (
              <time className="shrink-0" dateTime={releaseDate}>
                {releaseDate.slice(0, 4)}
              </time>
            )}
            {studio && (
              <>
                {releaseMonth && <span aria-hidden="true">·</span>}
                <Link
                  to="/studio/$id"
                  params={{ id: studio.id }}
                  search={{}}
                  title={studio.name}
                  dir="auto"
                  className="truncate hover:text-crimson-300 hover:underline focus-visible:underline"
                >
                  {studio.name}
                </Link>
              </>
            )}
          </div>
          {cast}
        </div>
      ) : (
        <div className="relative p-3">
          {reasonChip}
          <div
            className={`flex h-4 items-baseline gap-1 text-xs text-pearl-500 ${reason ? 'pe-8' : ''}`}
          >
            {studio && (
              <Link
                to="/studio/$id"
                params={{ id: studio.id }}
                search={{}}
                dir="auto"
                className="truncate transition-colors hover:text-crimson-400"
              >
                {studio.name}
              </Link>
            )}
            {studio && releaseMonth && <span aria-hidden="true">·</span>}
            {releaseMonth && (
              <time dateTime={releaseDate} className="shrink-0">
                {releaseMonth}
              </time>
            )}
          </div>
          <Link
            to={titleRoute(scene.contentType)}
            params={{ id: scene.id }}
            onClick={handleOpen}
            {...warmIntent}
            className={`mt-1 block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500 ${reason ? 'pe-8' : ''}`}
          >
            <h2
              dir="auto"
              className={`line-clamp-2 ${landscape || wideFilm ? '' : 'min-h-10'} text-sm font-medium leading-5 text-pearl-100 [text-align:match-parent] group-hover:text-pearl-50`}
            >
              {scene.title}
            </h2>
          </Link>
          <p
            className={`scene-card-performers mt-1 break-words text-xs text-pearl-500 ${landscape || wideFilm ? 'line-clamp-1' : 'line-clamp-2 min-h-8'}`}
          >
            {scene.performers.length > 0
              ? scene.performers.map((performer, index) => (
                  <React.Fragment key={performer.id}>
                    <Link
                      to="/performer/$id"
                      params={{ id: performer.id }}
                      search={{}}
                      dir="auto"
                      className="transition-colors hover:text-crimson-400"
                    >
                      {performer.name}
                    </Link>
                    {index < scene.performers.length - 1 ? ', ' : ''}
                  </React.Fragment>
                ))
              : t`Unknown performers`}
          </p>
        </div>
      )}
    </article>
  );
};

export default React.memo(CanonicalSceneCard);
