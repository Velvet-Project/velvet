import { handoffPositions } from './playbackHandoff';
import { randomUUID } from './randomUUID';
export { playbackHandoffPosition } from './playbackHandoff';
import type { CoreResumeProtection } from '../modules/playback/coreResumeProtection';

export type PlaybackTrustSource = 'vidstack' | 'native' | 'xr';

export interface PlaybackTrustOptions {
  progressIntervalMs: number;
  progressDeltaSeconds: number;
  startedThresholdSeconds: number;
  tailPositionRatio: number;
}

export interface PlaybackTrustState {
  options: PlaybackTrustOptions;
  hasReportedStart: boolean;
  isPlaying: boolean;
  lastProgressReportTime: number | null;
  lastReportedPosition: number;
}

export type PlaybackTrustEvent =
  | {
      type:
        | 'play'
        | 'timeupdate'
        | 'progress-tick'
        | 'seek'
        | 'ratechange'
        | 'pause'
        | 'stop'
        | 'ended'
        | 'error';
      time: number;
      duration?: number;
      nowMs?: number;
      source?: PlaybackTrustSource;
      preservePosition?: boolean;
    }
  | { type: 'reset' };

export type PlaybackTrustEffect =
  | { type: 'report-started'; time: number }
  | { type: 'report-progress'; time: number }
  | { type: 'report-stopped'; time: number }
  | { type: 'reset-tail-position'; time: 0 }
  | { type: 'recover-stream' };

export interface PlaybackTrustResult {
  state: PlaybackTrustState;
  effects: PlaybackTrustEffect[];
}

export type PlaybackResumeSource = 'restore' | 'override' | 'progress';

export interface PlaybackTrustReporters {
  saveProgress: (
    sceneId: string,
    position: number,
    duration: number,
    context?: PlaybackTrustRuntimeContext
  ) => void | Promise<void>;
  reportStarted: (
    sceneId: string,
    position: number,
    duration?: number,
    context?: PlaybackTrustRuntimeContext
  ) => void | Promise<void>;
  reportStopped: (
    sceneId: string,
    position: number,
    duration: number,
    context?: PlaybackTrustRuntimeContext
  ) => void | Promise<void>;
}

export interface PlaybackTrustRuntimeContext {
  activeWatchSeconds?: number;
  watchSessionId?: string;
  sceneId?: string;
  libraryId?: string;
  /**
   * The scene page could not read the viewer's saved position from Velvet Core
   * (it failed, or the session started from this browser's copy). Keep it until
   * Core answers or the viewer chooses a position.
   */
  keepSavedResume?: boolean;
  coreResumeProtection?: CoreResumeProtection;
  /** The account epoch of the player that supplied this playback position. */
  resumeAccountEpoch?: number;
  /** Tells whether the play was private at any moment (sessionMode.ts). */
  privacyMark?: number;
  duration?: number;
  /** The length of the scene is not known: duration is the stream's, which grows while it is converted. */
  lengthUnknown?: boolean;
  getCurrentTime?: () => number;
  setCurrentTime?: (time: number) => void;
  onProgressUpdate?: (position: number, duration: number) => void;
  recoverStream?: () => void;
  sessionId?: string;
  playbackRate?: number;
  loopStartSeconds?: number | null;
  loopEndSeconds?: number | null;
  reason?: string;
}

export interface PlaybackTrustRuntimeOptions {
  options?: Partial<PlaybackTrustOptions>;
  reporters?: PlaybackTrustReporters;
  getSaveAllTimestamps?: () => boolean;
  saveAllTimestampStartSeconds?: number;
}

type PlaybackRecoveryStatus = 'idle' | 'recovering' | 'failed';

