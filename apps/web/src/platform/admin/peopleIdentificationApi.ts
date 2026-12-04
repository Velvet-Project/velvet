import {
  activateExtension,
  cancelOperationalJob,
  disableExtension,
  enableExtension,
  getExtensionResource,
  invokeExtensionTask,
  listExtensionRelationshipProposals,
  listExtensions,
  listOperationalJobs,
  listProviderPortraitCandidates as sdkListProviderPortraitCandidates,
  putExtensionResource,
  restoreExtensionData,
  retryExtensionOperationalJob,
  reviewExtensionRelationshipProposal,
  uninstallExtension,
  type ExtensionInstallation as SdkExtensionInstallation,
  type ExtensionManifest,
  type ExtensionRelationshipProposal,
  type OperationalJob,
  type OperationalJobProgress,
  type ProviderPortraitCandidate,
} from '../velvet/generated';
import { callVelvetSdk, compatibleVelvetSignal } from '../velvet/sdkTransport';

export type { ProviderPortraitCandidate };

export const PEOPLE_IDENTIFICATION_EXTENSION_ID = 'app.velvetproject.people-identification';

const extensionId = PEOPLE_IDENTIFICATION_EXTENSION_ID;

// The People Identification resource and task payloads below are owned by the extension, not by
// the Velvet Server contract (which types them as opaque `payload`), so they are validated here.
export interface PeoplePolicy {
  autoTag: boolean;
  matchThreshold: number;
  separationThreshold: number;
  expansionThreshold: number;
  unknownClusterThreshold: number;
  modelCalibrations: Record<
    string,
    Pick<
      PeoplePolicy,
      'matchThreshold' | 'separationThreshold' | 'expansionThreshold' | 'unknownClusterThreshold'
    >
  >;
}

export interface PeopleModelIdentity {
  name: string;
  version: string;
  dimension: number;
  recipe: string;
}

export interface PeopleModelStatus {
  identity: PeopleModelIdentity;
  status: string;
  buildId: string;
  previousKey?: string;
  expectedReferenceCount: number;
  stagedReferenceCount: number;
}

export interface PeopleIdentificationStatus {
  enabled: boolean;
  sensitiveData: boolean;
  autoTag: boolean;
  profileCount: number;
  analysisCount: number;
  clusterCount: number;
  modelCount: number;
  storageBytes: number;
  storageExact: boolean;
  brokers: string[];
  compatibility: {
    supported: boolean;
    recommended: boolean;
    backend: string;
    reason?: string;
  };
  policy: PeoplePolicy;
  models: PeopleModelStatus[];
}

export interface PeopleClusterMember {
  imageId: string;
  detectionId: string;
  evidenceDigest: string;
}

export interface PeopleCluster {
  id: string;
  model: PeopleModelIdentity;
  members: PeopleClusterMember[];
  name: string;
  performerId?: string;
  status: string;
  memberCount: number;
}

export interface PeopleClusterDecision {
  id: string;
  operation: string;
  actorId: string;
  requestId: string;
  clusterIds: string[];
  resultIds: string[];
}

export interface PeopleEvidence {
  id: string;
  imageId: string;
  performerId: string;
  reason: string;
  status: string;
  evidenceDigest: string;
}

export interface PeopleReview {
  evidenceDigest: string;
  performerId: string;
  decision: string;
  decisionKey: string;
}

// Core-owned shapes are projections of the generated Velvet Server contract.
export type RelationshipProposal = Pick<
  ExtensionRelationshipProposal,
  | 'id'
  | 'extensionId'
  | 'libraryId'
  | 'targetKind'
  | 'targetId'
  | 'entityId'
  | 'detectionId'
  | 'evidenceDigest'
  | 'confidence'
  | 'separation'
  | 'status'
>;

export type ExtensionInstallation = Pick<ExtensionManifest, 'id' | 'name' | 'version'> &
  Pick<SdkExtensionInstallation, 'state' | 'digest'> & {
    sensitiveData: boolean;
    permissions: ExtensionManifest['permissions'];
  };

