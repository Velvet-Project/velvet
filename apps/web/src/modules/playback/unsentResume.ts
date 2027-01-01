import type { ResumeInput } from '../../platform/velvet/generated';
import { client } from '../../platform/velvet/generated/client.gen';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import { queryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';
import { accountStorageKey, knownSubjectDigest, subjectDigest } from '../user-data/accountBuckets';
import {
  accountCurrent,
  subscribeAccountEpoch,
  type AccountToken,
} from '../user-data/accountState';
import { clearGenerationsLearned, heldClearGeneration } from '../user-data/clearGenerations';
import { registerUnsentResume } from './playbackProgressReporting';

// The last position of a scene that the server may not have. It is kept in this browser, per
// account, from the start of its save until the server has accepted it, and the next visit starts
// there. Nothing is sent from here, and nothing here decides what is sent.
//
// Beside it are the positions this page knows the server may have instead. The kept position is
// used only while the server has one of those. Anything else was written by another device or tab,
// finished or cleared, and it wins.
//
// A private play is never saved (privatePlay.ts), so nothing of it comes here. A clear in this
// browser removes the account's positions (localPlaybackProgress.ts), and a sign-out removes all
// (accountBuckets.ts). They stay when a session only expires.

export const UNSENT_RESUME_LIMIT = 20;
const DAY_MS = 24 * 60 * 60_000;
export const UNSENT_RESUME_MAX_AGE_MS = 14 * DAY_MS;
/** A save that failed here can still reach the server this long afterwards. */
const LATE_ARRIVAL_MS = 10_000;
/** Server times come in whole seconds. */
const CLOCK_MARGIN_MS = 1_500;
const UNANSWERED_MS = 120_000;
const SERVER_POSITIONS_LIMIT = 20;
const SAME_POSITION_MS = 250;

/** A position the server may have: exact from a read, or a save stored in a span of its time. */
interface ServerResume extends ResumeInput {
  updatedAt?: string;
  from?: number;
  to?: number;
}
interface UnsentResume extends ResumeInput {
  libraryId: string;
  servers: ServerResume[];
  generation?: number;
  keptAt: number;
}
type Entries = Record<string, UnsentResume>;

const isResume = (value: unknown): value is ResumeInput =>
  typeof value === 'object' &&
  value !== null &&
  Number.isFinite((value as ResumeInput).positionMs) &&
  Number.isFinite((value as ResumeInput).durationMs);

// Blocked, full or damaged storage keeps nothing; playback goes on without it.
const readEntries = (key: string): Entries => {
  try {
    const stored: unknown = JSON.parse(localStorage.getItem(key) ?? '{}');
    const oldest = Date.now() - UNSENT_RESUME_MAX_AGE_MS;
    return Object.fromEntries(
      Object.entries(stored as Entries).filter(
        ([, entry]) =>
          isResume(entry) &&
          Array.isArray(entry.servers) &&
          entry.servers.every(isResume) &&
          entry.keptAt > oldest &&
          entry.keptAt < Date.now() + DAY_MS
      )
    );
  } catch {
    return {};
  }
};
const writeEntries = (key: string, entries: Entries): void => {
  const kept = Object.entries(entries)
    .sort(([, a], [, b]) => b.keptAt - a.keptAt)
    .slice(0, UNSENT_RESUME_LIMIT);
  try {
    if (kept.length) localStorage.setItem(key, JSON.stringify(Object.fromEntries(kept)));
    else localStorage.removeItem(key);
  } catch {
    // As above.
  }
};
const changeEntries = (account: AccountToken, change: (entries: Entries) => void): void => {
  const digest = account.subject && knownSubjectDigest(account.subject);
  if (!digest || !accountCurrent(account)) return;
  const key = accountStorageKey('unsentResume', digest);
  const entries = readEntries(key);
  change(entries);
  writeEntries(key, entries);
};
// Also those of an account that never comes back.
function forgetOldEntries(): void {
  try {
    for (const key of Object.keys(localStorage))
      if (key.startsWith('unsentResume')) writeEntries(key, readEntries(key));
  } catch {
    // Blocked storage holds none.
  }
}
// Another tab may have kept a later position of the scene meanwhile: that one stays.
const forget = (account: AccountToken, sceneId: string, keptAt = Infinity): void =>
  changeEntries(account, (entries) => {
    if (entries[sceneId]?.keptAt <= keptAt) delete entries[sceneId];
  });

// The server's time now, from its last answer and the page's own steady timer. That timer can
// stand still while the computer sleeps, so a time is taken when something happens, not later.
let serverOffset = NaN;
client.interceptors.response.use((response) => {
  const date = Date.parse(response?.headers?.get('Date') ?? '');
  if (date) serverOffset = date - performance.now();
  return response;
});
const serverNow = (): number => serverOffset + performance.now();

/** A save this page made, or a position it has read. */
interface Save extends ServerResume {
  order: number;
  libraryId: string;
  generation?: number;
  /** By this device's clock, but it never goes back within a page. */
  keptAt: number;
  stored?: boolean;
  /** The last save that had begun when this one ended. */
  overlaps?: number;
}
interface SceneSaves {
  /** The save that began last, until the server has it for sure. */
  last?: Save;
  /** What the server may have: `last`, and everything that was not surely replaced before it. */
  sent: Save[];
}
const scenes = new Map<string, SceneSaves>();
const savesOf = (sceneId: string): SceneSaves => {
  let saves = scenes.get(sceneId);
  if (!saves) scenes.set(sceneId, (saves = { sent: [] }));
  return saves;
};
let count = 0;
let lastKeptAt = 0;
const newSave = (
  account: AccountToken,
  libraryId: string,
  { positionMs, durationMs }: ResumeInput
): Save => ({
  positionMs,
  durationMs,
  libraryId,
  order: ++count,
  generation: heldClearGeneration(account.subject, 'resume'),
  keptAt: (lastKeptAt = Math.max(Date.now(), lastKeptAt + 1)),
  from: serverNow() - CLOCK_MARGIN_MS,
});

const keep = (account: AccountToken, sceneId: string, { last, sent }: SceneSaves): void => {
  if (!last) return;
  const older = sent.filter(({ order }) => order < last.order);
  // Those the server had for sure come last, so saves in doubt never push them out.
  const isSure = ({ stored, updatedAt }: Save) => stored === true || updatedAt !== undefined;
  const ordered = [...older.filter((save) => !isSure(save)), ...older.filter(isSure)];
  const servers = ordered
    .slice(-SERVER_POSITIONS_LIMIT)
    .map(({ positionMs, durationMs, updatedAt, from, to }) =>
      updatedAt ? { positionMs, durationMs, updatedAt } : { positionMs, durationMs, from, to }
    );
  const { positionMs, durationMs, libraryId, generation, keptAt } = last;
  // Without any position the server may have, nothing could be compared later.
  if (servers.length)
    changeEntries(account, (entries) => {
      if (!(entries[sceneId]?.keptAt > keptAt))
        entries[sceneId] = { positionMs, durationMs, libraryId, servers, generation, keptAt };
    });
};

type Outcome = 'saved' | 'unavailable' | 'dropped' | 'failed';

/** Notes one save as it begins; returns how it ends. */
export function noteResumeSave(
  account: AccountToken,
  libraryId: string,
  sceneId: string,
  position: ResumeInput
): (outcome: Outcome, error?: unknown) => void {
  const saves = savesOf(sceneId);
  const save = newSave(account, libraryId, position);
  saves.sent.push(save);
  saves.last = save;
  // The page may never hear the answer.
  keep(account, sceneId, saves);
  return (outcome, error) => {
    // A new visit, a clear or another account has ended it meanwhile.
    if (!accountCurrent(account) || !scenes.get(sceneId)?.sent.includes(save)) return;
    // A 4xx refuses the save. Anything else can hide an answer that was lost on its way back.
    const status = error instanceof VelvetSdkError ? error.status : undefined;
    const lost = outcome === 'failed' && (!status || status === 408 || status >= 500);
    save.stored = outcome === 'saved';
    save.to = serverNow() + (lost ? LATE_ARRIVAL_MS : CLOCK_MARGIN_MS);
    save.overlaps = count;
    if (!save.stored && !lost) saves.sent = saves.sent.filter((other) => other !== save);
    const { last } = saves;
    // Without an answer to the question whether the server holds user data, nothing was sent, and
    // the position is kept as after any other failure.
    const isKnown = queryClient.getQueryData(queryKeys.userDataCapability()) != null;
    if (
      save.generation !== undefined &&
      save.generation !== heldClearGeneration(account.subject, 'resume')
    ) {
      // Cleared while it was on its way: only a save that began after the clear is kept.
      saves.sent = saves.sent.filter((other) => other !== save);
      if (saves.last === save) saves.last = undefined;
      forget(account, sceneId, save.keptAt);
    } else if (outcome === 'dropped' || (outcome === 'unavailable' && isKnown)) {
      // Cleared, or the server holds no user data now: nothing is kept.
      saves.last = undefined;
      forget(account, sceneId);
    } else if (last?.stored) {
      // What ended before it began was stored before it, if at all. A pause saves its position twice.
      saves.sent = saves.sent.filter(
        (other) =>
          other === last ||
          (Math.abs(other.positionMs - last.positionMs) >= SAME_POSITION_MS &&
            !(other.overlaps! < last.order && (other.stored !== false || other.to! < last.from!)))
      );
      if (saves.sent.length > 1) return keep(account, sceneId, saves);
      saves.last = undefined;
      forget(account, sceneId, last.keptAt);
    } else keep(account, sceneId, saves);
  };
}

// A later write of the same position by another device has a later time and is not ours.
const isOneOf = (servers: ServerResume[], now: ServerResume): boolean =>
  servers.some((known) => {
    if (known.positionMs !== now.positionMs || known.durationMs !== now.durationMs) return false;
    if (known.updatedAt) return known.updatedAt === now.updatedAt;
    const at = Date.parse(now.updatedAt ?? '');
    return at >= known.from! && at <= (known.to ?? known.from! + UNANSWERED_MS);
  });

/**
 * Compares the position the server has now (null: none) with the one kept in this browser, and
 * returns the kept one, in seconds, when the server has nothing but an older save of ours.
 * `isLate` tells that playback did not wait: its own saves can have begun, and they know better.
 */
export async function newerUnsentResume(
  account: AccountToken,
  libraryId: string,
  sceneId: string,
  now: (ResumeInput & { updatedAt: string }) | null,
  isLate: () => boolean = () => false
): Promise<number | undefined> {
  if (!account.subject) return undefined;
  // The answer to this read also reports the clears it knows of.
  const [digest] = await Promise.all([subjectDigest(account.subject), clearGenerationsLearned()]);
  const saves = savesOf(sceneId);
  if (!accountCurrent(account) || (isLate() && saves.last)) return undefined;
  const entry = readEntries(accountStorageKey('unsentResume', digest))[sceneId];
  const read = now && {
    ...newSave(account, libraryId, now),
    updatedAt: now.updatedAt,
    overlaps: count,
  };
  // A generation that is not known yet says nothing. A clear also removes the position itself.
  const isKept =
    entry?.libraryId === libraryId &&
    (read?.generation ?? entry.generation) === (entry.generation ?? read?.generation) &&
    read !== null &&
    isOneOf(entry.servers, read);
  // This page's own last save goes on, whatever a read says while it is on its way.
  if (!isKept || saves.last?.keptAt !== entry.keptAt)
    Object.assign(saves, { last: undefined, sent: read ? [read] : [] });
  if (isKept) return entry.positionMs / 1000;
  forget(account, sceneId);
  return undefined;
}

registerUnsentResume(noteResumeSave);

forgetOldEntries();

subscribeAccountEpoch(() => scenes.clear());
