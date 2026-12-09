import { setDiagnosticsSink } from './diagnosticsSink';
import {
  attributableToCurrentAccount,
  onProblemReportAccountRetired,
} from './problemReportAccount';

/**
 * The in-memory diagnostics rings a problem report reads. Only structured entries
 * are kept: an event code from the shared closed list (DIAGNOSTIC_EVENTS) with
 * its own typed fields, never a message. Console output is only counted; an unhandled error keeps
 * only its class name, from a known list. Everything lives in this tab's memory and is lost when
 * the tab closes. Nothing here is ever sent by itself: only a person pressing Send in the report
 * sheet sends anything, and only to their own server.
 *
 * The rings belong to the account signed in now: they are cleared whenever it changes, and output
 * that cannot be attributed to it (before the account is known, from work started for an earlier
 * account, or just after a change) is never written.
 */

export type DiagnosticLevel = 'debug' | 'info' | 'warn' | 'error';
/**
 * The shared schema's event list (fixtures/problem-report-schema.json), version 2: each event's
 * source and level. Declared here rather than imported, so the schema and its lists load with the
 * report sheet, never with the rings; a test holds the two equal.
 */
export const EVENTS_VERSION = 2;
export const DIAGNOSTIC_EVENTS = {
  'api.request_failed': { source: 'api', level: 'error' },
  'api.network_failed': { source: 'api', level: 'error' },
  'playback.session_started': { source: 'playback', level: 'info' },
  'playback.start_failed': { source: 'playback', level: 'error' },
  'player.media_error': { source: 'player', level: 'error' },
  'player.recovery_started': { source: 'player', level: 'warn' },
  'player.recovery_failed': { source: 'player', level: 'error' },
  'app.uncaught_error': { source: 'app', level: 'error' },
  'app.unhandled_rejection': { source: 'app', level: 'error' },
  'console.warning': { source: 'console', level: 'warn' },
  'console.error': { source: 'console', level: 'error' },
  'network.offline': { source: 'network', level: 'warn' },
  'network.online': { source: 'network', level: 'info' },
} as const satisfies Record<string, { source: string; level: DiagnosticLevel }>;
export type DiagnosticEventName = keyof typeof DIAGNOSTIC_EVENTS;
export type PlaybackFailureReason =
  | 'conversion_failed'
  | 'no_response'
  | 'server_busy'
  | 'session_failed'
  | 'timed_out'
  | 'unavailable';
export type MediaErrorName = 'aborted' | 'decode' | 'network' | 'src_not_supported' | 'unknown';
export type NetworkFailureReason =
  'aborted' | 'dns' | 'offline' | 'other' | 'refused' | 'timeout' | 'tls';

/** Each event's own typed fields (the shared schema's; a test holds the two together). */
export interface DiagnosticEventFields {
  'api.request_failed': { status?: number; code?: string; route?: string; requestId?: string };
  'api.network_failed': { route?: string; reason: NetworkFailureReason };
  'playback.session_started': { intent?: string };
  'playback.start_failed': { reason: PlaybackFailureReason };
  'player.media_error': { mediaError: MediaErrorName; provider: 'hls' | 'native' };
  'player.recovery_started': Record<string, never>;
  'player.recovery_failed': Record<string, never>;
  'app.uncaught_error': { errorClass: string };
  'app.unhandled_rejection': { errorClass: string };
  'console.warning': { count: number };
  'console.error': { count: number };
  'network.offline': Record<string, never>;
  'network.online': Record<string, never>;
}

export interface DiagnosticLogEntry {
  time: string;
  level: DiagnosticLevel;
  source: string;
  event: DiagnosticEventName;
  fields: Record<string, string | number | boolean>;
}

export type DiagnosticErrorSource = 'server' | 'player' | 'app';

export interface DiagnosticError {
  time: string;
  source: DiagnosticErrorSource;
  code: string;
  status?: number;
  route?: string;
  requestId?: string;
  errorClass?: string;
}