export type PeopleOperationalJob = Pick<
  OperationalJob,
  'id' | 'libraryId' | 'status' | 'attempt' | 'maxAttempts'
> & {
  extensionId: string;
  progress: OperationalJobProgress;
  errorMessage?: string;
};

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null && !Array.isArray(value);
const isString = (value: unknown): value is string =>
  typeof value === 'string' && value.length > 0 && value.length <= 512;
const isCount = (value: unknown): value is number =>
  typeof value === 'number' && Number.isInteger(value) && value >= 0 && value <= 1_000_000_000;
const isScore = (value: unknown): value is number =>
  typeof value === 'number' && Number.isFinite(value) && value >= 0 && value <= 1;
const isStringArray = (value: unknown, limit = 100): value is string[] =>
  Array.isArray(value) && value.length <= limit && value.every(isString);

const invalid = (): never => {
  throw new Error('The People Identification response is invalid.');
};

const parseModelIdentity = (value: unknown): PeopleModelIdentity => {
  if (
    !isRecord(value) ||
    !isString(value.name) ||
    !isString(value.version) ||
    !isCount(value.dimension) ||
    value.dimension < 1 ||
    !isString(value.recipe)
  ) {
    return invalid();
  }
  return {
    name: value.name,
    version: value.version,
    dimension: value.dimension,
    recipe: value.recipe,
  };
};

const parsePolicy = (value: unknown): PeoplePolicy => {
  if (
    !isRecord(value) ||
    typeof value.autoTag !== 'boolean' ||
    !isScore(value.matchThreshold) ||
    !isScore(value.separationThreshold) ||
    !isScore(value.expansionThreshold) ||
    !isScore(value.unknownClusterThreshold) ||
    !isRecord(value.modelCalibrations) ||
    Object.keys(value.modelCalibrations).length > 100
  ) {
    return invalid();
  }
  for (const [key, calibration] of Object.entries(value.modelCalibrations)) {
    if (
      !key ||
      key.length > 320 ||
      !isRecord(calibration) ||
      !isScore(calibration.matchThreshold) ||
      !isScore(calibration.separationThreshold) ||
      !isScore(calibration.expansionThreshold) ||
      !isScore(calibration.unknownClusterThreshold)
    ) {
      return invalid();
    }
  }
  return value as unknown as PeoplePolicy;
};

const readResource = async (
  resource: string,
  query?: { cursor?: string; limit?: number }
): Promise<unknown> =>
  (
    await callVelvetSdk(() =>
      getExtensionResource({ path: { extensionId, resource }, query, throwOnError: true })
    )
  ).payload;

const writeResource = async (resource: string, payload: unknown): Promise<unknown> =>
  (
    await callVelvetSdk(() =>
      putExtensionResource({
        path: { extensionId, resource },
        body: { payload },
        throwOnError: true,
      })
    )
  ).payload;

const pageQuery = (cursor: string): { cursor?: string; limit: number } => ({
  limit: 50,
  ...(cursor ? { cursor } : {}),
});

