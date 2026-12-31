import { isSeekableVodPlan } from '../platform/velvet/playbackSessions';
import { loadHlsLibrary } from './playerChunks';
import { installReadyManifest } from '../platform/velvet/readyManifestLoader';
import React, { useCallback, useRef, useEffect, useState } from 'react';
import {
  useCoreResumeProtection,
  type CoreResumeProtection,
} from '../modules/playback/coreResumeProtection';
import { awaitSetting } from '../modules/playback/askForSetting';
import type Hls from 'hls.js';
import { configService } from '../config/runtime';
import LoadErrorState from './LoadErrorState';
import SceneVersionMenu from './SceneVersionMenu';
import ColorWarningNotice from './ColorWarningNotice';
import type { SceneVersionOption } from './sceneVersionOptions';
import {
  createPlaybackTrustRuntime,
  skipChosenPosition,
  type PlaybackTrustEvent,
} from '../utils/playbackTrust';
import { applyPreferredVideoVolume, savePreferredVideoVolume } from '../utils/videoPreferences';
import { requestImmediatePlayback } from '../utils/immediatePlayback';
import { useTimedActionPlugin } from '../modules/interactive/useTimedActionPlugin';
import TimedActionStopControl from '../modules/interactive/TimedActionStopControl';
import { playbackSessionIdFromSource } from '../modules/playback/playbackLifecycle';
import { playbackStageLabel } from '../modules/playback/loadingStage';
import { useChosenAudioStream } from '../modules/playback/audioStreamChoice';
import { useCanonicalPlaybackSource } from '../hooks/useCanonicalPlaybackSource';
import { useDirectPlayWatchdog } from '../hooks/useDirectPlayWatchdog';
import { useNetworkQuality } from '../hooks/useNetworkQuality';
import { VR_HLS_BUFFER } from '../modules/playback/networkShift';
import { planStreamBitrate } from '../platform/velvet/networkThroughput';
import { playsFullVRFrame } from '../platform/velvet/presentationSpecs';
import type { PlaybackSurfacePreference } from '../platform/velvet/canonicalPlaybackSelection';
import { useClientPolicy } from '../app/context/ClientPolicyProvider';
import { observeFirstFrame, startJourneyIfIdle } from '../platform/performance/journeys';
import { hlsStartPosition } from '../utils/hlsStartPosition';

import { t } from '@lingui/core/macro';

const PLAYBACK_TRUST_OPTIONS = { progressIntervalMs: 15000 };

// Focus targets that take every key: text entry and dialogs.
const TEXT_AND_DIALOGS = ['input', 'textarea', 'select', 'dialog', '[role="dialog"]'].join(', ');
// Other focus targets that handle keys of their own.
const CONTROLS = [
  'button',
  'a[href]',
  '[role="button"]',
  '[role="link"]',
  '[role="menuitem"]',
  '[role="option"]',
  '[role="slider"]',
  '[role="tab"]',
].join(', ');
// Containers whose arrows move within them, and an open popup's trigger.
const ARROW_OWNERS = [
  '[role="listbox"]',
  '[role="menu"]',
  '[role="menubar"]',
  '[role="tablist"]',
  '[role="radiogroup"]',
  '[role="slider"]',
  '[aria-expanded="true"]',
].join(', ');
// Each player's root, so a key is owned by the nearest player around its target.
const PLAYER_ROOT = '.native-video-player';
const ACTIVATION_KEYS = new Set(['Space', 'Enter', 'NumpadEnter']);
const ARROW_KEYS = new Set(['ArrowLeft', 'ArrowRight', 'ArrowUp', 'ArrowDown']);

/**
 * Whether a key press is the player's to handle. The video itself (whose built-in
 * controls live in its shadow DOM) and the page around it are. A text field or dialog keeps
 * every key, and so does a control outside the player. A control inside the player (Stop
 * interactive output, the version menu, Try again) keeps its activation keys (Space, Enter) and
 * the arrows while a menu or list it opened is in use; the other shortcuts (the arrows
 * otherwise, F) still act on the video, so focus left on one of them does not disable them.
 */
