import type { PlaybackProgress } from './playbackProgressStore';
import { normalizeResumeTime } from '../utils/playbackTrust';
import { chosenAudioStream } from '../modules/playback/audioStreamChoice';
import { useCallback, useEffect, useRef, useState } from 'react';
import {
  type CanonicalScene,
  type PlaybackPlan,
  type PlaybackPlanRequest,
} from '../platform/velvet/canonicalScenesSdk';
import { STEP_UP_LOCKOUT_MS, type NetworkShiftAction } from '../modules/playback/networkShift';
import {
  nextDecodeCeiling,
  prepareBrowserPlaybackRequest,
  type DirectPlayFailureReason,
  type PlaybackProbeSource,
} from '../platform/velvet/browserPlayback';
import {
  canonicalPlaybackOptions,
  selectClipPlayback,
  selectCanonicalPlayback,
  type PlaybackSurfacePreference,
} from '../platform/velvet/canonicalPlaybackSelection';
import {
  acquirePlaybackSession,
  markPlaybackSessionDead,
  warmPlaybackSession,
  type PlaybackSessionLease,
} from '../platform/velvet/playbackSessions';
import { resolvePlaybackProbeSource } from '../platform/velvet/playbackProbeSource';
import { reportDiagnosticError, reportPlaybackState } from '../modules/diagnostics/diagnosticsSink';
import { accountEpoch, type AccountToken } from '../modules/user-data/accountState';
import {
  PlaybackPreparationError,
  isPlaybackServerBusyError,
  playbackFailureKind,
  type PlaybackFailureKind,
} from '../platform/velvet/playbackPreparation';
import {
  MAX_AUTOMATIC_PLAYBACK_RESTARTS,
  PLAYBACK_FAILED,
  PLAYBACK_RESTART_REQUIRED,
  holdPlaybackSession,
  isPlaybackRestartRequiredError,
  playbackRestartBudget,
  playbackSessionEndedCode,
  playbackSessionRestartRequired,
  recordPlaybackSessionRestartRequired,
  resetPlaybackRestartBudget,
} from '../platform/velvet/playbackRestart';

interface CanonicalPlaybackSourceOptions {
  sceneId?: string;
  editionId?: string;
  presentationId?: string;
  renditionId?: string;
  enabled?: boolean;
  /**
   * The selected rendition and presentation. When given, the browser probes
   * this exact source and asks for direct play when it decodes it.
   * Without it the hook looks the source up from the scene.
   */
  probeSource?: PlaybackProbeSource;
  /** The surface a lookup without a rendition chooses for. */
  preference?: PlaybackSurfacePreference;
  /**
   * Where the viewer starts, in seconds (a resume position). A transcoded stream starts there
   * instead of at 0. Read when a session is acquired; changing it alone starts no new session.
   */
  startPosition?: number;
  /**
   * Which player holds the intent ('page', 'mini', 'vr', 'preview'): each keeps its own automatic
   * restart budget, so the page player and the mini-player never spend each other's.
   */
  consumer?: string;
  /**
   * The live playhead (seconds). A replacement session (another version, a network shift, a
   * converted plan) starts where playback is when it is asked for and resumes where it is when
   * the new stream is ready, so the swap keeps the viewer's place.
   */
  currentPosition?: () => number | undefined;
  /**
   * The source audio stream to deliver (the plan's audioStreams index). A change replaces the
   * session at the live playhead.
   */
  audioStreamIndex?: number;
}

/**
 * What the session side of playback is waiting for. `preparing`: the plan and
 * session request (probe, POST, and readiness checks before the server says anything more).
 * `starting_conversion`: the server created a transcode session and answers 425
 * playback_preparing until its first segments exist. The player adds `connecting` and
 * `buffering` from media events.
 * `lowering_quality`: a buffering report's new session is being prepared while the current stream
 * keeps playing (reported as `switching`, never as `stage`).
 */
export type PlaybackSessionStage =
  'preparing' | 'starting_conversion' | 'lowering_quality' | 'server_busy';

interface DirectPlayFailure {
  reason: DirectPlayFailureReason;
  renditionId: string;
  decoderFailed?: boolean;
}

interface PendingStart {
  position: number | undefined;
  /** Resume at the live playhead once the new stream is ready, not at position (a seek target). */
  followPlayhead: boolean;
}

