import { useEffect, useMemo } from 'react';
import { t } from '@lingui/core/macro';
import {
  infiniteQueryOptions,
  queryOptions,
  useQueryClient,
  type QueryClient,
} from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import { listCanonicalScenes, type CanonicalSceneListOptions } from '../velvet/canonicalScenesSdk';
import { defineAdminMutation } from './adminMutation';
import { refreshOperationalJobs } from './jobsQueries';
import { refreshCatalogEntity } from './catalogEntitiesQueries';
import { refreshSceneArtwork } from '../velvet/catalogArtworkQueries';
import {
  MetadataImportError,
  metadataImportProblem,
  metadataJobOutcome,
} from './metadataJobOutcome';
import {
  METADATA_JOB_TIMEOUT_MS,
  MetadataJobFailure,
  wait,
  waitForMetadataJob,
} from './waitForMetadataJob';
import { metadataRefreshReason } from './metadataRefreshReasons';
import { VelvetSdkError } from '../velvet/sdkTransport';
import {
  approveMetadataProviderHosts,
  clearMetadataProviderHold,
  clearMetadataOverride,
  getMetadataComparison,
  getSceneMetadataMatchEvidence,
  listMetadataMatchCandidates,
  listSceneLinkReviews,
  reviewMetadataMatchCandidate,
  runMetadataProvider,
  type MetadataProvider,
  type MetadataMatchCandidate,
  listMetadataProviders,
  queueMetadataProviderRefresh,
  revealMetadataProviderCredential,
  searchMetadataProviderExistingScenes,
  setMetadataOverride,
  setupMetadataProvider,
  testMetadataProviderSetup,
  type MetadataProviderSetupInput,
  type MetadataRefreshScope,
} from './metadataApi';
import { randomUUID } from '../../utils/randomUUID';

export const metadataProvidersQuery = (libraryId: string) =>
  queryOptions({
    queryKey: queryKeys.metadataProviders(libraryId),
    queryFn: ({ signal }) => listMetadataProviders(libraryId, signal),
    enabled: Boolean(libraryId),
  });

export const sceneMatchEvidenceQuery = (libraryId: string, sceneId: string) =>
  queryOptions({
    queryKey: queryKeys.sceneMatchEvidence(libraryId, sceneId),
    queryFn: ({ signal }) => getSceneMetadataMatchEvidence(libraryId, sceneId, signal),
    enabled: Boolean(libraryId && sceneId),
    staleTime: 30_000,
  });

/** The saved API key, read fresh for the edit form and never kept in the cache. */
export const metadataProviderCredentialQuery = (libraryId: string, providerId: string) =>
  queryOptions({
    queryKey: queryKeys.metadataProviderCredential(libraryId, providerId),
    queryFn: ({ signal }) => revealMetadataProviderCredential(libraryId, providerId, signal),
    staleTime: 0,
    gcTime: 0,
  });

export const metadataComparisonQuery = (libraryId: string, entityId: string, field: string) =>
  queryOptions({
    queryKey: queryKeys.metadataComparison(libraryId, entityId, field),
    queryFn: ({ signal }) => getMetadataComparison(libraryId, entityId, field, signal),
  });

export type ReviewInboxFilter = NonNullable<CanonicalSceneListOptions['review']>;

export const reviewInboxQuery = (libraryId: string, filter: ReviewInboxFilter) =>
  infiniteQueryOptions({
    queryKey: queryKeys.reviewInboxScenes(libraryId, filter),
    initialPageParam: null as string | null,
    queryFn: ({ pageParam, signal }) =>
      listCanonicalScenes(libraryId, pageParam, undefined, signal, { review: filter, limit: 20 }),
    getNextPageParam: (page) => page.nextCursor ?? undefined,
  });

interface ProviderSetupVariables {
  libraryId: string;
  input: MetadataProviderSetupInput;
}

/** Checks credentials without saving; nothing cached changes. */
export const testMetadataProviderSetupMutation = defineAdminMutation({
  mutationFn: ({ libraryId, input }: ProviderSetupVariables) =>
    testMetadataProviderSetup(libraryId, input),
});

/** Test on demand using the saved key; never retain it in query or mutation data. */
export const testSavedMetadataProviderMutation = defineAdminMutation({
  mutationFn: async ({
    libraryId,
    providerId,
    keyless,
    input,
  }: {
    libraryId: string;
    providerId: string;
    keyless: boolean;
    input: Omit<MetadataProviderSetupInput, 'apiKey'>;
  }) => {
    const apiKey = keyless
      ? 'public'
      : await revealMetadataProviderCredential(libraryId, providerId);
    await testMetadataProviderSetup(libraryId, { ...input, apiKey });
  },
});

