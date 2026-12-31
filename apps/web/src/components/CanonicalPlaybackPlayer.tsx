import { isSeekableVodPlan } from '../platform/velvet/playbackSessions';
import React, { Suspense, lazy, useCallback, useEffect, useRef, useState } from 'react';
import { t } from '@lingui/core/macro';

import {
  useCoreResumeProtection,
  type CoreResumeProtection,
} from '../modules/playback/coreResumeProtection';
import { useSceneSubtitleTracks } from '../hooks/useSceneSubtitleTracks';
import { startJourney } from '../platform/performance/journeys';
import type { PlaybackPlan } from '../platform/velvet/canonicalScenesSdk';
import type { VRProjectionMode } from '../utils/vrProjection';
import { chaptersVtt, type Chapter } from '../utils/chapters';
import {
  useCanonicalPlaybackSource,
  type DecodeStepDownSource,
} from '../hooks/useCanonicalPlaybackSource';
import { chooseAudioStream, useChosenAudioStream } from '../modules/playback/audioStreamChoice';
import type { NetworkShiftSource, NetworkStepUp } from '../hooks/useNetworkQuality';
import type { NetworkShiftAction } from '../modules/playback/networkShift';
import type {
  DirectPlayFailureReason,
  PlaybackProbeSource,
} from '../platform/velvet/browserPlayback';
import type { SceneVersionOption } from './sceneVersionOptions';
import {
  loadVidstackVideoPlayer,
  peekVidstackVideoPlayer,
  prefetchPlaybackPlayer,
} from './playerChunks';
import type { LoopRange, LoopRequest } from '../modules/clips/clipRange';
import { playbackFailureMessage, playbackStageLabel } from '../modules/playback/loadingStage';
import { useStageRetryOffer } from '../modules/playback/useStageTimes';
import ReportProblemButton from './problemReports/ReportProblemButton';

const LazyVidstackVideoPlayer = lazy(loadVidstackVideoPlayer);

interface CanonicalPlaybackPlayerProps {
  sceneId: string;
  libraryId?: string;
  /**
   * Leave the viewer's saved position in Velvet Core untouched for this playback,
   * because the page could not read it. Progress is still kept locally.
   */
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
  editionId: string;
  presentationId: string;
  renditionId: string;
  /** The viewer picked this version by hand; otherwise the server picks it (Auto). */
  versionPinned?: boolean;
  title: string;
  poster?: string;
  posterContent?: React.ReactNode;
  castingAllowed?: boolean;
  interactiveDevicesAllowed?: boolean;
  prominent?: boolean;
  useVRViewer?: boolean;
  docked?: boolean;
  vttPath?: string;
  onPlanChange?: (plan: PlaybackPlan | null) => void;
  onCurrentTimeChange?: (position: number) => void;
  /** Seconds to start from on mount, e.g. a mini-player handoff. */
  initialPosition?: number;
  autoPlay?: boolean;
  onReady?: (video: HTMLVideoElement) => void;
  onPlaybackStateChange?: (
    isPlaying: boolean,
    resumeProtection?: CoreResumeProtection,
    position?: number
  ) => void;
  versionOptions?: SceneVersionOption[];
  activeVersionIndex?: number;
  onSelectVersion?: (index: number) => void;
  chapters?: Chapter[];
  /** The selected rendition and presentation, probed for direct play. */
  probeSource?: PlaybackProbeSource;
  /** A saved clip's range to loop; see VidstackVideoPlayer. */
  loopRequest?: LoopRequest;
  /** Saves the A-B loop as a clip; see VidstackVideoPlayer. */
  onSaveLoop?: (range: LoopRange) => void;
}

