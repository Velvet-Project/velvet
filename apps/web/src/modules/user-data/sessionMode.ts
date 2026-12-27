import { accountEpoch } from './accountState.ts';

export const SESSION_MODES = {
  GHOST: 'ghost',
  LOCAL: 'local',
  FOREVER: 'forever',
} as const;

export type SessionMode = (typeof SESSION_MODES)[keyof typeof SESSION_MODES];

// What decides whether a play is private: see playback/privatePlay.ts.
// Counts up whenever this page sees Personalization off, also when another tab turns it off.
export let ghostSeen = 0;
// The account whose own setting the stored mode is. For any other, the mode is only left over, from
// signed-out use for example: it says whether to save, but not what a play is.
export let knownFor: number | undefined;
export let waitUntil = 0;

export const getSessionMode = (): SessionMode => {
  const mode = (localStorage.getItem('sessionMode') as SessionMode) || SESSION_MODES.LOCAL;
  if (mode === SESSION_MODES.GHOST && knownFor === accountEpoch()) ghostSeen += 1;
  return mode;
};

/**
 * `pending`: false when this is the account's own setting as read, true while that is not certain.
 * Without it, a person switched.
 */
export const setSessionMode = (mode: SessionMode, pending?: boolean) => {
  // Whoever switches it on saw it off, also when that was only left over.
  if (getSessionMode() === SESSION_MODES.GHOST && pending === undefined) ghostSeen += 1;
  localStorage.setItem('sessionMode', mode);
  if (!pending) knownFor = accountEpoch();
  getSessionMode();
};

/** The account's setting is being read: saves wait for it, but not longer than this. */
export const awaitSessionMode = (milliseconds: number) => {
  waitUntil = Date.now() + milliseconds;
};

// Web's server loads this module too, and has no events.
globalThis.addEventListener?.('storage', ({ key, newValue }) => {
  // Turned off, or on again where this page knows that it was off.
  if (key === 'sessionMode' && (newValue === SESSION_MODES.GHOST || knownFor === accountEpoch()))
    ghostSeen += 1;
});
