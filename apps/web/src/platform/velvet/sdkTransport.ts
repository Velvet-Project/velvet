import { client } from './generated/client.gen';
import { resolveBrowserDeviceClass } from '../policy/clientPolicy';
import { parseRetryAfter } from '../http/retryAfter.js';
import type { AccountToken } from '../../modules/user-data/accountSync';
import { VelvetSdkError } from './velvetSdkError';
import {
  reportDiagnosticError,
  reportDiagnosticEvent,
} from '../../modules/diagnostics/diagnosticsSink';
import type { NetworkFailureReason } from '../../modules/diagnostics/diagnosticsLog';
import { AccountChangedError, accountEpoch } from '../../modules/user-data/accountState';

export { VelvetSdkError };

// Every user-data answer reports the account's clear generations (Velvet-Clear-Generations) and
// the account Core answered for (Velvet-Account, its account pin). The observer learns them for
// the account the request was sent for: `stamp` captures that account in the step that hands the
// request to fetch (after a bound request's ensureCurrent, with no await in between).
const CLEAR_GENERATIONS_HEADER = 'Velvet-Clear-Generations';
const ACCOUNT_HEADER = 'Velvet-Account';
let clearGenerationsStamp: (() => unknown) | null = null;
let clearGenerationsObserver:
  ((header: string, answeredFor: string | null, account: unknown) => void) | null = null;
const requestAccounts = new WeakMap<Request, unknown>();
export const observeClearGenerationHeaders = (
  stamp: () => unknown,
  observer: (header: string, answeredFor: string | null, account: unknown) => void
): void => {
  clearGenerationsStamp = stamp;
  clearGenerationsObserver = observer;
};
/** The account (pin) a response says Core answered for, or null when it names none. */
export const answeredAccount = (response: Response | undefined): string | null =>
  typeof response?.headers?.get === 'function' ? response.headers.get(ACCOUNT_HEADER) : null;

// The account epoch each request was sent in: an error it answers after the account changed is
// not this account's and never reaches a problem report.
const requestEpochs = new WeakMap<Request, number>();

const policyAwareFetch = async (
  input: Parameters<typeof fetch>[0],
  init?: RequestInit,
  onDispatch?: () => void
): Promise<Response> => {
  if (input instanceof Request) requestEpochs.set(input, accountEpoch());
  if (clearGenerationsStamp && input instanceof Request)
    requestAccounts.set(input, clearGenerationsStamp());
  const request = new Request(input, init);
  request.headers.set('Velvet-Device-Class', resolveBrowserDeviceClass());
  const pending = globalThis.fetch(request);
  onDispatch?.();
  const response = await pending;
  // Headers are authoritative even if the optional error body is truncated.
  if (response.status === 401 && typeof window !== 'undefined')
    window.dispatchEvent(new Event('velvet-account-denied'));
  return response;
};

client.setConfig({
  baseUrl: typeof window === 'undefined' ? 'http://localhost' : window.location.origin,
  credentials: 'include',
  fetch: policyAwareFetch,
});

client.interceptors.response.use((response, request) => {
  const header =
    typeof response?.headers?.get === 'function'
      ? response.headers.get(CLEAR_GENERATIONS_HEADER)
      : null;
  if (header !== null && clearGenerationsObserver) {
    try {
      clearGenerationsObserver(header, answeredAccount(response), requestAccounts.get(request));
    } catch {
      // Learning generations never fails the answer.
    }
  }
  return response;
});

/**
 * Per-request SDK options for a gated send: its fetch awaits `revalidate` (the gate's re-read of
 * shared state) as the last await, then runs the account check and `gate` in the very step that
 * hands the request to fetch. A false gate sends nothing and rejects with `refusal()`.
 */
export const gatedFetchOptions = (
  gate: (() => boolean) & { revalidate?: () => Promise<void> },
  refusal: () => Error,
  bound?: AccountBoundRequest
): { signal?: AbortSignal; fetch: typeof fetch } => ({
  ...(bound ? { signal: compatibleVelvetSignal(bound.signal) } : {}),
  fetch: async (input, init) => {
    await gate.revalidate?.();
    bound?.ensureCurrent();
    if (!gate()) throw refusal();
    return policyAwareFetch(input, init);
  },
});

/**
 * Binds one request to the account it is made for. `signal` aborts it once that account stops
 * being the current one; `ensureCurrent` throws unless it still is, and runs in the very step that
 * hands the request to fetch (no await between the check and the send). `expectedAccount` names
 * that account as Core does: a destructive request sends it, and Core refuses the request with 409
 * account_mismatch, before the user-data plugin is invoked, when the session's cookie names
 * another account by the time Core reads it. `account` is that account's token, whose clear
 * generations a write sends.
 */
export interface AccountBoundRequest {
  signal: AbortSignal;
  ensureCurrent: () => void;
  expectedAccount: () => string;
  account?: AccountToken;
}

/** The per-request SDK options that bind a request to its account (none when unbound). A
 * destructive request also sends `removalQuery(bound)`. */