export const getPeopleIdentificationStatus = async (): Promise<PeopleIdentificationStatus> => {
  const value = await readResource('admin');
  if (
    !isRecord(value) ||
    typeof value.enabled !== 'boolean' ||
    typeof value.sensitiveData !== 'boolean' ||
    typeof value.autoTag !== 'boolean' ||
    !isCount(value.profileCount) ||
    !isCount(value.analysisCount) ||
    !isCount(value.clusterCount) ||
    !isCount(value.modelCount) ||
    !isStringArray(value.brokers, 32) ||
    !isRecord(value.compatibility) ||
    typeof value.compatibility.supported !== 'boolean' ||
    typeof value.compatibility.recommended !== 'boolean' ||
    !isString(value.compatibility.backend) ||
    !Array.isArray(value.models) ||
    value.models.length > 100
  ) {
    return invalid();
  }
  const models = value.models.map((item): PeopleModelStatus => {
    if (
      !isRecord(item) ||
      !isString(item.status) ||
      typeof item.buildId !== 'string' ||
      item.buildId.length > 160 ||
      !isCount(item.expectedReferenceCount) ||
      !isCount(item.stagedReferenceCount)
    ) {
      return invalid();
    }
    return {
      identity: parseModelIdentity(item.identity),
      status: item.status,
      buildId: item.buildId,
      ...(isString(item.previousKey) ? { previousKey: item.previousKey } : {}),
      expectedReferenceCount: item.expectedReferenceCount,
      stagedReferenceCount: item.stagedReferenceCount,
    };
  });
  return {
    enabled: value.enabled,
    sensitiveData: value.sensitiveData,
    autoTag: value.autoTag,
    profileCount: value.profileCount,
    analysisCount: value.analysisCount,
    clusterCount: value.clusterCount,
    modelCount: value.modelCount,
    storageBytes: isCount(value.storageBytes) ? value.storageBytes : 0,
    storageExact: typeof value.storageExact === 'boolean' ? value.storageExact : false,
    brokers: value.brokers,
    compatibility: {
      supported: value.compatibility.supported,
      recommended: value.compatibility.recommended,
      backend: value.compatibility.backend,
      ...(isString(value.compatibility.reason) ? { reason: value.compatibility.reason } : {}),
    },
    policy: parsePolicy(value.policy),
    models,
  };
};

export const getPeopleInstallation = async (): Promise<ExtensionInstallation | null> => {
  const { items } = await callVelvetSdk(() => listExtensions({ throwOnError: true }));
  const item = items.find(({ manifest }) => manifest.id === PEOPLE_IDENTIFICATION_EXTENSION_ID);
  if (!item) return null;
  return {
    id: PEOPLE_IDENTIFICATION_EXTENSION_ID,
    name: item.manifest.name,
    version: item.manifest.version,
    state: item.state,
    digest: item.digest,
    sensitiveData: item.manifest.sensitiveData ?? false,
    permissions: item.manifest.permissions,
  };
};

export const setPeopleIdentificationEnabled = async (enabled: boolean): Promise<void> => {
  const toggle = enabled ? enableExtension : disableExtension;
  await callVelvetSdk(() => toggle({ path: { extensionId }, throwOnError: true }));
};

export const activatePeopleIdentification = async (
  installation: ExtensionInstallation
): Promise<void> => {
  await callVelvetSdk(() =>
    activateExtension({
      path: { extensionId },
      body: { digest: installation.digest, permissions: installation.permissions },
      throwOnError: true,
    })
  );
};

export const uninstallPeopleIdentification = async (deleteData: boolean): Promise<void> => {
  await callVelvetSdk(() =>
    uninstallExtension({ path: { extensionId }, query: { deleteData }, throwOnError: true })
  );
};

export const updatePeopleIdentificationPolicy = async (policy: PeoplePolicy): Promise<void> => {
  await writeResource('admin', { operation: 'update-policy', policy });
};

const parseClusterMember = (value: unknown): PeopleClusterMember => {
  if (
    !isRecord(value) ||
    !isString(value.imageId) ||
    !isString(value.detectionId) ||
    !isString(value.evidenceDigest)
  ) {
    return invalid();
  }
  return value as unknown as PeopleClusterMember;
};