export interface PlaybackSessionNote {
  sessionId: string;
  sceneId: string;
  renditionId?: string;
  intent?: string;
  startedAt: string;
}

export interface PlaybackStateNote {
  sessionId?: string;
  sceneId?: string;
  renditionId?: string;
  positionMs?: number;
  playerState?: string;
  lastError?: string;
}

const LOG_CAPACITY = 2000;
const LOG_WINDOW_MS = 15 * 60_000;
const ERROR_CAPACITY = 50;
const SESSION_CAPACITY = 5;
// Operational bounds, as the shared schema's (none reaches 2^24, an address's size).
const MAX_COUNT = 1000;
const MAX_POSITION_MS = 2 ** 24 - 1;
const CODE = /^[a-z][a-z0-9_]{0,63}$/;
const REQUEST_ID = /^[A-Za-z0-9-]{8,64}$/;
// The method and the operation's path template, never a concrete path.
const ROUTE =
  /^(GET|HEAD|POST|PUT|PATCH|DELETE) \/api\/v1(\/([a-z0-9][a-z0-9._-]{0,63}|\{[A-Za-z][A-Za-z0-9_]{0,63}\}))*\/?$/;
const PLAYER_CODES = new Set<string>([
  'conversion_failed',
  'no_response',
  'server_busy',
  'session_failed',
  'timed_out',
  'unavailable',
]);
/** The error class names an unhandled error keeps; any other is "other". */
const ERROR_CLASSES = new Set([
  'AbortError',
  'AggregateError',
  'DataError',
  'EvalError',
  'InvalidStateError',
  'NetworkError',
  'NotAllowedError',
  'NotFoundError',
  'NotSupportedError',
  'QuotaExceededError',
  'RangeError',
  'ReferenceError',
  'SecurityError',
  'SyntaxError',
  'TimeoutError',
  'TypeError',
  'URIError',
]);

const logs: DiagnosticLogEntry[] = [];
const errors: DiagnosticError[] = [];
const sessions: PlaybackSessionNote[] = [];
let playback: PlaybackStateNote = {};
let dropped = 0;

function prune(now: number) {
  const cutoff = now - LOG_WINDOW_MS;
  let stale = 0;
  while (stale < logs.length && Date.parse(logs[stale].time) < cutoff) stale++;
  if (stale > 0) logs.splice(0, stale);
}

/** The class name an error keeps: one from the known list, else "other". Never its message. */
export function errorClassOf(value: unknown): string {
  try {
    const name =
      value && typeof value === 'object' && 'name' in value
        ? (value as { name: unknown }).name
        : '';
    return typeof name === 'string' && ERROR_CLASSES.has(name) ? name : 'other';
  } catch {
    // A hostile getter counts as none.
    return 'other';
  }
}

/** Only typed values of the shapes the schema holds; anything else is left out here already. */
function typedFields(fields: Record<string, unknown>): DiagnosticLogEntry['fields'] {
  const result: DiagnosticLogEntry['fields'] = {};
  for (const [key, value] of Object.entries(fields)) {
    if (typeof value === 'number' ? Number.isFinite(value) : typeof value === 'boolean')
      result[key] = value as number | boolean;
    else if (typeof value === 'string') {
      const valid =
        key === 'requestId'
          ? REQUEST_ID.test(value)
          : key === 'route'
            ? ROUTE.test(value)
            : CODE.test(value) || /^[A-Z][A-Za-z]{0,63}$/.test(value);
      if (valid) result[key] = value;
    }
  }
  return result;
}

/**
 * The typed logging facade: an event code from the closed list and its own typed fields. There is
 * no message: a value goes into a field the event defines, or nowhere.
 */
export function logDiagnosticEvent<E extends DiagnosticEventName>(
  event: E,
  fields: DiagnosticEventFields[E],
  epoch?: number
): void {
  try {
    if (!attributableToCurrentAccount(epoch)) return;
    const definition = DIAGNOSTIC_EVENTS[event];
    if (!definition) return;
    const now = Date.now();
    prune(now);
    if (logs.length >= LOG_CAPACITY) {
      logs.shift();
      dropped++;
    }
    logs.push({
      time: new Date(now).toISOString(),
      level: definition.level as DiagnosticLevel,
      source: definition.source,
      event,
      fields: typedFields(fields as Record<string, unknown>),
    });
  } catch {
    // Diagnostics never break the app.
  }
}

