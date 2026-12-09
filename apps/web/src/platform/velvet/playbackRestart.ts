/**
 * A playback session ends with 409 `playback_restart_required` when its GPU transcode stalled
 * after streaming began, or its software fallback failed. The player then starts a new session
 * at its current position; the server plans that one on another GPU or in software.
 */
export const PLAYBACK_RESTART_REQUIRED = 'playback_restart_required';

/**
 * Most automatic replacements of one play intent before the failure is shown instead
 * (useCanonicalPlaybackSource keeps the count; a viewer's retry resets it).
 */
export const MAX_AUTOMATIC_PLAYBACK_RESTARTS = 2;

export class PlaybackRestartRequiredError extends Error {
  constructor() {
    super(PLAYBACK_RESTART_REQUIRED);
    this.name = 'PlaybackRestartRequiredError';
  }
}

export const isPlaybackRestartRequiredError = (error: unknown): boolean =>
  error instanceof PlaybackRestartRequiredError;

const isAbort = (error: unknown) => error instanceof DOMException && error.name === 'AbortError';

/**
 * Reads why a session's master manifest is unavailable: the API error code of a 409 (or of the
 * given status), or null for any other answer. HEAD carries no body, so this is a GET; it is
 * only made after a failure.
 */
export async function playbackSessionEndedCode(
  masterManifestUrl: string,
  signal?: AbortSignal,
  status = 409
): Promise<string | null> {
  try {
    const response = await fetch(masterManifestUrl, { credentials: 'same-origin', signal });
    if (response.status !== status) return null;
    const body: unknown = await response.json();
    if (!body || typeof body !== 'object') return null;
    const record = body as { code?: unknown; error?: { code?: unknown } };
    const code = record.error?.code ?? record.code;
    return typeof code === 'string' ? code : null;
  } catch (error) {
    if (isAbort(error)) throw error;
    return null;
  }
}

export const isPlaybackRestartRequired = async (
  masterManifestUrl: string,
  signal?: AbortSignal
): Promise<boolean> =>
  (await playbackSessionEndedCode(masterManifestUrl, signal)) === PLAYBACK_RESTART_REQUIRED;

/** How long an untouched restart budget is kept for its play intent. */
const RESTART_BUDGET_TTL_MS = 10 * 60_000;

/**
 * The automatic-restart budget of one consumer of a play intent (scene and selected version):
 * the page player, the mini-player, and the VR player each have their own, so one of them
 * spending its restarts never takes the other's. It is kept per module, not per component, so a
 * route change or any other remount of the same consumer keeps it; it expires after ten minutes
 * untouched, and a viewer's retry resets it.
 */
export interface PlaybackRestartBudget {
  /** Replacement sessions this consumer created automatically for this intent. */
  count: number;
  /** New plans asked for automatically after a session ended with playback_busy. */
  busy: number;
  touched: number;
}

const budgets = new Map<string, PlaybackRestartBudget>();
const budgetKey = (intent: string, consumer: string) => `${consumer}\u0000${intent}`;

export function playbackRestartBudget(
  intent: string,
  consumer = 'player',
  now = Date.now()
): PlaybackRestartBudget {
  for (const [key, budget] of budgets) {
    if (now - budget.touched > RESTART_BUDGET_TTL_MS) budgets.delete(key);
  }
  const key = budgetKey(intent, consumer);
  let budget = budgets.get(key);
  if (!budget) {
    budget = { count: 0, busy: 0, touched: now };
    budgets.set(key, budget);
  }
  budget.touched = now;
  return budget;
}

/** A viewer's retry: this consumer starts the play intent again with a full budget. */
export function resetPlaybackRestartBudget(intent: string, consumer = 'player'): void {
  budgets.delete(budgetKey(intent, consumer));
}

/**
 * Sessions confirmed to have ended with playback_restart_required. A session id is the same
 * session for every consumer, so another player holding it follows without asking again; it
 * spends its own budget doing so.
 *
 * Once confirmed, the session is dropped from the shared cache and revoked, and its master then
 * answers playback_failed, not playback_restart_required: a player still holding it (a paused
 * mini-player) could no longer tell. So an entry a mounted player still holds is never
 * forgotten; the others expire after ten minutes, and at most MAX_ENDED_PLAYBACK_SESSIONS of
 * them are kept.
 */
const endedSessions = new Map<string, number>();
const heldSessions = new Map<string, number>();

/** Most ended sessions no player holds that are remembered; the oldest is forgotten first. */
export const MAX_ENDED_PLAYBACK_SESSIONS = 64;

function forgetEndedSessions(now: number) {
  let unheld = 0;
  for (const id of endedSessions.keys()) if (!heldSessions.has(id)) unheld += 1;
  // Insertion order is age order.
  for (const [id, at] of endedSessions) {
    if (heldSessions.has(id)) continue;
    if (now - at <= RESTART_BUDGET_TTL_MS && unheld <= MAX_ENDED_PLAYBACK_SESSIONS) break;
    endedSessions.delete(id);
    unheld -= 1;
  }
}

export function recordPlaybackSessionRestartRequired(sessionId: string, now = Date.now()): void {
  endedSessions.delete(sessionId);
  endedSessions.set(sessionId, now);
  forgetEndedSessions(now);
}

export function playbackSessionRestartRequired(sessionId: string, now = Date.now()): boolean {
  forgetEndedSessions(now);
  return endedSessions.has(sessionId);
}

/**
 * A mounted player holds the session it plays; returns the release. A held session's ended
 * entry is kept until every holder lets go.
 */
export function holdPlaybackSession(sessionId: string): () => void {
  heldSessions.set(sessionId, (heldSessions.get(sessionId) ?? 0) + 1);
  let released = false;
  return () => {
    if (released) return;
    released = true;
    const holders = (heldSessions.get(sessionId) ?? 1) - 1;
    if (holders > 0) heldSessions.set(sessionId, holders);
    else heldSessions.delete(sessionId);
  };
}

/** For tests: forget every budget and ended session. */
export function clearPlaybackRestartBudgets(): void {
  budgets.clear();
  endedSessions.clear();
  heldSessions.clear();
}

// Leave one transcode segment of headroom for a growing playlist.
const GROWING_STREAM_SEEK_MARGIN_SECONDS = 2;
const STREAM_START_TOLERANCE_SECONDS = 0.25;

export function shouldRestartPlaybackForSeek(
  target: number,
  streamStart: number,
  media: HTMLMediaElement,
  transcoded: boolean,
  playlist?: { edge: number; live: boolean }
): boolean {
  if (!Number.isFinite(target) || target < 0) return false;
  if (target < streamStart - STREAM_START_TOLERANCE_SECONDS) return true;
  if (!transcoded) return false;

  const buffered = media.buffered;
  for (let index = 0; index < buffered.length; index += 1) {
    if (target >= buffered.start(index) && target <= buffered.end(index)) return false;
  }
  if (playlist && !playlist.live) return false;
  // hls.js knows the playlist edge even when its MediaSource duration has
  // already been set to the full movie. Native HLS exposes its seekable range.
  const seekable = media.seekable;
  const edge = playlist?.edge ?? (seekable.length ? seekable.end(seekable.length - 1) : undefined);
  return edge !== undefined && target > edge + GROWING_STREAM_SEEK_MARGIN_SECONDS;
}
