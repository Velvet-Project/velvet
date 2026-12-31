import { VelvetSdkError } from './sdkTransport';

/**
 * Why a playback session could not be prepared, as far as the client can tell:
 *
 * - `conversion_failed`: the server ended a remux or transcode session (409 `playback_failed`).
 * - `session_failed`: the server ended a direct session (409 `playback_failed`).
 * - `no_response`: the request never got an answer (network error), or a gateway answered 502,
 *   503 or 504 for the server.
 * - `timed_out`: the server kept answering 425 `playback_preparing` past the readiness deadline.
 * - `server_busy`: the server ended the session with 503 `playback_busy` (every encoder slot was
 *   busy), and the player's automatic new plans were spent.
 * - `unavailable`: any other refusal, such as no playable rendition.
 */
export type PlaybackFailureKind =
  | 'conversion_failed'
  | 'session_failed'
  | 'no_response'
  | 'timed_out'
  | 'server_busy'
  | 'unavailable';

export class PlaybackPreparationError extends Error {
  readonly kind: PlaybackFailureKind;
  /** The rendition whose copied picture the server refused: a conversion may still play. */
  refusedCopy?: string;

  constructor(kind: PlaybackFailureKind, options?: { cause?: unknown }) {
    // The message predates the kinds; callers that log or match it keep working.
    super('playback_unavailable', options);
    this.name = 'PlaybackPreparationError';
    this.kind = kind;
  }
}

/** A session ended with 503 `playback_busy`: the player asks for a new plan after the delay. */
export const PLAYBACK_BUSY = 'playback_busy';

/** The wait when a `playback_busy` answer carries no usable Retry-After. */
export const PLAYBACK_BUSY_DEFAULT_RETRY_MS = 30_000;

/** The longest wait a `playback_busy` Retry-After may ask for before an automatic new plan. */
export const PLAYBACK_BUSY_MAX_RETRY_MS = 60_000;

export class PlaybackServerBusyError extends PlaybackPreparationError {
  /** How long to wait before asking for a new plan. */
  readonly retryAfterMs: number;

  constructor(retryAfterMs: number) {
    super('server_busy');
    this.name = 'PlaybackServerBusyError';
    this.retryAfterMs = Math.min(Math.max(retryAfterMs, 0), PLAYBACK_BUSY_MAX_RETRY_MS);
  }
}

export const isPlaybackServerBusyError = (error: unknown): error is PlaybackServerBusyError =>
  error instanceof PlaybackServerBusyError;

const GATEWAY_STATUSES = new Set([502, 503, 504]);

/** The failure kind of an error thrown while a playback session was prepared. */
export function playbackFailureKind(error: unknown): PlaybackFailureKind {
  if (error instanceof PlaybackPreparationError) return error.kind;
  if (error instanceof VelvetSdkError) {
    return error.status !== undefined && GATEWAY_STATUSES.has(error.status)
      ? 'no_response'
      : 'unavailable';
  }
  // callVelvetSdk wraps a fetch TypeError (no answer at all) with it as the cause.
  if (error instanceof Error && error.cause instanceof TypeError) return 'no_response';
  return 'unavailable';
}