export const listPeopleClusters = async (
  cursor = ''
): Promise<{
  items: PeopleCluster[];
  decisions: PeopleClusterDecision[];
  nextCursor: string;
}> => {
  const value = await readResource('clusters', pageQuery(cursor));
  if (
    !isRecord(value) ||
    !Array.isArray(value.items) ||
    value.items.length > 100 ||
    !Array.isArray(value.decisions) ||
    value.decisions.length > 100
  ) {
    return invalid();
  }
  const items = value.items.map((item): PeopleCluster => {
    if (
      !isRecord(item) ||
      !isString(item.id) ||
      !Array.isArray(item.members) ||
      item.members.length > 10_000 ||
      typeof item.name !== 'string' ||
      !isString(item.status)
    ) {
      return invalid();
    }
    const memberCount = isCount(item.memberCount) ? item.memberCount : item.members.length;
    if (memberCount < item.members.length || memberCount > 10_000) return invalid();
    return {
      id: item.id,
      model: parseModelIdentity(item.model),
      members: item.members.map(parseClusterMember),
      name: item.name,
      ...(isString(item.performerId) ? { performerId: item.performerId } : {}),
      status: item.status,
      memberCount,
    };
  });
  const decisions = value.decisions.map((item): PeopleClusterDecision => {
    if (
      !isRecord(item) ||
      !isString(item.id) ||
      !isString(item.operation) ||
      !isString(item.actorId) ||
      !isString(item.requestId) ||
      !isStringArray(item.clusterIds, 20) ||
      !isStringArray(item.resultIds, 20)
    ) {
      return invalid();
    }
    return item as unknown as PeopleClusterDecision;
  });
  if (typeof value.nextCursor !== 'string' || value.nextCursor.length > 512) return invalid();
  return { items, decisions, nextCursor: value.nextCursor };
};

export type ClusterMutation =
  | { operation: 'name'; clusterId: string; name: string }
  | { operation: 'keep-separate' | 'merge'; clusterIds: string[]; name?: string }
  | {
      operation: 'split';
      clusterId: string;
      groups: Array<Array<{ imageId: string; detectionId: string }>>;
    };

export const mutatePeopleClusters = async (mutation: ClusterMutation): Promise<void> => {
  await writeResource('clusters', mutation);
};

export const listPeopleClusterMembers = async (
  clusterId: string,
  cursor = ''
): Promise<{ items: PeopleClusterMember[]; total: number; nextCursor: string }> => {
  const value = await writeResource('clusters', {
    operation: 'members',
    clusterId,
    cursor,
    limit: 100,
  });
  if (
    !isRecord(value) ||
    !Array.isArray(value.items) ||
    value.items.length > 100 ||
    !isCount(value.total) ||
    value.total > 10_000 ||
    typeof value.nextCursor !== 'string' ||
    value.nextCursor.length > 512
  ) {
    return invalid();
  }
  return {
    items: value.items.map(parseClusterMember),
    total: value.total,
    nextCursor: value.nextCursor,
  };
};

const listResource = async <T>(
  resource: 'evidence' | 'reviews',
  parser: (item: unknown) => T,
  cursor = ''
): Promise<{ items: T[]; nextCursor: string }> => {
  const value = await readResource(resource, pageQuery(cursor));
  if (!isRecord(value) || !Array.isArray(value.items) || value.items.length > 100) {
    return invalid();
  }
  if (typeof value.nextCursor !== 'string' || value.nextCursor.length > 512) {
    return invalid();
  }
  return { items: value.items.map(parser), nextCursor: value.nextCursor };
};

export const listPeopleEvidence = (cursor = '') =>
  listResource<PeopleEvidence>(
    'evidence',
    (item) => {
      if (
        !isRecord(item) ||
        !isString(item.id) ||
        !isString(item.imageId) ||
        typeof item.performerId !== 'string' ||
        !isString(item.reason) ||
        !isString(item.status) ||
        !isString(item.evidenceDigest)
      ) {
        return invalid();
      }
      return item as unknown as PeopleEvidence;
    },
    cursor
  );

export const listPeopleReviews = (cursor = '') =>
  listResource<PeopleReview>(
    'reviews',
    (item) => {
      if (
        !isRecord(item) ||
        !isString(item.evidenceDigest) ||
        !isString(item.performerId) ||
        !isString(item.decision) ||
        !isString(item.decisionKey)
      ) {
        return invalid();
      }
      return item as unknown as PeopleReview;
    },
    cursor
  );

