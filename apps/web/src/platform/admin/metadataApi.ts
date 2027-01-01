import {
  approveMetadataProviderHosts as sdkApproveMetadataProviderHosts,
  clearCatalogEntityMetadataOverride as sdkClearMetadataOverride,
  clearMetadataProviderHold as sdkClearMetadataProviderHold,
  createMetadataProvider as sdkCreateMetadataProvider,
  forceSceneFingerprint as sdkForceSceneFingerprint,
  forceStudioFingerprints as sdkForceStudioFingerprints,
  forcePerformerMetadataRefresh as sdkForcePerformerMetadataRefresh,
  forcePerformerFingerprints as sdkForcePerformerFingerprints,
  forceStudioMetadataRefresh as sdkForceStudioMetadataRefresh,
  getCatalogEntityMetadata as sdkGetMetadataComparison,
  getSceneMetadataMatchEvidence as sdkGetSceneMetadataMatchEvidence,
  listMetadataMatchCandidates as sdkListMetadataMatchCandidates,
  listMetadataProviderEvents as sdkListMetadataProviderEvents,
  listMetadataProviders as sdkListMetadataProviders,
  listProviderMarkers as sdkListProviderMarkers,
  queueMetadataProviderRefresh as sdkQueueMetadataProviderRefresh,
  reviewMetadataMatchCandidate as sdkReviewMetadataMatchCandidate,
  reviewProviderMarkers as sdkReviewProviderMarkers,
  revealMetadataProviderCredential as sdkRevealMetadataProviderCredential,
  runMetadataProvider as sdkRunMetadataProvider,
  searchMetadataProviderExistingScenes as sdkSearchMetadataProviderExistingScenes,
  setCatalogEntityMetadataOverride as sdkSetMetadataOverride,
  setupMetadataProvider as sdkSetupMetadataProvider,
  testMetadataProviderSetup as sdkTestMetadataProviderSetup,
  updateMetadataProviderPolicy as sdkUpdateMetadataProviderPolicy,
  type CreateMetadataProviderRequest,
  type MetadataComparison,
  type MetadataDiscoveryQueue,
  type MetadataMatchCandidate,
  type MetadataMatchReviewRequest,
  type MetadataProvider,
  type MetadataProviderEvent,
  type MetadataProviderPlugin,
  type MetadataProviderPolicyRequest,
  type MetadataProviderSetupRequestWritable,
  type MetadataRefreshQueue,
  type MetadataRefreshRequest,
  type MetadataResolution,
  type ProviderMarkerItem,
  type ProviderMarkerPolicy,
  type ProviderMarkerStatus,
  type SceneMetadataMatchEvidence,
  type StudioFingerprintQueue,
  type StudioMetadataRefreshQueue,
  type PerformerFingerprintQueue,
  type PerformerMetadataRefreshQueue,
} from '../velvet/generated';
import {
  callVelvetSdk,
  callVelvetSdkWithResponse,
  compatibleVelvetSignal,
  VelvetSdkError,
} from '../velvet/sdkTransport';
import type { OperationalJob } from './jobsApi';
import { pluginDisplayName } from './pluginDisplayName';

export type {
  CreateMetadataProviderRequest as CreateMetadataProviderInput,
  MetadataComparison,
  MetadataDiscoveryQueue,
  MetadataContentProfile,
  MetadataMatchCandidate,
  MetadataMatchStatus,
  MetadataProvider,
  MetadataProviderAdapter,
  MetadataProviderEvent,
  MetadataProviderHostGrant,
  MetadataProviderPlugin,
  MetadataProviderPolicyRequest as MetadataProviderPolicy,
  MetadataProviderSetupRequestWritable as MetadataProviderSetupInput,
  MetadataRefreshQueue,
  MetadataResolution,
  ProviderMarkerItem,
  ProviderMarkerPolicy,
  ProviderMarkerStatus,
  RelationalMetadataClaim as MetadataClaim,
  SceneMetadataMatchEvidence,
  StudioFingerprintQueue,
  StudioMetadataRefreshQueue,
  PerformerFingerprintQueue,
  PerformerMetadataRefreshQueue,
} from '../velvet/generated';

