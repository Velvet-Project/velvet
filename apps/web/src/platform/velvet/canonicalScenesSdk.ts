import {
  getCanonicalScene as sdkGetCanonicalScene,
  listSceneFileLocations as sdkListSceneFileLocations,
  listCanonicalScenes as sdkListCanonicalScenes,
  listSceneSummaries as sdkListSceneSummaries,
  listSceneMarkers as sdkListSceneMarkers,
  listLibraries as sdkListLibraries,
  listSceneCatalogEntities as sdkListSceneCatalogEntities,
  resolveCanonicalSceneAlias as sdkResolveCanonicalSceneAlias,
  rescanCanonicalScene as sdkRescanCanonicalScene,
  revokePlaybackSession as sdkRevokePlaybackSession,
  resolvePlaybackPlan as sdkResolvePlaybackPlan,
  setSceneCatalogEntities as sdkSetSceneCatalogEntities,
  updateCanonicalScene as sdkUpdateCanonicalScene,
  type CanonicalScene,
  type SceneFileLocation,
  type CanonicalSceneList as CanonicalScenePage,
  type CanonicalSceneListItem,
  type SceneSummaryLookup,
  type CatalogEntity,
  type PlaybackPlan,
  type PlaybackPlanRequest,
  type SceneMarker,
  type SceneRescanResponse,
  type UpdateCanonicalSceneRequest,
  type Library as VelvetLibrary,
} from './generated';
import {
  callVelvetSdk as callSdk,
  compatibleVelvetSignal as compatibleSignal,
} from './sdkTransport';
import {
  PlaybackRestartRequiredError,
  isPlaybackRestartRequired,
  playbackSessionEndedCode,
} from './playbackRestart';
import {
  PLAYBACK_BUSY,
  PLAYBACK_BUSY_DEFAULT_RETRY_MS,
  PlaybackPreparationError,
  PlaybackServerBusyError,
} from './playbackPreparation';
import { parseRetryAfter } from '../http/retryAfter';

export type {
  CanonicalScene,
  SceneFileLocation,
  CanonicalSceneListItem,
  CanonicalScenePage,
  CatalogEntity,
  PlaybackPlan,
  PlaybackPlanRequest,
  SceneMarker,
  SceneRescanResponse,
  VelvetLibrary,
};

export interface CanonicalSceneListOptions {
  review?: 'unmatched' | 'ambiguous' | 'missing_artwork';
  limit?: number;
  sort?: 'created_at' | 'updated_at' | 'title' | 'duration';
  direction?: 'asc' | 'desc';
  performerId?: string[];
  studioId?: string[];
  tagId?: string[];
  /** Scenes with at least one of these tags. */
  anyTagId?: string[];
  /** A featured category's family, named by its tag; Core reads every member. */
  featuredCategory?: string;
  excludeSceneId?: string[];
  excludePerformerId?: string[];
  excludeStudioId?: string[];
  excludeTagId?: string[];
  releaseYear?: number;
  createdAfter?: string;
  durationMinMs?: number;
  durationMaxMs?: number;
  interactive?: boolean;
  video?: 'vr' | 'flat';
  orientation?: 'portrait';
  contentType?: CanonicalSceneListItem['contentType'];
  sourceId?: string[];
  /** Content category; Core drops the scenes it hides. Omit for all. */
  category?: 'straight' | 'gay' | 'trans';
  organization?: 'organized' | 'unorganized';
  fingerprint?: 'missing';
}