export const setupMetadataProviderMutation = defineAdminMutation({
  mutationFn: ({ libraryId, input }: ProviderSetupVariables) =>
    setupMetadataProvider(libraryId, input),
  // A provider is shared across libraries, so every library's provider list may change.
  onSuccess: (client) => client.invalidateQueries({ queryKey: queryKeys.metadataProvidersRoot() }),
});

export const approveMetadataProviderHostsMutation = defineAdminMutation({
  mutationFn: async (
    targets: Array<{
      libraryId: string;
      providerId: string;
      hosts: string[];
    }>
  ) => {
    // Wait for every write before refreshing, including partial failures. The grouped connection
    // must never display stale approvals while another library's write is still in flight.
    const results = await Promise.allSettled(
      targets.map(({ libraryId, providerId, hosts }) =>
        approveMetadataProviderHosts(libraryId, providerId, hosts)
      )
    );
    const failure = results.find((result) => result.status === 'rejected');
    if (failure?.status === 'rejected') throw failure.reason;
  },
  onSuccess: (client) => client.invalidateQueries({ queryKey: queryKeys.metadataProvidersRoot() }),
  onError: (client) => client.invalidateQueries({ queryKey: queryKeys.metadataProvidersRoot() }),
});

export const clearMetadataProviderHoldMutation = defineAdminMutation({
  mutationFn: async (targets: Array<{ libraryId: string; providerId: string }>) => {
    // A shared connection is held per library binding; clear every one before refreshing.
    const results = await Promise.allSettled(
      targets.map(({ libraryId, providerId }) => clearMetadataProviderHold(libraryId, providerId))
    );
    const failure = results.find((result) => result.status === 'rejected');
    if (failure?.status === 'rejected') throw failure.reason;
  },
  onSuccess: (client) => client.invalidateQueries({ queryKey: queryKeys.metadataProvidersRoot() }),
  onError: (client) => client.invalidateQueries({ queryKey: queryKeys.metadataProvidersRoot() }),
});

/**
 * Searches existing scenes with every eligible library binding of a connection. Resolves to
 * whether any binding had scenes to search.
 */
export const searchExistingScenesMutation = defineAdminMutation({
  mutationFn: async (targets: Array<{ libraryId: string; providerId: string }>) => {
    const results = await Promise.allSettled(
      targets.map(({ libraryId, providerId }) =>
        searchMetadataProviderExistingScenes(libraryId, providerId)
      )
    );
    const failure = results.find((result) => result.status === 'rejected');
    if (failure?.status === 'rejected') throw failure.reason;
    return results.some((result) => result.status === 'fulfilled' && result.value.queued);
  },
  onSuccess: (client) => {
    void refreshOperationalJobs(client);
  },
});

export const queueMetadataRefreshMutation = defineAdminMutation({
  mutationFn: ({ libraryId, scope }: { libraryId: string; scope: MetadataRefreshScope }) =>
    queueMetadataProviderRefresh(libraryId, scope),
  onSuccess: (client) => {
    void refreshOperationalJobs(client);
  },
});

interface MetadataFieldTarget {
  libraryId: string;
  entityId: string;
  field: string;
}

const refreshMetadataField = (
  client: QueryClient,
  { libraryId, entityId, field }: MetadataFieldTarget
): void => {
  void client.invalidateQueries({
    queryKey: queryKeys.metadataComparison(libraryId, entityId, field),
  });
  void client.invalidateQueries({ queryKey: queryKeys.historySceneSummariesRoot() });
  // The canonical value is what entity reads show.
  void client.invalidateQueries({ queryKey: queryKeys.adminCatalogEntity(libraryId, entityId) });
  void client.invalidateQueries({ queryKey: queryKeys.catalogEntity(libraryId, entityId) });
  void client.invalidateQueries({ queryKey: queryKeys.catalogEntityById(entityId) });
};

export const setMetadataOverrideMutation = defineAdminMutation({
  mutationFn: ({ libraryId, entityId, field, value }: MetadataFieldTarget & { value: unknown }) =>
    setMetadataOverride(libraryId, entityId, field, value),
  onSuccess: (client, _resolution, target) => refreshMetadataField(client, target),
});

