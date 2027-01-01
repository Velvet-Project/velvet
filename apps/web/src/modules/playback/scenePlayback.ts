import { queryOptions } from '@tanstack/react-query';
import { readAccountQuery, type AccountKey } from '../../platform/query/accountQueries';
import { queryKeys } from '../../platform/query/keys';
import type { Chapter } from '../../utils/chapters';
import type { Funscript } from '../../utils/funscript';
import { normalizeResumeTime } from '../../utils/playbackTrust';
import type { CanonicalScene, SceneMarker } from '../../platform/velvet/canonicalScenesSdk';
import { getPlaybackSessionManifest } from '../../platform/velvet/timedActionsSdk';
import { getSceneResume, listAccountContinue } from '../../platform/velvet/accountStateSdk';
import { VelvetSdkError } from '../../platform/velvet/sdkTransport';
import { isSessionAuthenticated } from '../../platform/query/sessionAuthQueryOptions';
import {
  loadTimedActionTracks,
  selectTimedActionResources,
} from '../interactive/timedActionScripts';
import { loadWithoutReload } from '../../app/preloadErrorRecovery';
import { AccountChangedError, captureAccount, type AccountToken } from '../user-data/accountState';
import { loadLocalPlaybackProgress } from '../user-data/localPlaybackProgress';
import { isUserDataUnavailableForPrincipal } from '../user-data/userDataAvailability';

// The scene playback module answers, for one scene on one surface, what to
// play, where to start, and what travels alongside the video. Pages render its
// answer; they do not re-derive resume, layout, chapters, or timed actions.

export type ScenePlaybackSurface = 'flat' | 'xr';

export interface XRStereoLayout {
  /** Core presentation says the picture is stereo or projected, not a flat 2D frame. */
  immersive: boolean;
  /** Frame packing the native player uses when it shows one eye. */
  monoLayout: 'sbs' | 'tb';
}

type PresentationShape = { kind: string; projection: string; stereoLayout: string };

const firstPlayablePresentation = (scene: CanonicalScene): PresentationShape | undefined => {
  for (const edition of scene.editions ?? []) {
    for (const presentation of edition.presentations) {
      if (
        presentation.renditions.some((rendition) =>
          rendition.availability.some((location) => location.available)
        )
      ) {
        return presentation;
      }
    }
  }
  return scene.editions?.[0]?.presentations[0];
};

/**
 * XR frame layout comes only from Core presentation data. Scenes Core describes
 * as flat play as flat video; fix the presentation in Core rather than guessing
 * from tags here.
 */
export function xrStereoLayout(scene: CanonicalScene): XRStereoLayout {
  const presentation = firstPlayablePresentation(scene);
  if (!presentation) return { immersive: false, monoLayout: 'sbs' };
  const flat =
    presentation.kind === 'flat' &&
    presentation.projection === 'rectilinear' &&
    presentation.stereoLayout === 'mono';
  return {
    immersive: !flat,
    monoLayout: presentation.stereoLayout === 'top_bottom' ? 'tb' : 'sbs',
  };
}

/** Chapters use the selected edition's timeline when Core supplies one. */
export function sceneChapters(markers: readonly SceneMarker[], editionId?: string): Chapter[] {
  return [...markers]
    .map((marker) => {
      const timing = marker.editionTimings.find((item) => item.editionId === editionId);
      const endMs = timing ? timing.endMs : marker.endMs;
      return {
        id: marker.id,
        title: marker.title,
        startTime: (timing?.startMs ?? marker.startMs) / 1000,
        endTime: endMs === null ? undefined : endMs / 1000,
        thumbnailUrl: marker.artwork.status === 'ready' ? marker.artwork.url : undefined,
      };
    })
    .sort((left, right) => left.startTime - right.startTime || left.id.localeCompare(right.id));
}

/**
 * Where playback starts. A mini-player handoff wins because the viewer just left
 * that position; otherwise the saved resume point applies. Playback Trust owns
 * the rule for discarding a point too close to the end.
 */
export function startPositionSeconds(input: {
  handoffSeconds?: number;
  savedSeconds?: number | null;
  durationSeconds?: number;
}): number | undefined {
  const { handoffSeconds, savedSeconds, durationSeconds } = input;
  if (handoffSeconds !== undefined && handoffSeconds > 0) return handoffSeconds;
  const position = normalizeResumeTime(savedSeconds ?? undefined, durationSeconds);
  return position > 0 ? position : undefined;
}