const keyIsForPlayer = (
  event: KeyboardEvent,
  video: HTMLVideoElement,
  container: HTMLElement | null
): boolean => {
  const target = event.target;
  if (!(target instanceof Element) || target === video) return true;
  // A key inside another player (one nested in this one) is that player's.
  const owner = target.closest(PLAYER_ROOT);
  if (owner && container && owner !== container) return false;
  if ((target as HTMLElement).isContentEditable || target.closest(TEXT_AND_DIALOGS)) return false;
  const control = target.closest(CONTROLS);
  if (!control) return true;
  if (!container?.contains(control)) return false;
  if (ACTIVATION_KEYS.has(event.code)) return false;
  return !(ARROW_KEYS.has(event.code) && target.closest(ARROW_OWNERS));
};

interface NativeVideoPlayerProps {
  /** The surface the direct-play probe chooses a source for when no rendition is named. */
  playbackPreference?: PlaybackSurfacePreference;
  src: string;
  poster?: string;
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
  /** Reports the resolved playback source, such as a Core playback session URL. */
  onSourceChange?: (source: string) => void;
  autoPlay?: boolean;
  // Resume playback support
  sceneId?: string;
  libraryId?: string;
  /**
   * Leave the viewer's saved position in Velvet Core untouched for this playback,
   * because the page could not read it. Progress is still kept locally.
   */
  keepSavedResume?: boolean;
  /** Handed over with a play that goes on here. */
  coreResumeProtection?: CoreResumeProtection;
  resumeAccountEpoch?: number;
  editionId?: string;
  presentationId?: string;
  renditionId?: string;
  initialPosition?: number;
  duration?: number;
  onProgressUpdate?: (position: number, duration: number) => void;
  onPlaybackStateChange?: (isPlaying: boolean) => void;
  monoEye?: 'left' | 'right';
  monoLayout?: 'sbs' | 'tb';
  // Prebuffering for instant start (use on scene pages)
  prebuffer?: boolean;
  versionOptions?: SceneVersionOption[];
  activeVersionIndex?: number;
  onSelectVersion?: (index: number) => void;
  preload?: 'none' | 'metadata' | 'auto';
  castingAllowed?: boolean;
  interactiveDevicesAllowed?: boolean;
  sessionId?: string;
}

const VIDEO_MIME_TYPE_BY_EXTENSION = {
  mp4: 'video/mp4',
  webm: 'video/webm',
  ogv: 'video/ogg',
  m4v: 'video/mp4',
} as const;

const inferNativeSourceType = (src: string) => {
  if (!src.includes('path=')) {
    return undefined;
  }

  const encodedPath = src.split('path=')[1];
  if (!encodedPath) {
    return undefined;
  }

  const decodedPath = decodeURIComponent(encodedPath.split('&')[0] || '');
  const extension = decodedPath.split('.').pop()?.toLowerCase();

  return extension && extension in VIDEO_MIME_TYPE_BY_EXTENSION
    ? VIDEO_MIME_TYPE_BY_EXTENSION[extension as keyof typeof VIDEO_MIME_TYPE_BY_EXTENSION]
    : undefined;
};