/** A named preset; 'plugin' connections follow their plugin's manifest instead. */
export type MetadataProviderPreset = Exclude<
  MetadataProviderSetupRequestWritable['provider'],
  'plugin'
>;

/** The server refused a setup check because the provider's plugin is not ready. */
export const isMetadataPluginUnavailable = (error: unknown): boolean =>
  error instanceof VelvetSdkError && error.code === 'metadata_plugin_unavailable';

/** The provider answered a credential test, or the test before a save, by refusing the credential. */
export const isMetadataCredentialRejected = (error: unknown): boolean =>
  error instanceof VelvetSdkError && error.code === 'metadata_credentials_rejected';

/** No usable answer came back from the provider: a network error, a timeout or a 5xx. */
export const isMetadataProviderUnreachable = (error: unknown): boolean =>
  error instanceof VelvetSdkError && error.code === 'metadata_provider_unreachable';

/** Why a plugin-backed provider cannot run yet. */
export type MetadataProviderPluginNeed = {
  pluginId: string;
  state: Exclude<MetadataProviderPlugin['state'], 'ready'>;
};

/**
 * A plugin-backed provider needs its plugin until the server reports it ready; its runs fail as
 * unavailable until then. Built-in providers never need a plugin.
 */
export const metadataProviderPluginNeed = (
  provider: MetadataProvider
): MetadataProviderPluginNeed | null => {
  const plugin = provider.plugin;
  if (!plugin || plugin.state === 'ready') return null;
  return { pluginId: plugin.id, state: plugin.state };
};
export type MetadataMatchDecision = MetadataMatchReviewRequest['decision'];
export type MetadataRefreshScope = MetadataRefreshRequest['scope'];

