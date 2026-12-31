import { registerPlaybackCleanup } from './playbackCleanup';
import { playbackTimer } from '../performance/playbackTiming';
import { activateReadyManifest, clearReadyManifests, hasReadyVodManifest } from './readyManifest';
import { playsFullVRFrame } from './presentationSpecs';
import { isCanonicalSceneId } from './canonicalSceneQueries';
import {
  isCanonicalPlaybackReady,
  resolveCanonicalPlayback,
  resolveCanonicalSceneAlias,
  revokeCanonicalPlayback,
  type PlaybackPlan,
  type PlaybackPlanRequest,
} from './canonicalScenesSdk';
import { PlaybackPreparationError, isPlaybackServerBusyError } from './playbackPreparation';
import { PLAYBACK_FAILED } from './playbackRestart';
import {
  reportDiagnosticError,
  reportPlaybackSession,
  reportPlaybackState,
} from '../../modules/diagnostics/diagnosticsSink';
import { accountEpoch } from '../../modules/user-data/accountState';

const IDLE_MS = 30_000;
// Allow one local revocation round trip, without blocking on a slow gateway.
const VR_SWITCH_WAIT_MS = 350;
const MAX_REUSE_AGE_MS = 5 * 60_000;
const entries = new Set<Entry>();
let idle: Entry | undefined;
let intentVersion = 0;
const revocations = new Set<Promise<void>>();
/**
 * A viewer's retry waits this long for the sessions it replaces to be revoked before it asks for
 * a new one, so the server never holds both. A creation request that never answers cannot be
 * revoked until it does; its revocation still follows the answer, so the wait is bounded.
 */
const REPLACE_WAIT_MS = 3_000;

interface Entry {
  sceneId: string;
  request: PlaybackPlanRequest;
  created: number;
  controller: AbortController;
  plan?: PlaybackPlan;
  available?: boolean;
  revalidation?: Promise<boolean>;
  invalid?: boolean;
  creation: Promise<PlaybackPlan>;
  disposal?: Promise<void>;
  ready: Promise<PlaybackPlan>;
  users: number;
  timer?: ReturnType<typeof setTimeout>;
  /** The VR transcode is preparing or the manifest answered 425. */
  preparing?: boolean;
  /** Told once when a plan is preparing. */
  watchers: Set<(plan: PlaybackPlan) => void>;
}

const revoke = (id: string) => revokeCanonicalPlayback(id).catch(() => undefined);

function discard(entry: Entry) {
  if (entry.disposal) return entry.disposal;
  entries.delete(entry);
  if (idle === entry) idle = undefined;
  clearTimeout(entry.timer);
  entry.controller.abort();
  entry.disposal = entry.plan
    ? revoke(entry.plan.sessionId)
    : entry.creation.then((plan) => revoke(plan.sessionId)).catch(() => undefined);
  const disposal = entry.disposal;
  revocations.add(disposal);
  void disposal.then(() => revocations.delete(disposal));
  return disposal;
}

function retainIdle(entry: Entry) {
  if (idle && idle !== entry) discard(idle);
  idle = entry;
  clearTimeout(entry.timer);
  entry.timer = setTimeout(() => discard(entry), IDLE_MS);
}

function delay(ms: number, signal: AbortSignal): Promise<void> {
  return new Promise((resolve, reject) => {
    signal.throwIfAborted();
    const abort = () => {
      clearTimeout(timer);
      reject(signal.reason);
    };
    const timer = setTimeout(() => {
      signal.removeEventListener('abort', abort);
      resolve();
    }, ms);
    signal.addEventListener('abort', abort, { once: true });
  });
}

/** Resolves once every promise settled, or after ms, whichever comes first. */
function settleWithin(promises: Promise<unknown>[], ms: number): Promise<void> {
  if (promises.length === 0) return Promise.resolve();
  return new Promise((resolve) => {
    const timer = setTimeout(resolve, ms);
    void Promise.allSettled(promises).then(() => {
      clearTimeout(timer);
      resolve();
    });
  });
}