/**
 * Counts a console warning or error: the latest entry of the same kind within the same minute
 * counts one more, else a new entry starts. What was written is never kept.
 */
function countConsole(event: 'console.warning' | 'console.error'): void {
  try {
    if (!attributableToCurrentAccount(undefined)) return;
    const now = Date.now();
    prune(now);
    const minute = new Date(now).toISOString().slice(0, 16);
    const last = logs[logs.length - 1];
    if (last && last.event === event && last.time.slice(0, 16) === minute) {
      last.fields.count = Math.min(MAX_COUNT, Number(last.fields.count) + 1);
      return;
    }
    logDiagnosticEvent(event, { count: 1 });
  } catch {
    // Diagnostics never break the app.
  }
}

export interface DiagnosticErrorInput {
  source: DiagnosticErrorSource;
  code: string;
  status?: number;
  route?: string;
  requestId?: string;
  errorClass?: string;
  epoch?: number;
}

/** Records an error a person might report: an API answer, a playback failure, an app exception. */
export function recordDiagnosticError(input: DiagnosticErrorInput): void {
  try {
    if (!attributableToCurrentAccount(input.epoch)) return;
    const code =
      input.source === 'player'
        ? PLAYER_CODES.has(input.code)
          ? input.code
          : null
        : input.source === 'app'
          ? input.code === 'uncaught_error' || input.code === 'unhandled_rejection'
            ? input.code
            : null
          : CODE.test(input.code)
            ? input.code
            : null;
    if (code === null) return;
    const status =
      typeof input.status === 'number' &&
      Number.isInteger(input.status) &&
      input.status >= 100 &&
      input.status <= 599
        ? input.status
        : undefined;
    const route = input.route && ROUTE.test(input.route) ? input.route : undefined;
    const requestId =
      input.requestId && REQUEST_ID.test(input.requestId) ? input.requestId : undefined;
    const errorClass = input.errorClass ? errorClassOf({ name: input.errorClass }) : undefined;
    if (errors.length >= ERROR_CAPACITY) errors.shift();
    errors.push({
      time: new Date().toISOString(),
      source: input.source,
      code,
      ...(status !== undefined ? { status } : {}),
      ...(route ? { route } : {}),
      ...(requestId ? { requestId } : {}),
      ...(errorClass ? { errorClass } : {}),
    });
    if (input.source === 'server')
      logDiagnosticEvent(
        'api.request_failed',
        {
          code,
          ...(status !== undefined ? { status } : {}),
          ...(route ? { route } : {}),
          ...(requestId ? { requestId } : {}),
        },
        input.epoch
      );
    else if (input.source === 'player')
      logDiagnosticEvent(
        'playback.start_failed',
        { reason: code as PlaybackFailureReason },
        input.epoch
      );
    else
      logDiagnosticEvent(
        code === 'uncaught_error' ? 'app.uncaught_error' : 'app.unhandled_rejection',
        { errorClass: errorClass ?? 'other' },
        input.epoch
      );
  } catch {
    // Diagnostics never break the app.
  }
}

const UUID = /^[0-9A-Fa-f]{8}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{4}-[0-9A-Fa-f]{12}$/;
const INTENTS = new Set(['direct', 'remux', 'transcode']);