export interface PlaybackTrustMediaOptions {
  source: string;
  initialPosition?: number;
  /** An explicit seek or replacement target can be near the end of the movie. */
  preserveInitialPosition?: boolean;
  /**
   * Where the stream starts in scene time (seconds): a transcode started at a resume or restart
   * position has nothing before it. 0 or absent for a stream from the beginning.
   */
  streamStart?: number;
  autoPlay: boolean;
  duration?: number;
  requestPlay: () => void | Promise<unknown>;
  reload: () => void;
  onReady?: () => void;
  /** Where the viewer is while the media loads again and its own position says nothing. */
  heldPosition?: () => number | undefined;
  /** Handle a viewer's chosen seek before it reaches the media element. */
  interceptSeek?: (position: number) => boolean;
  onChosenPosition?: (position: number) => void;
  onRecoveryChange: (status: PlaybackRecoveryStatus) => void;
  /**
   * Asked before a media error is recovered by reloading. Resolves true when the player is
   * replacing the session instead (it ended with `playback_restart_required`), so the dead
   * session is not reloaded; false to recover as usual.
   */
  interceptError?: () => Promise<boolean>;
}

export interface PlaybackTrustRuntime {
  /** Reattachment preserves intent and positioning for the same source and target. */
  attachMedia: (media: HTMLMediaElement, options: PlaybackTrustMediaOptions) => () => void;
  retryMedia: () => void;
  getTrustedPosition: () => number | undefined;
  flushProgressOnHide: (
    position: number,
    duration: number | undefined,
    context: PlaybackTrustRuntimeContext
  ) => Promise<boolean>;
  dispatch: (
    event: PlaybackTrustEvent,
    context?: PlaybackTrustRuntimeContext
  ) => PlaybackTrustEffect[];
  getState: () => PlaybackTrustState;
  reportProgress: (
    position: number,
    duration: number | undefined,
    context?: PlaybackTrustRuntimeContext
  ) => void;
  startProgressTicker: (context?: PlaybackTrustRuntimeContext) => void;
  stopProgressTicker: () => void;
  reset: () => void;
}

// The length of a transcoded HLS segment: a stream started at a target serves it in its first one.
const STREAM_SEGMENT_SECONDS = 2;

const DEFAULT_OPTIONS: PlaybackTrustOptions = {
  progressIntervalMs: 15000,
  progressDeltaSeconds: 1,
  startedThresholdSeconds: 2,
  tailPositionRatio: 0.95,
};

function isPositiveFinite(value: unknown): value is number {
  return typeof value === 'number' && Number.isFinite(value) && value > 0;
}

function sanitizeTime(time: number): number {
  return Number.isFinite(time) && time > 0 ? time : 0;
}

function shouldReportProgress(
  state: PlaybackTrustState,
  time: number,
  duration: number | undefined,
  nowMs: number
): boolean {
  if (!state.isPlaying || !isPositiveFinite(duration)) return false;

  if (
    state.lastProgressReportTime !== null &&
    nowMs - state.lastProgressReportTime < state.options.progressIntervalMs
  ) {
    return false;
  }

  return Math.abs(time - state.lastReportedPosition) >= state.options.progressDeltaSeconds;
}

function withProgressReported(state: PlaybackTrustState, time: number, nowMs: number) {
  return {
    ...state,
    lastProgressReportTime: nowMs,
    lastReportedPosition: time,
  };
}

export function createPlaybackTrustState(
  options: Partial<PlaybackTrustOptions> = {}
): PlaybackTrustState {
  return {
    options: { ...DEFAULT_OPTIONS, ...options },
    hasReportedStart: false,
    isPlaying: false,
    lastProgressReportTime: null,
    lastReportedPosition: 0,
  };
}

export function normalizeResumeTime(
  time: number | undefined,
  duration: number | undefined,
  options: Partial<PlaybackTrustOptions> = {}
): number {
  if (!isPositiveFinite(time) || !isPositiveFinite(duration)) return 0;

  const tailPositionRatio = options.tailPositionRatio ?? DEFAULT_OPTIONS.tailPositionRatio;
  return time >= duration * tailPositionRatio ? 0 : time;
}

