import { useCallback, useEffect, useRef, useState } from 'react';
import { type PlaybackPlan, type PlaybackPlanRequest } from '../platform/velvet/canonicalScenesSdk';
import { STEP_UP_LOCKOUT_MS, type NetworkShiftAction } from '../modules/playback/networkShift';
import {
  prepareBrowserPlaybackRequest,
  type DirectPlayFailureReason,
  type PlaybackProbeSource,
} from '../platform/velvet/browserPlayback';
import type { PlaybackSurfacePreference } from '../platform/velvet/canonicalPlaybackSelection';
import {
  acquirePlaybackSession,
  markPlaybackSessionDead,
  warmPlaybackSession,
} from '../platform/velvet/playbackSessions';
import { resolvePlaybackProbeSource } from '../platform/velvet/playbackProbeSource';
import {
  playbackFailureKind,
  type PlaybackFailureKind,
} from '../platform/velvet/playbackPreparation';
import {
  MAX_AUTOMATIC_PLAYBACK_RESTARTS,
  holdPlaybackSession,
  isPlaybackRestartRequired,
  isPlaybackRestartRequiredError,
  playbackRestartBudget,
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
}

/**
 * What the session side of playback is waiting for. `preparing`: the plan and
 * session request (probe, POST, and readiness checks before the server says anything more).
 * `starting_conversion`: the server created a transcode session and answers 425
 * playback_preparing until its first segments exist. The player adds `connecting` and
 * `buffering` from media events.
 * `lowering_quality`: a buffering report's new session is being prepared.
 */
export type PlaybackSessionStage = 'preparing' | 'starting_conversion' | 'lowering_quality';

interface DirectPlayFailure {
  reason: DirectPlayFailureReason;
  renditionId: string;
}

interface PendingNetworkShift {
  request: NonNullable<PlaybackPlanRequest['network']>;
  /** The previous plan's cap identifies a downshift that has reached the floor. */
  fromCap?: number;
}

