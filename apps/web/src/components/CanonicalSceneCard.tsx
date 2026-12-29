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
  FilmIcon,
  DevicePhoneMobileIcon,
  EllipsisHorizontalCircleIcon,
  ExclamationTriangleIcon,
  PhotoIcon,
} from '@heroicons/react/24/outline';
import { t } from '@lingui/core/macro';
import { useAppLocale } from '../i18n/LinguiAppProvider';

import { useSceneCardProgress } from '../app/context/SceneCardProgressProvider';
import { formatDuration, formatShortDate } from '../utils/formatting';
import { isVRPresentation, resolutionClass } from '../platform/velvet/presentationSpecs';
import { useCollectionsAvailability } from '../app/context/CollectionsProvider';
import { useFavorites } from '../hooks/useFavorites';
import PolicyImage from './PolicyImage';
import { useSceneCardPreview } from './SceneCardPreview';
import { selectScenePreview } from './scenePreviewSelection';
import { packedEye } from '../platform/velvet/stereoEye';
import { useIsVRHeadset } from '../modules/webxr/hooks/useVRHeadsetDetection';
import { summaryCardMedia } from '../platform/velvet/sceneCardMedia';
import { libraryAssetUrl } from '../platform/velvet/generatedAssetUrl';
import { useSceneCoverDisplay } from '../platform/velvet/sceneCoverDisplay';
import SceneCardScrubber from './SceneCardScrubber';
import { formatRemainingTime } from '../hooks/formatRemainingTime';
import { usePlaybackWarmIntent } from '../hooks/usePlaybackWarmIntent';
import { startJourneyOnLinkActivation } from '../platform/performance/useJourney';
import {
  previewWaiting,
  scrubberWaiting,
  useScrubberPriorityOnView,
} from '../modules/scrubber-priority/useScrubberPriority';
import type { CanonicalScene, CanonicalSceneListItem } from '../platform/velvet/canonicalScenesSdk';
import type { FeedReason } from '../utils/recommendations';
import { menuChunk } from './actionPanelChunk';

const { render: TitleActions, preload: loadTitleActions } = menuChunk(
  () => import('./TitleActions')
);

