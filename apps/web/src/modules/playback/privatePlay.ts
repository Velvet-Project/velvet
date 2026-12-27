import { accountEpoch } from '../user-data/accountState';
import {
  getSessionMode,
  ghostSeen,
  knownFor,
  SESSION_MODES,
  waitUntil,
} from '../user-data/sessionMode';

/** Taken when a scene is opened: see isPrivatePlay. */
export const privacyMark = (): number => ghostSeen;

/**
 * Whether nothing of a play is saved now: Personalization is off, or was at any moment since the
 * play's scene was opened, or the account's setting is still being read.
 */
export const isPrivatePlay = (mark?: number): boolean =>
  getSessionMode() === SESSION_MODES.GHOST ||
  (mark !== undefined && mark !== ghostSeen) ||
  (knownFor !== accountEpoch() && Date.now() < waitUntil);
