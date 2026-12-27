import { queryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import { personalizationPinRequiredFor } from '../../utils/personalizationLock';
import {
  learnPersonalizationPinRequired,
  loadPreferencesFromCore,
  settingFailure,
} from '../../utils/userPreferences';
import { knownSubjectDigest } from '../user-data/accountBuckets';
import {
  accountCurrent,
  captureAccount,
  serverHoldsNoUserData,
  subscribeAccountEpoch,
} from '../user-data/accountState';
import { knownFor, waitUntil } from '../user-data/sessionMode';

// The server can refuse to say whether Personalization is on. While a player is open, its setting is
// then asked for again: this long after the last answer, and never sooner than the server allows.
const GAPS_MS = [2_000, 5_000, 10_000, 20_000, 40_000, 60_000];
const CHECK_MS = 1_000;

const players = new Set<() => void>();
let timer: ReturnType<typeof setInterval> | undefined;
let epoch = -1;
let asked = 0;
let answeredAt = 0;
// The account the open question is for. One that never returns does not hold up the next account.
let asking = -1;

const allowedAt = (error: unknown, failedAt: number): number =>
  failedAt + ((error instanceof VelvetSdkError && error.retryAfterMs) || 0);

const ask = async () => {
  const account = captureAccount();
  asking = account.epoch;
  asked += 1;
  try {
    // What the server holds is kept for a while. Only a refusal is dropped, never an answer.
    const held = queryKeys.userDataCapability();
    if (queryClient.getQueryData(held) !== true && !serverHoldsNoUserData())
      await Promise.all(
        [held, queryKeys.userDataStatus()].map((queryKey) =>
          queryClient.invalidateQueries({ queryKey, exact: true, refetchType: 'none' })
        )
      );
    const digest = knownSubjectDigest(account.subject!);
    await Promise.all([
      loadPreferencesFromCore(false),
      digest && personalizationPinRequiredFor(digest) === null
        ? learnPersonalizationPinRequired(account).catch(() => undefined)
        : undefined,
    ]);
  } finally {
    if (accountCurrent(account)) {
      asking = -1;
      answeredAt = Date.now();
    }
  }
};

const check = () => {
  const account = captureAccount();
  if (account.epoch !== epoch) {
    epoch = account.epoch;
    asked = 0;
    answeredAt = 0;
  }
  if (knownFor === account.epoch) {
    clearInterval(timer);
    timer = undefined;
    players.forEach((known) => known());
    return;
  }
  if (!account.settled || !account.subject || asking === epoch || !navigator.onLine) return;
  const status = queryClient.getQueryState(queryKeys.userDataStatus());
  const next = Math.max(
    // The end of the last read that saves waited for, or of the last question.
    Math.max(waitUntil, answeredAt) + GAPS_MS[Math.min(asked, GAPS_MS.length - 1)],
    allowedAt(status?.error, status?.errorUpdatedAt ?? 0),
    allowedAt(settingFailure?.error, settingFailure?.at ?? 0)
  );
  if (Date.now() >= next) void ask();
};

const start = () => {
  if (players.size) timer ??= setInterval(check, CHECK_MS);
};
// A player can stay open while another account signs in.
subscribeAccountEpoch(start);

/** A player is open. `known` is called once the account's setting is certain. */
export const awaitSetting = (known: () => void): (() => void) => {
  players.add(known);
  start();
  return () => {
    players.delete(known);
    if (players.size) return;
    clearInterval(timer);
    timer = undefined;
  };
};