/**
 * How long to wait before the next readiness check (ms) when the server answered at once (it does
 * not hold answers). Most sessions are ready within a second or two, so the first second is checked
 * closely; long conversions are checked less often.
 */
/** An answer that took this long was held by the server, so the next check needs no pause. */
const HELD_ANSWER_MS = 1_000;

export const readinessPollDelay = (polls: number): number =>
  polls < 10 ? 100 : polls < 26 ? 250 : 1_000;

function create(sceneId: string, request: PlaybackPlanRequest): Entry {
  const entry: Entry = {
    sceneId,
    request,
    created: Date.now(),
    controller: new AbortController(),
    users: 0,
    watchers: new Set(),
    creation: undefined as unknown as Promise<PlaybackPlan>,
    ready: undefined as unknown as Promise<PlaybackPlan>,
  };
  entries.add(entry);
  const signal = entry.controller.signal;
  entry.creation = (async () => {
    // An incompatible VR stream cannot be reused. Give its decoder a
    // chance to exit before the new plan falls back to software decoding.
    if (
      idle &&
      playsFullVRFrame(idle.plan?.presentation) &&
      (idle.sceneId !== sceneId || (idle.plan && !matches(idle.plan, request)))
    ) {
      await settleWithin([discard(idle)], VR_SWITCH_WAIT_MS);
    }
    const canonicalId = isCanonicalSceneId(sceneId)
      ? sceneId
      : await resolveCanonicalSceneAlias('stash', sceneId, signal);
    // Keep the POST response so a late-created session can still be revoked.
    signal.throwIfAborted();
    return resolveCanonicalPlayback(canonicalId, request);
  })();
  entry.ready = entry.creation
    .then(async (plan) => {
      entry.plan = plan;
      signal.throwIfAborted();
      // A transcode is already preparing. Hold the first manifest request
      // instead of spending a round trip and a polling delay on a 425.
      const transcoding = plan.intent === 'transcode';
      const preparing = () => {
        if (entry.preparing) return;
        entry.preparing = true;
        for (const watcher of entry.watchers) watcher(plan);
      };
      if (transcoding) preparing();
      const deadline = Date.now() + 120_000;
      let polls = 0;
      while (Date.now() < deadline) {
        let ready: boolean;
        const asked = Date.now();
        try {
          ready = await isCanonicalPlaybackReady(plan.masterManifestUrl, signal, {
            wait: transcoding || polls > 0,
            reuseMaster: true,
          });
        } catch (error) {
          // The server ended a session it was converting: the file could not be converted.
          if (error instanceof PlaybackPreparationError && error.kind === 'session_failed') {
            const failed =
              plan.intent === 'direct'
                ? error
                : new PlaybackPreparationError('conversion_failed', { cause: error });
            if (error.cause === PLAYBACK_FAILED && plan.streamPlan?.video?.action === 'copy')
              failed.refusedCopy = plan.rendition?.id;
            throw failed;
          }
          throw error;
        }
        if (ready) {
          signal.throwIfAborted();
          if (hasReadyVodManifest(plan.masterManifestUrl)) vodPlans.add(plan);
          entry.available = true;
          entry.watchers.clear();
          return plan;
        }
        preparing();
        // A server that held the answer until its own deadline is asked again at once.
        const held = Date.now() - asked >= HELD_ANSWER_MS;
        polls += 1;
        if (!held) await delay(readinessPollDelay(polls - 1), signal);
      }
      throw new PlaybackPreparationError('timed_out');
    })
    .catch((error: unknown) => {
      entry.watchers.clear();
      if (!signal.aborted) discard(entry);
      throw error;
    });
  // Speculation has no consumer yet; players still receive the rejected promise.
  void entry.ready.catch(() => undefined);
  // A problem report names the session (ids only, never a title) and why it failed,
  // for the account that started it only.
  const epoch = accountEpoch();
  void entry.creation
    .then((plan) =>
      reportPlaybackSession({
        sessionId: plan.sessionId,
        sceneId: plan.sceneId,
        renditionId: plan.rendition?.id,
        intent: plan.intent,
        epoch,
      })
    )
    .catch(() => undefined);
  void entry.ready.catch((error: unknown) => {
    if (signal.aborted || !(error instanceof PlaybackPreparationError)) return;
    // A busy server is retried automatically; the player reports it once its tries are spent.
    if (isPlaybackServerBusyError(error)) return;
    reportPlaybackState({ playerState: 'failed', lastError: error.kind, epoch });
    reportDiagnosticError({ code: error.kind, source: 'player', epoch });
  });
  return entry;
}