export const clearMetadataOverrideMutation = defineAdminMutation({
  mutationFn: ({ libraryId, entityId, field }: MetadataFieldTarget) =>
    clearMetadataOverride(libraryId, entityId, field),
  onSuccess: (client, _resolution, target) => refreshMetadataField(client, target),
});

interface MetadataTarget {
  libraryId: string;
  entityId: string;
  entityKind: 'scene' | 'performer' | 'studio';
  isFilm?: boolean;
}

export const isTMDBPlugin = (provider: MetadataProvider) =>
  provider.pluginId === 'app.velvetproject.metadata.tmdb';

export const requiresFilmForScene = (provider: MetadataProvider) =>
  provider.key === 'tmdb' || provider.adapter === 'tmdb' || isTMDBPlugin(provider);

/** Only providers capable of this entity kind participate in interactive and bulk work. */
export const metadataProvidersForEntity = (
  providers: MetadataProvider[],
  entityKind: MetadataTarget['entityKind'],
  isFilm = false
): MetadataProvider[] =>
  providers.filter((provider) => {
    if (!provider.enabled || !provider.outboundEnabled) return false;
    if (entityKind === 'performer' && isTMDBPlugin(provider)) return true;
    if (requiresFilmForScene(provider)) return entityKind === 'scene' && isFilm;
    const performerWebsite =
      provider.key === 'babepedia' ||
      provider.key === 'boobpedia' ||
      provider.pluginId === 'app.velvetproject.metadata.babepedia' ||
      provider.pluginId === 'app.velvetproject.metadata.boobpedia';
    const sceneOnly =
      provider.key === 'timestamp_trade' ||
      provider.key === 'javdb' ||
      provider.pluginId === 'app.velvetproject.metadata.timestamp-trade' ||
      provider.pluginId === 'app.velvetproject.metadata.javdb';
    return (
      (!performerWebsite || entityKind === 'performer') && (!sceneOnly || entityKind === 'scene')
    );
  });

interface MetadataCandidates {
  candidates: MetadataMatchCandidate[];
  choices: MetadataMatchCandidate[];
}

export const metadataMatchCandidatesQuery = (
  libraryId: string,
  providerId: string,
  entityId: string
) =>
  queryOptions({
    queryKey: queryKeys.metadataMatchCandidates(libraryId, providerId, entityId),
    queryFn: async ({ signal }): Promise<MetadataCandidates> => {
      const candidates = await listMetadataMatchCandidates(libraryId, providerId, entityId, signal);
      return { candidates, choices: candidates.filter((candidate) => candidate.available) };
    },
    staleTime: 15_000,
  });

/** A scene's pending studio conflicts and name ties from one provider. */
export const sceneLinkReviewsQuery = (libraryId: string, providerId: string, sceneId: string) =>
  queryOptions({
    queryKey: queryKeys.sceneLinkReviews(libraryId, providerId, sceneId),
    queryFn: ({ signal }) => listSceneLinkReviews(libraryId, providerId, sceneId, signal),
    staleTime: 15_000,
  });

const newRunKey = (entityId: string, providerId: string): string => {
  const nonce = randomUUID();
  return `manual-refresh-${entityId}-${providerId}-${nonce}`;
};

/** Includes candidates: an already-mounted Find match must observe a completed refresh. */
const refreshMetadata = async (
  client: QueryClient,
  { libraryId, entityId, entityKind }: MetadataTarget,
  providerIds: string[],
  candidates = true
): Promise<void> => {
  const invalidations = [
    ...providerIds.flatMap((providerId) => [
      client.invalidateQueries({
        queryKey: queryKeys.metadataEntityEvents(libraryId, providerId, entityId),
      }),
      // A refresh can hold a new studio conflict or name tie for review.
      client.invalidateQueries({
        queryKey: queryKeys.sceneLinkReviews(libraryId, providerId, entityId),
      }),
      ...(candidates
        ? [
            client.invalidateQueries({
              queryKey: queryKeys.metadataMatchCandidates(libraryId, providerId, entityId),
            }),
          ]
        : []),
    ]),
    client.invalidateQueries({ queryKey: queryKeys.sceneMatchEvidence(libraryId, entityId) }),
    client.invalidateQueries({ queryKey: queryKeys.reviewInbox(libraryId) }),
    client.invalidateQueries({ queryKey: queryKeys.providerPortraits(libraryId, entityId) }),
    refreshOperationalJobs(client),
  ];
  if (entityKind === 'scene') {
    invalidations.push(refreshSceneArtwork(client, libraryId, entityId).then(() => undefined));
    invalidations.push(client.invalidateQueries({ queryKey: queryKeys.scenesRoot() }));
    // The edit form reads the catalog graph, while browse reads the canonical scene.
    invalidations.push(
      client.invalidateQueries({ queryKey: queryKeys.catalogEntity(libraryId, entityId) })
    );
    invalidations.push(
      client.invalidateQueries({ queryKey: queryKeys.adminCatalogEntity(libraryId, entityId) }),
      client.invalidateQueries({ queryKey: queryKeys.catalogEntityById(entityId) })
    );
  } else {
    refreshCatalogEntity(client, libraryId, entityKind, entityId);
  }
  await Promise.all(invalidations);
};