export const listRelationshipProposals = async (
  libraryId: string,
  cursor = ''
): Promise<{ items: RelationshipProposal[]; nextCursor: string }> =>
  callVelvetSdk(() =>
    listExtensionRelationshipProposals({
      path: { libraryId },
      query: { extensionId, status: 'review_required', limit: 100, ...(cursor ? { cursor } : {}) },
      throwOnError: true,
    })
  );

export const listProviderPortraitCandidates = async (
  libraryId: string,
  cursor = '',
  performerId = '',
  signal?: AbortSignal
): Promise<{ items: ProviderPortraitCandidate[]; nextCursor: string }> =>
  callVelvetSdk(() =>
    sdkListProviderPortraitCandidates({
      path: { libraryId },
      query: { ...(cursor ? { cursor } : {}), ...(performerId ? { performerId } : {}) },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const listPerformerPortraitCandidates = async (
  libraryId: string,
  performerId: string,
  signal?: AbortSignal
): Promise<ProviderPortraitCandidate[]> => {
  const items: ProviderPortraitCandidate[] = [];
  let cursor = '';
  let hasMore = true;
  const seenCursors = new Set<string>();
  while (hasMore) {
    if (signal?.aborted) throw new DOMException('Aborted', 'AbortError');
    const page = await listProviderPortraitCandidates(libraryId, cursor, performerId, signal);
    items.push(...page.items);
    if (!page.nextCursor) break;
    // A repeated cursor would page forever; stop rather than loop.
    if (seenCursors.has(page.nextCursor)) {
      throw new Error('Velvet Server repeated a portrait candidate cursor.');
    }
    seenCursors.add(page.nextCursor);
    cursor = page.nextCursor;
    hasMore = Boolean(cursor);
  }
  return items;
};

export const listPeopleOperationalJobs = async (
  libraryId: string
): Promise<PeopleOperationalJob[]> => {
  const { items } = await callVelvetSdk(() =>
    listOperationalJobs({
      path: { libraryId },
      query: { type: 'extension_task', extensionId, limit: 20 },
      throwOnError: true,
    })
  );
  return items.map((item) => ({
    id: item.id,
    libraryId: item.libraryId,
    extensionId: item.extensionId ?? extensionId,
    status: item.status,
    progress: item.progress,
    attempt: item.attempt,
    maxAttempts: item.maxAttempts,
    ...(item.error?.message ? { errorMessage: item.error.message } : {}),
  }));
};

export const cancelPeopleOperationalJob = async (job: PeopleOperationalJob): Promise<void> => {
  await callVelvetSdk(() =>
    cancelOperationalJob({
      path: { libraryId: job.libraryId, jobId: job.id },
      throwOnError: true,
    })
  );
};

export const retryPeopleOperationalJob = async (job: PeopleOperationalJob): Promise<void> => {
  await callVelvetSdk(() =>
    retryExtensionOperationalJob({
      path: { libraryId: job.libraryId, jobId: job.id },
      body: { idempotencyKey: `people-retry-${job.id}-${Date.now()}` },
      throwOnError: true,
    })
  );
};

export const reviewRelationshipProposal = async (
  proposal: RelationshipProposal,
  decision: 'confirmed' | 'rejected'
): Promise<void> => {
  await callVelvetSdk(() =>
    reviewExtensionRelationshipProposal({
      path: { libraryId: proposal.libraryId, proposalId: proposal.id },
      body: { decision },
      throwOnError: true,
    })
  );
};

export const invokePeopleTask = async (task: string, payload: unknown): Promise<unknown> =>
  (
    await callVelvetSdk(() =>
      invokeExtensionTask({ path: { extensionId, task }, body: { payload }, throwOnError: true })
    )
  ).payload;

// Browser navigation target for the download; the generated client cannot drive a file download.
export const protectedPeopleExportURL = `/api/v1/extensions/${extensionId}/export?includeSensitiveData=true`;

export const restoreProtectedPeopleExport = async (file: File): Promise<void> => {
  await callVelvetSdk(() =>
    restoreExtensionData({
      path: { extensionId },
      query: { includeSensitiveData: true },
      body: file,
      throwOnError: true,
    })
  );
};
