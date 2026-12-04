/** A buffering report (down) or a step-up ask (up) about the session playing now. */
export type NetworkShiftAction = 'down' | 'up';

/** Mid-play waits that lower quality: this many within the window. */
export const BUFFERING_WAIT_COUNT = 3;
export const BUFFERING_WAIT_WINDOW_MS = 120_000;
/** Or this much waiting in total within the shorter window. */
export const BUFFERING_TOTAL_MS = 8_000;
export const BUFFERING_TOTAL_WINDOW_MS = 60_000;
/** Play this long without buffering before asking for more quality. */
export const STEP_UP_AFTER_MS = 600_000;
/** Buffering this soon after a step up steps down and ends step-ups for this playback. */
export const STEP_UP_LOCKOUT_MS = 120_000;
