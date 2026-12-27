import { accountEpoch } from '../user-data/accountState';
import {
  getSessionMode,
  ghostSeen,
  knownFor,
  SESSION_MODES,
  waitUntil,
} from '../user-data/sessionMode';

// Another tab turned it off, or on again where this page knows that it was off.
let switchedElsewhere = 0;
window.addEventListener('storage', ({ key, newValue }) => {
  if (key === 'sessionMode' && (newValue === SESSION_MODES.GHOST || knownFor === accountEpoch()))
    switchedElsewhere += 1;
});

/** Taken when a scene is opened: see isPrivatePlay. */
export const privacyMark = (): number => ghostSeen + switchedElsewhere;

/**
 * Whether nothing of a play is saved now: Personalization is off, or was at any moment since the
 * play's scene was opened, or the account's setting is still being read.
 */
export const isPrivatePlay = (mark?: number): boolean =>
  getSessionMode() === SESSION_MODES.GHOST ||
  (mark !== undefined && mark !== privacyMark()) ||
  (knownFor !== accountEpoch() && Date.now() < waitUntil);