function capabilityKey(request: PlaybackPlanRequest) {
  const capabilities = { ...request };
  delete capabilities.editionId;
  delete capabilities.presentationId;
  delete capabilities.renditionId;
  delete capabilities.startPositionMs;
  return JSON.stringify(capabilities);
}

/** A transcoded stream starts on a 2 s segment boundary at or before the requested position. */
const SEGMENT_MS = 2_000;
/** The server serves a complete cached package from its start instead of encoding at the target. */
const COMPLETE_PACKAGE_CACHED = 'complete_package_cached';
const vodPlans = new WeakSet<PlaybackPlan>();

/** Only a confirmed VOD playlist can serve arbitrary forward seeks while encoding. */
export function isSeekableVodPlan(plan: PlaybackPlan): boolean {
  return vodPlans.has(plan) || !!plan.reasonCodes?.includes(COMPLETE_PACKAGE_CACHED);
}

function matches(plan: PlaybackPlan, request: PlaybackPlanRequest) {
  // A stream only has media from its own start. Direct play and remux seek forward in the
  // client. Growing EVENT transcodes still require a new plan for distant starts.
  const planStart = plan.startPositionMs ?? 0;
  const wantedStart = request.startPositionMs ?? 0;
  const startServed =
    wantedStart >= planStart &&
    (plan.intent !== 'transcode' ||
      isSeekableVodPlan(plan) ||
      wantedStart - planStart < SEGMENT_MS);
  return (
    startServed &&
    (!request.editionId || request.editionId === plan.editionId) &&
    (!request.presentationId || request.presentationId === plan.presentation.id) &&
    (!request.renditionId || request.renditionId === plan.rendition.id)
  );
}

/**
 * A session that ended with `playback_restart_required` is dead for every consumer: its entry is
 * dropped once, so the next acquisition (by any player sharing it) creates one replacement.
 */
export function markPlaybackSessionDead(sessionId: string): void {
  for (const entry of entries) {
    if (entry.plan?.sessionId === sessionId) discard(entry);
  }
}

export function clearPlaybackSessions(): void {
  intentVersion += 1;
  clearReadyManifests();
  for (const entry of entries) discard(entry);
}

registerPlaybackCleanup(clearPlaybackSessions);

export function warmPlaybackSession(sceneId: string, request: PlaybackPlanRequest): void {
  if ([...entries].some((entry) => entry.users > 0)) return;
  if (idle?.sceneId === sceneId && JSON.stringify(idle.request) === JSON.stringify(request)) return;
  if (idle) discard(idle);
  const version = ++intentVersion;
  const prepare = () => {
    if (version === intentVersion && ![...entries].some((entry) => entry.users > 0)) {
      retainIdle(create(sceneId, request));
    }
  };
  // Retiring a slow creation response must not overlap another speculative POST.
  if (revocations.size > 0) void Promise.all([...revocations]).then(prepare);
  else prepare();
}

export interface PlaybackSessionLease {
  ready: Promise<PlaybackPlan>;
  release: () => void;
}

export interface AcquirePlaybackSessionOptions {
  /**
   * Called once for a transcode (including revalidation) or when a manifest answers 425. Called at
   * once for a shared session that is already in that state.
   */
  onPreparing?: (plan: PlaybackPlan) => void;
  /**
   * A viewer's retry: retire this scene's sessions no player holds (waiting, within a bound, for
   * their revocation) and create a new one instead of reusing them.
   */
  replace?: boolean;
}

