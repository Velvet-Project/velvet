import { useEffect, useSyncExternalStore } from 'react';
import type { ProblemReportStatus } from '../../platform/velvet/problemReportsSdk';
import { captureAccount, type AccountToken } from '../user-data/accountState';
import { onProblemReportAccountRetired } from './problemReportAccount';

// Apart from the request below: the build counts `import(file).then(request)` as loading the file,
// and a file that cannot load reloads the page.
const loadSdk = () => import('../../platform/velvet/problemReportsSdk');

/**
 * Opening the problem report sheet from anywhere: Settings → Help and the player's
 * error screen. The sheet itself loads only when opened, and belongs to the account signed in
 * when it was opened (captured here, synchronously).
 */
export const OPEN_PROBLEM_REPORT_EVENT = 'velvet:open-problem-report';

export type ProblemReportOrigin = 'settings' | 'player_error';

export interface OpenProblemReportDetail {
  origin: ProblemReportOrigin;
  account: AccountToken;
}

export function openProblemReport(origin: ProblemReportOrigin): void {
  const account = captureAccount();
  if (!account.subject || !account.settled) return;
  window.dispatchEvent(
    new CustomEvent<OpenProblemReportDetail>(OPEN_PROBLEM_REPORT_EVENT, {
      detail: { origin, account },
    })
  );
}

// Whether this sign-in may send a report: read once per account and shared by every entry point.
// A small store rather than a query, so an entry point works wherever it renders (a player's error
// screen included) and the status is read only when an entry point is shown. It is keyed by the
// account and its epoch, and dropped whenever the account changes.
const STALE_MS = 5 * 60_000;
let status: ProblemReportStatus | null = null;
let statusFor: string | null = null;
let readAt = 0;
let reading: Promise<void> | null = null;
// Moves with every reset, so a read still in flight when the account changed never lands.
let generation = 0;
const listeners = new Set<() => void>();

const notify = () => listeners.forEach((listener) => listener());
const keyOf = (account: AccountToken) =>
  account.subject && account.settled ? `${account.epoch}:${account.subject}` : null;

/** Reads the status again for the account signed in now. */
export function refreshProblemReportStatus(): Promise<void> {
  const account = captureAccount();
  const key = keyOf(account);
  // Nobody signed in reads nothing; the account's retirement already dropped what it had.
  if (!key) return Promise.resolve();
  if (reading) return reading;
  const started = generation;
  const current = loadSdk()
    .then((sdk) => sdk.readProblemReportStatus(account))
    .then((value) => {
      // An answer for an account that is no longer signed in teaches nothing.
      if (started !== generation || keyOf(captureAccount()) !== key) return;
      status = value;
      statusFor = key;
    })
    .catch(() => {
      // Unknown status offers nothing.
      if (started === generation && statusFor === key) status = null;
    })
    .finally(() => {
      if (started !== generation) return;
      readAt = Date.now();
      if (reading === current) reading = null;
      notify();
    });
  reading = current;
  return current;
}

const subscribe = (listener: () => void) => {
  listeners.add(listener);
  return () => {
    listeners.delete(listener);
  };
};

const snapshot = (): ProblemReportStatus | null =>
  status && statusFor === keyOf(captureAccount()) ? status : null;

/** The status for the account signed in now, or null while it is unknown. */
export function useProblemReportStatus(): ProblemReportStatus | null {
  const value = useSyncExternalStore(subscribe, snapshot, () => null);
  // A reset (an account change) moves the generation even while the status was unknown, so an
  // entry point reads again for the new account without waiting to be shown again.
  const version = useSyncExternalStore(
    subscribe,
    () => generation,
    () => 0
  );
  useEffect(() => {
    const key = keyOf(captureAccount());
    if (!reading && (statusFor !== key || Date.now() - readAt > STALE_MS))
      void refreshProblemReportStatus();
  }, [value, version]);
  return value;
}

/** True only once the server reports problem reports enabled for this sign-in. */
export const useProblemReportsEnabled = (): boolean => useProblemReportStatus()?.enabled === true;

/** Forgets the status: on every account change, and in tests. */
export function resetProblemReportStatus(): void {
  generation++;
  status = null;
  statusFor = null;
  readAt = 0;
  reading = null;
  notify();
}

onProblemReportAccountRetired(resetProblemReportStatus);

/** The screenshot code: its own chunk, which the host fetches beside the sheet's. */
export const loadScreenshot = () => import('./screenshot');