interface CanonicalSceneCardProps {
  scene: CanonicalSceneListItem;
  imagesAllowed: boolean;
  filmLibrary?: boolean;
  showUnorganizedStatus?: boolean;
  onOpen?: (sceneId: string) => void;
  onWarmDetail?: (scene: CanonicalScene) => void;
  removeResume?: () => void;
  imagePriority?: 'high' | 'low' | 'auto';
  feedReason?: FeedReason;
  onRecommendationFeedback?: (command: RecommendationFeedbackCommand) => void;
  recommendationFeedback?: RecommendationFeedback;
  showProgress?: boolean;
  landscape?: boolean;
  compactPoster?: boolean;
  verticalPoster?: boolean;
  onPlayVertical?: (id: string) => void;
  disablePreview?: boolean;
  favorited?: boolean;
  collectionsEnabled?: boolean;
  onFavoriteClick?: (event: React.MouseEvent<HTMLButtonElement>) => void | Promise<void>;
}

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
  filmLibrary = false,
  showUnorganizedStatus = false,
  onOpen,
  onWarmDetail,
  removeResume,
  imagePriority = 'low',
  feedReason,
  onRecommendationFeedback,
  recommendationFeedback,
  showProgress: progressEnabled = true,
  landscape = false,
  compactPoster = false,
  onPlayVertical,
  verticalPoster = Boolean(onPlayVertical),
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
  const toggleFavorite = async (event: React.MouseEvent<HTMLButtonElement>) => {
    event.preventDefault();
    event.stopPropagation();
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
        ...summaryCardMedia(scene),
      });
    }
  };
  const menu = useCardMenu();
  const menuId = scene.libraryId + scene.id;
  const [scrubPosition, setScrubPosition] = useState<{ key: string; positionMs: number } | null>(
    null
  );
  const [scrubbedScene, setScrubbedScene] = useState<string | null>(null);
  const scrubberUrl = scene.scrubberState === 'ready' ? scene.scrubberUrl : '';
  const scrubberAllowed = scene.durationMs > 0 && !!libraryAssetUrl(scene.libraryId, scrubberUrl);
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
  const quality = !scene.isVr
    ? undefined
    : qualityClass === '4K' || (!qualityClass && scene.height >= 2160)
      ? t`4K`
      : qualityClass || (scene.height > 0 ? `${scene.height}p` : undefined);
  const viewAngle = vrAngle(scene);
  const vrOnly =
    scene.isVr &&
    scene.presentationFormats?.length &&
    scene.presentationFormats.every(isVRPresentation);
  const vrLabel = vrOnly
    ? viewAngle
      ? t`VR only · ${viewAngle}°`
      : t`VR only`
    : viewAngle
      ? t`VR ${viewAngle}°`
      : t`VR`;
  const reason =
    feedReason?.type === 'recommendation' && !feedReason.because.trim() ? undefined : feedReason;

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
  // Dedicated Verticals use the same edge-to-edge frame for artwork, video and
  // the scrubber. A portrait clip in a mixed landscape row must stay visible in full.
  const verticalFrame = verticalPoster && scene.contentType !== 'film' && !scene.isVr;
  const portraitInWideFrame = portrait && !verticalFrame;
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
          portraitInWideFrame || (scene.contentType === 'film' && coverDisplay.kind !== 'backup')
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
  const warmIntent = usePlaybackWarmIntent(
    scene.id,
    scene.isVr && showProgress ? resume : undefined,
    onPlayVertical
      ? { libraryId: scene.libraryId, renditionId: scene.cardRendition?.id }
      : undefined,
    manualPreviewAllowed ? onWarmDetail : undefined,
    scene.libraryId
  );
  const remainingSeconds = showProgress ? resume.durationSeconds - resume.positionSeconds : 0;
  const progressPercentage = showProgress
    ? (resume.positionSeconds / resume.durationSeconds) * 100
    : 0;
  const progressId = useId();
  const formatId = useId();
  const watchedPercent = Math.round(progressPercentage);
  const showFilm = scene.contentType === 'film' && !filmLibrary;
  const actions =
    !disablePreview &&
    menu.render(menuId, {
      preload: loadTitleActions,
      title: scene.title,
      className: 'absolute end-0 top-0',
      children: (close) => (
        <TitleActions
          removeResume={removeResume}
          scene={scene}
          close={close}
          saved={saved}
          toggle={saveAvailable ? toggleFavorite : undefined}
          reason={reason}
          vote={recommendationFeedback?.action}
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
      ),
    });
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

      className="group isolate media-card"
    >
      <div className="relative">
        <div
          className={
            verticalFrame
              ? 'relative aspect-[9/16] overflow-hidden rounded-lg bg-noir-900'
              : scene.contentType === 'film' && !wideFilm
                ? 'relative aspect-[2/3] overflow-hidden rounded-lg bg-noir-900'
                : 'relative aspect-video overflow-hidden bg-noir-900'
          }
        >
          <Link
            to={titleRoute(scene.contentType)}
            viewTransition={false}
            params={{ id: scene.id }}
            onClick={(event) => {
              if (
                !onPlayVertical ||
                event.metaKey ||
                event.ctrlKey ||
                event.shiftKey ||
                event.altKey ||
                event.button !== 0
              ) {
                handleOpen(event);
                return;
              }
              event.preventDefault();
              event.currentTarget.focus({ preventScroll: true });
              onPlayVertical(scene.id);
            }}
            {...warmIntent}
            aria-label={onPlayVertical ? t`Play ${scene.title}` : t`Open ${scene.title}`}
            aria-describedby={
              [
                ((portrait && !onPlayVertical) || showFilm || scene.isVr) && formatId,
                showProgress && progressId,
              ]
                .filter(Boolean)
                .join(' ') || undefined
            }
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
              className={`pointer-events-none absolute inset-0 h-full w-full overflow-hidden${wideFilm || portraitInWideFrame ? ' film-preview' : ''}`}
              aria-hidden="true"
            >
              {preview}
            </div>
            {(showFilm || (portrait && !onPlayVertical) || scene.isVr) && (
              <span className="card-specs format-badge absolute end-2 top-2 motion-safe:transition-opacity thumbnail-badge">
                {portrait && <DevicePhoneMobileIcon className="h-4 w-4" aria-hidden="true" />}
                {showFilm && <FilmIcon className="h-4 w-4" aria-hidden="true" />}
                {scene.isVr && (
                  <svg
                    role="img"
                    aria-label={vrLabel}
                    viewBox="0 0 24 24"
                    fill="none"
                    stroke="currentColor"
                    strokeWidth="1.6"
                    strokeLinejoin="round"
                    className="h-4 w-4"
                  >
                    <path d="M5 5.5h14a3 3 0 0 1 3 3v7a3 3 0 0 1-3 3h-3l-2.6-3a1.9 1.9 0 0 0-2.8 0l-2.6 3H5a3 3 0 0 1-3-3v-7a3 3 0 0 1 3-3Z" />
                    <circle cx="7" cy="11.5" r="2" />
                    <circle cx="17" cy="11.5" r="2" />
                  </svg>
                )}
                <span id={formatId}>
                  {[portrait && t`Vertical video`, showFilm && t`Film`, scene.isVr && vrLabel]
                    .filter(Boolean)
                    .join(' · ')}
                </span>
              </span>
            )}
            {scene.contentType === 'film' &&
              scene.versionCount !== undefined &&
              scene.versionCount > 1 && (
                <span className="card-specs pointer-events-none absolute end-2 top-8 motion-safe:transition-opacity thumbnail-badge">{t`${scene.versionCount} versions`}</span>
              )}
            {(!compactPoster || wideFilm || scene.contentType !== 'film') &&
              (quality || scene.durationMs > 0) && (
                <div className="card-specs pointer-events-none absolute bottom-2 end-2 flex gap-1 motion-safe:transition-opacity">
                  {quality && <span className="thumbnail-badge">{quality}</span>}
                  {scene.durationMs > 0 && (
                    <span className="thumbnail-badge">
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
                className="card-specs absolute start-2 top-2 inline-flex h-7 w-7 items-center justify-center rounded-md border border-amber-400/30 bg-noir-950/90 text-amber-300"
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
                  className="card-specs absolute start-2 top-2 inline-flex h-7 w-7 items-center justify-center rounded-md border border-noir-600 bg-noir-950/90 text-pearl-300"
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
        </div>
        {manualPreviewAllowed && scene.durationMs > 0 && (
          <SceneCardScrubber
            key={scrubKey}
            url={scrubberAllowed ? scrubberUrl : undefined}
            durationMs={scene.durationMs}
            active={scrubbing}
            verticalFrame={verticalFrame}
            onPositionChange={commitScrubPosition}
            onActiveChange={changeScrubActive}
            // The timeline's own layout: it can come from another version than the preview.
            eye={vrDevice ? undefined : packedEye(scene.scrubberSource)}
          />
        )}
      </div>
      {compactPoster ? (
        <div className="relative min-h-24 ps-2.5 pe-11 py-1">
          {actions}
          <Link
            to={titleRoute(scene.contentType)}
            viewTransition={false}
            params={{ id: scene.id }}
            onClick={handleOpen}
            {...warmIntent}
            className="block rounded-sm focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
          >
            <h3
              dir="auto"
              title={scene.title}
              className="line-clamp-2 break-words media-title group-hover:text-crimson-300"
            >
              {scene.title}
            </h3>
          </Link>
          <div className="flex h-6 items-baseline gap-1 overflow-hidden text-xs leading-6 text-pearl-400">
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
        <div className="relative min-h-24 p-3 pe-11">
          {actions}
          <div className="flex h-4 items-baseline gap-1 text-xs text-pearl-500">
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
            viewTransition={false}
            params={{ id: scene.id }}
            onClick={handleOpen}
            {...warmIntent}
            className="mt-1 block focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-500"
          >
            <h2
              dir="auto"
              className={`line-clamp-2 ${landscape || wideFilm ? '' : 'min-h-10'} media-title [text-align:match-parent] group-hover:text-pearl-50`}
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