export const accountBoundOptions = (
  bound?: AccountBoundRequest,
  onDispatch?: () => void
): { signal?: AbortSignal; fetch?: typeof fetch } =>
  bound
    ? {
        signal: compatibleVelvetSignal(bound.signal),
        fetch: (input, init) => {
          bound.ensureCurrent();
          return policyAwareFetch(input, init, onDispatch);
        },
      }
    : {};

/** The expectedAccount query of a destructive request bound to its account (none when unbound). */
export const removalQuery = (bound?: AccountBoundRequest): { expectedAccount?: string } =>
  bound ? { expectedAccount: bound.expectedAccount() } : {};

const readErrorEnvelope = (
  error: unknown
): { message?: string; code?: string; details?: Record<string, unknown> } | undefined => {
  if (
    typeof error === 'object' &&
    error !== null &&
    'error' in error &&
    typeof error.error === 'object' &&
    error.error !== null
  ) {
    const message =
      'message' in error.error && typeof error.error.message === 'string'
        ? error.error.message
        : undefined;
    const code =
      'code' in error && typeof error.code === 'string'
        ? error.code
        : 'code' in error.error && typeof error.error.code === 'string'
          ? error.error.code
          : undefined;
    const details =
      'details' in error.error &&
      typeof error.error.details === 'object' &&
      error.error.details !== null &&
      !Array.isArray(error.error.details)
        ? (error.error.details as Record<string, unknown>)
        : undefined;
    return { message, code, details };
  }
  return undefined;
};

// An AbortSignal may come from a different realm than the SDK's DOMException.
const isAbort = (error: unknown) =>
  typeof error === 'object' && error !== null && 'name' in error && error.name === 'AbortError';

/** Why a fetch got no HTTP answer, as far as the browser says. */
const networkFailureReason = (error: unknown): NetworkFailureReason => {
  const name = error && typeof error === 'object' && 'name' in error ? String(error.name) : '';
  if (name === 'AbortError') return 'aborted';
  if (name === 'TimeoutError') return 'timeout';
  if (typeof navigator !== 'undefined' && navigator.onLine === false) return 'offline';
  return 'other';
};

client.interceptors.error.use((error, response, request, options) => {
  // A problem report carries the route pattern (the operation's path template, never the
  // concrete path), never a message.
  const template = typeof options?.url === 'string' ? options.url : '';
  const route =
    request?.method && template.startsWith('/api/v1/')
      ? `${request.method.toUpperCase()} ${template}`
      : undefined;
  const epoch = request ? (requestEpochs.get(request) ?? -1) : -1;
  if (!response) {
    reportDiagnosticEvent(
      'api.network_failed',
      { ...(route ? { route } : {}), reason: networkFailureReason(error) },
      epoch
    );
    return error;
  }
  if (response.ok || isAbort(error)) return error;
  const envelope = readErrorEnvelope(error);
  // Recent API errors carry Core's own diagnostic id for the request, the id Core issued, so an
  // administrator can find the server's side: never an id a client chose.
  reportDiagnosticError({
    source: 'server',
    code: envelope?.code ?? `http_${response.status}`,
    status: response.status,
    requestId: response.headers.get('Velvet-Diagnostic-ID') ?? undefined,
    route,
    epoch,
  });
  const retryAfterMs = parseRetryAfter(response.headers.get('Retry-After'))?.delayMs;
  const message =
    response.status === 429 && retryAfterMs
      ? `Too many requests. Try again in ${Math.ceil(retryAfterMs / 1000)} seconds.`
      : envelope?.message;
  return new VelvetSdkError(
    message ?? 'Velvet Server could not complete the request.',
    envelope?.code,
    {
      status: response.status,
      method: request?.method ?? '',
      retryAfterMs,
    },
    envelope?.details
  );
});

export const compatibleVelvetSignal = (signal?: AbortSignal): AbortSignal | undefined => {
  // An aborted signal stops the request; it is never dropped.
  signal?.throwIfAborted();
  if (!signal || typeof window === 'undefined') return signal;
  // Only a browser whose Request rejects this signal type sends without one.
  try {
    new Request(window.location.origin, { signal });
    return signal;
  } catch {
    return undefined;
  }
};

export interface VelvetSdkResponse<T> {
  data: T;
  response: Response;
}

export const callVelvetSdkWithResponse = async <T>(
  request: () => Promise<VelvetSdkResponse<T>>
): Promise<VelvetSdkResponse<T>> => {
  try {
    return await request();
  } catch (error) {
    if (error instanceof VelvetSdkError || error instanceof AccountChangedError) throw error;
    const envelope = readErrorEnvelope(error);
    if (envelope?.message !== undefined) {
      throw new VelvetSdkError(envelope.message, envelope.code);
    }
    if (isAbort(error)) throw error;
    if (error instanceof TypeError)
      throw new Error('Velvet Server could not be reached.', { cause: error });
    if (error instanceof SyntaxError)
      throw new Error('Velvet Server returned an invalid response.', { cause: error });
    throw new Error('Velvet Server could not complete the request.', { cause: error });
  }
};

export const callVelvetSdk = async <T>(request: () => Promise<VelvetSdkResponse<T>>): Promise<T> =>
  (await callVelvetSdkWithResponse(request)).data;
