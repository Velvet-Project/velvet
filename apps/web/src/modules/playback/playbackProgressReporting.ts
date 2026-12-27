import type {
  PlaybackTrustReporters,
  PlaybackTrustRuntimeContext,
} from '../../utils/playbackTrust';
import {
  createPlaybackProgressStore,
  type PlaybackProgress,
} from '../../hooks/playbackProgressStore';
import { queryClient } from '../../platform/query/client';
import { queryKeys } from '../../platform/query/keys';
import { isSessionAuthenticated } from '../../platform/query/sessionAuthQueryOptions';
import { putSceneResume, type ResumeInput } from '../../platform/velvet/accountStateSdk';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import {
  AccountChangedError,
  accountCurrent,
  captureAccount,
  subscribeAccountEpoch,
  type AccountToken,
} from '../user-data/accountState';
import { accountBoundRequest, isClearingCategory } from '../user-data/clearGenerations';
import { isUnavailableUserDataResponse } from '../user-data/userDataAvailability';
import { saveBrowserProgress, saveHiddenBrowserProgress } from '../user-data/localPlaybackProgress';
import {
  flushSceneWatchProgress,
  getViewingHistoryPlayCount,
  recordSceneView,
  recordSceneWatchProgress,
  type ViewedSceneDetails,
  type ViewedSceneInput,
} from '../user-data/viewingHistory';
import { getSessionMode, isPrivatePlay, SESSION_MODES } from '../user-data/sessionMode';
import { recordSessionPlaybackEvent, type PlaybackLifecycleKind } from './playbackLifecycle';

export type { PlaybackProgress } from '../../hooks/playbackProgressStore';

export const playbackProgressStore = createPlaybackProgressStore(
  typeof window !== 'undefined' ? window : undefined
);

// A watch is complete at 90% of a known duration. Unknown/zero durations (live streams,
// metadata not loaded yet) must never mark a scene completed.
export function isPlaybackCompleted(positionSeconds: number, durationSeconds: number): boolean {
  return (
    Number.isFinite(durationSeconds) &&
    durationSeconds > 0 &&
    Number.isFinite(positionSeconds) &&
    positionSeconds >= durationSeconds * 0.9
  );
}

// Every Web session, TV mode included, reads progress and Continue from Core or this browser.
const refreshPlaybackQueries = (): void => {
  void queryClient.invalidateQueries({
    queryKey: queryKeys.playbackProgressForSource('core'),
    refetchType: 'active',
  });
  void queryClient.invalidateQueries({
    queryKey: queryKeys.continueWatchingForSource('core'),
    refetchType: 'active',
  });
};

type CachedEntityRef = { id: string; name: string };

// Scene facts the scene page already loaded. History keeps them so recommendations can score
// tags, performers, and studio without another request.
const readCachedSceneDetails = (sceneId: string): ViewedSceneDetails | undefined => {
  const scene = queryClient.getQueryData<{ title?: string; artworkUrl?: string }>(
    queryKeys.canonicalScene(sceneId)
  );
  const related = (kind: string) =>
    queryClient
      .getQueryData<CachedEntityRef[]>(queryKeys.canonicalSceneRelationships(sceneId, kind))
      ?.map(({ id, name }) => ({ id, name }));
  const performers = related('performer');
  const tags = related('tag');
  const studio = related('studio')?.[0];
  if (!scene && !performers && !tags && !studio) return undefined;
  return {
    title: scene?.title || undefined,
    thumbnailUrl: scene?.artworkUrl || undefined,
    performers,
    tags,
    studio,
  };
};

const sceneLength = (durationSeconds: number, context: PlaybackTrustRuntimeContext) =>
  context.lengthUnknown ? undefined : durationSeconds;