/** Notes a playback session the app started: ids only, never a title. */
export function notePlaybackSession(
  input: Omit<PlaybackSessionNote, 'startedAt'> & { epoch?: number }
): void {
  if (!attributableToCurrentAccount(input.epoch)) return;
  if (!UUID.test(input.sessionId)) return;
  const intent = input.intent && INTENTS.has(input.intent) ? input.intent : undefined;
  const note: PlaybackSessionNote = {
    sessionId: input.sessionId,
    sceneId: input.sceneId,
    ...(input.renditionId ? { renditionId: input.renditionId } : {}),
    ...(intent ? { intent } : {}),
    startedAt: new Date().toISOString(),
  };
  const existing = sessions.findIndex((item) => item.sessionId === note.sessionId);
  if (existing >= 0) sessions.splice(existing, 1);
  sessions.push(note);
  if (sessions.length > SESSION_CAPACITY) sessions.shift();
  playback = {
    ...playback,
    sessionId: note.sessionId,
    sceneId: note.sceneId,
    renditionId: note.renditionId,
  };
  logDiagnosticEvent('playback.session_started', intent ? { intent } : {}, input.epoch);
}

/** Updates what the player is doing now (state, position, last error code). */
export function notePlaybackState(input: PlaybackStateNote & { epoch?: number }): void {
  if (!attributableToCurrentAccount(input.epoch)) return;
  const state: PlaybackStateNote & { epoch?: number } = { ...input };
  delete state.epoch;
  if (state.lastError !== undefined && !CODE.test(state.lastError)) delete state.lastError;
  if (
    state.positionMs !== undefined &&
    !(
      Number.isInteger(state.positionMs) &&
      state.positionMs >= 0 &&
      state.positionMs <= MAX_POSITION_MS
    )
  )
    delete state.positionMs;
  playback = { ...playback, ...state };
}

let installed = false;

/**
 * Counts console warnings and errors, keeps uncaught errors' class names, and notes the network
 * going on and off line. The console itself is untouched. Call once, early.
 */
export function installDiagnosticsCapture(): void {
  if (installed || typeof window === 'undefined') return;
  installed = true;
  setDiagnosticsSink({
    recordDiagnosticError,
    notePlaybackSession,
    notePlaybackState,
    logDiagnosticEvent,
  });
  onProblemReportAccountRetired(resetDiagnostics);
  const original = { warn: console.warn.bind(console), error: console.error.bind(console) };
  console.warn = (...args: unknown[]) => {
    countConsole('console.warning');
    original.warn(...args);
  };
  console.error = (...args: unknown[]) => {
    countConsole('console.error');
    original.error(...args);
  };
  window.addEventListener('error', (event) => {
    recordDiagnosticError({
      source: 'app',
      code: 'uncaught_error',
      errorClass: errorClassOf(event.error),
    });
  });
  window.addEventListener('unhandledrejection', (event) => {
    recordDiagnosticError({
      source: 'app',
      code: 'unhandled_rejection',
      errorClass: errorClassOf(event.reason),
    });
  });
  window.addEventListener('offline', () => logDiagnosticEvent('network.offline', {}));
  window.addEventListener('online', () => logDiagnosticEvent('network.online', {}));
}

/** The last 15 minutes of log entries (at most 2,000), oldest first. */
export function snapshotLogs(): {
  eventsVersion: number;
  entries: DiagnosticLogEntry[];
  droppedEntries: number;
  windowMinutes: number;
} {
  prune(Date.now());
  return {
    eventsVersion: EVENTS_VERSION,
    entries: logs.map((entry) => ({ ...entry, fields: { ...entry.fields } })),
    droppedEntries: Math.min(dropped, LOG_CAPACITY),
    windowMinutes: 15,
  };
}

/** The last 50 errors, oldest first. */
export function snapshotErrors(): { entries: DiagnosticError[] } {
  return { entries: errors.map((entry) => ({ ...entry })) };
}

/** The current playback state and the recent sessions, ids only. */
export function snapshotPlayback(): {
  current: PlaybackStateNote;
  recentSessions: PlaybackSessionNote[];
} {
  return { current: { ...playback }, recentSessions: sessions.map((item) => ({ ...item })) };
}

/** Clears every ring: on every account change, sign-out and account denial, and in tests. */
export function resetDiagnostics(): void {
  logs.length = 0;
  errors.length = 0;
  sessions.length = 0;
  playback = {};
  dropped = 0;
}
