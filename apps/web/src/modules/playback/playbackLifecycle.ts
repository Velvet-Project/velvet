import {
  getPlaybackActivity,
  recordPlaybackActivity,
} from '../../platform/velvet/playbackLifecycleSdk';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import { randomUUID } from '../../utils/randomUUID';

export type PlaybackLifecycleKind = 'started' | 'progress' | 'stopped';

export interface NormalizedPlaybackEvent {
  eventId: string;
  sequence: number;
  kind: PlaybackLifecycleKind;
  canonicalSceneId: string;
  positionMs: number;
  durationMs: number;
  playbackRate: number;
  loopStartMs?: number;
  loopEndMs?: number;
  reason: string;
}

export interface PlaybackLifecycleContext {
  sessionId?: string;
  playbackRate?: number;
  loopStartSeconds?: number | null;
  loopEndSeconds?: number | null;
  reason?: string;
}

interface SessionLifecycleState {
  sequence: number;
  kind: PlaybackLifecycleKind | '';
  loaded: boolean;
  queue: Promise<void>;
}

const sessionStates = new Map<string, SessionLifecycleState>();
const MAX_SESSION_STATES = 32;

const clampMS = (seconds: number, durationMS: number): number =>
  Math.min(durationMS, Math.max(0, Math.round((Number.isFinite(seconds) ? seconds : 0) * 1000)));

const sessionState = (sessionId: string): SessionLifecycleState => {
  const existing = sessionStates.get(sessionId);
  if (existing) {
    sessionStates.delete(sessionId);
    sessionStates.set(sessionId, existing);
    return existing;
  }
  const created: SessionLifecycleState = {
    sequence: 0,
    kind: '',
    loaded: false,
    queue: Promise.resolve(),
  };
  sessionStates.set(sessionId, created);
  if (sessionStates.size > MAX_SESSION_STATES) {
    sessionStates.delete(sessionStates.keys().next().value!);
  }
  return created;
};

const loadSessionState = async (sessionId: string, state: SessionLifecycleState): Promise<void> => {
  if (state.loaded) return;
  const activity = await getPlaybackActivity(sessionId);
  state.sequence = Number.isSafeInteger(activity?.sequence) ? Number(activity?.sequence) : 0;
  state.kind = activity?.kind || '';
  state.loaded = true;
};

const recordWithIdempotentRetry = async (
  sessionId: string,
  event: Parameters<typeof recordPlaybackActivity>[1]
) => {
  try {
    return await recordPlaybackActivity(sessionId, event);
  } catch {
    return recordPlaybackActivity(sessionId, event);
  }
};

const reconcileKind = (
  requested: PlaybackLifecycleKind,
  current: PlaybackLifecycleKind | ''
): PlaybackLifecycleKind => {
  if (current === '' || current === 'stopped') return 'started';
  if (requested === 'started') return 'progress';
  return requested;
};

const isLifecycleConflict = (error: unknown): boolean =>
  error instanceof VelvetSdkError && error.code === 'activity_conflict';

export const playbackSessionIdFromSource = (source?: string): string | undefined =>
  source?.match(/\/api\/v1\/playback-sessions\/([A-Za-z0-9-]+)\//)?.[1];

export const createNormalizedPlaybackEvent = (
  kind: PlaybackLifecycleKind,
  canonicalSceneId: string,
  positionSeconds: number,
  durationSeconds: number,
  context: PlaybackLifecycleContext = {},
  sequence = 0,
  eventId = randomUUID()
): NormalizedPlaybackEvent => {
  const durationMs = Math.max(1, Math.round(durationSeconds * 1000));
  const event: NormalizedPlaybackEvent = {
    eventId,
    sequence,
    kind,
    canonicalSceneId,
    positionMs: clampMS(positionSeconds, durationMs),
    durationMs,
    playbackRate: Math.min(4, Math.max(0.25, context.playbackRate || 1)),
    reason: (context.reason || kind).slice(0, 40),
  };
  if (context.loopStartSeconds != null) {
    event.loopStartMs = clampMS(context.loopStartSeconds, durationMs);
  }
  if (context.loopEndSeconds != null) {
    event.loopEndMs = clampMS(context.loopEndSeconds, durationMs);
  }
  return event;
};

export const recordSessionPlaybackEvent = (
  requestedKind: PlaybackLifecycleKind,
  canonicalSceneId: string,
  positionSeconds: number,
  durationSeconds: number,
  context: PlaybackLifecycleContext = {}
): void => {
  if (!context.sessionId || !Number.isFinite(durationSeconds) || durationSeconds <= 0) return;
  const state = sessionState(context.sessionId);
  state.queue = state.queue
    .then(async () => {
      await loadSessionState(context.sessionId!, state);
      let event = createNormalizedPlaybackEvent(
        reconcileKind(requestedKind, state.kind),
        canonicalSceneId,
        positionSeconds,
        durationSeconds,
        context,
        state.sequence + 1
      );
      const submit = () =>
        recordWithIdempotentRetry(context.sessionId!, {
          eventId: event.eventId,
          sequence: event.sequence,
          kind: event.kind,
          positionMs: event.positionMs,
          durationMs: event.durationMs,
          playbackRate: event.playbackRate,
          loopStartMs: event.loopStartMs,
          loopEndMs: event.loopEndMs,
          reason: event.reason,
        });
      let accepted;
      try {
        accepted = await submit();
      } catch (error) {
        if (!isLifecycleConflict(error)) throw error;
        state.loaded = false;
        await loadSessionState(context.sessionId!, state);
        event = createNormalizedPlaybackEvent(
          reconcileKind(requestedKind, state.kind),
          canonicalSceneId,
          positionSeconds,
          durationSeconds,
          context,
          state.sequence + 1
        );
        accepted = await submit();
      }
      state.sequence = accepted.sequence;
      state.kind = accepted.kind;
      if (accepted.kind === 'stopped') sessionStates.delete(context.sessionId!);
    })
    .catch((error) => {
      console.warn('Playback activity could not be synchronized.', error);
    });
};

export const resetPlaybackLifecycleForTests = (): void => sessionStates.clear();