export const listMetadataProviders = async (
  libraryId: string,
  signal?: AbortSignal
): Promise<MetadataProvider[]> =>
  (
    await callVelvetSdk(() =>
      sdkListMetadataProviders({
        path: { libraryId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items.map((provider) => ({
    ...provider,
    name: pluginDisplayName(provider.pluginId, provider.name),
  }));

export const createMetadataProvider = async (
  libraryId: string,
  input: CreateMetadataProviderRequest
): Promise<MetadataProvider> =>
  callVelvetSdk(() =>
    sdkCreateMetadataProvider({ path: { libraryId }, body: input, throwOnError: true })
  );

export const testMetadataProviderSetup = async (
  libraryId: string,
  input: MetadataProviderSetupRequestWritable
): Promise<void> => {
  await callVelvetSdk(() =>
    sdkTestMetadataProviderSetup({ path: { libraryId }, body: input, throwOnError: true })
  );
};

export const setupMetadataProvider = async (
  libraryId: string,
  input: MetadataProviderSetupRequestWritable
): Promise<MetadataProvider> =>
  callVelvetSdk(() =>
    sdkSetupMetadataProvider({ path: { libraryId }, body: input, throwOnError: true })
  );

export const revealMetadataProviderCredential = async (
  libraryId: string,
  providerId: string,
  signal?: AbortSignal
): Promise<string> =>
  (
    await callVelvetSdk(() =>
      sdkRevealMetadataProviderCredential({
        path: { libraryId, providerId },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).apiKey;

export const updateMetadataProviderPolicy = async (
  libraryId: string,
  providerId: string,
  policy: MetadataProviderPolicyRequest
): Promise<MetadataProvider> =>
  callVelvetSdk(() =>
    sdkUpdateMetadataProviderPolicy({
      path: { libraryId, providerId },
      body: policy,
      throwOnError: true,
    })
  );

/**
 * Replaces the hosts an administrator approved for a provider's plugin: omitted hosts are revoked.
 * Only the endpoint host ever receives the provider credential.
 */
export const approveMetadataProviderHosts = async (
  libraryId: string,
  providerId: string,
  hosts: string[]
): Promise<MetadataProvider> =>
  callVelvetSdk(() =>
    sdkApproveMetadataProviderHosts({
      path: { libraryId, providerId },
      body: { hosts },
      throwOnError: true,
    })
  );

/**
 * Ends a provider's Provider Hold early so it runs again now. Administrators only; the server
 * audits the command and moves the refreshes the hold deferred back to now.
 */
export const clearMetadataProviderHold = async (
  libraryId: string,
  providerId: string
): Promise<MetadataProvider> =>
  callVelvetSdk(() =>
    sdkClearMetadataProviderHold({ path: { libraryId, providerId }, throwOnError: true })
  );

/**
 * Searches the library's existing scenes with one provider that declares scene discovery. The
 * server refuses a provider without it, or one that is disabled or has outbound access off.
 */
export const searchMetadataProviderExistingScenes = async (
  libraryId: string,
  providerId: string
): Promise<MetadataDiscoveryQueue> =>
  callVelvetSdk(() =>
    sdkSearchMetadataProviderExistingScenes({ path: { libraryId, providerId }, throwOnError: true })
  );

export const forceStudioMetadataRefresh = async (
  libraryId: string,
  studioId: string
): Promise<StudioMetadataRefreshQueue> =>
  callVelvetSdk(() =>
    sdkForceStudioMetadataRefresh({ path: { libraryId, studioId }, throwOnError: true })
  );

export const forceStudioFingerprints = async (
  libraryId: string,
  studioId: string
): Promise<StudioFingerprintQueue> =>
  callVelvetSdk(() =>
    sdkForceStudioFingerprints({ path: { libraryId, studioId }, throwOnError: true })
  );

// A performer's forced refresh and fingerprints, as a studio's.
export const forcePerformerMetadataRefresh = async (
  libraryId: string,
  performerId: string
): Promise<PerformerMetadataRefreshQueue> =>
  callVelvetSdk(() =>
    sdkForcePerformerMetadataRefresh({ path: { libraryId, performerId }, throwOnError: true })
  );

export const forcePerformerFingerprints = async (
  libraryId: string,
  performerId: string
): Promise<PerformerFingerprintQueue> =>
  callVelvetSdk(() =>
    sdkForcePerformerFingerprints({ path: { libraryId, performerId }, throwOnError: true })
  );

export const queueMetadataProviderRefresh = async (
  libraryId: string,
  scope: MetadataRefreshScope
): Promise<MetadataRefreshQueue> =>
  callVelvetSdk(() =>
    sdkQueueMetadataProviderRefresh({
      path: { libraryId },
      body: { scope },
      throwOnError: true,
    })
  );

export const runMetadataProvider = async (
  libraryId: string,
  providerId: string,
  entityId: string,
  idempotencyKey: string,
  options: {
    searchQuery?: string;
    externalId?: string;
    background?: boolean;
    pullGalleries?: boolean;
    signal?: AbortSignal;
  } = {}
): Promise<OperationalJob> =>
  callVelvetSdk(() =>
    sdkRunMetadataProvider({
      path: { libraryId, providerId },
      body: {
        entityId,
        idempotencyKey,
        ...(options.pullGalleries ? { pullGalleries: true } : {}),
        ...(options.background ? { background: true } : {}),
        ...(options.searchQuery ? { searchQuery: options.searchQuery } : {}),
        ...(options.externalId ? { externalId: options.externalId } : {}),
      },
      signal: compatibleVelvetSignal(options.signal),
      throwOnError: true,
    })
  );

export const getSceneMetadataMatchEvidence = async (
  libraryId: string,
  sceneId: string,
  signal?: AbortSignal
): Promise<SceneMetadataMatchEvidence> =>
  callVelvetSdk(() =>
    sdkGetSceneMetadataMatchEvidence({
      path: { libraryId, sceneId },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const forceSceneFingerprint = async (
  libraryId: string,
  sceneId: string
): Promise<OperationalJob> =>
  (
    await callVelvetSdk(() =>
      sdkForceSceneFingerprint({ path: { libraryId, sceneId }, throwOnError: true })
    )
  ).job;

export const listMetadataMatchCandidates = async (
  libraryId: string,
  providerId: string,
  entityId: string,
  signal?: AbortSignal
): Promise<MetadataMatchCandidate[]> => {
  return (
    await callVelvetSdk(() =>
      sdkListMetadataMatchCandidates({
        path: { libraryId, providerId },
        query: { entityId },
        cache: 'no-store',
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;
};

export const reviewMetadataMatchCandidate = async (
  libraryId: string,
  providerId: string,
  candidateId: string,
  decision: MetadataMatchDecision,
  signal?: AbortSignal
): Promise<MetadataMatchCandidate> =>
  callVelvetSdk(() =>
    sdkReviewMetadataMatchCandidate({
      path: { libraryId, providerId, candidateId },
      body: { decision },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

/**
 * A scene's pending scene-data linking items from one provider: a studio that differs from the
 * scene's studio, or a studio or performer name several local entities share.
 */
export const listSceneLinkReviews = async (
  libraryId: string,
  providerId: string,
  sceneId: string,
  signal?: AbortSignal
): Promise<MetadataMatchCandidate[]> =>
  (
    await callVelvetSdk(() =>
      sdkListMetadataMatchCandidates({
        path: { libraryId, providerId },
        query: { entityId: sceneId, kind: 'linking', status: 'pending', linkSourceVersion: 2 },
        cache: 'no-store',
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;

/** Decides a linking item; `entityId` names the local entity a tie is matched to. */
export const decideSceneLinkReview = async (
  libraryId: string,
  providerId: string,
  candidateId: string,
  decision: MetadataMatchDecision,
  entityId?: string,
  signal?: AbortSignal
): Promise<MetadataMatchCandidate> =>
  callVelvetSdk(() =>
    sdkReviewMetadataMatchCandidate({
      path: { libraryId, providerId, candidateId },
      query: { linkSourceVersion: 2 },
      body: entityId ? { decision, entityId } : { decision },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const listProviderMarkers = async (
  libraryId: string,
  providerId: string,
  sceneId: string,
  status: ProviderMarkerStatus = 'pending',
  signal?: AbortSignal
): Promise<ProviderMarkerItem[]> => {
  return (
    await callVelvetSdk(() =>
      sdkListProviderMarkers({
        path: { libraryId, providerId, sceneId },
        query: { status, limit: 200 },
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;
};

export const reviewProviderMarkers = async (
  libraryId: string,
  providerId: string,
  sceneId: string,
  policy: ProviderMarkerPolicy,
  externalIds: string[]
): Promise<ProviderMarkerItem[]> =>
  (
    await callVelvetSdk(() =>
      sdkReviewProviderMarkers({
        path: { libraryId, providerId, sceneId },
        body: { policy, externalIds },
        throwOnError: true,
      })
    )
  ).items;

export const listMetadataProviderEvents = async (
  libraryId: string,
  providerId: string,
  signal?: AbortSignal,
  entityId?: string
): Promise<MetadataProviderEvent[]> =>
  (
    await callVelvetSdk(() =>
      sdkListMetadataProviderEvents({
        path: { libraryId, providerId },
        query: entityId ? { entityId } : undefined,
        signal: compatibleVelvetSignal(signal),
        throwOnError: true,
      })
    )
  ).items;

export const getMetadataComparison = async (
  libraryId: string,
  entityId: string,
  field: string,
  signal?: AbortSignal
): Promise<MetadataComparison> =>
  callVelvetSdk(() =>
    sdkGetMetadataComparison({
      path: { libraryId, entityId },
      query: { field },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const setMetadataOverride = async (
  libraryId: string,
  entityId: string,
  field: string,
  value: unknown
): Promise<MetadataResolution> =>
  callVelvetSdk(() =>
    sdkSetMetadataOverride({
      path: { libraryId, entityId, field },
      body: { value },
      throwOnError: true,
    })
  );

/** Resolves to null when the override was cleared and no provider claim resolves the field. */
export const clearMetadataOverride = async (
  libraryId: string,
  entityId: string,
  field: string
): Promise<MetadataResolution | null> => {
  const { data, response } = await callVelvetSdkWithResponse(() =>
    sdkClearMetadataOverride({ path: { libraryId, entityId, field }, throwOnError: true })
  );
  return response.status === 204 || !data ? null : data;
};