const NativeVideoPlayer: React.FC<NativeVideoPlayerProps> = ({
  src,
  poster,
  textTracks = [],
  className = '',
  onReady,
  onSourceChange,
  autoPlay = false,
  sceneId,
  libraryId,
  keepSavedResume = false,
  coreResumeProtection,
  resumeAccountEpoch,
  editionId,
  presentationId,
  renditionId,
  initialPosition,
  duration,
  onProgressUpdate,
  onPlaybackStateChange,
  monoEye,
  monoLayout = 'sbs',
  prebuffer: _prebuffer = false,
  versionOptions = [],
  activeVersionIndex = 0,
  onSelectVersion,
  preload = 'auto',
  castingAllowed: castingAllowedOverride,
  interactiveDevicesAllowed: interactiveDevicesAllowedOverride,
  sessionId,
  playbackPreference,
}) => {
  void _prebuffer;
  const globalPolicy = useClientPolicy();
  const castingAllowed = castingAllowedOverride ?? globalPolicy.castingAllowed;
  const interactiveDevicesAllowed =
    interactiveDevicesAllowedOverride ?? globalPolicy.interactiveDevicesAllowed;
  const videoRef = useRef<HTMLVideoElement>(null);
  const hlsRef = useRef<Hls | null>(null);
  // The player's own light-DOM controls live in here (see keyIsForPlayer).
  const containerRef = useRef<HTMLDivElement>(null);
  const [videoElement, setVideoElement] = useState<HTMLVideoElement | null>(null);
  const playbackTrustRuntimeRef = useRef(
    createPlaybackTrustRuntime({
      options: PLAYBACK_TRUST_OPTIONS,
      getSaveAllTimestamps: () => configService.getConfigSync().VITE_SAVE_ALL_TIMESTAMPS,
    })
  );
  const hasAppliedVolumePreferenceRef = useRef<boolean>(false);
  const [isRecovering, setIsRecovering] = useState(false);
  const [recoveryFailed, setRecoveryFailed] = useState(false);
  const chosenAudio = useChosenAudioStream(sceneId);
  const canonicalPlayback = useCanonicalPlaybackSource({
    sceneId,
    editionId,
    presentationId,
    renditionId,
    preference: playbackPreference,
    // A transcoded stream starts at the resume position instead of re-encoding from 0.
    startPosition: initialPosition,
    // The audio stream picked in the scene's player.
    audioStreamIndex: chosenAudio,
    consumer: 'vr',
    currentPosition: () => videoRef.current?.currentTime,
  });
  // A step-down's new session is prepared while this stream plays on.
  const { switching } = canonicalPlayback;
  // With no frame signal the watchdog cannot judge a stall: offer the
  // manual "Play converted" (this session only) instead.
  const [unjudged, setUnjudged] = useState(false);
  const markUnjudged = useCallback(() => setUnjudged(true), []);
  useEffect(() => setUnjudged(false), [canonicalPlayback.plan]);
  useDirectPlayWatchdog(videoElement, {
    enabled: Boolean(sceneId) && canonicalPlayback.watchDirectPlay,
    onFailure: canonicalPlayback.reportDirectPlayFailure,
    onNoFrameSignal: markUnjudged,
  });
  const effectiveSource = sceneId ? canonicalPlayback.source : src;
  const isHlsSource = Boolean(effectiveSource?.includes('.m3u8'));
  const immersive = playsFullVRFrame(canonicalPlayback.plan?.presentation);
  useNetworkQuality(videoElement, {
    enabled: Boolean(sceneId) && Boolean(canonicalPlayback.plan),
    immersive,
    converted: canonicalPlayback.plan?.streamPlan?.video?.action === 'transcode',
    canStepUp: canonicalPlayback.canStepUp,
    bitrate: planStreamBitrate(canonicalPlayback.plan),
    hlsBandwidth: isHlsSource ? () => hlsRef.current?.bandwidthEstimate : undefined,
    onDown: (measuredKbps) =>
      canonicalPlayback.shiftNetwork('down', videoRef.current?.currentTime ?? 0, measuredKbps),
    onUp: () => canonicalPlayback.shiftNetwork('up', videoRef.current?.currentTime ?? 0),
  });
  // The movie's authorized length: a session's growing EVENT playlist reports only what has
  // been encoded so far, which must not turn a resume position into a tail position.
  const planDurationMs = canonicalPlayback.plan?.rendition?.durationMs;
  const authorizedDuration =
    duration ?? (planDurationMs && planDurationMs > 0 ? planDurationMs / 1000 : undefined);
  // A session whose GPU stalled mid-stream answers 409 playback_restart_required. The source hook
  // replaces it (once per failed session, within its budget) and the replacement resumes where the
  // viewer was; until it answers, the dead session is not reloaded.
  const sourceFailureRef = useRef<(() => Promise<boolean>) | undefined>(undefined);
  sourceFailureRef.current = sceneId
    ? // 0 before the media is at its place: the session's own start counts.
      () => canonicalPlayback.handleSourceFailure(videoRef.current?.currentTime || undefined)
    : undefined;
  // A replacement or seek session starts where the viewer was.
  const effectiveInitialPosition =
    sceneId && canonicalPlayback.startPosition !== undefined
      ? canonicalPlayback.startPosition
      : initialPosition;
  // While a resume target is pending, the element must not autoplay from 0.
  const holdAutoplay = (effectiveInitialPosition ?? 0) > 0;
  const streamBoundsRef = useRef({ start: 0, loadStart: 0, onBefore: canonicalPlayback.restartAt });
  const streamStart = sceneId ? (canonicalPlayback.streamStart ?? 0) : 0;
  const vod = sceneId && canonicalPlayback.plan && isSeekableVodPlan(canonicalPlayback.plan);
  const loadStart = hlsStartPosition(
    streamStart,
    vod ? effectiveInitialPosition : undefined,
    authorizedDuration
  );
  streamBoundsRef.current = {
    start: streamStart,
    loadStart,
    onBefore: canonicalPlayback.restartAt,
  };
  const handleProviderFailure = useCallback(() => {
    const failure = sourceFailureRef.current;
    if (!failure) {
      setRecoveryFailed(true);
      return;
    }
    setRecoveryFailed(false);
    setIsRecovering(true);
    void failure()
      .catch(() => false)
      .then((replacing) => {
        if (!replacing) {
          setIsRecovering(false);
          setRecoveryFailed(true);
        }
      });
  }, []);
  const sourceType = effectiveSource ? inferNativeSourceType(effectiveSource) : undefined;
  const libraryIdRef = useRef<string | undefined>(libraryId);
  libraryIdRef.current = libraryId;
  const keepSavedResumeRef = useRef(keepSavedResume);
  const resumeAccountEpochRef = useRef(resumeAccountEpoch);
  keepSavedResumeRef.current = keepSavedResume;
  const playMark = useCoreResumeProtection(
    sceneId,
    libraryId,
    resumeAccountEpoch,
    coreResumeProtection
  )?.privacyMark;
  useEffect(() => (sceneId ? awaitSetting(() => undefined) : undefined), [sceneId]);
  const privacyMarkRef = useRef(playMark);
  privacyMarkRef.current = playMark;
  const interactive = useTimedActionPlugin(
    videoElement,
    effectiveSource || '',
    interactiveDevicesAllowed,
    sceneId
  );
  useEffect(() => {
    onSourceChange?.(effectiveSource || '');
  }, [effectiveSource, onSourceChange]);

  useEffect(() => {
    const video = videoRef.current;
    if (!video || !effectiveSource || !isHlsSource) return;
    if (video.canPlayType('application/vnd.apple.mpegurl')) {
      video.src = effectiveSource;
      return () => {
        video.removeAttribute('src');
        video.load();
      };
    }
    // hls.js is only needed where the browser cannot play HLS natively, so it is
    // fetched on demand instead of shipping with every page that can show a player.
    let cancelled = false;
    let hls: Hls | undefined;
    loadHlsLibrary()
      .then(({ default: HlsPlayer }) => {
        if (cancelled) return;
        if (!HlsPlayer.isSupported()) {
          setRecoveryFailed(true);
          return;
        }
        // Start at the stream start: an offset session lists gap segments before it.
        hls = new HlsPlayer({
          enableWorker: true,
          startPosition: streamBoundsRef.current.loadStart,
          ...(immersive ? VR_HLS_BUFFER : {}),
        });
        installReadyManifest(hls.config);
        // hls.js gives up on a 409 at once and never sets video.error (Quest Browser), so a
        // fatal network error asks whether the session must be replaced.
        hls.on(HlsPlayer.Events.ERROR, (_event, data) => {
          if (data.fatal && data.type === HlsPlayer.ErrorTypes.NETWORK_ERROR)
            handleProviderFailure();
        });
        hls.loadSource(effectiveSource);
        hls.attachMedia(video);
        hlsRef.current = hls;
      })
      .catch(() => {
        if (!cancelled) setRecoveryFailed(true);
      });
    return () => {
      cancelled = true;
      hlsRef.current = null;
      hls?.destroy();
      video.removeAttribute('src');
      video.load();
    };
  }, [effectiveSource, handleProviderFailure, immersive, isHlsSource]);

  useEffect(() => {
    if (canonicalPlayback.failed) setRecoveryFailed(true);
  }, [canonicalPlayback.failed]);

  // play_first_frame: a play request before any frame is decoded is the intent; the first
  // loadeddata/playing on this element is the result.
  useEffect(() => {
    const video = videoRef.current;
    if (!video) return;
    let stopObserving: (() => void) | undefined;
    const handlePlayIntent = () => {
      if (video.readyState >= 2) return;
      startJourneyIfIdle('play_first_frame');
      stopObserving?.();
      stopObserving = observeFirstFrame(video);
    };
    video.addEventListener('play', handlePlayIntent);
    return () => {
      video.removeEventListener('play', handlePlayIntent);
      stopObserving?.();
    };
  }, [effectiveSource]);

  useEffect(() => {
    hasAppliedVolumePreferenceRef.current = false;
  }, [effectiveSource]);

  useEffect(() => {
    const videoElement = videoRef.current;
    if (!videoElement) return;
    const playbackTrustRuntime = playbackTrustRuntimeRef.current;

    const dispatchPlaybackTrust = (event: PlaybackTrustEvent) => {
      playbackTrustRuntime.dispatch(event, {
        sceneId,
        libraryId: libraryIdRef.current,
        keepSavedResume: keepSavedResumeRef.current,
        resumeAccountEpoch: resumeAccountEpochRef.current,
        privacyMark: privacyMarkRef.current,
        duration: 'duration' in event ? event.duration : undefined,
        lengthUnknown: !(authorizedDuration! > 0),
        getCurrentTime: () => videoElement.currentTime,
        setCurrentTime: (time) => {
          videoElement.currentTime = time;
        },
        onProgressUpdate,
        sessionId: sessionId || playbackSessionIdFromSource(effectiveSource || ''),
        playbackRate: videoElement.playbackRate,
        reason: event.type,
      });
    };

    const handleLoadedMetadata = () => {
      applyPreferredVideoVolume(videoElement);
      hasAppliedVolumePreferenceRef.current = true;
      onReady?.(videoElement);
    };

    // What is saved must be the movie's length, not that of a stream which is still being encoded: a
    // few seconds would then count as a large part of it.
    const movieDuration = () =>
      authorizedDuration! > 0 ? authorizedDuration! : videoElement.duration;

    // Start progress tracking when video plays
    const handlePlay = () => {
      dispatchPlaybackTrust({
        type: 'play',
        time: videoElement.currentTime,
        duration: movieDuration(),
        source: 'native',
      });

      onPlaybackStateChange?.(true);
    };

    // Stop progress tracking when video pauses
    const handlePause = () => {
      onPlaybackStateChange?.(false);
      dispatchPlaybackTrust({
        type: 'pause',
        time: videoElement.currentTime,
        duration: movieDuration(),
        source: 'native',
      });
    };

    // Report progress when video ends
    const handleEnded = () => {
      onPlaybackStateChange?.(false);
      dispatchPlaybackTrust({
        type: 'ended',
        time: movieDuration(),
        duration: movieDuration(),
        source: 'native',
      });
    };

    const handleVolumeChange = () => {
      if (!hasAppliedVolumePreferenceRef.current) return;

      savePreferredVideoVolume(videoElement.volume);
    };

    const handleSeekingOutsideStream = () => {
      const { start, onBefore } = streamBoundsRef.current;
      const target = videoElement.currentTime;
      // A transcoded stream that starts later has only gap segments before its start.
      if (start > 0 && target < start - 0.25) onBefore(target);
    };

    const handleSeeked = () => {
      dispatchPlaybackTrust({
        type: 'seek',
        time: videoElement.currentTime,
        duration: movieDuration(),
        source: 'native',
      });
    };

    const handleRateChange = () => {
      dispatchPlaybackTrust({
        type: 'ratechange',
        time: videoElement.currentTime,
        duration: movieDuration(),
        source: 'native',
      });
    };

    const handleKeyDown = (e: KeyboardEvent) => {
      if (!videoElement) return;
      // A page that owns the keys while it shows this player (the VR page) handles them first and
      // marks them; one press is one action.
      if (e.defaultPrevented) return;

      if (!keyIsForPlayer(e, videoElement, containerRef.current)) return;
      if (e.ctrlKey || e.metaKey || e.altKey) return;

      // Speed keys go by character, so they follow the keyboard layout.
      if (e.key === '>' || e.key === '<') {
        e.preventDefault();
        const step = e.key === '>' ? 0.25 : -0.25;
        videoElement.playbackRate = Math.min(2, Math.max(0.25, videoElement.playbackRate + step));
        return;
      }
      switch (e.code) {
        case 'KeyM':
          e.preventDefault();
          videoElement.muted = !videoElement.muted;
          break;
        case 'KeyK':
        case 'Space':
          e.preventDefault();
          if (videoElement.paused) {
            videoElement.play();
          } else {
            videoElement.pause();
          }
          break;
        case 'KeyF':
          e.preventDefault();
          if (document.fullscreenElement) {
            document.exitFullscreen();
          } else {
            videoElement.requestFullscreen();
          }
          break;
        // Skips are chosen positions, so a deferred resume point does not undo them.
        case 'KeyJ':
        case 'ArrowLeft':
          e.preventDefault();
          skipChosenPosition(videoElement, -10);
          break;
        case 'KeyL':
        case 'ArrowRight':
          e.preventDefault();
          skipChosenPosition(videoElement, 10);
          break;
      }
    };

    const detachMedia = playbackTrustRuntime.attachMedia(videoElement, {
      source: effectiveSource || '',
      initialPosition: effectiveInitialPosition,
      streamStart,
      autoPlay,
      duration: authorizedDuration,
      requestPlay: () => requestImmediatePlayback(videoElement),
      reload: () => videoElement.load(),
      onReady: handleLoadedMetadata,
      interceptError: sourceFailureRef.current
        ? () => sourceFailureRef.current?.() ?? Promise.resolve(false)
        : undefined,
      onRecoveryChange: (status) => {
        setIsRecovering(status === 'recovering');
        setRecoveryFailed(status === 'failed');
      },
    });

    videoElement.addEventListener('volumechange', handleVolumeChange);
    videoElement.addEventListener('play', handlePlay);
    videoElement.addEventListener('pause', handlePause);
    videoElement.addEventListener('ended', handleEnded);
    videoElement.addEventListener('seeked', handleSeeked);
    videoElement.addEventListener('seeking', handleSeekingOutsideStream);
    videoElement.addEventListener('ratechange', handleRateChange);
    document.addEventListener('keydown', handleKeyDown);

    return () => {
      detachMedia();
      videoElement.removeEventListener('volumechange', handleVolumeChange);
      videoElement.removeEventListener('play', handlePlay);
      videoElement.removeEventListener('pause', handlePause);
      videoElement.removeEventListener('ended', handleEnded);
      videoElement.removeEventListener('seeked', handleSeeked);
      videoElement.removeEventListener('seeking', handleSeekingOutsideStream);
      videoElement.removeEventListener('ratechange', handleRateChange);
      document.removeEventListener('keydown', handleKeyDown);
      playbackTrustRuntime.stopProgressTicker();
    };
  }, [
    autoPlay,
    authorizedDuration,
    initialPosition,
    effectiveInitialPosition,
    streamStart,
    onPlaybackStateChange,
    onProgressUpdate,
    onReady,
    sceneId,
    libraryId,
    effectiveSource,
    sessionId,
  ]);

  const handleManualRetry = () => {
    if (sceneId) {
      setRecoveryFailed(false);
      setIsRecovering(true);
      canonicalPlayback.retry();
      return;
    }
    playbackTrustRuntimeRef.current.retryMedia();
  };

  const monoCropStyles = monoEye
    ? monoLayout === 'tb'
      ? {
          width: '100%',
          height: '200%',
          maxWidth: undefined,
          maxHeight: 'none',
          objectFit: 'cover' as const,
          objectPosition: monoEye === 'right' ? 'center 100%' : 'center 0%',
        }
      : {
          width: '200%',
          height: '100%',
          maxWidth: 'none',
          maxHeight: undefined,
          objectFit: 'cover' as const,
          objectPosition: monoEye === 'right' ? '100% center' : '0% center',
        }
    : {
        width: '100%',
        height: '100%',
        maxWidth: undefined,
        maxHeight: undefined,
        objectFit: undefined,
        objectPosition: undefined,
      };

  return (
    <div
      ref={containerRef}
      className={`native-video-player ${className}`}
      style={{ width: '100%', height: '100%' }}
    >
      <video
        ref={(element) => {
          videoRef.current = element;
          setVideoElement(element);
        }}
        poster={poster}
        controls
        dir="ltr"
        autoPlay={autoPlay && !holdAutoplay}
        style={{
          width: monoCropStyles.width,
          height: monoCropStyles.height,
          backgroundColor: '#000',
          maxWidth: monoCropStyles.maxWidth,
          maxHeight: monoCropStyles.maxHeight,
          objectFit: monoCropStyles.objectFit,
          objectPosition: monoCropStyles.objectPosition,
        }}
        preload={preload}
        playsInline
        x-webkit-airplay={castingAllowed ? 'allow' : 'deny'}
        disableRemotePlayback={!castingAllowed}
      >
        {effectiveSource &&
        (!isHlsSource || videoRef.current?.canPlayType('application/vnd.apple.mpegurl')) ? (
          <source
            src={effectiveSource}
            type={isHlsSource ? 'application/vnd.apple.mpegurl' : sourceType}
          />
        ) : null}
        {textTracks.map((track) => (
          <track
            key={`${track.kind}-${track.language}-${track.src}`}
            src={track.src}
            label={track.label}
            srcLang={track.language}
            kind={track.kind}
            default={track.default}
          />
        ))}
      </video>
      <div role="status" className="sr-only">
        {switching ? playbackStageLabel(switching) : ''}
      </div>
      {switching && (
        <div className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center px-4 text-center text-sm text-pearl-50">
          <p aria-hidden="true" className="rounded-md bg-noir-950/80 px-3 py-2">
            {playbackStageLabel(switching)}
          </p>
        </div>
      )}
      <TimedActionStopControl interactive={interactive} />
      {sceneId &&
      (canonicalPlayback.offerColorFix || (unjudged && canonicalPlayback.watchDirectPlay)) ? (
        <div className="absolute bottom-16 start-4 z-20 flex flex-col items-start gap-2">
          {unjudged && canonicalPlayback.watchDirectPlay ? (
            <button
              type="button"
              onClick={() => canonicalPlayback.reportDirectPlayFailure('stalled_unverified')}
              className="min-h-[44px] rounded-md bg-noir-900/80 px-3 text-sm text-pearl-100 hover:bg-noir-800"
            >
              {t`Not playing well? Play converted`}
            </button>
          ) : null}
          {canonicalPlayback.offerColorFix ? (
            <button
              type="button"
              onClick={() => canonicalPlayback.reportDirectPlayFailure('hdr_display')}
              className="min-h-[44px] rounded-md bg-noir-900/80 px-3 text-sm text-pearl-100 hover:bg-noir-800"
            >
              {t`Colors look wrong? Play converted`}
            </button>
          ) : null}
        </div>
      ) : null}
      {isRecovering && !recoveryFailed ? (
        <div
          data-testid="video-recovery-status"
          className="pointer-events-none absolute inset-0 z-10 flex items-center justify-center bg-black/35 px-4 text-center text-sm font-medium text-pearl-50"
        >
          {t`Reconnecting stream…`}
        </div>
      ) : null}
      {canonicalPlayback.colorWarning ? <ColorWarningNotice /> : null}
      {recoveryFailed ? (
        <div className="absolute inset-0 z-20 flex items-center justify-center bg-black/80 px-4">
          <LoadErrorState
            title={t`Playback interrupted`}
            description="The connection dropped while streaming. Try reconnecting the stream."
            onRetry={handleManualRetry}
          />
        </div>
      ) : null}
      {versionOptions.length > 1 && onSelectVersion ? (
        <SceneVersionMenu
          files={versionOptions}
          activeFileIndex={activeVersionIndex}
          onSelectVersion={onSelectVersion}
          className="absolute bottom-16 end-4 z-20"
        />
      ) : null}
      <style>{`
        .native-video-player {
          position: relative;
          background: #000;
        }

         .native-video-player {
           overflow: hidden;
         }

         .native-video-player video {
           object-fit: contain;
         }

        .native-video-player video:focus:not(:focus-visible) {
          outline: none;
        }

        .native-video-player video:focus-visible {
          outline: 2px solid var(--crimson-500);
          outline-offset: 2px;
        }
      `}</style>
    </div>
  );
};

export default NativeVideoPlayer;