const playbackSessionId = (source: string): string | null =>
  source.match(/\/api\/v1\/playback-sessions\/([A-Za-z0-9-]+)\/master\.m3u8(?:\?|$)/)?.[1] ?? null;

/**
 * Loads the stroke track Core attached to a playback session, as a funscript
 * for the XR haptics player. Resolves null when the session carries none.
 */
export async function loadSessionStrokeScript(
  source: string,
  signal: AbortSignal
): Promise<Funscript | null> {
  const sessionId = playbackSessionId(source);
  if (!sessionId) return null;
  const manifest = await getPlaybackSessionManifest(sessionId, signal);
  const stroke = selectTimedActionResources(
    manifest.timedActions.filter((resource) => resource.axis === 'stroke')
  );
  if (manifest.status !== 'ready' || stroke.length === 0) return null;
  const [track] = await loadTimedActionTracks(stroke.slice(0, 1), signal);
  if (!track || track.actions.length === 0) return null;
  // The session plays action `at` when media time plus the binding offset reaches it.
  return {
    actions: track.actions
      .map((action) => ({ at: action.at - track.offsetMs, pos: action.pos }))
      .filter((action) => action.at >= 0),
  };
}

/**
 * Where a playback session keeps its progress: Velvet Core, or this browser's
 * own copy. A session that could not read Core may learn its resume during playback.
 */
export type ProgressStore = 'core' | 'browser';

/**
 * What the scene page knows about the viewer's saved position, and which store
 * it came from. `none` means a read succeeded and found nothing; `unknown` means
 * the read failed or could not find out, so a position may still be saved where
 * this page cannot see it.
 */
export type SceneResumePosition =
  | { kind: 'saved'; seconds: number; store: ProgressStore }
  | { kind: 'none'; store: ProgressStore }
  | { kind: 'unknown' };

const UNKNOWN_POSITION: SceneResumePosition = { kind: 'unknown' };
const noPosition = (store: ProgressStore): SceneResumePosition => ({ kind: 'none', store });
const savedAt = (seconds: number, store: ProgressStore): SceneResumePosition => ({
  kind: 'saved',
  seconds,
  store,
});

/** Continue pages the home-rails.v1 fallback reads before it stops looking. */
export const SCENE_RESUME_CONTINUE_PAGE_LIMIT = 10;
const CONTINUE_PAGE_SIZE = 50;
/** Pauses before the second and third read attempts. */
const READ_RETRY_DELAYS_MS = [200, 400];

const browserResume = async (
  sceneId: string,
  account?: AccountToken
): Promise<SceneResumePosition> => {
  const saved = await loadLocalPlaybackProgress('Saved playback progress is unavailable.', account);
  const item = saved.find((entry) => entry.sceneId === sceneId);
  return item ? savedAt(item.positionSeconds, 'browser') : noPosition('browser');
};

/** Playback starts at the server's position when the kept one is not compared by then. */
const UNSENT_RESUME_WAIT_MS = 1_500;
/**
 * Whether a position of the scene is kept (see unsentResume.ts): also after a page that was closed
 * while it played, so another scene must not wait for it.
 */
const keepsUnsentResume = (sceneId: string): boolean => {
  try {
    return Object.keys(localStorage).some(
      (key) =>
        key.startsWith('unsentResume') &&
        localStorage.getItem(key)!.includes(JSON.stringify(sceneId))
    );
  } catch {
    return false;
  }
};

const isUpgradeRequired = (error: unknown): boolean =>
  error instanceof VelvetSdkError && error.code === 'user_data_upgrade_required';

const abortReason = (signal: AbortSignal): unknown =>
  signal.reason ?? new DOMException('The scene resume read was aborted.', 'AbortError');

// Network failures, timeouts, throttling, and server errors may pass; a refusal or a
// user-data answer (no plugin, plugin too old) will not change on a second ask.
const isTransientReadFailure = (error: unknown): boolean => {
  if (error instanceof AccountChangedError) return false;
  if (!(error instanceof VelvetSdkError)) return true;
  if (isUpgradeRequired(error) || isUserDataUnavailableForPrincipal(error)) return false;
  const status = error.status;
  return status === undefined || status === 408 || status === 429 || status >= 500;
};

const pause = (ms: number, signal: AbortSignal): Promise<void> =>
  new Promise((resolve, reject) => {
    if (signal.aborted) {
      reject(abortReason(signal));
      return;
    }
    const onAbort = () => {
      clearTimeout(timer);
      reject(abortReason(signal));
    };
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', onAbort);
      resolve();
    }, ms);
    signal.addEventListener('abort', onAbort, { once: true });
  });