export const listVelvetLibraries = async (signal?: AbortSignal): Promise<VelvetLibrary[]> => {
  const page = await callSdk(() =>
    sdkListLibraries({
      query: { limit: 100 },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );
  return page.items;
};

export const listCanonicalScenes = (
  libraryId: string,
  cursor?: string | null,
  query?: string,
  signal?: AbortSignal,
  options: CanonicalSceneListOptions = {},
  /** A background read (a prefetch) asks the browser for low fetch priority. */
  init: { priority?: RequestPriority } = {}
): Promise<CanonicalScenePage> =>
  callSdk(() =>
    sdkListCanonicalScenes({
      path: { libraryId },
      query: {
        limit: options.limit ?? 100,
        ...(cursor ? { cursor } : {}),
        ...(query ? { q: query } : {}),
        ...options,
      },
      signal: compatibleSignal(signal),
      ...(init.priority ? { priority: init.priority } : {}),
      throwOnError: true,
    })
  );

export const listSceneSummaries = (
  ids: readonly string[],
  signal?: AbortSignal
): Promise<SceneSummaryLookup> =>
  callSdk(() =>
    sdkListSceneSummaries({
      query: { ids: ids.join(',') },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );

export const getCanonicalScene = (sceneId: string, signal?: AbortSignal): Promise<CanonicalScene> =>
  callSdk(() =>
    sdkGetCanonicalScene({
      path: { sceneId },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );

export const listSceneFileLocations = (
  sceneId: string,
  signal?: AbortSignal
): Promise<SceneFileLocation[]> =>
  callSdk(() =>
    sdkListSceneFileLocations({
      path: { sceneId },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  ).then((page) => page.items);

export const rescanCanonicalScene = (
  libraryId: string,
  sceneId: string
): Promise<SceneRescanResponse> =>
  callSdk(() =>
    sdkRescanCanonicalScene({
      path: { libraryId, sceneId },
      throwOnError: true,
    })
  );

export const listSceneMarkers = async (
  sceneId: string,
  signal?: AbortSignal
): Promise<{ items: SceneMarker[] }> => {
  const items: SceneMarker[] = [];
  const seen = new Set<string>();
  let cursor: string | null = null;
  do {
    const page = await callSdk(() =>
      sdkListSceneMarkers({
        path: { sceneId },
        query: { limit: 200, ...(cursor ? { cursor } : {}) },
        signal: compatibleSignal(signal),
        throwOnError: true,
      })
    );
    items.push(...page.items);
    cursor = page.nextCursor;
    if (cursor && seen.has(cursor)) throw new Error('Scene marker cursor repeated.');
    if (cursor) seen.add(cursor);
  } while (cursor);
  return { items };
};

export const resolveCanonicalPlayback = (
  sceneId: string,
  input: PlaybackPlanRequest,
  signal?: AbortSignal
): Promise<PlaybackPlan> =>
  callSdk(() =>
    sdkResolvePlaybackPlan({
      path: { sceneId },
      body: input,
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );

export const revokeCanonicalPlayback = (sessionId: string): Promise<void> =>
  callSdk(() =>
    sdkRevokePlaybackSession({
      path: { sessionId },
      throwOnError: true,
    })
  ).then(() => undefined);

/**
 * Whether the session's master manifest can be played: true when it answers, false while the
 * server answers 425 `playback_preparing` (the encoder has not published the first segments yet).
 * Otherwise it throws a PlaybackPreparationError naming why, or
 * PlaybackRestartRequiredError for a session that must be replaced.
 */
/**
 * The master's URL asking the server to hold a not-yet-ready answer until the session publishes
 * (up to 10 s), so readiness is seen as soon as it happens. A server without the hold answers at
 * once, as before.
 */
const heldUntilReady = (masterManifestUrl: string) => {
  const at = masterManifestUrl.indexOf('?');
  const path = at < 0 ? masterManifestUrl : masterManifestUrl.slice(0, at);
  const params = new URLSearchParams(at < 0 ? '' : masterManifestUrl.slice(at + 1));
  params.set('wait', '1');
  return `${path}?${params}`;
};

export const isCanonicalPlaybackReady = async (
  masterManifestUrl: string,
  signal?: AbortSignal,
  { wait = false }: { wait?: boolean } = {}
): Promise<boolean> => {
  let response: Response;
  try {
    response = await fetch(wait ? heldUntilReady(masterManifestUrl) : masterManifestUrl, {
      method: 'HEAD',
      credentials: 'same-origin',
      signal,
    });
  } catch (error) {
    if (error instanceof DOMException && error.name === 'AbortError') throw error;
    throw new PlaybackPreparationError('no_response', { cause: error });
  }
  if (response.ok) return true;
  if (response.status === 425) return false;
  if (response.status === 409) {
    // A session whose GPU stalled must be replaced by a new one, not reported as broken.
    if (await isPlaybackRestartRequired(masterManifestUrl, signal)) {
      throw new PlaybackRestartRequiredError();
    }
    // 409 playback_failed: the server ended the session. The caller knows whether it converted.
    throw new PlaybackPreparationError('session_failed');
  }
  if (
    response.status === 503 &&
    (await playbackSessionEndedCode(masterManifestUrl, signal, 503)) === PLAYBACK_BUSY
  ) {
    // Every encoder slot was busy: the session is over, and a new plan after the delay may start.
    const retryAfter = parseRetryAfter(response.headers.get('Retry-After'));
    throw new PlaybackServerBusyError(retryAfter?.delayMs ?? PLAYBACK_BUSY_DEFAULT_RETRY_MS);
  }
  if (response.status >= 502 && response.status <= 504) {
    throw new PlaybackPreparationError('no_response');
  }
  throw new PlaybackPreparationError('unavailable');
};

export const resolveCanonicalSceneAlias = async (
  namespace: string,
  externalId: string,
  signal?: AbortSignal
): Promise<string> => {
  const result = await callSdk(() =>
    sdkResolveCanonicalSceneAlias({
      query: { namespace, externalId },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );
  return result.sceneId;
};

export const updateCanonicalScene = (
  sceneId: string,
  input: UpdateCanonicalSceneRequest
): Promise<CanonicalScene> =>
  callSdk(() =>
    sdkUpdateCanonicalScene({
      path: { sceneId },
      body: input,
      throwOnError: true,
    })
  );

export const listSceneRelationships = async (
  sceneId: string,
  kind: CatalogEntity['kind'],
  signal?: AbortSignal
): Promise<CatalogEntity[]> => {
  const result = await callSdk(() =>
    sdkListSceneCatalogEntities({
      path: { sceneId, kind },
      query: { linkSourceVersion: 2 },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );
  return result.items;
};

export const setSceneRelationships = (
  sceneId: string,
  kind: CatalogEntity['kind'],
  ids: string[]
): Promise<void> =>
  callSdk(() =>
    sdkSetSceneCatalogEntities({
      path: { sceneId, kind },
      body: { ids },
      throwOnError: true,
    })
  );
