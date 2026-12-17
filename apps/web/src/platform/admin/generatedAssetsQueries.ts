import { queryOptions, type QueryClient } from '@tanstack/react-query';

import { queryKeys } from '../query/keys';
import {
  generateCatalogArtwork,
  getGeneratedAsset,
  getLibraryFingerprints,
  listGeneratedAssets,
  listMediaCapabilities,
  listMediaDevices,
  regenerateGeneratedAsset,
  resetCatalogArtwork,
  selectCatalogArtwork,
  startLibraryFingerprintOperation,
  startSeekAssetGeneration,
  startThumbnailGeneration,
  type ArtworkTarget,
  type CatalogArtwork,
  type GeneratedAsset,
  type GeneratedAssetStatus,
  type LibraryFingerprintStatus,
  type SeekAssetGenerationRequest,
  type ThumbnailGenerationRequest,
} from '../velvet/generatedAssetsSdk';
import { defineAdminMutation } from './adminMutation';
import { refreshOperationalJobs } from './jobsQueries';
import { ACTIVE_SUMMARY_POLL_INTERVAL_MS, pollingBackoff } from './polling';
import { ACTIVE_ASSET_STATUSES, ACTIVE_POLL_INTERVAL_MS } from '../velvet/catalogArtworkQueries';

export const makeIdempotencyKey = (): string =>
  typeof crypto.randomUUID === 'function' ? crypto.randomUUID() : `web-${Date.now().toString(36)}`;

/** Polls while any listed asset is still generating. */
export const generatedAssetsQuery = (libraryId: string, status: GeneratedAssetStatus | '') =>
  queryOptions({
    queryKey: queryKeys.generatedAssets(libraryId, status),
    queryFn: ({ signal }) => listGeneratedAssets(libraryId, status || undefined, signal),
    enabled: Boolean(libraryId),
    refetchInterval: (query) =>
      query.state.data?.items.some((asset) => ACTIVE_ASSET_STATUSES.has(asset.status))
        ? ACTIVE_POLL_INTERVAL_MS
        : false,
  });

export const generatedAssetQuery = (asset: Pick<GeneratedAsset, 'libraryId' | 'id'> | null) =>
  queryOptions({
    queryKey: queryKeys.generatedAsset(asset?.libraryId ?? '', asset?.id ?? ''),
    queryFn: ({ signal }) => getGeneratedAsset(asset!.libraryId, asset!.id, signal),
    enabled: Boolean(asset),
  });

/** Device health and probes change as jobs run, so the page refreshes every 30 s. */
export const mediaDevicesQuery = () =>
  queryOptions({
    queryKey: queryKeys.mediaDevices(),
    queryFn: ({ signal }) => listMediaDevices(signal),
    staleTime: 15_000,
    refetchInterval: 30_000,
  });

export const mediaCapabilitiesQuery = () =>
  queryOptions({
    queryKey: queryKeys.mediaCapabilities(),
    queryFn: ({ signal }) => listMediaCapabilities(signal),
    staleTime: 60_000,
  });

/** New generation work shows up in the asset list and in Activity. */
const refreshGeneratedWork = (client: QueryClient): Promise<unknown> =>
  Promise.all([
    client.invalidateQueries({ queryKey: queryKeys.generatedAssetsRoot() }),
    refreshOperationalJobs(client),
  ]);

export type GeneratedAssetRequest =
  | { kind: 'thumbnail'; body: ThumbnailGenerationRequest }
  | { kind: 'seek'; body: SeekAssetGenerationRequest };

export const startGeneratedAssetMutation = defineAdminMutation({
  mutationFn: ({ libraryId, request }: { libraryId: string; request: GeneratedAssetRequest }) =>
    request.kind === 'thumbnail'
      ? startThumbnailGeneration(libraryId, request.body)
      : startSeekAssetGeneration(libraryId, request.body),
  onSuccess: (client) => refreshGeneratedWork(client),
});