interface PendingNetworkShift {
  request: NonNullable<PlaybackPlanRequest['network']>;
  /** The previous plan's cap identifies a downshift that has reached the floor. */
  fromCap?: number;
}

const freshNetworkState = () => ({
  lastUpAt: undefined as number | undefined,
  upLocked: false,
  floorBitrate: undefined as number | undefined,
});

// Only the probed fields: a refetched scene (new seek-asset status, say) must
// not restart playback.
const probeSourceKey = (source?: PlaybackProbeSource) => {
  if (!source) return '';
  const { rendition, presentation } = source;
  return JSON.stringify([
    rendition.id,
    rendition.videoCodec,
    rendition.videoProfile ?? '',
    rendition.videoLevel ?? '',
    rendition.bitDepth ?? 0,
    rendition.width,
    rendition.height,
    rendition.frameRate ?? '',
    rendition.bitrate ?? 0,
    rendition.hdrFormat ?? '',
    rendition.dolbyVision ?? null,
    presentation.kind,
    presentation.projection,
    presentation.stereoLayout ?? '',
  ]);
};

/** A session that can replace a stream the browser could not decode with a lower-quality one. */
export interface DecodeStepDownSource {
  /** Asks for a session one decode step below the frame (or the last step); false when none is. */
  stepDownDecode: (
    frame: { width: number; height: number } | undefined,
    position?: number
  ) => boolean;
  canStepDownDecode: (frame?: { width: number; height: number }) => boolean;
}

// A copied plan's frame is its rendition's; a conversion's size is not in the plan.
const copiedFrame = (plan: PlaybackPlan): { width: number; height: number } | undefined =>
  plan.streamPlan?.video?.action === 'copy' && plan.rendition.width > 0 && plan.rendition.height > 0
    ? { width: plan.rendition.width, height: plan.rendition.height }
    : undefined;

const validPosition = (seconds: number | undefined): number | undefined =>
  seconds !== undefined && Number.isFinite(seconds) && seconds >= 0 ? seconds : undefined;

const toMs = (seconds: number | undefined): number | undefined =>
  seconds !== undefined && Number.isFinite(seconds) && seconds > 0
    ? Math.floor(seconds * 1000)
    : undefined;

/**
 * Warms the session the hook asks for with the same probe, so a player that opens this source
 * reuses it. Kept here so pre-intent warming loads the session code as one chunk.
 */
export async function warmScenePlayback(
  sceneId: string,
  scene: CanonicalScene,
  stillWanted: () => boolean,
  resume?: PlaybackProgress
) {
  const selected = selectCanonicalPlayback(
    canonicalPlaybackOptions(scene),
    undefined,
    window.localStorage.getItem('surfaceMode') === 'vr' ? 'immersive' : 'flat'
  );
  if (!selected) return;
  // Start the speculative encode at the card's saved position. The actual player
  // still reads authoritative progress and checks the returned segment before reuse.
  const start = normalizeResumeTime(
    resume?.positionSeconds,
    selected.rendition.durationMs / 1000 || resume?.durationSeconds
  );
  await warmPlaybackSource(sceneId, selected, stillWanted, start);
}

// The clip viewer pins its version, even when there is only one. Use
// its exact request, but leave the fresh detail/resume checks on open.
export async function warmClipPlayback(
  sceneId: string,
  scene: CanonicalScene,
  clip: { libraryId: string; renditionId?: string },
  account: AccountToken,
  signal: AbortSignal,
  stillWanted: () => boolean
) {
  if (scene.id !== sceneId || scene.library.id !== clip.libraryId || scene.contentType !== 'scene')
    return;
  const selected = selectClipPlayback(scene, clip.renditionId);
  if (!selected) return;
  const { readSceneResume, startPositionSeconds } =
    await import('../modules/playback/scenePlayback');
  if (!stillWanted()) return;
  const resume = await readSceneResume({ libraryId: clip.libraryId, sceneId, signal, account });
  if (resume.kind === 'unknown' || !stillWanted()) return;
  const start = startPositionSeconds({
    savedSeconds: resume.kind === 'saved' ? resume.seconds : null,
    durationSeconds: selected.rendition.durationMs / 1000,
  });
  await warmPlaybackSource(sceneId, selected, stillWanted, start, selected.rendition.id);
}

