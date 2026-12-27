// Maps a headset's playback events to the resume and history writes they call for, per grant.
// HereSphere sends open (0), play (1, also seeks and speed changes), pause (2) and close (3).
import { headsetPersonalizationOn, quietly } from './headset-library.js';

export const HEADSET_EVENT = Object.freeze({ open: 0, play: 1, pause: 2, close: 3 });
// HereSphere has no field for where to start: a point this early never replaces a saved one.
export const HEADSET_RESUME_MIN_MS = 10_000;
// A play (a seek or speed change) saves the position at most this often.
export const HEADSET_PLAY_SAVE_INTERVAL_MS = 30_000;
// Writes for one grant are at least this far apart; a close writes once per play instead.
export const HEADSET_WRITE_GAP_MS = 2_000;
// History's largest watched time (ViewingHistoryInput), for a scene of unknown length.
const MAX_WATCHED_MS = 1_000_000_000;
const MAX_SESSIONS = 1_000;

/** `{ event, timeMs }` from an event body, or null. Other event codes are kept: they plan nothing. */
export function readPlaybackEvent(body) {
  const event = body?.event;
  const time = body?.time;
  if (!Number.isInteger(event)) return null;
  if (typeof time !== 'number' || !Number.isFinite(time) || time < 0) return null;
  return { event, timeMs: Math.round(time) };
}

export function createPlaybackEventPlanner({
  now = () => Date.now(),
  maxSessions = MAX_SESSIONS,
} = {}) {
  // Per grant, in use order, so the least recently used is forgotten first.
  const sessions = new Map();
  const sessionOf = (key) => {
    const known = sessions.get(key);
    if (known) sessions.delete(key);
    else if (sessions.size >= maxSessions) sessions.delete(sessions.keys().next().value);
    const session = known || {
      counted: false,
      closed: false,
      unrecorded: false,
      lastWriteAt: -Infinity,
      lastResumeAt: -Infinity,
    };
    sessions.set(key, session);
    return session;
  };

  return {
    /** The writes one event calls for, `{ history?, resume? }`; a durationMs of 0 is unknown. */
    plan(key, { event, timeMs }, durationMs) {
      if (event === HEADSET_EVENT.open) return {};
      // A code newer HereSphere builds add (buffering, for example) writes nothing.
      if (
        event !== HEADSET_EVENT.play &&
        event !== HEADSET_EVENT.pause &&
        event !== HEADSET_EVENT.close
      ) {
        return {};
      }
      const session = sessionOf(key);
      if (session.unrecorded) return {};
      const at = now();
      const closing = event === HEADSET_EVENT.close;
      if (closing ? session.closed : at - session.lastWriteAt < HEADSET_WRITE_GAP_MS) return {};
      const positionMs = Math.min(timeMs, durationMs > 0 ? durationMs : MAX_WATCHED_MS);
      const watched = (plays) => ({
        plays,
        watchedSeconds: positionMs / 1000,
        ...(durationMs > 0 ? { durationSeconds: durationMs / 1000 } : {}),
      });
      const writes = {};
      if (event === HEADSET_EVENT.play && !session.counted) writes.history = watched(1);
      if (closing && session.counted) writes.history = watched(0);
      const due =
        event !== HEADSET_EVENT.play || at - session.lastResumeAt >= HEADSET_PLAY_SAVE_INTERVAL_MS;
      if (durationMs > 0 && positionMs >= HEADSET_RESUME_MIN_MS && due) {
        writes.resume = { positionMs, durationMs };
        session.lastResumeAt = at;
      }
      if (writes.history?.plays === 1) session.counted = true;
      if (writes.history || writes.resume) session.lastWriteAt = at;
      session.closed = closing;
      return writes;
    },
    /**
     * Whether planned writes may be saved: only while the owner has personalization on. One grant is
     * one play, and a play seen with it off stays unrecorded. It is off until someone turns it on,
     * so never stored is off too. Unreadable settings save nothing now, but decide nothing for later
     * events. `request` answers a Core path with `{ status, json }`.
     */
    async mayRecord(key, request) {
      const answer = await quietly(() => request('/api/v1/user-settings/preferences'));
      const read = answer?.status >= 200 && answer.status < 300;
      const on = read && headsetPersonalizationOn(answer.json?.value);
      const neverStored =
        answer?.status === 404 && answer.json?.error?.code === 'settings_not_found';
      const session = sessionOf(key);
      if (neverStored || (read && !on)) session.unrecorded = true;
      return on && !session.unrecorded;
    },
  };
}