export const regenerateGeneratedAssetMutation = defineAdminMutation({
  mutationFn: (asset: Pick<GeneratedAsset, 'libraryId' | 'id'>) =>
    regenerateGeneratedAsset(asset.libraryId, asset.id, makeIdempotencyKey()),
  onSuccess: (client) => refreshGeneratedWork(client),
});

const writeArtwork = (client: QueryClient, target: ArtworkTarget, artwork: CatalogArtwork) => {
  client.setQueryData(queryKeys.catalogArtwork(target), artwork);
  void refreshGeneratedWork(client);
};

/** Regenerates the current artwork's asset when there is one, otherwise generates new artwork. */
export const generateCatalogArtworkMutation = defineAdminMutation({
  mutationFn: async ({
    target,
    current,
  }: {
    target: ArtworkTarget;
    current: CatalogArtwork | undefined;
  }): Promise<CatalogArtwork> => {
    if (current?.assetId && !ACTIVE_ASSET_STATUSES.has(current.status)) {
      await regenerateGeneratedAsset(current.libraryId, current.assetId, makeIdempotencyKey());
      return { ...current, status: 'pending' as const };
    }
    return (await generateCatalogArtwork(target, makeIdempotencyKey())).artwork;
  },
  onSuccess: (client, artwork, { target }) => writeArtwork(client, target, artwork),
});

export const selectCatalogArtworkMutation = defineAdminMutation({
  mutationFn: ({ target, assetId }: { target: ArtworkTarget; assetId: string }) =>
    selectCatalogArtwork(target, assetId),
  onSuccess: (client, artwork, { target }) => writeArtwork(client, target, artwork),
});

export const resetCatalogArtworkMutation = defineAdminMutation({
  mutationFn: async (target: ArtworkTarget): Promise<CatalogArtwork> => {
    await resetCatalogArtwork(target);
    return {
      ...target,
      assetId: '',
      recipeVersion: '',
      status: 'missing',
      url: '',
      createdAt: null,
      updatedAt: null,
    };
  },
  onSuccess: (client, artwork, target) => writeArtwork(client, target, artwork),
});

const ACTIVE_OPERATION_STATUSES = new Set<string>(['queued', 'running', 'cancelling']);
const FINGERPRINT_OPERATION_POLL_INTERVAL_MS = 5_000;

/** True while a library-wide fingerprint operation is still walking the library. */
export const fingerprintOperationActive = (status: LibraryFingerprintStatus | undefined): boolean =>
  [status?.queueMissing, status?.retryFailed].some(
    (job) => job && ACTIVE_OPERATION_STATUSES.has(job.status)
  );

/** Polls quickly while an operation runs and slowly while fingerprint jobs are queued. */
export const libraryFingerprintsQuery = (libraryId: string) =>
  queryOptions({
    queryKey: queryKeys.libraryFingerprints(libraryId),
    queryFn: ({ signal }) => getLibraryFingerprints(libraryId, signal),
    enabled: Boolean(libraryId),
    refetchInterval: (query) => {
      const status = query.state.data;
      if (fingerprintOperationActive(status)) {
        return pollingBackoff(
          FINGERPRINT_OPERATION_POLL_INTERVAL_MS,
          query.state.fetchFailureCount
        );
      }
      return status && status.queued + status.running > 0
        ? pollingBackoff(ACTIVE_SUMMARY_POLL_INTERVAL_MS, query.state.fetchFailureCount)
        : false;
    },
  });

export const startLibraryFingerprintOperationMutation = defineAdminMutation({
  mutationFn: ({
    libraryId,
    operation,
    reason,
  }: {
    libraryId: string;
    reason?: string;
    operation: 'queue-missing' | 'retry-failed';
  }) => startLibraryFingerprintOperation(libraryId, operation, reason),
  onSuccess: (client, _result, { libraryId }) =>
    Promise.all([
      client.invalidateQueries({ queryKey: queryKeys.libraryFingerprints(libraryId) }),
      client.invalidateQueries({ queryKey: queryKeys.generatedAssetsRoot() }),
      refreshOperationalJobs(client),
    ]),
});