export function acquirePlaybackSession(
  sceneId: string,
  request: PlaybackPlanRequest,
  options: AcquirePlaybackSessionOptions = {}
): PlaybackSessionLease {
  if (!options.replace) return acquire(sceneId, request, options.onPreparing);
  // Only this scene's sessions that no player holds; each is waited for, not others' disposals.
  const retiring = [...entries]
    .filter((entry) => entry.sceneId === sceneId && entry.users === 0)
    .map(discard);
  let lease: PlaybackSessionLease | undefined;
  let released = false;
  const ready = settleWithin(retiring, REPLACE_WAIT_MS).then(() => {
    if (released) throw new DOMException('Playback lease released', 'AbortError');
    lease = acquire(sceneId, request, options.onPreparing);
    return lease.ready;
  });
  return {
    ready,
    release: () => {
      released = true;
      lease?.release();
    },
  };
}

function acquire(
  sceneId: string,
  request: PlaybackPlanRequest,
  onPreparing?: (plan: PlaybackPlan) => void
): PlaybackSessionLease {
  const masterReady = playbackTimer('lease-to-master');
  const entry =
    [...entries].find(
      (candidate) =>
        candidate.sceneId === sceneId &&
        !candidate.invalid &&
        Date.now() - candidate.created < MAX_REUSE_AGE_MS &&
        (request.renditionId || !candidate.request.renditionId) &&
        capabilityKey(candidate.request) === capabilityKey(request) &&
        (!candidate.plan || matches(candidate.plan, request))
    ) ?? create(sceneId, request);
  // Publish the gate before counting this holder. A concurrent mini-player joins
  // the same check instead of mistaking a pending validation for active playback.
  if (!entry.users && entry.available && entry.plan && !entry.revalidation) {
    const plan = entry.plan;
    entry.revalidation = isCanonicalPlaybackReady(plan.masterManifestUrl, entry.controller.signal, {
      reuseMaster: true,
    })
      .catch(() => false)
      .then((valid) => {
        entry.revalidation = undefined;
        if (!valid) {
          entry.invalid = true;
          if (!entry.users) discard(entry);
        } else if (hasReadyVodManifest(plan.masterManifestUrl)) vodPlans.add(plan);
        return valid;
      });
  }
  const validation = entry.revalidation;
  let notified = false;
  const watcher = (plan: PlaybackPlan) => {
    if (notified || (entry.request !== request && !matches(plan, request))) return;
    notified = true;
    onPreparing?.(plan);
  };
  clearTimeout(entry.timer);
  if (idle === entry) idle = undefined;
  entry.users += 1;
  if (onPreparing) {
    if (entry.preparing && !entry.available && entry.plan) watcher(entry.plan);
    else if (!entry.available) entry.watchers.add(watcher);
  }
  const releaseEntry = () => {
    entry.watchers.delete(watcher);
    entry.users -= 1;
    if (entry.users === 0 && entries.has(entry)) {
      if (entry.invalid) discard(entry);
      else retainIdle(entry);
    }
  };
  let released = false;
  let replacement: PlaybackSessionLease | undefined;
  // A mismatched warm plan can be replaced as soon as its POST returns,
  // without waiting for the wrong position to finish encoding.
  const ready = entry.creation.then(async (plan) => {
    if (validation && !released && plan.intent === 'transcode') watcher(plan);
    const usable = validation
      ? await validation
      : entry.request === request || matches(plan, request);
    entry.controller.signal.throwIfAborted();
    if (!usable) {
      if (released) throw new DOMException('Playback lease released', 'AbortError');
      releaseEntry();
      // All holders of a failed check can share the new POST.
      replacement = acquire(sceneId, request, onPreparing);
      return replacement.ready;
    }
    const confirmed = await entry.ready;
    entry.controller.signal.throwIfAborted();
    if (!released) {
      // Use the actual opening boundary. VR and portrait segments can be just one second.
      masterReady();
      const deltaMs = (request.startPositionMs ?? 0) - (confirmed.startPositionMs ?? 0);
      activateReadyManifest(confirmed.masterManifestUrl, deltaMs < 0 || deltaMs >= 1_000);
    }
    return confirmed;
  });
  return {
    ready,
    release: () => {
      if (released) return;
      released = true;
      if (replacement) replacement.release();
      else releaseEntry();
    },
  };
}