const freshNetworkState = () => ({
  lastUpAt: undefined as number | undefined,
  upLocked: false,
  atFloor: false,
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

const toMs = (seconds: number | undefined): number | undefined =>
  seconds !== undefined && Number.isFinite(seconds) && seconds > 0
    ? Math.floor(seconds * 1000)
    : undefined;

/**
 * Warms the session the hook asks for with the same probe, so a player that opens this source
 * reuses it. Kept here so pre-intent warming loads the session code as one chunk.
 */
export async function warmPlaybackSource(
  sceneId: string,
  source: PlaybackProbeSource & { edition: { id: string }; presentation: { id: string } },
  stillWanted: () => boolean
): Promise<void> {
  const request = await prepareBrowserPlaybackRequest(
    source.edition.id,
    source.presentation.id,
    undefined,
    { source }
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
}: CanonicalPlaybackSourceOptions) {
  const [plan, setPlan] = useState<PlaybackPlan | null>(null);
  const [failure, setFailure] = useState<PlaybackFailureKind | null>(null);
  // The server answered 425 for a transcode session this acquisition is waiting on.
  const [converting, setConverting] = useState(false);
  const [attempt, setAttempt] = useState(0);
  const [directPlayFailure, setDirectPlayFailure] = useState<DirectPlayFailure | undefined>();
  // Where the session being acquired starts (seconds): the resume position, or the position at
  // which the previous session ended or the viewer seeked outside its stream.
  const [requestedStart, setRequestedStart] = useState<number | undefined>(undefined);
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
  const startRef = useRef(startPosition);
  startRef.current = startPosition;
  const pendingStartRef = useRef<number | undefined>(undefined);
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

  const replaceAt = useCallback((position: number | undefined) => {
    pendingStartRef.current = position;
    setAttempt((value) => value + 1);
  }, []);

  /**
   * A viewer's retry: a fresh session and a fresh restart budget. It starts at position when
   * given, else where the last session was asked to start (a seek or restart position is kept).
   */
  const retry = useCallback(
    (position?: number) => {
      resetPlaybackRestartBudget(intentRef.current, consumerRef.current);
      movedFrom.current = new Set();
      // The viewer asked again: a new session, never the one that kept them waiting.
      replaceRef.current = true;
      replaceAt(position ?? lastStartRef.current);
    },
    [replaceAt]
  );

  /** The viewer seeked outside the current stream: start a new session there (not budgeted). */
  const restartAt = useCallback((position: number) => replaceAt(position), [replaceAt]);

  // A new source resets direct-play fallback and network shift history.
  useEffect(() => {
    setDirectPlayFailure(undefined);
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
  const reportDirectPlayFailure = useCallback((reason: DirectPlayFailureReason): boolean => {
    const current = planRef.current;
    if (!current || failureRef.current) return false;
    // The color fix also works on a re-encoded HDR plan; every other reason needs a copy.
    const delivered = (current.streamPlan?.deliveredHdrFormat ?? 'sdr').toLowerCase();
    const allowed =
      current.streamPlan?.video?.action === 'copy' ||
      (reason === 'hdr_display' && delivered !== 'sdr');
    if (!allowed) return false;
    const failure = { reason, renditionId: current.rendition.id };
    failureRef.current = failure;
    setDirectPlayFailure(failure);
    return true;
  }, []);

  /** Replans for network conditions and briefly reloads the player at the given position in seconds. */
  const shiftNetwork = useCallback(
    (action: NetworkShiftAction, position: number, measuredKbps?: number): boolean => {
      const current = planRef.current;
      if (!current || networkShiftRef.current) return false;
      const state = networkState.current;
      const now = Date.now();
      if (action === 'up') {
        if (state.upLocked || !current.networkCap?.canStepUp) return false;
        state.lastUpAt = now;
        state.atFloor = false;
      } else {
        if (state.lastUpAt !== undefined && now - state.lastUpAt < STEP_UP_LOCKOUT_MS) {
          state.upLocked = true;
          setUpLocked(true);
        }
        if (state.atFloor) return false;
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
   * starting at that position is under way: the player must not reload the dead session.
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
        const required = await isPlaybackRestartRequired(current.masterManifestUrl);
        if (!required) return false;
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
    [replaceAt]
  );

  useEffect(() => {
    if (!sceneId || !enabled) {
      planRef.current = null;
      setPlan(null);
      setFailure(null);
      setConverting(false);
      setShifting(null);
      return;
    }
    let mounted = true;
    let lease: ReturnType<typeof acquirePlaybackSession> | undefined;
    const start = pendingStartRef.current ?? startRef.current;
    pendingStartRef.current = undefined;
    lastStartRef.current = start;
    setRequestedStart(start);
    const replace = replaceRef.current;
    replaceRef.current = false;
    const shift = networkShiftRef.current;
    networkShiftRef.current = undefined;
    const prepare = async () => {
      try {
        planRef.current = null;
        setPlan(null);
        setFailure(null);
        setConverting(false);
        setShifting(shift?.request.action ?? null);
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
            startPositionMs: toMs(start),
            network: shift?.request,
          }
        );
        if (!mounted) return;
        lease = acquirePlaybackSession(sceneId, request, {
          replace,
          onPreparing: (preparingPlan) => {
            if (mounted && preparingPlan.intent === 'transcode') setConverting(true);
          },
        });
        const nextPlan = await lease.ready;
        if (mounted) {
          if (shift) {
            markPlaybackSessionDead(shift.request.fromSessionId);
            const cap = nextPlan.networkCap?.bitrate;
            if (
              shift.request.action === 'down' &&
              shift.fromCap !== undefined &&
              cap !== undefined &&
              cap >= shift.fromCap
            ) {
              networkState.current.atFloor = true;
            }
            setShifting(null);
          }
          planRef.current = nextPlan;
          setPlan(nextPlan);
        }
      } catch (error) {
        if (!mounted) return;
        setShifting(null);
        if (shift) {
          replaceAt(start);
          return;
        }
        const budget = playbackRestartBudget(intentRef.current, consumerRef.current);
        if (
          isPlaybackRestartRequiredError(error) &&
          budget.count < MAX_AUTOMATIC_PLAYBACK_RESTARTS
        ) {
          // The GPU stalled before this session could start: a new session plans around it.
          budget.count += 1;
          replaceAt(start);
          return;
        }
        console.warn('Unable to prepare opaque HLS playback', error);
        setFailure(playbackFailureKind(error));
      }
    };
    void prepare();
    return () => {
      mounted = false;
      lease?.release();
    };
  }, [
    attempt,
    directPlayFailure,
    editionId,
    enabled,
    preference,
    presentationId,
    renditionId,
    replaceAt,
    sceneId,
    sourceKey,
  ]);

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
        : converting
          ? 'starting_conversion'
          : 'preparing';
  return {
    plan,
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
    /** The plan offers more quality and step-ups are not locked out. */
    canStepUp: Boolean(plan?.networkCap?.canStepUp) && !upLocked,
    /** Where the current session was asked to start (seconds), when not at its resume default. */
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