const recordViewingHistory = (
  record: (input: ViewedSceneInput, account: AccountToken) => boolean,
  input: Omit<ViewedSceneInput, 'details'>,
  account: AccountToken
): void => {
  try {
    if (record({ ...input, details: readCachedSceneDetails(input.sceneId) }, account)) {
      // Changed history and Watch Again membership fetches via the new batch key. Mark cached
      // batches stale for the next mount without fetching the same catalog data on progress ticks.
      void queryClient.invalidateQueries({
        queryKey: queryKeys.historySceneSummariesRoot(),
        refetchType: 'none',
      });
    }
  } catch {
    console.warn('Viewing history could not be saved locally.');
  }
};

const preservesCoreResume = (position: number, context: PlaybackTrustRuntimeContext): boolean =>
  context.keepSavedResume === true &&
  position < (context.coreResumeProtection?.earliestPosition ?? Infinity);

// The position of each scene's last save, once the server accepted it. A page that is hidden or
// left there sends nothing: another device can have gone on, and the scene can have been removed
// from Continue Watching or cleared meanwhile.
const acceptedResumes = new Map<string, ResumeInput>();
// A browser can report a paused position a little differently each time it is asked.
const SAME_POSITION_MS = 250;
const isSame = (one: ResumeInput | undefined, other: ResumeInput): boolean =>
  one?.durationMs === other.durationMs &&
  Math.abs(one.positionMs - other.positionMs) < SAME_POSITION_MS;
// The save each scene began last: an older one can be answered after it.
const lastSaves = new Map<string, ResumeInput>();
// The saves of each scene that can still reach the server: on their way, or ended without an
// answer. One of them can be stored after a later save, so that one does not count as accepted.
interface OpenSave extends ResumeInput {
  ended?: boolean;
}
const openSaves = new Map<string, OpenSave[]>();
// When playback last saved each scene's position. A page that is hidden or left repeats one that
// was not accepted, or is in doubt, only this long: enough for a save that failed just before the
// page is closed, and too short to go on watching on another device.
const savedAt = new Map<string, number>();
const RESCUE_MS = 5_000;

// A clear can refuse a write after it was prepared. The dropped position is kept nowhere.
const upsertCoreSceneResume = async (
  sceneId: string,
  positionSeconds: number,
  durationSeconds: number,
  context: PlaybackTrustRuntimeContext,
  account: AccountToken,
  onDispatch?: () => void
): Promise<boolean> => {
  if (preservesCoreResume(positionSeconds, context)) return false;
  const libraryId = context.libraryId;
  if (!libraryId || !sceneId) return false;
  if (getSessionMode() === SESSION_MODES.GHOST) return false;
  if (onDispatch ? !account.subject : !(await isSessionAuthenticated())) return false;
  if (!accountCurrent(account)) {
    console.debug('Scene resume write dropped because the account changed.');
    return true;
  }
  const durationMs = Math.max(0, Math.round(durationSeconds * 1000));
  const positionMs = Math.min(Math.max(0, Math.round(positionSeconds * 1000)), durationMs);
  const body: OpenSave = { positionMs, durationMs };
  const repeats = isSame(acceptedResumes.get(sceneId), body);
  // This clock runs on while the device sleeps. Setting it ends the time as well.
  const now = Date.now();
  if (!onDispatch || !isSame(lastSaves.get(sceneId), body)) savedAt.set(sceneId, now);
  if (onDispatch && (repeats || Math.abs(now - savedAt.get(sceneId)!) > RESCUE_MS)) {
    onDispatch();
    return true;
  }
  acceptedResumes.delete(sceneId);
  const older = openSaves.get(sceneId) ?? [];
  // Once this one is accepted, a save that ended before it began no longer raises doubt.
  const lost = older.filter(({ ended }) => ended);
  openSaves.set(sceneId, [...older, body]);
  lastSaves.set(sceneId, body);
  const answered = (saves: OpenSave[]) =>
    openSaves.set(sceneId, openSaves.get(sceneId)?.filter((save) => !saves.includes(save)) ?? []);
  try {
    const bound = accountBoundRequest(account);
    const outcome = await (onDispatch
      ? putSceneResume(libraryId, sceneId, body, bound, onDispatch)
      : putSceneResume(libraryId, sceneId, body, bound));
    if (accountCurrent(account)) {
      answered(outcome === 'saved' ? [...lost, body] : [body]);
      // Refused for a clear, a repeated position brings nothing back either.
      if (
        lastSaves.get(sceneId) === body &&
        older.every((save) => isSame(save, body)) &&
        (outcome === 'saved' || (outcome === 'dropped' && repeats))
      )
        acceptedResumes.set(sceneId, body);
    }
    return outcome === 'saved' || outcome === 'dropped';
  } catch (error) {
    body.ended = true;
    if (!accountCurrent(account) || error instanceof AccountChangedError) {
      console.debug('Scene resume write dropped because the account changed.');
      return true;
    }
    if (error instanceof VelvetSdkError && error.status && error.status < 500) answered([body]);
    if (!isUnavailableUserDataResponse(error)) {
      console.warn('Scene resume could not be synchronized.');
    }
    return false;
  }
};