export function isValidResumePosition(
  time: number | undefined,
  duration: number | undefined,
  options: Partial<PlaybackTrustOptions> = {}
): time is number {
  return normalizeResumeTime(time, duration, options) > 0;
}

export function reducePlaybackTrust(
  state: PlaybackTrustState,
  event: PlaybackTrustEvent
): PlaybackTrustResult {
  if (event.type === 'reset') {
    return { state: createPlaybackTrustState(state.options), effects: [] };
  }

  let time = sanitizeTime(event.time);
  const nowMs = event.nowMs ?? Date.now();
  const effects: PlaybackTrustEffect[] = [];
  let nextState = state;

  if (event.type === 'play' && !event.preservePosition && isPositiveFinite(event.duration)) {
    const shouldResetTail = time >= event.duration * nextState.options.tailPositionRatio;
    if (shouldResetTail) {
      time = 0;
      effects.push({ type: 'reset-tail-position', time: 0 });
    }
  }

  if (event.type === 'play') {
    nextState = {
      ...nextState,
      isPlaying: true,
      lastProgressReportTime: nextState.lastProgressReportTime ?? nowMs,
      lastReportedPosition: nextState.lastReportedPosition || time,
    };
  }

  if (
    (event.type === 'play' || event.type === 'timeupdate' || event.type === 'progress-tick') &&
    !nextState.hasReportedStart &&
    time >= nextState.options.startedThresholdSeconds
  ) {
    effects.push({ type: 'report-started', time });
    nextState = { ...nextState, hasReportedStart: true };
  }

  if (
    (event.type === 'timeupdate' || event.type === 'progress-tick') &&
    shouldReportProgress(nextState, time, event.duration, nowMs)
  ) {
    effects.push({ type: 'report-progress', time });
    nextState = withProgressReported(nextState, time, nowMs);
  }

  if ((event.type === 'seek' || event.type === 'ratechange') && isPositiveFinite(event.duration)) {
    effects.push({ type: 'report-progress', time });
    nextState = withProgressReported(nextState, time, nowMs);
  }

  if (event.type === 'pause') {
    nextState = { ...nextState, isPlaying: false };
    if (isPositiveFinite(event.duration)) {
      effects.push({ type: 'report-progress', time });
      effects.push({ type: 'report-stopped', time });
      nextState = withProgressReported(nextState, time, nowMs);
    }
  }

  if (event.type === 'stop' && nextState.isPlaying) {
    nextState = { ...nextState, isPlaying: false };
    if (isPositiveFinite(event.duration)) effects.push({ type: 'report-stopped', time });
  }

  if (event.type === 'ended') {
    nextState = { ...nextState, isPlaying: false };
    if (isPositiveFinite(event.duration)) {
      effects.push({ type: 'report-progress', time: event.duration });
      effects.push({ type: 'report-stopped', time: event.duration });
      nextState = withProgressReported(nextState, event.duration, nowMs);
    }
  }

  if (event.type === 'error') {
    effects.push({ type: 'recover-stream' });
  }

  return { state: nextState, effects };
}

// How a session's start position is settled: by a viewer's choice, or by another session taking
// over the media.
type PositionSettlement = 'chosen' | 'superseded';
// The playback trust session attached to each media element. Calling its entry settles that
// session's start position: a deferred resume point is no longer applied.
const chosenPositionHandlers = new WeakMap<
  HTMLMediaElement,
  (how: PositionSettlement, position?: number) => void
>();

/**
 * Seeks to a position the viewer chose and tells the playback trust session attached to the
 * media. Its deferred resume point (waiting for a duration) is then not applied over
 * the choice. Every seek the app makes on the viewer's behalf goes through here: the scene page's
 * section jumps, the VR page's chapters and skips, and the native player's keyboard skips.
 *
 * Automatic seeks stay plain currentTime assignments and never cancel the resume: the engine's
 * or the browser's own, loop enforcement, resets and restored positions.
 *
 * Vidstack's own controls issue a seek request that the player can intercept separately.
 */
