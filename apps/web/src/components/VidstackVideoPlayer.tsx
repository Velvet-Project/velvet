import { isSeekableVodPlan } from '../platform/velvet/playbackSessions';
import {
  limitMediaRecovery,
  type HlsMediaFailure,
  type HlsMediaRecovery,
} from '../platform/velvet/hlsMediaRecovery';
import { reloadLostRange, type NativeHlsReload } from '../platform/velvet/nativeHlsReload';
import { installReadyManifest } from '../platform/velvet/readyManifestLoader';
import React, {
  Suspense,
  lazy,
  useCallback,
  useEffect,
  useLayoutEffect,
  useMemo,
  useRef,
  useState,
} from 'react';
import {
  MediaPlayer,
  MediaProvider,
  Poster,
  SeekButton,
  Track,
  isHLSProvider,
  type HLSLevelUpdatedEvent,
  type MediaKeyShortcuts,
  type MediaPauseRequestEvent,
  type MediaSeekRequestEvent,
  type MediaProviderAdapter,
  type MediaPlayerInstance,
  type PlayerSrc,
} from '@vidstack/react';
import { DefaultVideoLayout, defaultLayoutIcons } from '@vidstack/react/player/layouts/default';
import type Hls from 'hls.js';
import type { HlsConfig } from 'hls.js';
import { SeekBackward10Icon, SeekForward10Icon } from './playerIcons';
import '@vidstack/react/player/styles/default/theme.css';
import '@vidstack/react/player/styles/default/layouts/video.css';
import './playerDirection.css';
import { configService } from '../config/runtime';
import ABLoopMenu from './ABLoopMenu';
import PlaybackConnection from './PlaybackConnection';
import type { LoopRange, LoopRequest } from '../modules/clips/clipRange';
import {
  useCoreResumeProtection,
  retryCoreResumeRead,
  type CoreResumeProtection,
} from '../modules/playback/coreResumeProtection';
import { awaitSetting } from '../modules/playback/askForSetting';
import { isPrivatePlay } from '../modules/playback/privatePlay';
import { playbackSessionIdFromSource } from '../modules/playback/playbackLifecycle';
import LoadErrorState from './LoadErrorState';
import PlayerLoadingOverlay from './PlayerLoadingOverlay';
import { playbackFailureMessage, playbackStageLabel } from '../modules/playback/loadingStage';
import { qualityLabel } from '../modules/playback/qualityLabel';
import PlayerVersionMenu from './PlayerVersionMenu';
import AudioTrackMenu from './AudioTrackMenu';
import type { PlaybackAudioStream } from './audioStreamLabels';
import { chooseAudioStream, useChosenAudioStream } from '../modules/playback/audioStreamChoice';
import ColorWarningNotice from './ColorWarningNotice';
import type { SceneVersionOption } from './sceneVersionOptions';
import {
  createPlaybackTrustRuntime,
  normalizeResumeTime,
  type PlaybackTrustEvent,
} from '../utils/playbackTrust';
import {
  applyPreferredVideoVolume,
  playerStorage,
  savePreferredVideoVolume,
  viewerChoice,
} from '../utils/videoPreferences';
import { requestImmediatePlayback } from '../utils/immediatePlayback';
import { useTimedActionPlugin } from '../modules/interactive/useTimedActionPlugin';
import TimedActionStopControl from '../modules/interactive/TimedActionStopControl';
import {
  projectionScopeForMode,
  readPackedSideBySideEyes,
  scopeForFrame,
  videoHasSampleableFrame,
  type ProjectionScope,
  type VRProjectionMode,
  isVRTextureLimitError,
} from '../utils/vrProjection';
import { shouldRestartPlaybackForSeek } from '../platform/velvet/playbackRestart';
import {
  useCanonicalPlaybackSource,
  type DecodeStepDownSource,
  type PlaybackSessionStage,
} from '../hooks/useCanonicalPlaybackSource';
import { useSeekThumbnailVtt } from '../hooks/useSeekThumbnailVtt';
import { playerThumbnailEye } from '../platform/velvet/stereoEye';
import { useIsVRHeadset } from '../modules/webxr/hooks/useVRHeadsetDetection';
import { decoderRejected, useDirectPlayWatchdog } from '../hooks/useDirectPlayWatchdog';
import { useNetworkQuality, type NetworkShiftSource } from '../hooks/useNetworkQuality';
import { VR_HLS_BUFFER, type NetworkShiftAction } from '../modules/playback/networkShift';
import { planStreamBitrate } from '../platform/velvet/networkThroughput';
import { playsFullVRFrame } from '../platform/velvet/presentationSpecs';
import PlayConvertedMenuItem from './PlayConvertedMenuItem';
import MiniPlayerMenuActions from './MiniPlayerMenuActions';
import type { DirectPlayFailureReason } from '../platform/velvet/browserPlayback';
import { hlsStartPosition } from '../utils/hlsStartPosition';
import { isSafariUserAgent } from '../utils/safariUserAgent';
import { loadHlsLibrary } from './playerChunks';
import { useClientPolicy } from '../app/context/ClientPolicyProvider';
import {
  observeFirstFrame,
  startJourneyIfIdle,
  type PlaybackDelivery,
} from '../platform/performance/journeys';
import ReportProblemButton from './problemReports/ReportProblemButton';
import { reportDiagnosticEvent } from '../modules/diagnostics/diagnosticsSink';

const SEEK_POSITION_TOLERANCE = 0.25;

const isViewerSeek = (seek: MediaSeekRequestEvent): boolean => {
  // Clip and loop resets go through the same request. Their chain can contain earlier input.
  if (seek.trigger?.type === 'end') return false;
  const type = seek.originEvent?.type;
  return (
    type === 'media-session-action' ||
    (seek.isOriginTrusted &&
      /^(?:click|dblclick|(?:pointer|mouse)(?:down|up|move)|key(?:down|up)|touch(?:start|end|move))$/.test(
        type ?? ''
      ))
  );
};

/** A media element error's code by name (MediaError.MEDIA_ERR_*). */
const mediaErrorName = (code: number | undefined) =>
  code === 1
    ? 'aborted'
    : code === 2
      ? 'network'
      : code === 3
        ? 'decode'
        : code === 4
          ? 'src_not_supported'
          : 'unknown';

import { t } from '@lingui/core/macro';

type VidstackLoadMode = 'eager' | 'visible' | 'play' | 'custom';

const loadProjection = () => import('./VR180ProjectionSurface');
const VR180ProjectionSurface = lazy(loadProjection);

interface VRProjectionErrorBoundaryProps extends React.PropsWithChildren {
  onError: (error: Error) => void;
}

interface VRProjectionErrorBoundaryState {
  hasError: boolean;
}

export class VRProjectionErrorBoundary extends React.Component<
  VRProjectionErrorBoundaryProps,
  VRProjectionErrorBoundaryState
> {
  state: VRProjectionErrorBoundaryState = { hasError: false };

  static getDerivedStateFromError(): VRProjectionErrorBoundaryState {
    return { hasError: true };
  }

  componentDidCatch(error: Error): void {
    this.props.onError(error);
  }

  render(): React.ReactNode {
    return this.state.hasError ? null : this.props.children;
  }
}

// Above this many pixels a frame the browser cannot decode is named as too large.
const FOUR_K_FRAME_PIXELS = 4096 * 2160;

interface VidstackVideoPlayerProps {
  src: string;
  poster?: string;
  title?: string;
  duration?: number;
  textTracks?: Array<{
    src: string;
    label?: string;
    language: string;
    kind: 'subtitles' | 'captions' | 'chapters';
    type?: 'vtt';
    default?: boolean;
  }>;
  className?: string;
  onReady?: (video: HTMLVideoElement) => void;
  onRetrySource?: () => void;
  /** The chosen speed, held by the owner of a play that "Try Again" gives a new player. */
  speed?: { current: number };
  /**
   * Called when the stream fails. Resolves true when the session ended with
   * `playback_restart_required` and a replacement session is being prepared, so the dead one
   * must not be reloaded (useCanonicalPlaybackSource.handleSourceFailure).
   */
  onSourceFailure?: () => Promise<boolean>;
  /** Where a transcoded stream starts (seconds of scene time); 0 when it has media from 0. */
  streamStart?: number;
  seekableVod?: boolean;
  /** An offset or growing transcode may need a new session at the chosen position. */
  transcodedStream?: boolean;
  preserveInitialPosition?: boolean;
  onSeekOutsideStream?: (position: number) => void;
  autoPlay?: boolean;
  sceneId?: string;
  /** Scene to report progress for when the caller already resolved the source. */
  reportingSceneId?: string;
  libraryId?: string;
  /**
   * Protect an unread Core position until a later read or an explicit choice.
   */
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
  editionId?: string;
  /** Initial shape before the browser decodes the first frame. */
  renditionSize?: { width: number; height: number };
  presentationId?: string;
  renditionId?: string;
  vttPath?: string;
  /**
   * The presentation being played. A stereo-packed one shown on a flat display gets seek
   * thumbnails of the half the player draws. The mini player, which resolves its own
   * plan, uses that plan's presentation instead.
   */
  presentation?: {
    viewMode?: string;
    projection?: string;
    stereoLayout: string;
    eyeOrder?: string;
  };
  initialPosition?: number;
  onProgressUpdate?: (position: number, duration: number) => void;
  onCurrentTimeChange?: (position: number) => void;
  onPlaybackStateChange?: (
    isPlaying: boolean,
    resumeProtection?: CoreResumeProtection,
    position?: number
  ) => void;
  versionOptions?: SceneVersionOption[];
  activeVersionIndex?: number;
  onSelectVersion?: (index: number) => void;
  /**
   * The plan's audio streams and the one it delivers; with two or more the settings menu offers
   * them. The mini player, which resolves its own plan, uses that plan's.
   */
  audioStreams?: PlaybackAudioStream[];
  activeAudioStream?: number;
  onSelectAudioStream?: (index: number) => void;
  preload?: 'none' | 'metadata' | 'auto';
  load?: VidstackLoadMode;
  vrProjection?: VRProjectionMode;
  startInVRView?: boolean;
  docked?: boolean;
  castingAllowed?: boolean;
  interactiveDevicesAllowed?: boolean;
  sessionId?: string;
  delivery?: PlaybackDelivery;
  /** Watch this direct-play (copied) source for a decode error or no first frame. */
  watchDirectPlay?: boolean;
  onDirectPlayFailure?: (reason: DirectPlayFailureReason, decoderFailed?: boolean) => void;
  /** Offer "Play converted" for a direct (copied) plan. */
  offerPlayConverted?: boolean;
  /** Also offer "Colors look wrong? Play converted" (HDR sent as is). */
  offerColorFix?: boolean;
  /** The plan's colors cannot be shown correctly here. */
  colorWarning?: boolean;
  onPlayConverted?: (reason: DirectPlayFailureReason) => void;
  /** The caller's session for network shifts when it resolved the plan (the scene page). */
  network?: NetworkShiftSource;
  /** The caller's session for a decode step-down when it resolved the plan (the scene page). */
  decodeStepDown?: DecodeStepDownSource;
  /** The caller's replacement session being prepared while this stream plays on. */
  switchingStage?: PlaybackSessionStage | null;
  /**
   * A range to loop from outside, a saved clip: the A-B loop starts as it, and takes
   * it again whenever its key changes. The caller seeks to it.
   */
  loopRequest?: LoopRequest;
  /** Offered in the A-B loop menu while a range is set: saves it as a clip. */
  onSaveLoop?: (range: LoopRange) => void;
}