// Progress lives in Velvet Core when the user-data plugin holds it, and only in this
// browser otherwise: signed out, no plugin, or Core unreachable.
const persistProgress = async (
  progress: PlaybackProgress,
  context: PlaybackTrustRuntimeContext,
  account: AccountToken
): Promise<void> => {
  playbackProgressStore.upsert(progress);
  const savedInCore = await upsertCoreSceneResume(
    progress.sceneId,
    progress.positionSeconds,
    progress.durationSeconds,
    context,
    account
  );
  if (savedInCore) return;
  try {
    await saveBrowserProgress(progress, account);
  } catch (error) {
    if (!accountCurrent(account) || error instanceof AccountChangedError) {
      console.debug('Browser progress write dropped because the account changed.');
      return;
    }
    console.warn('Playback progress could not be saved locally.');
  }
};

export function mergePlaybackProgressItems(progressItems: PlaybackProgress[]): void {
  progressItems.forEach((item) => {
    playbackProgressStore.upsert(item);
  });
  playbackProgressStore.setLastFetchTime(Date.now());
}

const accountForPosition = (context: PlaybackTrustRuntimeContext): AccountToken | null => {
  const account = captureAccount();
  const epoch = context.resumeAccountEpoch;
  return epoch === undefined || (epoch === account.epoch && account.settled) ? account : null;
};

/**
 * Every save of a play asks here, or in flushPlaybackProgressOnHide. A play that was private at any
 * moment is recorded nowhere, to its end; only its running stream still hears where it is.
 */
const accountToSaveFor = (
  kind: PlaybackLifecycleKind,
  sceneId: string,
  positionSeconds: number,
  durationSeconds: number,
  context: PlaybackTrustRuntimeContext
): AccountToken | null => {
  const account = accountForPosition(context);
  if (!account || !isPrivatePlay(context.privacyMark)) return account;
  recordSessionPlaybackEvent(kind, sceneId, positionSeconds, durationSeconds, context);
  return null;
};

export async function savePlaybackProgress(
  sceneId: string,
  positionSeconds: number,
  durationSeconds: number,
  context: PlaybackTrustRuntimeContext = {}
): Promise<void> {
  const account = accountToSaveFor('progress', sceneId, positionSeconds, durationSeconds, context);
  if (!account) return;
  await persistProgress(
    {
      sceneId,
      positionSeconds,
      durationSeconds,
      completed: isPlaybackCompleted(positionSeconds, durationSeconds),
      updatedAt: Date.now() / 1000,
    },
    context,
    account
  );
  recordSessionPlaybackEvent('progress', sceneId, positionSeconds, durationSeconds, context);
  recordViewingHistory(
    recordSceneWatchProgress,
    {
      sceneId,
      positionSeconds,
      durationSeconds: sceneLength(durationSeconds, context),
      activeWatchSeconds: context.activeWatchSeconds,
      watchSessionId: context.watchSessionId,
    },
    account
  );
  refreshPlaybackQueries();
}