/** One provider whose refresh needs attention, and why. */
export interface MetadataRefreshProblem {
  providerId: string;
  providerName: string;
  /** The row's short state. */
  label: string;
  message: string;
  /** The job to open in Activity, when one ran. */
  jobId?: string;
}

const metadataDeadline = (controller: AbortController): ReturnType<typeof setTimeout> =>
  globalThis.setTimeout(
    () =>
      controller.abort(
        new DOMException(
          t`Metadata refresh is still running. Check Activity for progress.`,
          'TimeoutError'
        )
      ),
    METADATA_JOB_TIMEOUT_MS
  );

/**
 * One entity editor owns the interactive lifecycle. Aborting stops browser work, never Core's
 * durable job. A newer intent supersedes earlier work for that provider (or the whole refresh).
 */
export const useMetadataWorkflow = ({
  libraryId,
  entityId,
  entityKind,
  isFilm,
}: MetadataTarget) => {
  const client = useQueryClient();
  const workflow = useMemo(() => {
    const target = { libraryId, entityId, entityKind };
    const active = new Map<string, AbortController>();
    const cancel = () => {
      active.forEach((controller) => controller.abort());
      active.clear();
    };
    const execute = async <T>(
      scope: string,
      operation: (signal: AbortSignal) => Promise<T>
    ): Promise<T> => {
      if (scope === '*') cancel();
      else {
        active.get('*')?.abort();
        active.get(scope)?.abort();
      }
      const controller = new AbortController();
      active.set(scope, controller);
      const timeout = metadataDeadline(controller);
      let rejectAborted: () => void = () => {};
      try {
        // A transport may be unable to cancel a response already in flight. Settle the
        // superseded intent now; run/search still guard eventual response writes.
        return await new Promise<T>((resolve, reject) => {
          rejectAborted = () => reject(controller.signal.reason);
          controller.signal.addEventListener('abort', rejectAborted, { once: true });
          void operation(controller.signal).then(resolve, reject);
        });
      } catch (error) {
        if (controller.signal.aborted && !(error instanceof MetadataImportError))
          throw controller.signal.reason;
        throw error;
      } finally {
        controller.signal.removeEventListener('abort', rejectAborted);
        globalThis.clearTimeout(timeout);
        if (active.get(scope) === controller) active.delete(scope);
      }
    };
    const run = async (
      providerId: string,
      signal: AbortSignal,
      options: { searchQuery?: string; externalId?: string } = {},
      runEntityId = entityId
    ) => {
      signal.throwIfAborted();
      const job = await runMetadataProvider(
        libraryId,
        providerId,
        runEntityId,
        newRunKey(runEntityId, providerId),
        { ...options, signal }
      );
      signal.throwIfAborted();
      const completed = await waitForMetadataJob(libraryId, job.id, signal);
      signal.throwIfAborted();
      return completed;
    };
    return {
      cancel,
      search: (providerId: string, options: { searchQuery?: string; externalId?: string }) =>
        execute(providerId, async (signal) => {
          const queryKey = queryKeys.metadataMatchCandidates(libraryId, providerId, entityId);
          // Stop an older query response from overwriting reconciliation or a saved decision.
          await client.cancelQueries({ queryKey });
          const previous = client.getQueryData<MetadataCandidates>(queryKey)?.candidates ?? [];
          const observedAt = previous.reduce(
            (latest, candidate) => Math.max(latest, Date.parse(candidate.observedAt) || 0),
            0
          );
          try {
            const completed = await run(providerId, signal, options);
            let refreshed = await listMetadataMatchCandidates(
              libraryId,
              providerId,
              entityId,
              signal
            );
            signal.throwIfAborted();
            if (
              observedAt > 0 &&
              !refreshed.some((candidate) => (Date.parse(candidate.observedAt) || 0) > observedAt)
            )
              refreshed = [];
            const confirmed = (
              client.getQueryData<MetadataCandidates>(queryKey)?.candidates ?? previous
            ).filter((candidate) => candidate.status === 'matched');
            client.setQueryData<MetadataCandidates>(queryKey, {
              candidates: [
                ...refreshed,
                ...confirmed.filter(
                  (candidate) => !refreshed.some((item) => item.id === candidate.id)
                ),
              ],
              choices: refreshed.filter((candidate) => candidate.available),
            });
            return { applied: metadataJobOutcome(completed).state === 'applied' };
          } finally {
            if (!signal.aborted) await refreshMetadata(client, target, [providerId], false);
          }
        }),
      approve: (providerId: string, candidateId: string) => {
        let identitySaved = false;
        return execute(providerId, async (signal) => {
          const queryKey = queryKeys.metadataMatchCandidates(libraryId, providerId, entityId);
          await client.cancelQueries({ queryKey });
          const updated = await reviewMetadataMatchCandidate(
            libraryId,
            providerId,
            candidateId,
            'matched',
            signal
          );
          identitySaved = true;
          signal.throwIfAborted();
          // The review write establishes identity even if import fails or the editor closes.
          client.setQueryData<MetadataCandidates>(queryKey, (current) => {
            const replace = (candidates: MetadataMatchCandidate[]) => {
              const replaced = candidates.map((candidate) =>
                candidate.id === updated.id
                  ? updated
                  : candidate.status === 'matched'
                    ? { ...candidate, status: 'pending' as const }
                    : candidate
              );
              return replaced.some((candidate) => candidate.id === updated.id)
                ? replaced
                : [...replaced, updated];
            };
            return {
              candidates: replace(current?.candidates ?? []),
              choices: replace(current?.choices ?? []).filter((candidate) => candidate.available),
            };
          });
          // The source ID redirects after a version merge. Run imports against the surviving film.
          const owner =
            entityKind === 'scene' && updated.matchedEntityId ? updated.matchedEntityId : entityId;
          try {
            signal.throwIfAborted();
            const completed = await run(providerId, signal, {}, owner);
            const problem = metadataImportProblem(completed);
            if (problem) throw new MetadataImportError(problem);
            return updated;
          } catch (error) {
            if (signal.aborted && signal.reason?.name === 'AbortError') throw signal.reason;
            throw new MetadataImportError(
              error instanceof MetadataImportError
                ? error.message
                : t`Check Activity for the import result before retrying.`
            );
          } finally {
            // The saved review response is authoritative; do not replace it with an older list.
            await refreshMetadata(client, target, [providerId], false);
            if (owner !== entityId)
              await refreshMetadata(client, { ...target, entityId: owner }, [providerId]);
          }
        }).catch((error) => {
          // The outer deadline settles immediately, before an uncancelable import
          // response returns. Preserve the already-durable identity outcome here too.
          if (identitySaved && error?.name === 'TimeoutError')
            throw new MetadataImportError(t`Check Activity for the import result before retrying.`);
          throw error;
        });
      },
      refresh: () =>
        execute('*', async (signal) => {
          const providers = metadataProvidersForEntity(
            client.getQueryData<MetadataProvider[]>(queryKeys.metadataProviders(libraryId)) ??
              (await listMetadataProviders(libraryId, signal)),
            entityKind,
            isFilm
          );
          try {
            const results = await Promise.allSettled(
              providers.map(async (provider) => ({
                provider,
                job: await run(provider.id, signal),
              }))
            );
            signal.throwIfAborted();
            // Each provider says only what happened to it, in its own words: a run
            // that succeeded with no match or a pending review is its normal state, not a problem.
            const problems: MetadataRefreshProblem[] = results.flatMap((result, index) => {
              const provider = providers[index];
              const base = { providerId: provider.id, providerName: provider.name };
              if (result.status === 'fulfilled') {
                const outcome = metadataJobOutcome(result.value.job);
                if (outcome.code === 'no_match' || outcome.code === 'review_required') return [];
                const description = metadataImportProblem(result.value.job);
                return description
                  ? [
                      {
                        ...base,
                        label: outcome.label,
                        message: description,
                        jobId: result.value.job.id,
                      },
                    ]
                  : [];
              }
              const error: unknown = result.reason;
              const code =
                error instanceof MetadataJobFailure || error instanceof VelvetSdkError
                  ? (error.code ?? '')
                  : '';
              const reason = metadataRefreshReason(code, provider.name, provider.holdUntil);
              return [
                {
                  ...base,
                  label: reason.label,
                  message: reason.message,
                  jobId: error instanceof MetadataJobFailure ? error.jobId : undefined,
                },
              ];
            });
            const completed = results.filter((result) => result.status === 'fulfilled').length;
            // What each provider's finished run found, so its row says it at once.
            const outcomes: Record<string, string> = {};
            results.forEach((result, index) => {
              if (result.status === 'fulfilled')
                outcomes[providers[index].id] = metadataJobOutcome(result.value.job).code;
            });
            return { completed, failed: problems.length, problems, outcomes };
          } finally {
            if (!signal.aborted)
              await refreshMetadata(
                client,
                target,
                providers.map((provider) => provider.id)
              );
          }
        }),
    };
  }, [client, libraryId, entityId, entityKind, isFilm]);
  const { cancel, ...commands } = workflow;
  useEffect(() => cancel, [cancel]);
  return commands;
};