export function seekToChosenPosition(media: HTMLMediaElement, seconds: number): void {
  const choose = chosenPositionHandlers.get(media);
  if (choose) choose('chosen', seconds);
  else media.currentTime = seconds;
}

/**
 * Skips by a step the viewer chose (keyboard ±10 s) as a chosen position. It never goes below 0,
 * and is clamped to the duration only once that is a positive finite number: while it is
 * unknown, a forward skip goes from where playback is, never to 0.
 */
export function skipChosenPosition(media: HTMLMediaElement, deltaSeconds: number): void {
  const target = Math.max(0, media.currentTime + deltaSeconds);
  const duration = media.duration;
  const known = Number.isFinite(duration) && duration > 0;
  seekToChosenPosition(media, known ? Math.min(duration, target) : target);
}

export function createPlaybackTrustRuntime({
  options = {},
  reporters = createPlaybackTrustReporters(),
  getSaveAllTimestamps = () => false,
  saveAllTimestampStartSeconds = 10,
}: PlaybackTrustRuntimeOptions): PlaybackTrustRuntime {
  let state = createPlaybackTrustState(options);
  let lastSavedPosition = 0;
  let activeWatchSeconds = 0;
  let watchSessionId = randomUUID();
  let watchMedia: HTMLMediaElement | null = null;
  let lastWatchAt = Date.now();
  let lastWatchPosition = 0;
  let lastWatchEligible = false;
  const sampleWatch = (reset = false) => {
    const media = watchMedia;
    const now = Date.now();
    if (!media) return;
    const elapsed = (now - lastWatchAt) / 1000;
    const advance = media.currentTime - lastWatchPosition;
    const rate = Math.max(0.25, media.playbackRate || 1);
    if (
      !reset &&
      lastWatchEligible &&
      !media.seeking &&
      media.readyState >= 2 &&
      elapsed > 0 &&
      elapsed <= 5 &&
      advance > 0 &&
      advance <= elapsed * rate + 0.25
    ) {
      activeWatchSeconds += Math.min(elapsed, advance / rate);
    }
    lastWatchAt = now;
    lastWatchPosition = media.currentTime;
    lastWatchEligible = !reset && !media.paused && !media.seeking && media.readyState >= 2;
  };
  const watchContext = (context: PlaybackTrustRuntimeContext): PlaybackTrustRuntimeContext =>
    watchMedia ? { ...context, activeWatchSeconds, watchSessionId } : context;
  let tickerContext: PlaybackTrustRuntimeContext = {};
  let progressTicker: ReturnType<typeof setInterval> | null = null;

  let playback:
    | {
        source: string;
        media: HTMLMediaElement;
        initialPosition?: number;
        autoPlay: boolean;
        wantsPlay: boolean;
        positioned: boolean;
        /** The source has played here: a reload of it keeps its place. */
        played: boolean;
        /** wantsPlay is the viewer's (a play or pause here, or carried from the last source). */
        intended: boolean;
        recoveryAttempts: number;
        recoveryStatus: PlaybackRecoveryStatus;
        awaitingTarget: boolean;
        intercepting: boolean;
        errorsWhileIntercepting: number;
      }
    | undefined;
  let detachMedia: (() => void) | undefined;
  let retryMedia = () => {};
  let getTrustedPosition: PlaybackTrustRuntime['getTrustedPosition'] = () => undefined;

  const attachMedia = (media: HTMLMediaElement, config: PlaybackTrustMediaOptions) => {
    detachMedia?.();
    // A new source on the same element that already played (a replacement session) plays on or
    // stays paused as the viewer left it.
    const carriedPlay =
      playback && playback.media === media && playback.played ? playback.wantsPlay : undefined;
    if (!playback || playback.source !== config.source) {
      stopProgressTicker();
      state = createPlaybackTrustState(options);
      lastSavedPosition = 0;
      activeWatchSeconds = 0;
      watchSessionId = randomUUID();
      tickerContext = {};
      playback = {
        source: config.source,
        media,
        initialPosition: config.initialPosition,
        autoPlay: config.autoPlay,
        wantsPlay: carriedPlay ?? config.autoPlay,
        positioned: false,
        played: false,
        intended: carriedPlay !== undefined,
        recoveryAttempts: 0,
        recoveryStatus: 'idle',
        awaitingTarget: false,
        intercepting: false,
        errorsWhileIntercepting: 0,
      };
    } else {
      if (playback.media !== media || playback.initialPosition !== config.initialPosition) {
        playback.media = media;
        playback.initialPosition = config.initialPosition;
        playback.positioned = false;
      }
      // Until the viewer's own play or pause, a changed autoplay choice is the intent.
      if (playback.autoPlay !== config.autoPlay) {
        playback.autoPlay = config.autoPlay;
        if (!playback.intended) playback.wantsPlay = config.autoPlay;
      }
    }
    watchMedia = media;
    lastWatchAt = Date.now();
    lastWatchPosition = media.currentTime;
    lastWatchEligible = false;
    const watchTick = setInterval(() => sampleWatch(), 1000);
    const resetWatch = () => sampleWatch(true);
    media.addEventListener('seeking', resetWatch);
    media.addEventListener('seeked', resetWatch);
    media.addEventListener('ratechange', resetWatch);
    const session = playback;
    let lastTrustedPosition: number | undefined;
    const readTrustedPosition = () => {
      if (
        session.positioned &&
        media.readyState >= HTMLMediaElement.HAVE_METADATA &&
        !media.seeking &&
        Number.isFinite(media.currentTime) &&
        media.currentTime >= Math.max(0, (config.streamStart ?? 0) - 0.25)
      ) {
        lastTrustedPosition = media.currentTime;
      }
      return lastTrustedPosition;
    };
    getTrustedPosition = readTrustedPosition;
    const readHandoffPosition = () =>
      config.heldPosition?.() ??
      readTrustedPosition() ??
      session.initialPosition ??
      config.streamStart;
    handoffPositions.set(media, readHandoffPosition);
    let attached = true;
    // Set when another runtime's session takes over this media: this one no longer
    // asks it to play.
    let superseded = false;
    let frame: number | null = null;
    let timer: ReturnType<typeof setTimeout> | null = null;
    let playAttempts = 0;

    const cancelPlayback = () => {
      if (frame !== null) window.cancelAnimationFrame(frame);
      if (timer !== null) clearTimeout(timer);
      frame = null;
      timer = null;
      playAttempts = 0;
    };
    const requestPlayback = () => {
      if (!attached || superseded || !session.wantsPlay) return;
      playAttempts += 1;
      // The adapter may synchronously deliver pause/play while handling this command.
      void Promise.resolve(config.requestPlay()).catch(() => undefined);
      if (attached && session.wantsPlay && media.paused && playAttempts < 4) {
        timer = setTimeout(() => {
          timer = null;
          schedulePlayback();
        }, 250);
      }
    };
    const schedulePlayback = () => {
      if (!attached || superseded || !session.wantsPlay || frame !== null || timer !== null) return;
      frame = window.requestAnimationFrame(() => {
        frame = null;
        requestPlayback();
      });
    };
    // Positions the media once. Returns false while it waits for a growing playlist to reach the
    // resume target, during which playback must not start from the beginning.
    const positionMedia = (): boolean => {
      if (session.positioned) return true;
      const streamStart = isPositiveFinite(config.streamStart) ? config.streamStart : 0;
      if (streamStart > 0) {
        // A stream that starts later serves its first segment at once: a target there is
        // placed now, never held for a duration or reset as a tail position, and nothing before
        // the start is ever a position.
        const target = isPositiveFinite(session.initialPosition)
          ? Math.max(session.initialPosition, streamStart)
          : streamStart;
        if (target < streamStart + STREAM_SEGMENT_SECONDS) {
          if (media.currentTime !== target) media.currentTime = target;
          session.positioned = true;
          return true;
        }
      }
      // The authorized duration is the whole movie; a growing EVENT playlist (a new session, or
      // one that replaced a stalled one) reports only what has been encoded so far.
      const duration = isPositiveFinite(config.duration) ? config.duration : media.duration;
      if (!isPositiveFinite(duration)) {
        // Without a duration a resume target cannot be placed yet: hold playback until one.
        if (!isPositiveFinite(session.initialPosition)) return true;
        session.awaitingTarget = true;
        return false;
      }
      const resumeTime =
        (config.preserveInitialPosition || streamStart > 0) &&
        isPositiveFinite(session.initialPosition)
          ? Math.min(session.initialPosition, duration)
          : normalizeResumeTime(session.initialPosition, duration, options);
      if (resumeTime > 0) {
        if (isPositiveFinite(media.duration) && media.duration < resumeTime) {
          session.awaitingTarget = true;
          return false;
        }
        media.currentTime = resumeTime;
      } else if (media.ended || normalizeResumeTime(media.currentTime, duration, options) === 0) {
        media.currentTime = streamStart;
      }
      session.positioned = true;
      return true;
    };
    // A position chosen through seekToChosenPosition (a section jump) stands: a
    // deferred resume point is not applied over it when the duration arrives. Other seeks,
    // including the engine's or the browser's own, leave the deferred resume in place.
    const choosePosition = (how: PositionSettlement, position?: number) => {
      if (position !== undefined) {
        if (how === 'chosen') config.onChosenPosition?.(position);
        if (config.interceptSeek?.(position)) return;
        media.currentTime = position;
      }
      session.positioned = true;
      if (how === 'superseded') {
        // Another session owns the media now. This one gives up its resume and its play intent:
        // its listeners, still attached, must neither place the old target nor play.
        superseded = true;
        session.awaitingTarget = false;
        cancelPlayback();
        return;
      }
      // A hold for a resume target (no duration yet, or a growing playlist short of it)
      // waited for a position the choice replaces: play from the choice now, if playback is
      // wanted (autoplay on, and not paused since).
      if (session.awaitingTarget) {
        session.awaitingTarget = false;
        cancelPlayback();
        requestPlayback();
      }
    };
    // Another runtime's session still attached to this media (none on any current path) gives
    // way: its deferred resume is superseded, so it cannot undo a choice made through this one.
    chosenPositionHandlers.get(media)?.('superseded');
    chosenPositionHandlers.set(media, choosePosition);
    const handleMetadata = () => {
      const ready = positionMedia();
      config.onReady?.();
      cancelPlayback();
      if (ready) requestPlayback();
    };
    const handleDurationChange = () => {
      const waited = session.awaitingTarget;
      if (positionMedia() && waited) {
        session.awaitingTarget = false;
        cancelPlayback();
        requestPlayback();
      }
    };
    const setRecoveryStatus = (status: PlaybackRecoveryStatus) => {
      session.recoveryStatus = status;
      config.onRecoveryChange(status);
    };
    const clearRecovery = () => {
      session.recoveryAttempts = 0;
      setRecoveryStatus('idle');
    };
    // The browser pauses an element whose decoder failed. A pause after a play on the failed
    // element is the viewer's again.
    let playedAfterError: MediaError | null = null;
    const handlePlay = () => {
      playedAfterError = media.error;
      // Play announces intent; only canplay/playing confirms a recovered stream.
      session.wantsPlay = true;
      session.intended = true;
      cancelPlayback();
    };
    const handlePause = () => {
      if (media.error && playedAfterError !== media.error) return;
      session.wantsPlay = false;
      session.intended = true;
      cancelPlayback();
    };
    const handleReady = (event?: Event) => {
      if (event?.type === 'playing') session.played = true;
      clearRecovery();
      const ready = positionMedia();
      cancelPlayback();
      // Readiness starts a fresh bounded attempt even after the earlier budget expired.
      if (ready && media.paused) schedulePlayback();
    };
    const recover = () => {
      cancelPlayback();
      setRecoveryStatus('recovering');
      config.reload();
      requestPlayback();
    };
    const handleError = () => {
      if (!session.wantsPlay) {
        setRecoveryStatus('idle');
        return;
      }
      if (config.interceptError) {
        // One question per episode; never reload a session the player is replacing. Errors that
        // arrive meanwhile still count once the answer is "recover as usual".
        if (session.intercepting) {
          session.errorsWhileIntercepting += 1;
          return;
        }
        session.intercepting = true;
        session.errorsWhileIntercepting = 0;
        cancelPlayback();
        setRecoveryStatus('recovering');
        void config
          .interceptError()
          .catch(() => false)
          .then((replacing) => {
            session.intercepting = false;
            if (replacing || !attached) return;
            recoverAfterError();
            for (let extra = session.errorsWhileIntercepting; extra > 0; extra -= 1) {
              recoverAfterError();
            }
          });
        return;
      }
      recoverAfterError();
    };
    const recoverAfterError = () => {
      if (session.recoveryAttempts >= 1) {
        cancelPlayback();
        setRecoveryStatus('failed');
        return;
      }
      session.recoveryAttempts += 1;
      recover();
    };
    const retry = () => {
      session.recoveryAttempts = 0;
      recover();
    };
    retryMedia = retry;
    // A new source on the same element (a replacement session) can be attached while the element
    // still holds the last one's metadata, and is placed on it. Until the new source has played,
    // its own resource is placed again once it loads.
    const handleEmptied = () => {
      if (session.played) return;
      // Placed again where it last stood (a viewer's seek too), not back at the first target.
      const kept = readTrustedPosition();
      if (kept !== undefined) session.initialPosition = kept;
      session.positioned = false;
    };
    const listeners = {
      emptied: handleEmptied,
      loadedmetadata: handleMetadata,
      durationchange: handleDurationChange,
      play: handlePlay,
      pause: handlePause,
      ended: handlePause,
      canplay: handleReady,
      playing: handleReady,
      error: handleError,
    };
    Object.entries(listeners).forEach(([event, listener]) =>
      media.addEventListener(event, listener)
    );
    config.onRecoveryChange(session.recoveryStatus);
    if (!media.paused) session.wantsPlay = true;
    if (media.readyState >= 1) handleMetadata();
    // With a resume target, playing before metadata would start at 0 and jump: loadedmetadata
    // positions first, then plays.
    else if (session.positioned || !isPositiveFinite(session.initialPosition)) schedulePlayback();

    const detach = () => {
      if (!attached) return;
      sampleWatch();
      if (getTrustedPosition === readTrustedPosition) getTrustedPosition = () => undefined;
      if (handoffPositions.get(media) === readHandoffPosition) handoffPositions.delete(media);
      clearInterval(watchTick);
      media.removeEventListener('seeking', resetWatch);
      media.removeEventListener('seeked', resetWatch);
      media.removeEventListener('ratechange', resetWatch);
      if (watchMedia === media) watchMedia = null;
      attached = false;
      cancelPlayback();
      Object.entries(listeners).forEach(([event, listener]) =>
        media.removeEventListener(event, listener)
      );
      if (retryMedia === retry) retryMedia = () => {};
      if (detachMedia === detach) detachMedia = undefined;
      if (chosenPositionHandlers.get(media) === choosePosition)
        chosenPositionHandlers.delete(media);
    };
    detachMedia = detach;
    return detach;
  };

  const reportProgress = (
    position: number,
    duration: number | undefined,
    context: PlaybackTrustRuntimeContext = {}
  ) => {
    if (!isPositiveFinite(duration)) return;

    context.onProgressUpdate?.(position, duration);

    const { sceneId } = context;
    if (!sceneId) return;

    const saveAllTimestamps = getSaveAllTimestamps();
    if (saveAllTimestamps) {
      if (position < saveAllTimestampStartSeconds) return;
    } else if (Math.abs(position - lastSavedPosition) < state.options.progressDeltaSeconds) {
      return;
    }

    lastSavedPosition = position;
    void reporters.saveProgress(sceneId, position, duration, context);
  };

  const applyEffects = (
    effects: PlaybackTrustEffect[],
    duration: number | undefined,
    context: PlaybackTrustRuntimeContext = {}
  ) => {
    context = watchContext(context);
    effects.forEach((effect) => {
      if (effect.type === 'reset-tail-position') {
        context.setCurrentTime?.(effect.time);
        return;
      }

      if (effect.type === 'report-started') {
        if (context.sceneId) {
          void reporters.reportStarted(context.sceneId, effect.time, duration, context);
        }
        return;
      }

      if (effect.type === 'report-progress') {
        reportProgress(effect.time, duration, context);
        return;
      }

      if (effect.type === 'report-stopped') {
        if (context.sceneId && isPositiveFinite(duration)) {
          void reporters.reportStopped(context.sceneId, effect.time, duration, context);
        }
        return;
      }

      if (effect.type === 'recover-stream') {
        context.recoverStream?.();
      }
    });
  };

  const stopProgressTicker = () => {
    if (!progressTicker) {
      return;
    }

    clearInterval(progressTicker);
    progressTicker = null;
  };

  const runProgressTick = () => {
    sampleWatch();
    const currentTime = tickerContext.getCurrentTime?.();
    if (typeof currentTime !== 'number' || Number.isNaN(currentTime)) {
      return;
    }

    const tickDuration = tickerContext.duration;
    const result = reducePlaybackTrust(state, {
      type: 'progress-tick',
      time: currentTime,
      duration: tickDuration,
    });
    state = result.state;
    applyEffects(result.effects, tickDuration, tickerContext);
  };

  const startProgressTicker = (context: PlaybackTrustRuntimeContext = {}) => {
    tickerContext = { ...tickerContext, ...context };
    stopProgressTicker();
    progressTicker = setInterval(runProgressTick, state.options.progressIntervalMs);
  };

  return {
    attachMedia,
    retryMedia: () => retryMedia(),
    getTrustedPosition: () => getTrustedPosition(),
    async flushProgressOnHide(position, duration, context) {
      if (!context.sceneId || !isPositiveFinite(duration)) return false;
      sampleWatch();
      return flushPlaybackProgressOnHide(
        context.sceneId,
        position,
        duration,
        watchContext(context)
      );
    },
    dispatch(event, context = {}) {
      sampleWatch(event.type === 'seek' || event.type === 'reset');
      tickerContext = { ...tickerContext, ...context };
      const result = reducePlaybackTrust(state, event);
      state = result.state;
      applyEffects(
        result.effects,
        'duration' in event ? event.duration : tickerContext.duration,
        tickerContext
      );

      if (event.type === 'play') {
        startProgressTicker(tickerContext);
      } else if (
        event.type === 'pause' ||
        event.type === 'stop' ||
        event.type === 'ended' ||
        event.type === 'reset'
      ) {
        stopProgressTicker();
      }
      return result.effects;
    },
    getState() {
      return state;
    },
    reportProgress,
    startProgressTicker,
    stopProgressTicker,
    reset() {
      detachMedia?.();
      playback = undefined;
      stopProgressTicker();
      state = createPlaybackTrustState(options);
      lastSavedPosition = 0;
      tickerContext = {};
      activeWatchSeconds = 0;
      watchSessionId = randomUUID();
    },
  };
}
import {
  createPlaybackTrustReporters,
  flushPlaybackProgressOnHide,
} from '../modules/playback/playbackProgressReporting';