const vrProjectionForPlan = (plan: PlaybackPlan): VRProjectionMode | undefined => {
  const viewMode = plan.presentation.viewMode;
  if (viewMode !== 'viewport_2d' && viewMode !== 'immersive' && viewMode !== 'native')
    return undefined;
  if (
    plan.presentation.projection === 'equirectangular_180' &&
    plan.presentation.stereoLayout === 'side_by_side'
  ) {
    return 'vr180-sbs-left';
  }
  if (
    (plan.presentation.projection === 'equirectangular_360' ||
      plan.presentation.projection === 'equirectangular') &&
    (plan.presentation.stereoLayout === 'mono' || plan.presentation.stereoLayout === '')
  ) {
    return 'equirectangular-360';
  }
  return undefined;
};

const CanonicalPlaybackPlayer: React.FC<CanonicalPlaybackPlayerProps> = ({
  sceneId,
  libraryId,
  keepSavedResume = false,
  coreResumeProtection,
  resumeAccountEpoch,
  editionId,
  presentationId,
  renditionId,
  versionPinned = false,
  title,
  poster,
  posterContent,
  castingAllowed,
  interactiveDevicesAllowed,
  prominent = false,
  useVRViewer = false,
  docked = false,
  vttPath,
  onPlanChange,
  onCurrentTimeChange,
  initialPosition = 0,
  autoPlay = true,
  onReady,
  onPlaybackStateChange,
  versionOptions,
  activeVersionIndex,
  onSelectVersion,
  chapters = [],
  probeSource,
  loopRequest,
  onSaveLoop,
}) => {
  const textTracks = useSceneSubtitleTracks(libraryId, sceneId);
  const [isActivated, setIsActivated] = useState(prominent);
  // Chosen once per mount so already-loaded player code skips Suspense without remounting.
  const [VidstackVideoPlayer] = useState(
    () => peekVidstackVideoPlayer()?.default ?? LazyVidstackVideoPlayer
  );
  useEffect(() => {
    // A prominent player plays as soon as the scene opens; opening it is the play intent.
    if (prominent && autoPlay) startJourney('play_first_frame');
    // eslint-disable-next-line react-hooks/exhaustive-deps -- once per mount (keyed by rendition)
  }, []);
  useEffect(() => {
    // Warm the player and hls.js chunks while the playback plan and master prepare.
    if (isActivated) prefetchPlaybackPlayer();
  }, [isActivated]);
  const activate = () => {
    startJourney('play_first_frame');
    prefetchPlaybackPlayer();
    setIsActivated(true);
  };
  // The live playhead. A replacement session (another version, a network shift, a converted plan)
  // starts and resumes from it, on the same player.
  const playhead = useRef(initialPosition);
  const speed = useRef(1);
  const resumeProtection = useCoreResumeProtection(
    sceneId,
    libraryId,
    resumeAccountEpoch,
    coreResumeProtection
  );
  const trackPosition = useCallback(
    (position: number) => {
      playhead.current = position;
      onCurrentTimeChange?.(position);
    },
    [onCurrentTimeChange]
  );
  const currentPosition = useCallback(() => playhead.current, []);
  // A picked audio stream replaces the session at the live playhead.
  const audioStreamIndex = useChosenAudioStream(sceneId);
  const selectAudioStream = useCallback(
    (index: number) => chooseAudioStream(sceneId, index),
    [sceneId]
  );
  const canonicalPlayback = useCanonicalPlaybackSource({
    sceneId,
    editionId,
    presentationId,
    renditionId: versionPinned ? renditionId : undefined,
    enabled: isActivated,
    probeSource,
    // A transcoded stream starts at the resume position instead of re-encoding from 0.
    startPosition: initialPosition,
    consumer: 'page',
    currentPosition,
    audioStreamIndex,
  });
  const { plan: readyPlan, retry, restartAt, handleSourceFailure, streamStart } = canonicalPlayback;
  // A replacement session keeps reporting the last plan until a new one arrives.
  useEffect(() => {
    if (readyPlan) onPlanChange?.(readyPlan);
  }, [onPlanChange, readyPlan]);
  useEffect(() => () => onPlanChange?.(null), [onPlanChange]);
  // The session stage before the player mounts. Retry is offered once it has lasted
  // PLAYBACK_STAGE_RETRY_AFTER_MS; it keeps the position the session was asked to start at.
  const sessionStage = isActivated ? canonicalPlayback.stage : null;
  const offerStageRetry = useStageRetryOffer(sessionStage);
  const [chapterTrackUrl, setChapterTrackUrl] = useState('');
  useEffect(() => {
    const content = chaptersVtt(chapters, (readyPlan?.rendition.durationMs ?? 0) / 1000);
    if (!content) {
      setChapterTrackUrl('');
      return;
    }
    const url = URL.createObjectURL(new Blob([content], { type: 'text/vtt' }));
    setChapterTrackUrl(url);
    return () => URL.revokeObjectURL(url);
  }, [chapters, readyPlan?.rendition.durationMs]);
  const { reportDirectPlayFailure } = canonicalPlayback;
  // The converted plan replaces the direct one at the live playhead.
  const handleDirectPlayFailure = useCallback(
    (reason: DirectPlayFailureReason, decoderFailed?: boolean) => {
      reportDirectPlayFailure(reason, decoderFailed);
    },
    [reportDirectPlayFailure]
  );
  // The step-up lockout belongs to this playback, across sessions.
  const networkStepUp = useRef<NetworkStepUp>({ locked: false });
  const network: NetworkShiftSource = {
    plan: readyPlan,
    canStepUp: canonicalPlayback.canStepUp,
    stepUp: networkStepUp,
    // The current stream keeps playing until the new session is ready.
    shiftNetwork: (action: NetworkShiftAction, position: number, measuredKbps?: number) => {
      playhead.current = position;
      canonicalPlayback.shiftNetwork(action, position, measuredKbps);
    },
  };
  // After a failed decode, the new session starts where the viewer was.
  const decodeStepDown: DecodeStepDownSource = {
    canStepDownDecode: canonicalPlayback.canStepDownDecode,
    stepDownDecode: (frame, position) => {
      if (position !== undefined && position > 0) playhead.current = position;
      // A playhead the reattached element reset to 0 is not where the viewer was.
      const at = playhead.current;
      return canonicalPlayback.stepDownDecode(frame, at !== undefined && at > 0 ? at : undefined);
    },
  };
  const retrySource = useCallback(() => retry(playhead.current), [retry]);
  // The position when the stream failed is where the replacement session starts and resumes.
  const sourceFailure = useCallback(
    () => handleSourceFailure(playhead.current),
    [handleSourceFailure]
  );
  // Start the new session at the viewer's unclamped seek target.
  const seekOutsideStream = useCallback(
    (position: number) => {
      playhead.current = position;
      restartAt(position);
    },
    [restartAt]
  );
  // Where the player places each plan: the resume position, or for a replacement the playhead.
  const placeAt = canonicalPlayback.startPosition ?? initialPosition;
  // A prominent player is the scene page's hero: its poster is the page's largest image, so it
  // is fetched at high priority. Browsers without Fetch Priority ignore the hint.
  const prominentStatusFrame = (content: React.ReactNode) => (
    <div className="relative aspect-video w-full overflow-hidden rounded-lg bg-noir-900">
      {posterContent ? (
        posterContent
      ) : poster ? (
        <img
          src={poster}
          alt={t`${title} cover`}
          fetchPriority="high"
          className="h-full w-full object-cover opacity-50"
        />
      ) : (
        <div className="absolute inset-0 bg-noir-850" aria-hidden="true" />
      )}
      <div className="absolute inset-0 flex items-center justify-center bg-noir-950/45 px-6 text-center">
        {content}
      </div>
    </div>
  );

  if (!isActivated) {
    if (prominent) {
      return (
        <div className="group relative aspect-video w-full overflow-hidden rounded-lg bg-noir-900">
          {posterContent ? (
            posterContent
          ) : poster ? (
            <img
              src={poster}
              alt={t`${title} cover`}
              fetchPriority="high"
              className="h-full w-full object-cover opacity-70 transition-transform duration-300 group-hover:scale-[1.01] motion-reduced:transition-none"
            />
          ) : (
            <div className="absolute inset-0 bg-noir-850" aria-hidden="true" />
          )}
          <div className="absolute inset-0 bg-noir-950/30" aria-hidden="true" />
          <button
            type="button"
            onClick={activate}
            aria-label={t`Play ${title}`}
            className="absolute inset-0 flex min-h-[44px] items-center justify-center text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-inset focus-visible:ring-crimson-400"
          >
            <span className="flex h-16 w-16 items-center justify-center rounded-full bg-crimson-600 shadow-[0_4px_18px_rgba(0,0,0,0.45)] transition-transform duration-200 hover:scale-105 motion-reduced:transition-none">
              <svg viewBox="0 0 24 24" aria-hidden="true" className="ml-1 h-7 w-7 fill-current">
                <path d="M8 5.5v13l10-6.5z" />
              </svg>
            </span>
          </button>
        </div>
      );
    }
    return (
      <div className="mt-3">
        <button
          type="button"
          onClick={activate}
          aria-label={t`Play ${title}`}
          className="min-h-[44px] rounded-md bg-crimson-600 px-4 text-sm font-medium text-white hover:bg-crimson-500 disabled:opacity-50"
        >
          {t`Play`}
        </button>
      </div>
    );
  }

  if (canonicalPlayback.failure) {
    // A short, specific reason, from what the server answered.
    const message = playbackFailureMessage(canonicalPlayback.failure);
    if (prominent) {
      return prominentStatusFrame(
        <div>
          <p role="alert" className="text-sm text-crimson-300">
            {message}
          </p>
          <div className="mt-3 flex flex-wrap items-center gap-3">
            <button
              type="button"
              onClick={() => canonicalPlayback.retry()}
              className="min-h-[44px] rounded-md bg-noir-800 px-4 text-sm text-pearl-100 transition-colors hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
            >
              {t`Retry`}
            </button>
            <ReportProblemButton />
          </div>
        </div>
      );
    }
    return (
      <div className="mt-3">
        <p role="alert" className="text-sm text-crimson-300">
          {message}
        </p>
        <div className="mt-2 flex flex-wrap items-center gap-3">
          <button
            type="button"
            onClick={() => {
              canonicalPlayback.retry();
            }}
            className="min-h-[44px] text-sm text-pearl-300 underline hover:text-pearl-100"
          >
            {t`Retry`}
          </button>
          <ReportProblemButton />
        </div>
      </div>
    );
  }

  const plan = readyPlan ?? (prominent ? canonicalPlayback.preparingPlan : null);
  let preparation: React.ReactNode = null;
  if (!readyPlan) {
    // The label is a polite live region; Retry is a plain button after it.
    const stage = sessionStage ?? 'preparing';
    const starting = stage === 'preparing' || stage === 'starting_conversion';
    const label = (
      <p role="status" className="text-sm text-pearl-300">
        {starting && !offerStageRetry ? (
          <>
            <span
              aria-hidden="true"
              className="block size-6 rounded-full border-b-2 border-pearl-50 motion-safe:animate-spin"
            />
            <span className="sr-only">{playbackStageLabel(stage)}</span>
          </>
        ) : (
          playbackStageLabel(stage)
        )}
      </p>
    );
    const stageRetry = offerStageRetry ? (
      <button
        type="button"
        onClick={() => canonicalPlayback.retry()}
        className={
          prominent
            ? 'mt-3 min-h-[44px] rounded-md bg-noir-800 px-4 text-sm text-pearl-100 transition-colors hover:bg-noir-700 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400'
            : 'mt-2 min-h-[44px] text-sm text-pearl-300 underline hover:text-pearl-100'
        }
      >
        {t`Retry`}
      </button>
    ) : null;
    if (prominent) {
      preparation = prominentStatusFrame(
        <div className="flex flex-col items-center">
          {label}
          {stageRetry}
        </div>
      );
    } else
      return (
        <div className="mt-3">
          {label}
          {stageRetry}
        </div>
      );
  }

  if (!plan) return preparation;
  return (
    <>
      {preparation}
      <Suspense
        fallback={
          !readyPlan ? null : prominent ? (
            prominentStatusFrame(
              <p role="status" className="text-sm text-pearl-300">
                {t`Loading player…`}
              </p>
            )
          ) : (
            <p role="status" className="mt-3 text-sm text-pearl-400">
              {t`Loading player…`}
            </p>
          )
        }
      >
        <VidstackVideoPlayer
          src={plan.masterManifestUrl}
          sessionId={plan.sessionId}
          delivery={
            plan.intent === 'direct'
              ? 'direct'
              : plan.streamPlan?.video?.action === 'transcode'
                ? 'video_transcode'
                : plan.streamPlan?.audio?.action === 'transcode' ||
                    plan.streamPlan?.subtitle?.action === 'transcode'
                  ? 'audio_only'
                  : plan.intent === 'remux'
                    ? 'remux'
                    : undefined
          }
          poster={poster}
          title={title}
          reportingSceneId={sceneId}
          libraryId={libraryId}
          keepSavedResume={keepSavedResume}
          coreResumeProtection={resumeProtection}
          resumeAccountEpoch={resumeAccountEpoch}
          duration={plan.rendition.durationMs / 1000}
          vttPath={vttPath}
          presentation={plan.presentation}
          renditionSize={plan.rendition}
          textTracks={
            chapterTrackUrl
              ? [
                  ...textTracks,
                  {
                    src: chapterTrackUrl,
                    label: t`Chapters`,
                    language: 'und',
                    kind: 'chapters',
                    type: 'vtt',
                    default: true,
                  },
                ]
              : textTracks
          }
          initialPosition={placeAt}
          preserveInitialPosition={placeAt !== initialPosition}
          switchingStage={canonicalPlayback.switching}
          onRetrySource={retrySource}
          speed={speed}
          onSourceFailure={sourceFailure}
          seekableVod={isSeekableVodPlan(plan)}
          streamStart={readyPlan ? streamStart : (plan.startPositionMs ?? 0) / 1000}
          transcodedStream={plan.intent === 'transcode'}
          onSeekOutsideStream={seekOutsideStream}
          autoPlay={autoPlay}
          onReady={onReady}
          onPlaybackStateChange={onPlaybackStateChange}
          preload="auto"
          load={readyPlan ? 'eager' : 'custom'}
          vrProjection={
            vrProjectionForPlan(plan) === 'equirectangular-360' && !useVRViewer
              ? undefined
              : vrProjectionForPlan(plan)
          }
          startInVRView={
            vrProjectionForPlan(plan) === 'equirectangular-360'
              ? useVRViewer
              : vrProjectionForPlan(plan) === 'vr180-sbs-left'
          }
          docked={docked}
          className={prominent ? 'aspect-video w-full' : 'mt-4 aspect-video w-full'}
          castingAllowed={castingAllowed}
          interactiveDevicesAllowed={interactiveDevicesAllowed}
          onCurrentTimeChange={trackPosition}
          versionOptions={versionOptions}
          activeVersionIndex={activeVersionIndex}
          onSelectVersion={onSelectVersion}
          audioStreams={plan.audioStreams ?? []}
          activeAudioStream={plan.audioStreamIndex ?? 0}
          onSelectAudioStream={selectAudioStream}
          watchDirectPlay={canonicalPlayback.watchDirectPlay}
          onDirectPlayFailure={handleDirectPlayFailure}
          offerPlayConverted={canonicalPlayback.watchDirectPlay}
          offerColorFix={canonicalPlayback.offerColorFix}
          colorWarning={canonicalPlayback.colorWarning}
          onPlayConverted={handleDirectPlayFailure}
          network={network}
          decodeStepDown={decodeStepDown}
          loopRequest={loopRequest}
          onSaveLoop={onSaveLoop}
        />
      </Suspense>
    </>
  );
};

export default CanonicalPlaybackPlayer;