// Retries can return the same durable job; one bounded observer per client/job is enough.
const backgroundJobs = new WeakMap<QueryClient, Set<string>>();
const followMetadataJob = (
  client: QueryClient,
  target: MetadataTarget,
  providerId: string,
  jobId: string
): void => {
  let jobs = backgroundJobs.get(client);
  if (!jobs) {
    jobs = new Set();
    backgroundJobs.set(client, jobs);
  }
  const key = `${target.libraryId}:${jobId}`;
  if (jobs.has(key)) return;
  jobs.add(key);
  const controller = new AbortController();
  const timeout = metadataDeadline(controller);
  void (async () => {
    try {
      // A temporary failed status read must not retire observation while Core is still working.
      for (;;) {
        try {
          await waitForMetadataJob(target.libraryId, jobId, controller.signal);
          break;
        } catch (error) {
          if (controller.signal.aborted || error instanceof MetadataJobFailure) break;
          await wait(500, controller.signal);
        }
      }
    } finally {
      globalThis.clearTimeout(timeout);
      jobs.delete(key);
      await refreshMetadata(client, target, [providerId]);
    }
  })().catch(() => {
    /* Failed catalog reads remain invalidated for their mounted observers. */
  });
};

/** Queue acceptance is distinct from completion; accepted jobs reconcile every mounted read later. */
export const queueSceneMetadataRefresh = async (
  client: QueryClient,
  libraryId: string,
  sceneIds: string[],
  nonce: string,
  options: {
    signal?: AbortSignal;
    isFilm?: (entityId: string) => boolean;
    onProgress?: (item: { entityId: string; queued: number; providerCount: number }) => void;
  } = {}
): Promise<{
  accepted: string[];
  failed: string[];
  requestCount: number;
  providerCount: number;
}> => {
  const controller = new AbortController();
  const abort = () => controller.abort(options.signal?.reason);
  if (options.signal?.aborted) abort();
  options.signal?.addEventListener('abort', abort, { once: true });
  const timeout = metadataDeadline(controller);
  const signal = controller.signal;
  const accepted: string[] = [];
  const failed: string[] = [];
  let requestCount = 0;
  try {
    const available = await listMetadataProviders(libraryId, signal);
    signal.throwIfAborted();
    let providerCount = 0;
    for (const entityId of new Set(sceneIds)) {
      const providers = metadataProvidersForEntity(available, 'scene', options.isFilm?.(entityId));
      providerCount = Math.max(providerCount, providers.length);
      let queued = 0;
      for (const provider of providers) {
        signal.throwIfAborted();
        try {
          const job = await runMetadataProvider(
            libraryId,
            provider.id,
            entityId,
            `browse-refresh:${entityId}:${provider.id}:${nonce}`,
            { background: true, signal }
          );
          queued++;
          requestCount++;
          followMetadataJob(
            client,
            { libraryId, entityId, entityKind: 'scene' },
            provider.id,
            job.id
          );
        } catch (error) {
          if (signal.aborted) throw error;
        }
      }
      signal.throwIfAborted();
      (providers.length > 0 && queued === providers.length ? accepted : failed).push(entityId);
      if (providers.length)
        options.onProgress?.({ entityId, queued, providerCount: providers.length });
    }
    return { accepted, failed, requestCount, providerCount };
  } finally {
    globalThis.clearTimeout(timeout);
    options.signal?.removeEventListener('abort', abort);
    void refreshOperationalJobs(client);
  }
};