export async function reportPlaybackStarted(
  sceneId: string,
  positionSeconds: number = 0,
  durationSeconds?: number,
  context: PlaybackTrustRuntimeContext = {}
): Promise<void> {
  const account = accountToSaveFor(
    'started',
    sceneId,
    positionSeconds,
    durationSeconds ?? 0,
    context
  );
  if (!account) return;
  if (durationSeconds) {
    recordSessionPlaybackEvent('started', sceneId, positionSeconds, durationSeconds, context);
    await upsertCoreSceneResume(sceneId, positionSeconds, durationSeconds, context, account);
    recordViewingHistory(
      recordSceneView,
      {
        sceneId,
        positionSeconds,
        durationSeconds: sceneLength(durationSeconds, context),
        activeWatchSeconds: context.activeWatchSeconds,
        watchSessionId: context.watchSessionId,
      },
      account
    );
  }
}

export async function reportPlaybackStopped(
  sceneId: string,
  positionSeconds: number,
  durationSeconds: number,
  context: PlaybackTrustRuntimeContext = {}
): Promise<void> {
  const account = accountToSaveFor('stopped', sceneId, positionSeconds, durationSeconds, context);
  if (!account) return;
  recordSessionPlaybackEvent('stopped', sceneId, positionSeconds, durationSeconds, context);
  recordViewingHistory(
    recordSceneWatchProgress,
    {
      sceneId,
      positionSeconds,
      durationSeconds: sceneLength(durationSeconds, context),
      activeWatchSeconds: context.activeWatchSeconds,
      watchSessionId: context.watchSessionId,
    },
    account
  );
  await persistProgress(
    {
      sceneId,
      positionSeconds,
      durationSeconds,
      completed: isPlaybackCompleted(positionSeconds, durationSeconds),
      updatedAt: Date.now() / 1000,
    },
    context,
    account
  );
  refreshPlaybackQueries();
}

/** Save a trusted position while the document can still start keepalive requests. */
export async function flushPlaybackProgressOnHide(
  sceneId: string,
  positionSeconds: number,
  durationSeconds: number,
  context: PlaybackTrustRuntimeContext
): Promise<boolean> {
  const account = accountForPosition(context);
  if (
    !account?.settled ||
    isPrivatePlay(context.privacyMark) ||
    preservesCoreResume(positionSeconds, context) ||
    isClearingCategory(account.subject, 'resume')
  )
    return false;

  const progress = {
    sceneId,
    positionSeconds,
    durationSeconds,
    completed: isPlaybackCompleted(positionSeconds, durationSeconds),
    updatedAt: Date.now() / 1000,
  };
  playbackProgressStore.upsert(progress);
  recordViewingHistory(
    flushSceneWatchProgress,
    {
      sceneId,
      positionSeconds,
      durationSeconds: sceneLength(durationSeconds, context),
      activeWatchSeconds: context.activeWatchSeconds,
      watchSessionId: context.watchSessionId,
    },
    account
  );
  return new Promise((resolve) => {
    void (async () => {
      try {
        const saved = await upsertCoreSceneResume(
          sceneId,
          positionSeconds,
          durationSeconds,
          context,
          account,
          () => resolve(true)
        );
        if (!saved && !isClearingCategory(account.subject, 'resume')) {
          await saveHiddenBrowserProgress(progress, account);
        }
      } catch (error) {
        if (!(error instanceof AccountChangedError)) {
          console.warn('Playback progress could not be saved locally.');
        }
      } finally {
        resolve(false);
      }
    })();
  });
}

export const getLocalPlayCount = (sceneId: string): number => getViewingHistoryPlayCount(sceneId);

export function createPlaybackTrustReporters(): PlaybackTrustReporters {
  return {
    saveProgress: savePlaybackProgress,
    reportStarted: reportPlaybackStarted,
    reportStopped: reportPlaybackStopped,
  };
}

export function clearPlaybackProgressCache(): void {
  playbackProgressStore.clear();
}

// A merged Continue rail and the live progress store are both private to one session.
subscribeAccountEpoch(() => {
  clearPlaybackProgressCache();
  acceptedResumes.clear();
  openSaves.clear();
  lastSaves.clear();
});
