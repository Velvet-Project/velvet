export const SESSION_MODES = {
  GHOST: 'ghost',
  LOCAL: 'local',
  FOREVER: 'forever',
} as const;

export type SessionMode = (typeof SESSION_MODES)[keyof typeof SESSION_MODES];

// Counts up whenever this page sees Personalization off, also when another tab turns it off.
let ghostSeen = 0;
const see = <T>(mode: T): T => {
  if (mode === SESSION_MODES.GHOST) ghostSeen += 1;
  return mode;
};

export const getSessionMode = (): SessionMode =>
  see((localStorage.getItem('sessionMode') as SessionMode) || SESSION_MODES.LOCAL);

export const setSessionMode = (mode: SessionMode) => {
  localStorage.setItem('sessionMode', see(mode));
};

if (typeof window !== 'undefined')
  window.addEventListener('storage', ({ key, newValue }) => {
    if (key === 'sessionMode') see(newValue);
  });

/** Taken when a scene is opened: see isPrivatePlay. */
export const privacyMark = (): number =>
  getSessionMode() === SESSION_MODES.GHOST ? -1 : ghostSeen;

/** Whether Personalization is off, or was at any moment since the play's scene was opened. */
export const isPrivatePlay = (mark?: number): boolean =>
  getSessionMode() === SESSION_MODES.GHOST || (mark !== undefined && mark !== ghostSeen);