export async function warmPlaybackSource(
  sceneId: string,
  source: PlaybackProbeSource & { edition: { id: string }; presentation: { id: string } },
  stillWanted: () => boolean,
  start?: number,
  renditionId?: string
): Promise<void> {
  // The stream the player will ask for, so it reuses this session.
  const request = await prepareBrowserPlaybackRequest(
    source.edition.id,
    source.presentation.id,
    renditionId,
    { source, audioStreamIndex: chosenAudioStream(sceneId), startPositionMs: toMs(start) }
  );
  if (stillWanted()) warmPlaybackSession(sceneId, request);
}

export function useCanonicalPlaybackSource({
  sceneId,
  editionId,
  presentationId,
  renditionId,
  enabled = true,
  probeSource,
  preference,
  startPosition,
  consumer = 'player',
  currentPosition,
  audioStreamIndex,
}: CanonicalPlaybackSourceOptions) {
  const [plan, setPlan] = useState<PlaybackPlan | null>(null);
  const [failure, setFailure] = useState<PlaybackFailureKind | null>(null);
  // A 425 gives the page enough information to mount its player, but not to fetch media.
  const [preparingPlan, setPreparingPlan] = useState<PlaybackPlan | null>(null);
  // A session ended with playback_busy, and a new plan is asked for after its Retry-After.
  const [serverBusy, setServerBusy] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [directPlayFailure, setDirectPlayFailure] = useState<DirectPlayFailure | undefined>();
  // The viewer's "Play at lower quality" after a failed decode: an HEVC level whose frame bounds
  // this source's next sessions (browserPlaybackRequest's decodeCeiling).
  const [decodeCeiling, setDecodeCeiling] = useState<number | undefined>();
  const decodeCeilingRef = useRef(decodeCeiling);
  decodeCeilingRef.current = decodeCeiling;
  // The next acquisition is a decode step-down: named as lowering quality while it prepares.
  const decodeStepRef = useRef(false);
  // A direct-play re-ask is replacing the shown plan: named while its session prepares.
  const [reasking, setReasking] = useState(false);
  // Where the session being acquired starts (seconds): the resume position, or the position at
  // which the previous session ended or the viewer seeked outside its stream.
  const [requestedStart, setRequestedStart] = useState<number | undefined>(undefined);
  // The lease of the plan being shown. A replacement keeps it, so the current stream plays on,
  // until the new plan is ready.
  const shownLease = useRef<{ sceneId: string; lease: PlaybackSessionLease } | undefined>(
    undefined
  );
  // A replacement is being prepared while the shown plan keeps playing.
  const replacingRef = useRef(false);
  // A seek target outside the stream that a pending replacement owes; a later replacement keeps it.
  const pendingSeekRef = useRef<number | undefined>(undefined);
  const [seekPending, setSeekPending] = useState(false);
  // A stepped-from session, ended once the player shows its replacement.
  const retireRef = useRef<string | undefined>(undefined);
  const positionRef = useRef(currentPosition);
  positionRef.current = currentPosition;
  const networkShiftRef = useRef<PendingNetworkShift | undefined>(undefined);
  const [shifting, setShifting] = useState<NetworkShiftAction | null>(null);
  // A player reload keeps the lockout and floor for the current source.
  const networkState = useRef(freshNetworkState());
  const [upLocked, setUpLocked] = useState(false);
  const sourceKey = probeSourceKey(probeSource);
  const sourceRef = useRef(probeSource);
  sourceRef.current = probeSource;
  const planRef = useRef<PlaybackPlan | null>(null);
  const failureRef = useRef(directPlayFailure);
  failureRef.current = directPlayFailure;
  // The server refused the copy, so a viewer's retry asks for it again.
  const refusedRef = useRef(false);
  const startRef = useRef(startPosition);
  startRef.current = startPosition;
  const pendingStartRef = useRef<PendingStart | undefined>(undefined);
  // The next acquisition retires this scene's unheld sessions instead of reusing them.
  const replaceRef = useRef(false);
  const lastStartRef = useRef<number | undefined>(undefined);
  const consumerRef = useRef(consumer);
  consumerRef.current = consumer;
  // This consumer's own dead sessions and in-flight check: one replacement per failed session.
  const movedFrom = useRef(new Set<string>());
  const checking = useRef<string | null>(null);
  const intent = `${sceneId ?? ''}|${editionId ?? ''}|${presentationId ?? ''}|${renditionId ?? ''}`;
  const intentRef = useRef(intent);
  intentRef.current = intent;

  const replaceAt = useCallback((position: number | undefined, followPlayhead = true) => {
    pendingStartRef.current = { position, followPlayhead };
    setAttempt((value) => value + 1);
  }, []);

  /**
   * A viewer's retry: a fresh session and a fresh restart budget. It starts at position when
   * given, else where the last session was asked to start (a seek or restart position is kept).
   * A copy the server refused is asked for again: its storage may be back.
   */
  const retry = useCallback(
    (position?: number) => {
      resetPlaybackRestartBudget(intentRef.current, consumerRef.current);
      movedFrom.current = new Set();
      // The viewer asked again: a new session, never the one that kept them waiting.
      replaceRef.current = true;
      if (refusedRef.current) {
        refusedRef.current = false;
        failureRef.current = undefined;
        setDirectPlayFailure(undefined);
      }
      replaceAt(position ?? lastStartRef.current);
    },
    [replaceAt]
  );

  /** The viewer seeked outside the current stream: start a new session there (not budgeted). */
  const restartAt = useCallback((position: number) => replaceAt(position, false), [replaceAt]);

  // A new source resets direct-play fallback and network shift history.
  useEffect(() => {
    setDirectPlayFailure(undefined);
    refusedRef.current = false;
    setReasking(false);
    setDecodeCeiling(undefined);
    decodeCeilingRef.current = undefined;
    decodeStepRef.current = false;
    setShifting(null);
    if (networkShiftRef.current) {
      networkShiftRef.current = undefined;
      pendingStartRef.current = undefined;
    }
    networkState.current = freshNetworkState();
    setUpLocked(false);
  }, [sceneId, editionId, presentationId, renditionId, sourceKey]);

  /**
   * Re-asks the server once per session with directPlayFailed when the
   * browser could not play a direct (copied) plan, naming the rendition the
   * server played. Returns whether a new plan was requested.
   */
  const reportDirectPlayFailure = useCallback(
    (reason: DirectPlayFailureReason, decoderFailed?: boolean): boolean => {
      const current = planRef.current;
      if (!current || failureRef.current) return false;
      // The color fix also works on a re-encoded HDR plan; every other reason needs a copy.
      const delivered = (current.streamPlan?.deliveredHdrFormat ?? 'sdr').toLowerCase();
      const allowed =
        current.streamPlan?.video?.action === 'copy' ||
        (reason === 'hdr_display' && delivered !== 'sdr');
      if (!allowed) return false;
      const failure = { reason, renditionId: current.rendition.id, decoderFailed };
      failureRef.current = failure;
      setDirectPlayFailure(failure);
      setReasking(true);
      return true;
    },
    []
  );

  /**
   * The viewer's "Play at lower quality" after the browser could not decode the stream: asks
   * for a new session at the given position (seconds) whose every frame fits one decode step
   * below the frame that failed (or below the last step). Returns false when there is no lower
   * step. It is never stored as a network cap: the link was not the problem.
   */
  const stepDownDecode = useCallback(
    (frame: { width: number; height: number } | undefined, position?: number): boolean => {
      const current = planRef.current;
      if (!current) return false;
      const next = nextDecodeCeiling(frame ?? copiedFrame(current), decodeCeilingRef.current);
      if (next === undefined) return false;
      decodeCeilingRef.current = next;
      setDecodeCeiling(next);
      decodeStepRef.current = true;
      // A position the element lost (0 after a media reattach) restarts where this session began.
      replaceAt(position !== undefined && position > 0 ? position : lastStartRef.current);
      return true;
    },
    [replaceAt]
  );

  /**
   * Replans for network conditions from the given position in seconds. The current stream keeps
   * playing until the new one is ready.
   */
  const shiftNetwork = useCallback(
    (action: NetworkShiftAction, position: number, measuredKbps?: number): boolean => {
      const current = planRef.current;
      if (!current || networkShiftRef.current || replacingRef.current) return false;
      const state = networkState.current;
      const now = Date.now();
      if (action === 'up') {
        if (state.upLocked || !current.networkCap?.canStepUp) return false;
        state.lastUpAt = now;
      } else {
        if (state.lastUpAt !== undefined && now - state.lastUpAt < STEP_UP_LOCKOUT_MS) {
          state.upLocked = true;
          setUpLocked(true);
        }
        if (state.floorBitrate !== undefined) return false;
      }
      networkShiftRef.current = {
        request: {
          action,
          fromSessionId: current.sessionId,
          ...(measuredKbps && measuredKbps > 0 ? { measuredKbps: Math.round(measuredKbps) } : {}),
        },
        fromCap: current.networkCap?.bitrate,
      };
      replaceAt(position);
      return true;
    },
    [replaceAt]
  );

  /**
   * Called when the current session's stream failed, with the viewer's position (seconds).
   * Resolves true when the session ended with `playback_restart_required` and a replacement
   * starting at that position is under way: the player must not reload the dead session. A copied
   * stream that ended with `playback_failed` is replaced by a conversion instead, once.
   * Resolves false to recover as usual.
   */
  const handleSourceFailure = useCallback(
    async (position?: number): Promise<boolean> => {
      const current = planRef.current;
      if (!current) return false;
      const id = current.sessionId;
      if (movedFrom.current.has(id) || checking.current === id) return true;
      // Replaces the dead session from this consumer's own budget.
      const replace = () => {
        const budget = playbackRestartBudget(intentRef.current, consumerRef.current);
        if (budget.count >= MAX_AUTOMATIC_PLAYBACK_RESTARTS) return false;
        budget.count += 1;
        movedFrom.current.add(id);
        replaceAt(position ?? lastStartRef.current);
        return true;
      };
      // Another player holding this session already confirmed it dead: follow without asking.
      if (playbackSessionRestartRequired(id)) return replace();
      checking.current = id;
      try {
        const code = await playbackSessionEndedCode(current.masterManifestUrl);
        if (code === PLAYBACK_FAILED && planRef.current?.sessionId === id) {
          // The watchdog may have asked for the conversion already.
          if (!reportDirectPlayFailure('stalled_unverified'))
            return replacingRef.current && current.streamPlan?.video?.action === 'copy';
          refusedRef.current = true;
          movedFrom.current.add(id);
          replaceAt(position ?? lastStartRef.current);
          return true;
        }
        if (code !== PLAYBACK_RESTART_REQUIRED) return false;
        // Confirmed for this id: it is dead for every consumer, whether or not this one still
        // has a restart left, so no player picks its lease up again.
        recordPlaybackSessionRestartRequired(id);
        markPlaybackSessionDead(id);
        if (planRef.current?.sessionId !== id) return false;
        return replace();
      } catch {
        return false;
      } finally {
        if (checking.current === id) checking.current = null;
      }
    },
    [replaceAt, reportDirectPlayFailure]
  );

  // Lets go of the shown plan: its stream is no longer played here.
  const dropShown = useCallback(() => {
    shownLease.current?.lease.release();
    shownLease.current = undefined;
    planRef.current = null;
    setPlan(null);
  }, []);
  useEffect(
    () => () => {
      shownLease.current?.lease.release();
      shownLease.current = undefined;
    },
    []
  );

  useEffect(() => {
    if (!sceneId || !enabled) {
      replacingRef.current = false;
      pendingSeekRef.current = undefined;
      setSeekPending(false);
      dropShown();
      setFailure(null);
      setPreparingPlan(null);
      setServerBusy(false);
      setShifting(null);
      return;
    }
    let mounted = true;
    let busyRetry: ReturnType<typeof setTimeout> | undefined;
    let lease: PlaybackSessionLease | undefined;
    const replace = replaceRef.current;
    replaceRef.current = false;
    // Every replacement but a viewer's retry keeps the current stream playing until the new one
    // is ready: the player swaps sources instead of unmounting.
    const keep = !replace && planRef.current !== null && shownLease.current?.sceneId === sceneId;
    replacingRef.current = keep;
    const pending = pendingStartRef.current;
    pendingStartRef.current = undefined;
    const live = keep ? validPosition(positionRef.current?.()) : undefined;
    // A version switch while a seek's session is pending still goes to the seek target.
    const carriedSeek = keep && !pending ? pendingSeekRef.current : undefined;
    const start = pending ? pending.position : (carriedSeek ?? live ?? startRef.current);
    // A seek target stands; any other replacement resumes wherever playback has got to.
    const follow = keep && (pending ? pending.followPlayhead : carriedSeek === undefined);
    pendingSeekRef.current = keep && !follow ? start : undefined;
    setSeekPending(pendingSeekRef.current !== undefined);
    lastStartRef.current = start;
    if (!keep) {
      dropShown();
      setRequestedStart(start);
    }
    const shift = networkShiftRef.current;
    networkShiftRef.current = undefined;
    const decodeStep = decodeStepRef.current;
    decodeStepRef.current = false;
    const prepare = async () => {
      try {
        setFailure(null);
        setPreparingPlan(null);
        setServerBusy(false);
        setShifting(shift?.request.action ?? (decodeStep ? 'down' : null));
        // The probed source decides direct play; the start position where a
        // transcode begins.
        const source =
          sourceRef.current ??
          (await resolvePlaybackProbeSource(sceneId, {
            editionId,
            presentationId,
            renditionId,
            preference,
          }));
        if (!mounted) return;
        const request = await prepareBrowserPlaybackRequest(
          editionId,
          presentationId,
          renditionId,
          {
            source,
            directPlayFailed: directPlayFailure?.reason,
            failedRenditionId: directPlayFailure?.renditionId,
            decoderFailed: directPlayFailure?.decoderFailed,
            startPositionMs: toMs(start),
            network: shift?.request,
            audioStreamIndex,
            decodeCeiling: decodeCeilingRef.current,
          }
        );
        if (!mounted) return;
        lease = acquirePlaybackSession(sceneId, request, {
          replace,
          onPreparing: (pending) => {
            if (mounted && !keep) setPreparingPlan(pending);
          },
        });
        const nextPlan = await lease.ready;
        if (!mounted) return;
        // A seek or retry can receive a higher cap without an explicit step-up.
        // Keep the floor only while the accepted plan still uses that bitrate.
        const cap = nextPlan.networkCap?.bitrate;
        if (cap !== networkState.current.floorBitrate)
          networkState.current.floorBitrate = undefined;
        if (shift) {
          retireRef.current = shift.request.fromSessionId;
          if (
            shift.request.action === 'down' &&
            shift.fromCap !== undefined &&
            cap !== undefined &&
            cap >= shift.fromCap
          ) {
            networkState.current.floorBitrate = cap;
          }
          setShifting(null);
        }
        if (decodeStep) setShifting(null);
        setReasking(false);
        const previous = shownLease.current;
        shownLease.current = { sceneId, lease };
        previous?.lease.release();
        replacingRef.current = false;
        pendingSeekRef.current = undefined;
        setSeekPending(false);
        if (keep) {
          setRequestedStart(follow ? (validPosition(positionRef.current?.()) ?? start) : start);
        }
        setPreparingPlan(null);
        planRef.current = nextPlan;
        setPlan(nextPlan);
      } catch (error) {
        if (!mounted) return;
        setShifting(null);
        setReasking(false);
        setPreparingPlan(null);
        const budget = playbackRestartBudget(intentRef.current, consumerRef.current);
        if (isPlaybackServerBusyError(error)) {
          if (shift) {
            // A network shift is optional: the playing stream stays.
            replacingRef.current = false;
            return;
          }
          if (budget.busy < MAX_AUTOMATIC_PLAYBACK_RESTARTS) {
            // Every encoder slot was busy: ask for a new plan (never the ended session) after the
            // server's delay. A stream still shown keeps playing, and a seek target stands.
            budget.busy += 1;
            setServerBusy(true);
            busyRetry = setTimeout(() => {
              if (mounted) replaceAt(start, follow);
            }, error.retryAfterMs);
            return;
          }
          reportPlaybackState({
            playerState: 'failed',
            lastError: error.kind,
            epoch: accountEpoch(),
          });
          reportDiagnosticError({ code: error.kind, source: 'player', epoch: accountEpoch() });
        }
        replacingRef.current = false;
        if (!shift && !isPlaybackRestartRequiredError(error)) {
          pendingSeekRef.current = undefined;
          setSeekPending(false);
        }
        if (shift) {
          replaceAt(start, follow);
          return;
        }
        if (
          isPlaybackRestartRequiredError(error) &&
          budget.count < MAX_AUTOMATIC_PLAYBACK_RESTARTS
        ) {
          // The GPU stalled before this session could start: a new session plans around it.
          budget.count += 1;
          replaceAt(start, follow);
          return;
        }
        const refused = error instanceof PlaybackPreparationError && error.refusedCopy;
        if (refused && !failureRef.current && consumerRef.current !== 'preview') {
          // The server refused the copy before the player had it: ask once for a conversion.
          refusedRef.current = true;
          failureRef.current = { reason: 'stalled_unverified', renditionId: refused };
          setDirectPlayFailure(failureRef.current);
          replaceAt(start, follow);
          return;
        }
        console.warn('Unable to prepare opaque HLS playback', error);
        dropShown();
        setFailure(playbackFailureKind(error));
      }
    };
    void prepare();
    return () => {
      mounted = false;
      if (busyRetry !== undefined) clearTimeout(busyRetry);
      if (lease && shownLease.current?.lease !== lease) lease.release();
    };
  }, [
    attempt,
    audioStreamIndex,
    directPlayFailure,
    dropShown,
    editionId,
    enabled,
    preference,
    presentationId,
    renditionId,
    replaceAt,
    sceneId,
    sourceKey,
  ]);

  // The stepped-from session ends once its replacement is on screen, so its last loads finish.
  useEffect(() => {
    const retired = retireRef.current;
    if (!retired || plan?.sessionId === retired) return;
    retireRef.current = undefined;
    markPlaybackSessionDead(retired);
  }, [plan]);

  // While this player holds a session, a record that it ended stays, however long it waits.
  const heldSessionId = plan?.sessionId;
  useEffect(
    () => (heldSessionId ? holdPlaybackSession(heldSessionId) : undefined),
    [heldSessionId]
  );

  const watchDirectPlay = !directPlayFailure && plan?.streamPlan?.video?.action === 'copy';
  const delivered = (plan?.streamPlan?.deliveredHdrFormat ?? 'sdr').toLowerCase();
  const stage: PlaybackSessionStage | null =
    !sceneId || !enabled || plan || failure
      ? null
      : shifting === 'down'
        ? 'lowering_quality'
        : serverBusy
          ? 'server_busy'
          : preparingPlan?.intent === 'transcode'
            ? 'starting_conversion'
            : 'preparing';
  return {
    plan,
    preparingPlan,
    /**
     * A replacement (a network or decode step-down, a seek outside the stream, a direct-play
     * re-ask) is being prepared while the current stream keeps playing: a player names it
     * without covering the video.
     */
    switching: !plan
      ? null
      : shifting === 'down'
        ? ('lowering_quality' as const)
        : seekPending || reasking
          ? ('preparing' as const)
          : null,
    source: plan?.masterManifestUrl ?? null,
    failed: failure !== null,
    /** Why the session could not be prepared, while it could not. */
    failure,
    /** What the session side is waiting for, while there is no plan yet. */
    stage,
    retry,
    restartAt,
    handleSourceFailure,
    /** Ask for a new session on buffering (down) or after smooth play (up). */
    shiftNetwork,
    /** After a failed decode, ask for a session one decode step lower; false when none is. */
    stepDownDecode,
    /** Whether a decode step lower than the current one exists for the given frame. */
    canStepDownDecode: (frame?: { width: number; height: number }) =>
      plan !== null && nextDecodeCeiling(frame ?? copiedFrame(plan), decodeCeiling) !== undefined,
    /** The plan offers more quality and step-ups are not locked out. */
    canStepUp: Boolean(plan?.networkCap?.canStepUp) && !upLocked,
    /**
     * Where the player places the current plan (seconds): where its session was asked to start,
     * or for a replacement that followed playback, where playback was when the plan arrived.
     */
    startPosition: requestedStart,
    /** Where the current transcoded stream starts (seconds); 0 when it has media from the start. */
    streamStart: plan?.startPositionMs ? plan.startPositionMs / 1000 : 0,
    /** Watch the player only on a copied plan not yet re-asked this session. */
    watchDirectPlay,
    /** Offer "Colors look wrong? Play converted" while HDR is delivered (copied or re-encoded); reportDirectPlayFailure('hdr_display') re-asks. */
    offerColorFix: !directPlayFailure && delivered !== 'sdr',
    /** The server knows this plan's colors cannot be shown correctly here. */
    colorWarning: Boolean(plan?.streamPlan?.colorWarning),
    reportDirectPlayFailure,
  };
}