const VIDEO_MIME_TYPE_BY_EXTENSION = {
  mp4: 'video/mp4',
  webm: 'video/webm',
  ogv: 'video/ogg',
  m4v: 'video/mp4',
} as const;

// The usual player keys. The player ignores them while a text field or a menu has focus.
const DOCUMENT_KEY_SHORTCUTS: MediaKeyShortcuts = {
  togglePaused: 'k Space',
  toggleMuted: 'm',
  toggleFullscreen: 'f',
  togglePictureInPicture: 'i',
  toggleCaptions: 'c',
  seekBackward: 'j ArrowLeft',
  seekForward: 'l ArrowRight',
  volumeUp: 'ArrowUp',
  volumeDown: 'ArrowDown',
  speedUp: '>',
  slowDown: '<',
};

// The VR frame-geometry probe gives up after this many sampled frames or this long per source.
const VR_FRAME_PROBE_MAX_SAMPLES = 20;
const VR_FRAME_PROBE_MAX_MS = 10_000;

const inferVidstackSource = (src: string): PlayerSrc => {
  if (/\.m3u8(?:[?#]|$)/i.test(src)) {
    return { src, type: 'application/vnd.apple.mpegurl' };
  }

  if (!src.includes('/file?path=') && !src.includes('/files/stream?path=')) {
    return src;
  }

  const encodedPath = src.split('path=')[1];
  if (!encodedPath) {
    return src;
  }

  const decodedPath = decodeURIComponent(encodedPath.split('&')[0] || '');
  const extension = decodedPath.split('.').pop()?.toLowerCase();
  const type =
    extension && extension in VIDEO_MIME_TYPE_BY_EXTENSION
      ? VIDEO_MIME_TYPE_BY_EXTENSION[extension as keyof typeof VIDEO_MIME_TYPE_BY_EXTENSION]
      : undefined;

  return type ? { src, type } : src;
};

const PLAYBACK_TRUST_OPTIONS = { progressIntervalMs: 15000 };

const VidstackVideoPlayer: React.FC<VidstackVideoPlayerProps> = ({
  src,
  poster,
  title,
  duration,
  textTracks = [],
  className,
  onReady,
  onRetrySource,
  speed,
  onSourceFailure,
  streamStart,
  seekableVod,
  transcodedStream,
  preserveInitialPosition = false,
  onSeekOutsideStream,
  autoPlay = false,
  sceneId,
  reportingSceneId,
  libraryId,
  keepSavedResume = false,
  coreResumeProtection: handedOffResumeProtection,
  resumeAccountEpoch,
  editionId,
  presentationId,
  renditionId,
  vttPath,
  presentation,
  renditionSize,
  initialPosition,
  onProgressUpdate,
  onCurrentTimeChange,
  onPlaybackStateChange,
  versionOptions = [],
  activeVersionIndex = 0,
  onSelectVersion,
  audioStreams: givenAudioStreams,
  activeAudioStream: givenActiveAudioStream,
  onSelectAudioStream,
  preload = 'metadata',
  load = 'visible',
  vrProjection,
  startInVRView = false,
  docked = false,
  castingAllowed: castingAllowedOverride,
  interactiveDevicesAllowed: interactiveDevicesAllowedOverride,
  sessionId,
  delivery,
  watchDirectPlay = false,
  onDirectPlayFailure,
  offerPlayConverted = false,
  offerColorFix = false,
  colorWarning = false,
  onPlayConverted,
  network,
  decodeStepDown,
  switchingStage,
  loopRequest,
  onSaveLoop,
}) => {
  // Chromium can answer "maybe" for native HLS yet never decode this stream.
  // Prefer the bundled MSE provider there; Vidstack retains native fallback
  // when MSE is unavailable, and Safari keeps its native delivery path.
  const preferNativeHLS =
    typeof navigator !== 'undefined' && isSafariUserAgent(navigator.userAgent);
  const globalPolicy = useClientPolicy();
  const castingAllowed = castingAllowedOverride ?? globalPolicy.castingAllowed;
  const interactiveDevicesAllowed =
    interactiveDevicesAllowedOverride ?? globalPolicy.interactiveDevicesAllowed;
  const containerRef = useRef<HTMLDivElement | null>(null);
  const mediaPlayerRef = useRef<MediaPlayerInstance | null>(null);
  const preparing = load === 'custom';
  // Vidstack briefly renders a native <source> before the provider attaches.
  // Prevent that element racing the readiness check and downloading HLS twice.
  const mediaProps: React.MediaHTMLAttributes<HTMLMediaElement> | undefined = preparing
    ? { preload: 'none' }
    : undefined;
  useEffect(() => {
    if (startInVRView && vrProjection) void loadProjection().catch(() => undefined);
  }, [startInVRView, vrProjection]);
  // Vidstack reads its load strategy on attach. Release a pre-mounted provider
  // immediately when the server confirms readiness, without remounting the video.
  useEffect(() => {
    if (load === 'eager') mediaPlayerRef.current?.startLoading?.();
  }, [load]);
  const videoElementRef = useRef<HTMLVideoElement | null>(null);
  const mediaRecoveryRef = useRef<HlsMediaRecovery | null>(null);
  // Where the viewer is, also while hls.js attaches the media again.
  const playhead = () =>
    mediaRecoveryRef.current?.recovering()
      ? mediaRecoveryRef.current.heldPosition()
      : videoElementRef.current?.currentTime;
  const hasAppliedVolumePreferenceRef = useRef(false);
  const playbackTrustRuntimeRef = useRef(
    createPlaybackTrustRuntime({
      options: PLAYBACK_TRUST_OPTIONS,
      getSaveAllTimestamps: () => configService.getConfigSync().VITE_SAVE_ALL_TIMESTAMPS,
    })
  );
  const finishPlaybackRef = useRef<(() => void) | undefined>(undefined);
  // After the first frame the poster stays away, so a replacement session never flashes it.
  const [started, setStarted] = useState(false);
  const [fullscreen, setFullscreen] = useState(false);
  const compact = docked && !fullscreen;
  // The dock's settings item disappears as the full layout takes its place.
  // Only recover lost focus. Vidstack may already have moved it to a control.
  useLayoutEffect(() => {
    if (docked && fullscreen && document.activeElement === document.body) {
      containerRef.current
        ?.querySelector<HTMLElement>('[data-media-player]')
        ?.focus({ preventScroll: true });
    }
  }, [docked, fullscreen]);
  const [storage] = useState(() => playerStorage(speed ?? { current: 1 }));
  useLayoutEffect(() => () => finishPlaybackRef.current?.(), []);
  const onReadyRef = useRef(onReady);
  const onProgressUpdateRef = useRef(onProgressUpdate);
  const onCurrentTimeChangeRef = useRef(onCurrentTimeChange);
  const onPlaybackStateChangeRef = useRef(onPlaybackStateChange);
  const progressSceneId = sceneId ?? reportingSceneId;
  const coreResumeProtection = useCoreResumeProtection(
    progressSceneId,
    libraryId,
    resumeAccountEpoch,
    handedOffResumeProtection
  );
  const [isRecovering, setIsRecovering] = useState(false);
  const [recoveryFailed, setRecoveryFailed] = useState(false);
  // The element rejected data it had received: a decoder failure, never "the connection dropped".
  // It holds the frame size the element had then (0 x 0 before metadata).
  const [decodeFailure, setDecodeFailure] = useState<{ width: number; height: number } | null>(
    null
  );
  const [abLoopStart, setABLoopStart] = useState<number | null>(loopRequest?.startSeconds ?? null);
  const [abLoopEnd, setABLoopEnd] = useState<number | null>(loopRequest?.endSeconds ?? null);
  const abLoopRef = useRef({ start: abLoopStart, end: abLoopEnd });
  // A requested loop (a saved clip) replaces the viewer's A-B loop once per request. When the
  // request goes away (the scene opened again without a clip) its bounds go with it, unless the
  // viewer set their own loop by hand since; the same clip asked for again is applied again.
  const appliedLoopKeyRef = useRef(loopRequest?.key);
  const loopIsRequestedRef = useRef(Boolean(loopRequest));
  useEffect(() => {
    if (!loopRequest) {
      appliedLoopKeyRef.current = undefined;
      if (loopIsRequestedRef.current) {
        loopIsRequestedRef.current = false;
        setABLoopStart(null);
        setABLoopEnd(null);
      }
      return;
    }
    if (loopRequest.key === appliedLoopKeyRef.current) return;
    appliedLoopKeyRef.current = loopRequest.key;
    loopIsRequestedRef.current = true;
    setABLoopStart(loopRequest.startSeconds);
    setABLoopEnd(loopRequest.endSeconds);
  }, [loopRequest]);
  const [projectionVideo, setProjectionVideo] = useState<HTMLVideoElement | null>(null);
  // The decoded frame names the quality Auto is playing.
  const [decodedFrame, setDecodedFrame] = useState({ width: 0, height: 0 });
  useEffect(() => {
    const video = projectionVideo;
    if (!video) return;
    const update = () => {
      const { videoWidth: width, videoHeight: height } = video;
      setDecodedFrame((current) =>
        current.width === width && current.height === height ? current : { width, height }
      );
    };
    update();
    video.addEventListener('resize', update);
    video.addEventListener('loadedmetadata', update);
    return () => {
      video.removeEventListener('resize', update);
      video.removeEventListener('loadedmetadata', update);
    };
  }, [projectionVideo]);
  // The same projection follows the player into the dock. Switching to a raw
  // eye here would discard the camera pose and show an unprojected panorama.
  const [isVRProjectionActive, setVRProjectionActive] = useState(
    () => startInVRView && Boolean(vrProjection)
  );
  const [projectionError, setProjectionError] = useState<string | null>(null);
  const [measuredScope, setMeasuredScope] = useState<ProjectionScope | null>(null);

  const finiteDuration =
    typeof duration === 'number' && Number.isFinite(duration) && duration > 0
      ? duration
      : undefined;
  // The media's own duration, for a rendition whose duration Core does not know.
  const [mediaDuration, setMediaDuration] = useState(NaN);
  useEffect(() => {
    if (!projectionVideo || finiteDuration) return;
    const update = () => setMediaDuration(projectionVideo.duration);
    update();
    projectionVideo.addEventListener('durationchange', update);
    return () => projectionVideo.removeEventListener('durationchange', update);
  }, [finiteDuration, projectionVideo]);
  // WebKit forgets the subtitles inside a stream when its source goes. Vidstack keeps them, and two
  // that both say they show switch each other off without end. Those beside it have an address.
  useEffect(() => {
    if (!projectionVideo || !preferNativeHLS) return;
    const dropOldTracks = () => {
      const tracks = mediaPlayerRef.current?.textTracks;
      for (const track of tracks?.toArray() ?? []) if (!track.src) tracks?.remove(track);
    };
    projectionVideo.addEventListener('emptied', dropOldTracks);
    return () => projectionVideo.removeEventListener('emptied', dropOldTracks);
  }, [preferNativeHLS, projectionVideo]);
  // A clip made on a longer version can start past the end of this one. Its loop would end as
  // soon as it starts, over and over, so it stays off.
  const hasABLoop =
    typeof abLoopStart === 'number' &&
    typeof abLoopEnd === 'number' &&
    abLoopEnd > abLoopStart &&
    !(abLoopStart >= (finiteDuration ?? mediaDuration));
  useEffect(() => {
    abLoopRef.current = { start: abLoopStart, end: abLoopEnd };
  }, [abLoopEnd, abLoopStart]);
  const chosenAudio = useChosenAudioStream(sceneId);
  const canonicalPlayback = useCanonicalPlaybackSource({
    sceneId,
    editionId,
    presentationId,
    renditionId,
    audioStreamIndex: chosenAudio,
    startPosition: initialPosition,
    // The player owns its source only as the mini-player (the page player passes its source).
    consumer: 'mini',
    currentPosition: playhead,
  });
  const effectiveSource = sceneId ? canonicalPlayback.source || '' : src;
  const mediaSession = playbackSessionIdFromSource(effectiveSource);
  const mediaSource = useMemo(() => inferVidstackSource(effectiveSource), [effectiveSource]);
  const isHlsSource =
    typeof mediaSource === 'object' &&
    'type' in mediaSource &&
    mediaSource.type === 'application/vnd.apple.mpegurl';
  // Warm bundled hls.js as soon as the player mounts for non-Safari HLS playback so it
  // overlaps with Vidstack provider setup and load="custom" stream preparation.
  useEffect(() => {
    if (!preferNativeHLS && (isHlsSource || preparing)) {
      void loadHlsLibrary().catch(() => undefined);
    }
  }, [isHlsSource, preferNativeHLS, preparing]);
  // The seek thumbnail track is the played rendition's own, so the played presentation is its
  // layout. A VR device shows both eyes.
  const vrDevice = useIsVRHeadset();
  const playedPresentation = presentation ?? canonicalPlayback.plan?.presentation;
  const immersive = playedPresentation
    ? playsFullVRFrame(playedPresentation)
    : Boolean(vrProjection);
  const frame =
    decodedFrame.width && decodedFrame.height
      ? decodedFrame
      : (renditionSize ?? canonicalPlayback.plan?.rendition);
  const portrait =
    !immersive &&
    !vrProjection &&
    (!playedPresentation || playedPresentation.stereoLayout === 'mono') &&
    frame &&
    frame.width > 0 &&
    frame.height > frame.width;
  const seekThumbnails = useSeekThumbnailVtt(
    preparing || (autoPlay && (!effectiveSource || !projectionVideo)) ? undefined : vttPath,
    playerThumbnailEye(playedPresentation, { vrDevice }),
    autoPlay && projectionVideo ? projectionVideo : undefined
  );
  // A caller that resolved the plan (the scene page) watches through its own
  // callback; a player resolving by scene (the mini player) uses its own plan.
  const ownsPlan = Boolean(sceneId);
  const internalReport = canonicalPlayback.reportDirectPlayFailure;
  const reportDirectPlayFailure = useCallback(
    (reason: DirectPlayFailureReason, ...decoderFailed: [boolean?]) => {
      if (onDirectPlayFailure) onDirectPlayFailure(reason, ...decoderFailed);
      else if (ownsPlan) internalReport(reason, ...decoderFailed);
    },
    [internalReport, onDirectPlayFailure, ownsPlan]
  );
  const watchingDirectPlay =
    (watchDirectPlay && Boolean(onDirectPlayFailure)) ||
    (ownsPlan && !onDirectPlayFailure && canonicalPlayback.watchDirectPlay);
  useDirectPlayWatchdog(projectionVideo, {
    enabled: watchingDirectPlay,
    onFailure: reportDirectPlayFailure,
  });
  // A decoder failure the watchdog does not re-ask for (a conversion, or a copy already re-asked)
  // is named, with a lower quality to play, instead of reloading the same stream into black.
  useEffect(() => {
    setDecodeFailure(null);
    const video = projectionVideo;
    if (!video) return;
    const onError = () => {
      // The frame of this source, read now: an earlier source's size must not name it.
      if (decoderRejected(video)) {
        setDecodeFailure({ width: video.videoWidth, height: video.videoHeight });
      }
    };
    const onPlaying = () => setDecodeFailure(null);
    video.addEventListener('error', onError);
    video.addEventListener('playing', onPlaying);
    return () => {
      video.removeEventListener('error', onError);
      video.removeEventListener('playing', onPlaying);
    };
  }, [projectionVideo, effectiveSource]);
  const stepDownSource: DecodeStepDownSource | undefined =
    decodeStepDown ?? (ownsPlan ? canonicalPlayback : undefined);
  const failedFrame =
    decodeFailure && decodeFailure.width > 0 && decodeFailure.height > 0
      ? decodeFailure
      : undefined;
  const handlePlayLowerQuality = () => {
    // A reattached element reads 0: the session then restarts where it began, not at 0.
    const current = playhead();
    const position = current !== undefined && current > 0 ? current : undefined;
    if (stepDownSource?.stepDownDecode(failedFrame, position)) {
      setDecodeFailure(null);
      setRecoveryFailed(false);
    }
  };
  const readHlsBandwidth = useCallback(() => {
    const provider = mediaPlayerRef.current?.provider ?? null;
    if (!isHLSProvider(provider) || provider.currentSrc?.src !== effectiveSource) return;
    const hls = provider.instance;
    if (hls && hls.media === projectionVideo) return hls.bandwidthEstimate;
  }, [effectiveSource, projectionVideo]);
  const hlsBandwidth = isHlsSource ? readHlsBandwidth : undefined;
  // The caller's session when it resolved the plan, else this player's own (the mini player).
  const networkSource: NetworkShiftSource | undefined =
    network ?? (ownsPlan ? canonicalPlayback : undefined);
  const shiftNetwork = (action: NetworkShiftAction, measuredKbps?: number) =>
    networkSource?.shiftNetwork(action, videoElementRef.current?.currentTime ?? 0, measuredKbps);
  useNetworkQuality(projectionVideo, {
    enabled: Boolean(networkSource?.plan),
    immersive,
    converted: networkSource?.plan?.streamPlan?.video?.action === 'transcode',
    canStepUp: Boolean(networkSource?.canStepUp),
    bitrate: planStreamBitrate(networkSource?.plan),
    hlsBandwidth,
    stepUp: networkSource?.stepUp,
    onDown: (measuredKbps) => shiftNetwork('down', measuredKbps),
    onUp: () => shiftNetwork('up'),
  });
  // The manual escape hatches: the caller's when it resolved the plan,
  // otherwise this player's own plan (the mini player).
  const offerStalled = onPlayConverted
    ? offerPlayConverted
    : ownsPlan && canonicalPlayback.watchDirectPlay;
  const colorFix = onPlayConverted ? offerColorFix : canonicalPlayback.offerColorFix;
  // The color fix also applies to a re-encoded HDR plan, so it can offer the menu alone.
  const playConverted =
    offerStalled || colorFix
      ? (onPlayConverted ?? (ownsPlan ? internalReport : undefined))
      : undefined;
  const showColorWarning = onPlayConverted ? colorWarning : canonicalPlayback.colorWarning;
  // A step-down's new session is prepared while this stream plays on: named, never covering it.
  const switching = switchingStage ?? (ownsPlan ? canonicalPlayback.switching : null);
  // A replacement already on its way (the watchdog's re-ask, a step-down) is named instead.
  const showDecodeFailure = decodeFailure !== null && !watchingDirectPlay && !switching;
  const canPlayLowerQuality =
    showDecodeFailure && Boolean(stepDownSource?.canStepDownDecode(failedFrame));
  // A replacement or seek session starts where the viewer was, not at the docked position.
  const effectiveInitialPosition =
    sceneId && canonicalPlayback.startPosition !== undefined
      ? canonicalPlayback.startPosition
      : initialPosition;
  // While a resume target is pending, the element must not autoplay from 0: playback trust
  // positions first, then plays.
  const holdAutoplay = (effectiveInitialPosition ?? 0) > 0;
  const effectiveStreamStart = streamStart ?? (sceneId ? canonicalPlayback.streamStart : 0);
  const preservePosition =
    preserveInitialPosition ||
    effectiveStreamStart > 0 ||
    effectiveInitialPosition !== initialPosition;
  const seekOutsideStream =
    onSeekOutsideStream ?? (sceneId ? canonicalPlayback.restartAt : undefined);
  const isTranscoded = transcodedStream ?? canonicalPlayback.plan?.intent === 'transcode';
  const vod =
    seekableVod ??
    (ownsPlan && canonicalPlayback.plan && isSeekableVodPlan(canonicalPlayback.plan));
  const planDurationMs = ownsPlan ? canonicalPlayback.plan?.rendition?.durationMs : undefined;
  const loadStart = hlsStartPosition(
    effectiveStreamStart,
    vod ? effectiveInitialPosition : undefined,
    finiteDuration ?? (planDurationMs && planDurationMs > 0 ? planDurationMs / 1000 : undefined),
    preservePosition
  );
  const streamBoundsRef = useRef({
    start: effectiveStreamStart,
    loadStart,
    seekOutsideStream,
    isTranscoded,
  });
  streamBoundsRef.current = {
    start: effectiveStreamStart,
    loadStart,
    seekOutsideStream,
    isTranscoded,
  };
  const playlistEdgeRef = useRef<{ source: string; edge: number; live: boolean } | null>(null);
  const setPlaylistEdge = ({ details }: HLSLevelUpdatedEvent['detail']) => {
    if (details.edge > effectiveStreamStart) {
      playlistEdgeRef.current = { source: effectiveSource, edge: details.edge, live: details.live };
    }
  };
  // hls.js starts at the stream start: an offset session's playlist lists gap segments
  // before it, which hls.js would otherwise walk from 0. Progressive movie playlists are EVENT
  // while encoding but are not live broadcasts, so a stream from the beginning starts at 0.
  // The provider keeps one hls.js instance across sources, so each new manifest sets it again.
  const hlsInstanceRef = useRef<{
    config: HlsConfig;
    defaultBuffer: Pick<HlsConfig, keyof typeof VR_HLS_BUFFER>;
  } | null>(null);
  const applyBundledHls = useCallback((provider: MediaProviderAdapter | null) => {
    if (isHLSProvider(provider)) {
      // The bundled copy, not a CDN's; browsers with native HLS never load it.
      provider.library = loadHlsLibrary;
      provider.config = {
        ...provider.config,
        startPosition: streamBoundsRef.current.loadStart,
      };
    }
  }, []);
  const mediaFailureRef = useRef<(failure: HlsMediaFailure) => void>(() => {});
  const rememberHlsInstance = useCallback((hls: Hls) => {
    const { config } = hls;
    mediaRecoveryRef.current = limitMediaRecovery(
      hls,
      () => playbackTrustRuntimeRef.current.getTrustedPosition(),
      (failure) => mediaFailureRef.current(failure)
    );
    installReadyManifest(config);
    const { maxBufferLength, maxBufferSize, backBufferLength } = config;
    hlsInstanceRef.current = {
      config,
      defaultBuffer: { maxBufferLength, maxBufferSize, backBufferLength },
    };
  }, []);
  const startHlsAtStream = useCallback(() => {
    const instance = hlsInstanceRef.current;
    if (!instance) return;
    instance.config.startPosition = streamBoundsRef.current.loadStart;
    Object.assign(instance.config, immersive ? VR_HLS_BUFFER : instance.defaultBuffer);
  }, [immersive]);
  // A session whose GPU stalled mid-stream answers 409 playback_restart_required. The source
  // hook that owns the session decides whether to replace it (once per failed session, within
  // its budget); until it answers, the dead session is not reloaded.
  const sourceFailure =
    onSourceFailure ??
    (sceneId
      ? // Capture the position on every restart path (the mini-player owns its source).
        () => {
          const media = videoElementRef.current;
          const current = playhead();
          const position =
            current !== undefined &&
            current >= effectiveStreamStart &&
            (current > 0 || (media?.readyState ?? 0) >= 1)
              ? current
              : effectiveInitialPosition;
          return canonicalPlayback.handleSourceFailure(position);
        }
      : undefined);
  const sourceFailureRef = useRef(sourceFailure);
  sourceFailureRef.current = sourceFailure;
  const handlePlayerError = useCallback((detail: { mediaError?: MediaError | null }) => {
    // A problem report notes the error's code and provider, never its message.
    reportDiagnosticEvent('player.media_error', {
      mediaError: mediaErrorName(detail.mediaError?.code),
      provider: detail.mediaError ? 'native' : 'hls',
    });
    // An element error (native HLS, Safari) reaches playback trust's recovery, which asks
    // first. A provider error (hls.js, Chromium) never sets video.error: ask here.
    if (detail.mediaError) return;
    const failure = sourceFailureRef.current;
    if (!failure) return;
    setRecoveryFailed(false);
    setIsRecovering(true);
    reportDiagnosticEvent('player.recovery_started', {});
    void failure()
      .catch(() => false)
      .then((replacing) => {
        if (!replacing) {
          setIsRecovering(false);
          setRecoveryFailed(true);
          reportDiagnosticEvent('player.recovery_failed', {});
        }
      });
  }, []);
  mediaFailureRef.current = (failure) => {
    // A copied video is asked for again once, converted. The server remembers a refused video codec
    // for this device; any other failure may be this file's or this moment's, so only this play changes.
    if (watchingDirectPlay) {
      if (failure === 'video_refused') reportDirectPlayFailure('decode_error');
      else reportDirectPlayFailure('stalled_unverified', failure === 'lasting');
    } else {
      const video = videoElementRef.current;
      setDecodeFailure({ width: video?.videoWidth ?? 0, height: video?.videoHeight ?? 0 });
    }
  };
  const namedScope = useMemo(
    () => (vrProjection ? projectionScopeForMode(vrProjection) : null),
    [vrProjection]
  );
  const projectionScope = measuredScope ?? namedScope;

  useEffect(() => {
    setMeasuredScope(null);
    // Only a nominal 360 panorama can be reclassified. Sampling an
    // already packed 180 frame just forces a synchronous GPU readback.
    if (vrProjection !== 'equirectangular-360' || !projectionVideo) return;
    const namedMode: VRProjectionMode = vrProjection;
    const video = projectionVideo;
    let cancelled = false;
    let decided = false;
    // One small canvas per source, and a bounded probe: dark intros, cross-origin frames and
    // inconclusive content keep the named geometry instead of sampling forever.
    let canvas: HTMLCanvasElement | null = null;
    let samples = 0;
    let afterPaint: number | undefined;
    const deadline = window.setTimeout(() => stop(), VR_FRAME_PROBE_MAX_MS);
    const stop = () => {
      decided = true;
      window.clearTimeout(deadline);
      canvas = null;
      if (afterPaint !== undefined) window.cancelAnimationFrame(afterPaint);
      video.removeEventListener('loadeddata', deferProbe);
      video.removeEventListener('timeupdate', inspectFrame);
    };
    const inspectFrame = () => {
      if (cancelled || decided || afterPaint !== undefined || !videoHasSampleableFrame(video))
        return;
      canvas ??= document.createElement('canvas');
      samples += 1;
      const measurement = readPackedSideBySideEyes(video, canvas);
      if (samples >= VR_FRAME_PROBE_MAX_SAMPLES) stop();
      if (!measurement || measurement.contentSpread < 16) return;
      const scope = scopeForFrame(namedMode, video.videoWidth, video.videoHeight, measurement);
      if (scope.repeatX < 1) {
        setMeasuredScope(scope);
        stop();
        return;
      }
      if (measurement.medianAbsoluteDifference > 28) stop();
    };
    // Let the decoded frame paint before asking a 2D canvas for its pixels.
    const deferProbe = () => {
      if (afterPaint !== undefined || !videoHasSampleableFrame(video)) return;
      afterPaint = window.requestAnimationFrame(() => {
        afterPaint = window.requestAnimationFrame(() => {
          afterPaint = undefined;
          inspectFrame();
        });
      });
    };
    deferProbe();
    video.addEventListener('loadeddata', deferProbe);
    video.addEventListener('timeupdate', inspectFrame);
    return () => {
      cancelled = true;
      stop();
    };
  }, [projectionVideo, vrProjection, effectiveSource]);
  const interactive = useTimedActionPlugin(
    projectionVideo,
    effectiveSource,
    interactiveDevicesAllowed,
    progressSceneId
  );

  useEffect(() => {
    if (canonicalPlayback.failed) setRecoveryFailed(true);
  }, [canonicalPlayback.failed]);

  const handleSetLoopStart = useCallback(() => {
    const currentTime = videoElementRef.current?.currentTime;
    if (typeof currentTime !== 'number' || Number.isNaN(currentTime)) return;

    loopIsRequestedRef.current = false;
    setABLoopStart(currentTime);
    setABLoopEnd((existingEnd) =>
      typeof existingEnd === 'number' && existingEnd > currentTime ? existingEnd : null
    );
  }, []);

  const handleSetLoopEnd = useCallback(() => {
    const currentTime = videoElementRef.current?.currentTime;
    if (
      typeof currentTime !== 'number' ||
      Number.isNaN(currentTime) ||
      typeof abLoopStart !== 'number' ||
      currentTime <= abLoopStart
    ) {
      return;
    }

    loopIsRequestedRef.current = false;
    setABLoopEnd(currentTime);
  }, [abLoopStart]);

  const handleClearLoop = useCallback(() => {
    loopIsRequestedRef.current = false;
    setABLoopStart(null);
    setABLoopEnd(null);
  }, []);

  // The save dialog is the page's, outside the player, so a fullscreen player steps out first.
  const handleSaveLoop =
    onSaveLoop &&
    typeof abLoopStart === 'number' &&
    typeof abLoopEnd === 'number' &&
    abLoopEnd > abLoopStart
      ? () => {
          if (document.fullscreenElement) void document.exitFullscreen?.().catch(() => undefined);
          onSaveLoop({ startSeconds: abLoopStart, endSeconds: abLoopEnd });
        }
      : undefined;

  const handleProjectionError = useCallback(
    (error: Error) => {
      console.warn('VR projection unavailable', error);
      // The viewer cannot take this direct frame as one texture: ask for a
      // plan inside its limit (this session only).
      if (isVRTextureLimitError(error) && watchingDirectPlay) reportDirectPlayFailure('not_smooth');
      setProjectionError(
        projectionScope?.wrapsYaw
          ? t`VR view is unavailable on this device.`
          : t`VR view is unavailable on this device. Playing the flat left-eye view.`
      );
      setVRProjectionActive(false);
    },
    [projectionScope, reportDirectPlayFailure, watchingDirectPlay]
  );

  useEffect(() => {
    if (!vrProjection) {
      setVRProjectionActive(false);
      setProjectionError(null);
    }
  }, [vrProjection]);

  useEffect(() => {
    hasAppliedVolumePreferenceRef.current = false;
  }, [effectiveSource]);

  useEffect(() => {
    onReadyRef.current = onReady;
    onProgressUpdateRef.current = onProgressUpdate;
    onCurrentTimeChangeRef.current = onCurrentTimeChange;
    onPlaybackStateChangeRef.current = onPlaybackStateChange;
  }, [onCurrentTimeChange, onPlaybackStateChange, onProgressUpdate, onReady]);

  useEffect(() => {
    if (preparing) return;
    const playbackTrustRuntime = playbackTrustRuntimeRef.current;

    const container = containerRef.current;
    if (!container) return;

    let video: HTMLVideoElement | null = null;
    let observer: MutationObserver | null = null;
    let liveUiObserver: MutationObserver | null = null;
    let liveUiFrame: number | null = null;
    let detachMedia: (() => void) | undefined;
    let nativeReload: NativeHlsReload | undefined;
    let nativeReadinessTimer: number | null = null;
    let stopFirstFrameObserver: (() => void) | undefined;
    let nativeReadinessAttemptCount = 0;
    let nativeReadyWaitCount = 0;
    let hasReplayedLoadStart = false;
    let hasAskedVidstackToLoad = false;
    let providerWaitCount = 0;
    let lastRequestedVidstackDuration: number | null = null;
    let stopResumeRetry: (() => void) | undefined;
    let hiddenPosition: number | undefined;
    let hiddenFlush: { position: number; promise: Promise<boolean> } | undefined;
    let hiddenCycle = 0;
    let hasPlayed = false;
    const pendingSeek = () => coreResumeProtection?.pendingSeek;
    // The setting is certain at last: the saved position can be asked for, as when "play" is pressed.
    const stopAwaitingSetting = awaitSetting(() => {
      if (
        keepSavedResume &&
        coreResumeProtection &&
        !coreResumeProtection.reading &&
        playbackTrustRuntime.getState().isPlaying &&
        !isPrivatePlay(coreResumeProtection.privacyMark)
      )
        stopResumeRetry = retryCoreResumeRead(coreResumeProtection);
    });
    const getReportablePosition = () =>
      pendingSeek()
        ? undefined
        : (mediaRecoveryRef.current?.heldPosition() ?? playbackTrustRuntime.getTrustedPosition());

    // Attaching the media again is no new play and no new position.
    const recovering = () => mediaRecoveryRef.current?.recovering() === true;
    const confirmChosenPosition = (restartedStream = false) => {
      const pending = coreResumeProtection?.pendingSeek;
      if (!coreResumeProtection || !pending || !video || video.seeking) return;
      if (pending.restartSource !== undefined) {
        if (!effectiveSource || pending.restartSource === effectiveSource) return;
        if (restartedStream && video.readyState < HTMLMediaElement.HAVE_CURRENT_DATA) return;
      } else if (restartedStream) return;
      const position = playbackTrustRuntime.getTrustedPosition();
      if (position === undefined || position !== video.currentTime) return;
      if (Math.abs(position - pending.position) >= SEEK_POSITION_TOLERANCE) {
        // A clamped or superseded seek can settle somewhere else. Keep the existing Core floor.
        if (pending.restartSource === undefined) coreResumeProtection.pendingSeek = undefined;
        return;
      }
      coreResumeProtection.pendingSeek = undefined;
      coreResumeProtection.earliestPosition = 0;
      stopResumeRetry?.();
      stopResumeRetry = undefined;
    };

    const getResolvedFiniteDuration = () => {
      // A growing HLS/MSE timeline can temporarily exceed (or cover only part of) the
      // movie. The authorized rendition duration remains the on-demand timeline.
      if (finiteDuration) return finiteDuration;
      return video && Number.isFinite(video.duration) && video.duration > 0
        ? video.duration
        : undefined;
    };

    const requestVidstackDurationSync = () => {
      const mediaDuration = getResolvedFiniteDuration();
      if (!mediaDuration) return;

      const player = container.querySelector('[data-media-player]');
      if (!(player instanceof HTMLElement)) return;

      if (
        lastRequestedVidstackDuration !== null &&
        Math.abs(lastRequestedVidstackDuration - mediaDuration) < 0.001
      ) {
        return;
      }

      lastRequestedVidstackDuration = mediaDuration;
      player.dispatchEvent(
        new CustomEvent<number>('media-duration-change-request', {
          detail: mediaDuration,
          bubbles: true,
          composed: true,
        })
      );
    };

    const sanitizeOnDemandLiveUi = () => {
      if (!getResolvedFiniteDuration()) return;

      const player = container.querySelector('[data-media-player]');
      if (!(player instanceof HTMLElement)) return;
      if (player.getAttribute('data-stream-type') !== 'on-demand') return;

      requestVidstackDurationSync();
      player.removeAttribute('data-live');
      player.removeAttribute('data-live-edge');

      const label = player.getAttribute('aria-label');
      if (label?.startsWith('Live ')) {
        player.setAttribute('aria-label', label.replace(/^Live\s+/, ''));
      }

      container.querySelectorAll('.vds-live-button').forEach((button) => {
        if (!(button instanceof HTMLElement)) return;
        if (!button.hidden) button.hidden = true;
        if (button.style.display !== 'none') button.style.display = 'none';
        if (button.getAttribute('aria-hidden') !== 'true')
          button.setAttribute('aria-hidden', 'true');
      });

      container.querySelectorAll('.vds-slider-value').forEach((value) => {
        if (value.textContent?.trim() === 'LIVE') {
          value.textContent = '';
        }
      });
    };

    const scheduleLiveUiSanitization = () => {
      if (liveUiFrame !== null) return;
      liveUiFrame = window.requestAnimationFrame(() => {
        liveUiFrame = null;
        sanitizeOnDemandLiveUi();
      });
    };

    // Goes along when another player carries this play on.
    const playMark = coreResumeProtection && {
      sceneId: coreResumeProtection.sceneId,
      privacyMark: coreResumeProtection.privacyMark,
    };
    const playbackContext = () => ({
      sceneId: progressSceneId,
      libraryId,
      keepSavedResume,
      coreResumeProtection,
      privacyMark: coreResumeProtection?.privacyMark,
      resumeAccountEpoch,
      duration: getResolvedFiniteDuration(),
      lengthUnknown: !finiteDuration,
      getCurrentTime: () => getReportablePosition() ?? NaN,
      setCurrentTime: (time: number) => {
        if (video) video.currentTime = time;
      },
      onProgressUpdate: onProgressUpdateRef.current,
      sessionId: sessionId || playbackSessionIdFromSource(effectiveSource),
      playbackRate: video?.playbackRate,
      loopStartSeconds: hasABLoop ? abLoopRef.current.start : null,
      loopEndSeconds: hasABLoop ? abLoopRef.current.end : null,
    });
    const dispatchPlaybackTrust = (event: PlaybackTrustEvent) => {
      playbackTrustRuntime.dispatch(event, { ...playbackContext(), reason: event.type });
    };

    const replayNativeHLSReadiness = () => {
      if (!video || !/\.m3u8(?:[?#]|$)/i.test(effectiveSource)) {
        return;
      }

      const player = container.querySelector('[data-media-player]');
      if (player instanceof HTMLElement && player.hasAttribute('data-can-play')) {
        return;
      }

      if (video.readyState < HTMLMediaElement.HAVE_FUTURE_DATA) {
        nativeReadyWaitCount += 1;
        if (nativeReadyWaitCount >= 200) return;
        nativeReadinessTimer = window.setTimeout(replayNativeHLSReadiness, 100);
        return;
      }

      // Events dispatched before Vidstack attaches its provider are ignored,
      // so the spinner stays up and the controls stay hidden while the video
      // element itself is already playing. Wait for that provider. Do not call
      // MediaProvider.load() again: each call destroys the provider that is
      // still attaching. Do not call video.load() or dispatch loadedmetadata.
      if (player instanceof HTMLElement) {
        const foundPlayer: { current: { provider?: MediaProviderAdapter | null } | null } = {
          current: null,
        };
        player.dispatchEvent(
          new CustomEvent('find-media-player', {
            bubbles: true,
            detail: (found: { provider?: MediaProviderAdapter | null }) => {
              foundPlayer.current = found;
            },
          })
        );
        // HLS.js owns readiness for its MSE pipeline; replay only native events.
        if (isHLSProvider(foundPlayer.current?.provider ?? null)) return;
        if (foundPlayer.current && foundPlayer.current.provider == null) {
          providerWaitCount += 1;
          if (providerWaitCount >= 40) return;
          nativeReadinessTimer = window.setTimeout(() => {
            nativeReadinessTimer = null;
            replayNativeHLSReadiness();
          }, 200);
          return;
        }
      }

      if (player instanceof HTMLElement && !player.hasAttribute('data-can-load')) {
        if (!hasAskedVidstackToLoad) {
          hasAskedVidstackToLoad = true;
          const foundPlayer: { current: { startLoading?: () => void } | null } = {
            current: null,
          };
          player.dispatchEvent(
            new CustomEvent('find-media-player', {
              bubbles: true,
              detail: (found: { startLoading?: () => void }) => {
                foundPlayer.current = found;
              },
            })
          );
          if (foundPlayer.current?.startLoading) {
            foundPlayer.current.startLoading();
            nativeReadinessTimer = window.setTimeout(() => {
              nativeReadinessTimer = null;
              replayNativeHLSReadiness();
            }, 200);
            return;
          }
        } else {
          nativeReadinessAttemptCount += 1;
          if (nativeReadinessAttemptCount >= 40) return;
          nativeReadinessTimer = window.setTimeout(() => {
            nativeReadinessTimer = null;
            replayNativeHLSReadiness();
          }, 200);
          return;
        }
      }

      if (!hasReplayedLoadStart) {
        hasReplayedLoadStart = true;
        video.dispatchEvent(new Event('loadstart'));
      }
      video.dispatchEvent(new Event('canplay'));
      if (!video.paused) {
        video.dispatchEvent(new Event('play'));
        video.dispatchEvent(new Event('playing'));
      }

      const playerAfter = container.querySelector('[data-media-player]');
      if (playerAfter instanceof HTMLElement && playerAfter.hasAttribute('data-can-play')) {
        return;
      }

      nativeReadinessAttemptCount += 1;
      if (nativeReadinessAttemptCount >= 10) return;
      nativeReadinessTimer = window.setTimeout(() => {
        nativeReadinessTimer = null;
        replayNativeHLSReadiness();
      }, 50);
    };

    const handleLoadedMetadata = () => {
      if (!video) return;

      applyPreferredVideoVolume(video);
      hasAppliedVolumePreferenceRef.current = true;
      onReadyRef.current?.(video);
      requestVidstackDurationSync();
      scheduleLiveUiSanitization();
    };

    const handleDurationChange = () => {
      requestVidstackDurationSync();
      scheduleLiveUiSanitization();
    };

    const handleTimeUpdate = () => {
      if (!video || video.currentTime < effectiveStreamStart - 0.25) return;
      if (recovering()) return;
      confirmChosenPosition(true);
      if (!video.paused && !video.ended && !playbackTrustRuntime.getState().isPlaying) {
        handlePlay();
      }
      // Only a placed position: a new source's first update at 0 is not where the viewer is.
      const placed = playbackTrustRuntime.getTrustedPosition();
      if (placed !== undefined) onCurrentTimeChangeRef.current?.(placed);
      const position = getReportablePosition();
      if (position === undefined) return;
      dispatchPlaybackTrust({
        type: 'timeupdate',
        time: position,
        duration: getResolvedFiniteDuration(),
        source: 'vidstack',
      });
    };

    // A loop near the end is where the viewer wants to be, not a scene to start over.
    const keepTail = preservePosition || hasABLoop;
    const handlePlay = () => {
      if (!video || recovering()) return;

      hasPlayed = true;
      // play_first_frame: a play request before any decoded frame is a play intent.
      if (video.readyState < 2) {
        startJourneyIfIdle('play_first_frame');
        stopFirstFrameObserver?.();
        stopFirstFrameObserver = observeFirstFrame(video, delivery);
      }

      const position = getReportablePosition();
      const duration = getResolvedFiniteDuration();
      // The no-target tail reset is safe even when play preceded metadata.
      if (
        position === undefined &&
        !pendingSeek() &&
        !holdAutoplay &&
        !keepTail &&
        duration &&
        video.currentTime > 0 &&
        normalizeResumeTime(video.currentTime, duration) === 0
      )
        video.currentTime = 0;
      dispatchPlaybackTrust({
        type: 'play',
        time: position ?? 0,
        duration: position === undefined ? undefined : duration,
        preservePosition: keepTail,
        source: 'vidstack',
      });

      if (keepSavedResume && coreResumeProtection)
        stopResumeRetry ??= retryCoreResumeRead(coreResumeProtection);
      onPlaybackStateChangeRef.current?.(
        true,
        keepSavedResume ? coreResumeProtection : playMark,
        position ?? effectiveInitialPosition
      );
    };

    const handlePlaying = () => {
      if (recovering()) return;
      setStarted(true);
      confirmChosenPosition(true);
      if (!playbackTrustRuntime.getState().isPlaying) handlePlay();
    };

    const samePosition = (position: number, other: number) =>
      Math.abs(position - other) < SEEK_POSITION_TOLERANCE;
    const alreadySavedOnHide = (position: number | undefined) =>
      position !== undefined &&
      hiddenPosition !== undefined &&
      samePosition(position, hiddenPosition);

    const finishPlayback = () => {
      const position = getReportablePosition();
      if (alreadySavedOnHide(position)) return;
      dispatchPlaybackTrust({
        type: 'stop',
        time: position ?? 0,
        duration: position === undefined ? undefined : getResolvedFiniteDuration(),
        source: 'vidstack',
      });
    };
    finishPlaybackRef.current = finishPlayback;

    const flushHiddenProgress = (event: Event) => {
      const position = getReportablePosition();
      if (!hasPlayed || position === undefined || alreadySavedOnHide(position)) return;
      if (hiddenFlush && samePosition(position, hiddenFlush.position)) {
        // A matching pagehide still gets a chance if visibilitychange couldn't dispatch.
        const cycle = hiddenCycle;
        if (event.type === 'pagehide') {
          void hiddenFlush.promise.then((sent) => {
            if (!sent && hiddenCycle === cycle && hiddenFlush === undefined)
              flushHiddenProgress(event);
          });
        }
        return;
      }
      const promise = playbackTrustRuntime.flushProgressOnHide(
        position,
        getResolvedFiniteDuration(),
        playbackContext()
      );
      const attempt = { position, promise };
      hiddenFlush = attempt;
      void promise.then((sent) => {
        if (hiddenFlush !== attempt) return;
        hiddenFlush = undefined;
        if (sent) hiddenPosition = position;
      });
    };
    const resetHiddenProgress = () => {
      hiddenCycle += 1;
      hiddenPosition = undefined;
      hiddenFlush = undefined;
    };
    const handleVisibilityChange = (event: Event) => {
      if (document.visibilityState === 'hidden') flushHiddenProgress(event);
      else resetHiddenProgress();
    };
    const handlePageShow = (event: PageTransitionEvent) => {
      if (event.persisted) resetHiddenProgress();
    };
    window.addEventListener('pagehide', flushHiddenProgress);
    window.addEventListener('pageshow', handlePageShow);
    document.addEventListener('visibilitychange', handleVisibilityChange);

    // Vidstack ends each lap of the A-B loop with a pause and a seek to its start. Neither is the
    // viewer's, so neither is saved: a loop saves its position as often as other playback does.
    let lapEnding = false;
    const handlePauseRequest = (event: Event) => {
      // Only the end of the loop asks for a pause because the time changed.
      if ((event as MediaPauseRequestEvent).trigger?.type === 'time-change' && !video?.paused)
        lapEnding = true;
    };
    container.addEventListener('media-pause-request', handlePauseRequest, true);

    const handlePause = () => {
      if (!video) return;
      // A loop up to the end of the media has no such request.
      if (hasABLoop && video.ended) lapEnding = true;
      if (lapEnding) return;

      stopResumeRetry?.();
      stopResumeRetry = undefined;
      onPlaybackStateChangeRef.current?.(false, playMark);

      const position = getReportablePosition();
      dispatchPlaybackTrust({
        type: 'pause',
        time: position ?? 0,
        duration:
          position === undefined || alreadySavedOnHide(position)
            ? undefined
            : getResolvedFiniteDuration(),
        source: 'vidstack',
      });
    };

    const handleEnded = () => {
      if (!video || lapEnding) return;

      stopResumeRetry?.();
      stopResumeRetry = undefined;
      onPlaybackStateChangeRef.current?.(false, playMark);

      const position = getReportablePosition();
      const duration = position === undefined ? undefined : getResolvedFiniteDuration();
      dispatchPlaybackTrust({
        type: 'ended',
        time: duration ?? position ?? 0,
        duration,
        source: 'vidstack',
      });
    };

    const handleVolumeChange = () => {
      if (!video) return;
      if (!hasAppliedVolumePreferenceRef.current) return;

      savePreferredVideoVolume(video.volume);
    };

    const restartForSeek = (target: number, forward = true) => {
      const { start, seekOutsideStream: restart, isTranscoded } = streamBoundsRef.current;
      // Only a jump that needs no new session may load this one again.
      const reload = () => forward && (nativeReload?.seek(target) ?? false);
      if (!video || !restart || !effectiveSource) return reload();
      const edge = playlistEdgeRef.current;
      if (
        !shouldRestartPlaybackForSeek(
          target,
          start,
          video,
          forward && isTranscoded,
          edge?.source === effectiveSource ? edge : undefined
        )
      )
        return reload();

      const pending = pendingSeek();
      if (forward && pending && samePosition(target, pending.position))
        pending.restartSource = effectiveSource;
      restart(target);
      return true;
    };
    const handleSeekingOutsideStream = () => {
      if (video) restartForSeek(video.currentTime, false);
    };
    const chooseResumePosition = (position: number) => {
      if (coreResumeProtection && Number.isFinite(position))
        coreResumeProtection.pendingSeek = { position };
    };
    const handleSeekRequest = (event: Event) => {
      const seek = event as MediaSeekRequestEvent;
      // Vidstack uses this request for internal resets too. Only intercept a
      // viewer action, before Vidstack or the media element clamps its target.
      if (!isViewerSeek(seek)) return;
      if (!Number.isFinite(seek.detail)) return;
      const start = hasABLoop ? (abLoopRef.current.start ?? 0) : 0;
      const end = (hasABLoop ? abLoopRef.current.end : getResolvedFiniteDuration()) ?? Infinity;
      const target = Math.min(end, Math.max(start, seek.detail + start));
      chooseResumePosition(target);
      if (restartForSeek(target)) {
        seek.preventDefault();
        seek.stopPropagation();
      }
    };
    container.addEventListener('media-seek-request', handleSeekRequest, true);
    // Vidstack queues its `currentTime` prop (0) when it mounts and applies it once the media can
    // play. A position placed before then (a resume or mini-player hand-over, applied on
    // loadedmetadata) would be sent back to 0, which a progressive (MP4) source reaches before it
    // can play. Each early seek replaces that queued request, so Vidstack keeps the position.
    // Vidstack counts it from the start of its clip range, the A-B loop.
    const keepEarlyPosition = () => {
      const player = mediaPlayerRef.current;
      if (!video || !player || player.state.canPlay) return;
      player.currentTime = video.currentTime - player.state.clipStartTime;
    };
    const handleSeeked = () => {
      confirmChosenPosition();
      if (lapEnding) {
        lapEnding = false;
        // Paused by the viewer in between: that pause is theirs.
        if (video?.paused) handlePause();
        return;
      }
      const position = getReportablePosition();
      if (position === undefined) return;
      dispatchPlaybackTrust({
        type: 'seek',
        time: position,
        duration: getResolvedFiniteDuration(),
        source: 'vidstack',
      });
    };

    const handleRateChange = () => {
      const position = getReportablePosition();
      if (position === undefined) return;
      dispatchPlaybackTrust({
        type: 'ratechange',
        time: position,
        duration: getResolvedFiniteDuration(),
        source: 'vidstack',
      });
    };

    const cleanupVideo = () => {
      detachMedia?.();
      detachMedia = undefined;
      nativeReload?.detach();
      if (nativeReload && mediaRecoveryRef.current === nativeReload)
        mediaRecoveryRef.current = null;
      nativeReload = undefined;
      stopFirstFrameObserver?.();
      stopFirstFrameObserver = undefined;
      if (!video) return;

      video.removeEventListener('volumechange', handleVolumeChange);
      video.removeEventListener('durationchange', handleDurationChange);
      video.removeEventListener('timeupdate', handleTimeUpdate);
      video.removeEventListener('play', handlePlay);
      video.removeEventListener('playing', handlePlaying);
      video.removeEventListener('pause', handlePause);
      video.removeEventListener('ended', handleEnded);
      video.removeEventListener('seeked', handleSeeked);
      video.removeEventListener('seeking', keepEarlyPosition);
      video.removeEventListener('seeking', handleSeekingOutsideStream);
      video.removeEventListener('ratechange', handleRateChange);
    };

    const attachVideo = (nextVideo: HTMLVideoElement) => {
      if (video === nextVideo) return;

      cleanupVideo();
      video = nextVideo;
      videoElementRef.current = nextVideo;
      // Ends a play_first_frame journey started by the play intent (e.g. CanonicalPlaybackPlayer).
      stopFirstFrameObserver = observeFirstFrame(nextVideo, delivery);
      setProjectionVideo(nextVideo);
      video.setAttribute('x-webkit-airplay', castingAllowed ? 'allow' : 'deny');
      video.disableRemotePlayback = !castingAllowed;
      // Set both ways: an element that autoplayed an earlier source must not keep it while a
      // resume target is pending (playback trust positions first, then plays).
      video.autoplay = autoPlay && !holdAutoplay;
      if (!video.autoplay) video.removeAttribute('autoplay');
      video.preload = preload;
      applyPreferredVideoVolume(video);
      // Before playback trust attaches: it may place the resume position at once.
      video.addEventListener('seeking', keepEarlyPosition);

      detachMedia = playbackTrustRuntime.attachMedia(video, {
        source: effectiveSource,
        initialPosition: effectiveInitialPosition,
        preserveInitialPosition: preservePosition,
        streamStart: effectiveStreamStart,
        autoPlay,
        duration: finiteDuration,
        heldPosition: () => mediaRecoveryRef.current?.heldPosition(),
        interceptSeek: restartForSeek,
        onChosenPosition: chooseResumePosition,
        requestPlay: () => requestImmediatePlayback(nextVideo),
        reload: () => nextVideo.load(),
        onReady: handleLoadedMetadata,
        interceptError: sourceFailureRef.current
          ? () => sourceFailureRef.current?.() ?? Promise.resolve(false)
          : undefined,
        onRecoveryChange: (status) => {
          setIsRecovering(status === 'recovering');
          setRecoveryFailed(status === 'failed');
        },
      });

      video.addEventListener('volumechange', handleVolumeChange);
      video.addEventListener('durationchange', handleDurationChange);
      video.addEventListener('timeupdate', handleTimeUpdate);
      video.addEventListener('play', handlePlay);
      video.addEventListener('playing', handlePlaying);
      video.addEventListener('pause', handlePause);
      video.addEventListener('ended', handleEnded);
      video.addEventListener('seeked', handleSeeked);
      video.addEventListener('seeking', handleSeekingOutsideStream);
      video.addEventListener('ratechange', handleRateChange);

      if (preferNativeHLS && /\.m3u8(?:[?#]|$)/i.test(effectiveSource))
        mediaRecoveryRef.current = nativeReload = reloadLostRange(nextVideo, effectiveSource);
      nativeReadinessTimer = window.setTimeout(replayNativeHLSReadiness, 0);
      if (!video.paused) handlePlay();
    };

    liveUiObserver = new MutationObserver(scheduleLiveUiSanitization);
    liveUiObserver.observe(container, {
      attributes: true,
      attributeFilter: ['aria-hidden', 'aria-label', 'data-live', 'data-live-edge'],
      childList: true,
      subtree: true,
    });
    scheduleLiveUiSanitization();

    const existingVideo = container.querySelector('video');
    if (existingVideo instanceof HTMLVideoElement) {
      attachVideo(existingVideo);
    } else {
      observer = new MutationObserver(() => {
        const nextVideo = container.querySelector('video');
        if (nextVideo instanceof HTMLVideoElement) {
          attachVideo(nextVideo);
          observer?.disconnect();
          observer = null;
        }
      });

      observer.observe(container, { childList: true, subtree: true });
    }

    return () => {
      observer?.disconnect();
      liveUiObserver?.disconnect();
      if (liveUiFrame !== null) {
        window.cancelAnimationFrame(liveUiFrame);
      }
      if (nativeReadinessTimer !== null) {
        window.clearTimeout(nativeReadinessTimer);
      }
      stopAwaitingSetting();
      stopResumeRetry?.();
      window.removeEventListener('pageshow', handlePageShow);
      window.removeEventListener('pagehide', flushHiddenProgress);
      document.removeEventListener('visibilitychange', handleVisibilityChange);
      resetHiddenProgress();
      container.removeEventListener('media-seek-request', handleSeekRequest, true);
      container.removeEventListener('media-pause-request', handlePauseRequest, true);
      if (finishPlaybackRef.current === finishPlayback) finishPlaybackRef.current = undefined;
      playbackTrustRuntime.stopProgressTicker();
      cleanupVideo();
      videoElementRef.current = null;
    };
  }, [
    autoPlay,
    castingAllowed,
    coreResumeProtection,
    effectiveSource,
    preferNativeHLS,
    finiteDuration,
    hasABLoop,
    keepSavedResume,
    libraryId,
    progressSceneId,
    resumeAccountEpoch,
    effectiveInitialPosition,
    holdAutoplay,
    preservePosition,
    preparing,
    preload,
    sessionId,
    delivery,
    effectiveStreamStart,
  ]);

  const handleManualRetry = () => {
    mediaRecoveryRef.current?.cancel();
    if (onRetrySource || sceneId) {
      setRecoveryFailed(false);
      setIsRecovering(true);
      if (onRetrySource) onRetrySource();
      else canonicalPlayback.retry(playhead() || undefined);
      return;
    }
    playbackTrustRuntimeRef.current.retryMedia();
  };
  // Retry from a loading stage: the same new request, but the stream was never
  // interrupted, so the next stage is named instead of "Reconnecting".
  const handleStageRetry = () => {
    mediaRecoveryRef.current?.cancel();
    if (onRetrySource) onRetrySource();
    else if (sceneId) {
      // Before any media played, the session keeps the start it was asked for.
      const position = playhead();
      canonicalPlayback.retry(position && position > 0 ? position : undefined);
    } else playbackTrustRuntimeRef.current.retryMedia();
  };

  const projectionButton = vrProjection ? (
    <button
      type="button"
      className={compact ? 'vds-menu-item' : 'vds-button'}
      aria-label={isVRProjectionActive ? t`Exit VR view` : t`Enter VR view`}
      title={isVRProjectionActive ? t`Exit VR view` : t`Enter VR view`}
      role={compact ? 'menuitem' : undefined}
      aria-pressed={compact ? undefined : isVRProjectionActive}
      onClick={() => {
        setProjectionError(null);
        setVRProjectionActive((active) => !active);
      }}
    >
      <svg className="vds-icon" aria-hidden="true" viewBox="0 0 32 32" fill="none">
        <path
          d="M5.5 11.5c2.7-2.2 6.2-3.3 10.5-3.3s7.8 1.1 10.5 3.3v9c0 1.7-1.3 3-3 3h-3.2l-2.1-3h-4.4l-2.1 3H8.5c-1.7 0-3-1.3-3-3v-9Z"
          stroke="currentColor"
          strokeWidth="2"
          strokeLinejoin="round"
        />
        <path d="M10 15.5h3M19 15.5h3" stroke="currentColor" strokeWidth="2" />
      </svg>
      {compact && (isVRProjectionActive ? t`Exit VR view` : t`Enter VR view`)}
    </button>
  ) : undefined;
  // The page player passes its plan's streams; the mini player shows its own plan's.
  const ownPlan = sceneId ? canonicalPlayback.plan : null;
  const audioStreams = givenAudioStreams ?? ownPlan?.audioStreams ?? [];
  const activeAudioStream = givenActiveAudioStream ?? ownPlan?.audioStreamIndex ?? 0;
  const selectAudioStream =
    onSelectAudioStream ??
    (sceneId ? (index: number) => chooseAudioStream(sceneId, index) : undefined);
  const versionButton =
    versionOptions.length > 1 && onSelectVersion ? (
      <PlayerVersionMenu
        nested={compact}
        files={versionOptions}
        activeFileIndex={activeVersionIndex}
        autoQuality={qualityLabel(decodedFrame.width, decodedFrame.height, Boolean(vrProjection))}
        onSelectVersion={onSelectVersion}
      />
    ) : undefined;

  return (
    <div
      ref={containerRef}
      hidden={preparing}
      data-testid="vidstack-player"
      data-ab-loop={hasABLoop || undefined}
      data-vr-projection={isVRProjectionActive ? 'active' : 'flat'}
      className={`relative overflow-hidden rounded-xl bg-black ${isVRProjectionActive ? 'vr180-projection-active' : projectionScope && projectionScope.repeatX < 1 ? 'vr180-flat-left-eye' : ''} ${className ?? ''}`}
    >
      <TimedActionStopControl interactive={interactive} />
      <MediaPlayer
        ref={mediaPlayerRef}
        src={mediaSource}
        duration={finiteDuration}
        clipStartTime={hasABLoop ? abLoopStart : 0}
        clipEndTime={hasABLoop ? abLoopEnd : 0}
        onFullscreenChange={setFullscreen}
        viewType="video"
        streamType="on-demand"
        preferNativeHLS={preferNativeHLS}
        storage={storage}
        // Before the first frame only a press counts: a mute for autoplay is not the viewer's.
        onMediaMuteRequest={() => void (viewerChoice.muted = true)}
        onMediaUnmuteRequest={() => void (viewerChoice.muted = false)}
        onVolumeChange={({ muted }) => void (started && (viewerChoice.muted = muted))}
        onError={handlePlayerError}
        onProviderChange={applyBundledHls}
        onHlsInstance={rememberHlsInstance}
        onHlsManifestLoading={startHlsAtStream}
        onHlsLevelUpdated={setPlaylistEdge}
        logLevel="warn"
        crossOrigin="anonymous"
        poster={started ? undefined : poster}
        title={title}
        load={load}
        preload={preload}
        autoPlay={!preparing && autoPlay && !holdAutoplay}
        keyDisabled={preparing}
        keyTarget="document"
        keyShortcuts={DOCUMENT_KEY_SHORTCUTS}
        loop={hasABLoop || undefined}
        playsInline
        style={{ aspectRatio: 'var(--portrait,16/9)' }}
        className="h-full w-full bg-black"
      >
        <MediaProvider mediaProps={mediaProps}>
          <Poster className="vds-poster" />
          {textTracks.map((track) => (
            <Track
              key={`${track.kind}-${track.language}-${track.src}`}
              src={track.src}
              label={track.label}
              language={track.language}
              kind={track.kind}
              type={track.type || 'vtt'}
              default={track.default}
            />
          ))}
        </MediaProvider>
        {isVRProjectionActive && projectionVideo && projectionScope ? (
          <VRProjectionErrorBoundary onError={handleProjectionError}>
            <Suspense
              fallback={
                <div className="pointer-events-none absolute inset-0 z-[1] bg-black" aria-hidden />
              }
            >
              <VR180ProjectionSurface
                video={projectionVideo}
                scope={projectionScope}
                docked={docked}
                onError={handleProjectionError}
              />
            </Suspense>
          </VRProjectionErrorBoundary>
        ) : null}
        <DefaultVideoLayout
          icons={defaultLayoutIcons}
          thumbnails={seekThumbnails}
          slots={{
            beforePlayButton:
              portrait || compact ? null : (
                <SeekButton
                  seconds={-10}
                  aria-label={t`Back 10 seconds`}
                  title={t`Back 10 seconds`}
                  className="vds-seek-button vds-button min-h-11 min-w-11"
                >
                  <SeekBackward10Icon className="vds-icon" />
                </SeekButton>
              ),
            afterPlayButton:
              portrait || compact ? null : (
                <SeekButton
                  seconds={10}
                  aria-label={t`Forward 10 seconds`}
                  title={t`Forward 10 seconds`}
                  className="vds-seek-button vds-button min-h-11 min-w-11"
                >
                  <SeekForward10Icon className="vds-icon" />
                </SeekButton>
              ),
            ...(compact
              ? {
                  // Keep one menu and the primary transport in both dock layouts.
                  airPlayButton: null,
                  googleCastButton: null,
                  captionButton: null,
                  pipButton: null,
                  fullscreenButton: null,
                  chaptersMenu: null,
                  settingsMenuItemsStart: (
                    <>
                      <MiniPlayerMenuActions />
                      {projectionButton}
                      {versionButton}
                    </>
                  ),
                }
              : {
                  afterFullscreenButton: projectionButton,
                  afterSettingsMenu: versionButton,
                }),
            settingsMenuItemsEnd: (
              <>
                <ABLoopMenu
                  loopStart={abLoopStart}
                  loopEnd={abLoopEnd}
                  onSetLoopStart={handleSetLoopStart}
                  onSetLoopEnd={handleSetLoopEnd}
                  onClearLoop={handleClearLoop}
                  onSaveClip={handleSaveLoop}
                />
                {audioStreams.length > 1 && selectAudioStream ? (
                  <AudioTrackMenu
                    streams={audioStreams}
                    activeIndex={activeAudioStream}
                    onSelect={selectAudioStream}
                  />
                ) : null}
                {playConverted ? (
                  <PlayConvertedMenuItem
                    onPlayConverted={playConverted}
                    colorFix={colorFix}
                    notPlayingWell={offerStalled}
                  />
                ) : null}
                {mediaSession ? (
                  <PlaybackConnection key={mediaSession} session={mediaSession} />
                ) : null}
              </>
            ),
          }}
        />
        {showColorWarning ? <ColorWarningNotice /> : null}
      </MediaPlayer>
      <style>{`
        .vds-menu-items:has(.velvet-audio-track-menu) .vds-audio-track-menu {
          display: none;
        }
        .vr180-projection-active [data-media-provider] video,
        .vr180-projection-active .vds-poster {
          opacity: 0 !important;
        }
        .vr180-flat-left-eye [data-media-provider] {
          overflow: hidden;
        }
        .vr180-flat-left-eye [data-media-provider] video {
          /* Fit both eyes at their natural proportions, then show only the
             first. Its center is a quarter of the way across the frame. */
          position: absolute;
          left: 0;
          top: 0;
          width: 200%;
          max-width: none;
          height: 100%;
          object-fit: cover;
          object-position: 25% center;
        }
      `}</style>
      {projectionError ? (
        <div
          className="pointer-events-none absolute left-1/2 top-3 z-20 -translate-x-1/2 rounded-md border border-white/15 bg-black/80 px-3 py-2 text-center text-xs font-medium text-white"
          role="status"
        >
          {projectionError}
        </div>
      ) : null}
      <div role="status" className="sr-only">
        {switching ? playbackStageLabel(switching) : ''}
      </div>
      {switching ? (
        <div
          aria-hidden="true"
          data-testid="video-switching-status"
          className="pointer-events-none absolute end-4 top-4 z-10 rounded-md bg-noir-950/80 px-3 py-2 text-sm font-medium text-pearl-50"
        >
          {playbackStageLabel(switching)}
        </div>
      ) : null}
      <PlayerLoadingOverlay
        video={projectionVideo}
        source={effectiveSource}
        autoPlay={autoPlay}
        sessionStage={ownsPlan ? canonicalPlayback.stage : null}
        recovering={isRecovering && !showDecodeFailure}
        recoveryFailed={recoveryFailed || showDecodeFailure}
        onRetry={handleStageRetry}
      />
      {isRecovering && !recoveryFailed && !showDecodeFailure ? (
        <div
          data-testid="video-recovery-status"
          aria-hidden="true"
          className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center bg-black/35 px-4 text-center text-sm font-medium text-pearl-50"
        >
          {t`Reconnecting stream…`}
        </div>
      ) : null}
      {showDecodeFailure ? (
        <div
          data-testid="video-decode-failure"
          className="absolute inset-0 z-20 flex items-center justify-center bg-black/80 px-4"
        >
          <LoadErrorState
            title={
              failedFrame && failedFrame.width * failedFrame.height > FOUR_K_FRAME_PIXELS
                ? t`This video is too large for this browser to play.`
                : t`This browser could not decode this video.`
            }
            description={
              canPlayLowerQuality
                ? t`Play it at a lower quality that this browser can decode.`
                : t`Try again, or report the problem.`
            }
            retryLabel={canPlayLowerQuality ? t`Play at lower quality` : t`Retry`}
            onRetry={canPlayLowerQuality ? handlePlayLowerQuality : handleManualRetry}
            secondaryAction={<ReportProblemButton />}
          />
        </div>
      ) : recoveryFailed ? (
        <div className="absolute inset-0 z-20 flex items-center justify-center bg-black/80 px-4">
          {ownsPlan && canonicalPlayback.failure ? (
            // The mini player's own session could not be prepared: say why.
            <LoadErrorState
              title={playbackFailureMessage(canonicalPlayback.failure)}
              description=""
              retryLabel={t`Retry`}
              onRetry={handleManualRetry}
              secondaryAction={<ReportProblemButton />}
            />
          ) : (
            <LoadErrorState
              title={t`Playback interrupted`}
              description={t`The connection dropped while streaming. Try reconnecting the stream.`}
              onRetry={handleManualRetry}
              secondaryAction={<ReportProblemButton />}
            />
          )}
        </div>
      ) : null}
    </div>
  );
};

export default VidstackVideoPlayer;