const withReadRetries = async <T>(read: () => Promise<T>, signal: AbortSignal): Promise<T> => {
  for (let attempt = 0; ; attempt += 1) {
    try {
      return await read();
    } catch (error) {
      if (signal.aborted) throw abortReason(signal);
      const delay = READ_RETRY_DELAYS_MS[attempt];
      if (delay === undefined || !isTransientReadFailure(error)) throw error;
      await pause(delay, signal);
    }
  }
};

// home-rails.v1 has no per-scene read, but its Continue rail carries the same
// positions. Page through it; running out of pages without the scene means none.
const continueResume = async (
  sceneId: string,
  signal: AbortSignal,
  account?: AccountToken
): Promise<SceneResumePosition> => {
  let cursor: string | undefined;
  for (let page = 0; page < SCENE_RESUME_CONTINUE_PAGE_LIMIT; page += 1) {
    const result = await withReadRetries(
      () =>
        account
          ? listAccountContinue(signal, { cursor, limit: CONTINUE_PAGE_SIZE }, account)
          : listAccountContinue(signal, { cursor, limit: CONTINUE_PAGE_SIZE }),
      signal
    );
    const item = result.items.find((entry) => entry.scene.id === sceneId);
    if (item) return savedAt(item.positionMs / 1000, 'core');
    if (!result.nextCursor) return noPosition('core');
    cursor = result.nextCursor;
  }
  return UNKNOWN_POSITION;
};

/**
 * The saved position for one scene. Signed-in positions live in Velvet Core when
 * the user-data plugin holds them; otherwise this browser's own copy is the only
 * one. A browser answer protects any unread Core position until a later Core read
 * or a viewer-chosen position. Never rejects except when
 * `signal` aborts or the account changes: a read that fails after its
 * retries, or a fallback that cannot find out, resolves `unknown`.
 */
export async function readSceneResume(input: {
  libraryId?: string;
  sceneId: string;
  signal: AbortSignal;
  account?: AccountToken;
  coreOnly?: boolean;
}): Promise<SceneResumePosition> {
  const { libraryId, sceneId, signal, account, coreOnly = false } = input;
  try {
    if (!libraryId || (!coreOnly && !(await isSessionAuthenticated())))
      return coreOnly ? UNKNOWN_POSITION : await browserResume(sceneId, account);
    // Without it, playback starts and saves as if nothing had been kept.
    const loading = loadWithoutReload(() => import('./unsentResume')).catch(() => undefined);
    try {
      const resume = await withReadRetries(
        () =>
          account
            ? getSceneResume(libraryId, sceneId, signal, account)
            : getSceneResume(libraryId, sceneId, signal),
        signal
      );
      let late = coreOnly || !keepsUnsentResume(sceneId);
      const compared = loading.then((module) =>
        // A first read can start before this tab knows its account.
        module?.newerUnsentResume(
          account ?? captureAccount(),
          libraryId,
          sceneId,
          resume,
          () => late
        )
      );
      // Playback, and saves that wait for this read, never wait for a download without need, nor
      // for long.
      const unsent = late
        ? undefined
        : await Promise.race([
            compared,
            new Promise<undefined>((resolve) => setTimeout(resolve, UNSENT_RESUME_WAIT_MS)),
          ]);
      late = true;
      if (unsent !== undefined) return savedAt(unsent, 'core');
      return resume ? savedAt(resume.positionMs / 1000, 'core') : noPosition('core');
    } catch (error) {
      if (isUpgradeRequired(error)) return await continueResume(sceneId, signal, account);
      if (isUserDataUnavailableForPrincipal(error))
        return coreOnly ? UNKNOWN_POSITION : await browserResume(sceneId, account);
      throw error;
    }
  } catch (error) {
    if (signal.aborted) throw abortReason(signal);
    if (error instanceof AccountChangedError) throw error;
    console.warn('The saved playback position could not be read.');
    return UNKNOWN_POSITION;
  }
}

export const sceneResumeQuery = (
  account: AccountKey,
  libraryId: string | undefined,
  sceneId: string
) =>
  queryOptions({
    queryKey: queryKeys.sceneResume(account, libraryId ?? '', sceneId),
    queryFn: ({ signal }) =>
      readAccountQuery(account, (token) =>
        readSceneResume({ libraryId, sceneId, signal, account: token.settled ? token : undefined })
      ),
    // Read once per open. The player moves the position from here on.
    staleTime: Infinity,
    gcTime: 0,
    retry: false,
  });
