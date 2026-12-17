import {
  generateCatalogArtwork as sdkGenerateCatalogArtwork,
  getCatalogArtwork as sdkGetCatalogArtwork,
  getGeneratedAsset as sdkGetGeneratedAsset,
  getLibraryFingerprints as sdkGetLibraryFingerprints,
  listGeneratedAssets as sdkListGeneratedAssets,
  listMediaCapabilities as sdkListMediaCapabilities,
  listMediaDevices as sdkListMediaDevices,
  queueMissingLibraryFingerprints as sdkQueueMissingLibraryFingerprints,
  retryFailedLibraryFingerprints as sdkRetryFailedLibraryFingerprints,
  regenerateGeneratedAsset as sdkRegenerateGeneratedAsset,
  rejectStudioMarkCrop as sdkRejectStudioMarkCrop,
  reprobeMediaDevices as sdkReprobeMediaDevices,
  resetCatalogArtwork as sdkResetCatalogArtwork,
  selectCatalogArtwork as sdkSelectCatalogArtwork,
  startClipGeneration as sdkStartClipGeneration,
  startSeekAssetGeneration as sdkStartSeekAssetGeneration,
  startThumbnailGeneration as sdkStartThumbnailGeneration,
  startTranscodedRendition as sdkStartTranscodedRendition,
  undoStudioMarkCropRejection as sdkUndoStudioMarkCropRejection,
  uploadCatalogArtwork as sdkUploadCatalogArtwork,
  type ArtworkRole,
  type ArtworkTargetKind,
  type CatalogArtwork,
  type CatalogArtworkJob,
  type ArtworkUploadRequest,
  type GeneratedAsset,
  type GeneratedAssetJob,
  type GeneratedAssetStatus,
  type LibraryFingerprintOperation,
  type LibraryFingerprintStatus,
  type MediaCapability,
  type MediaDevice,
  type MediaDeviceGraph,
  type MediaDeviceLost,
  type SeekAssetGenerationRequest,
  type SeekAssetType,
  type ThumbnailGenerationRequest,
  type TranscodedRenditionRequest,
  type ClipGenerationRequest,
} from './generated';
import { callVelvetSdk as call, compatibleVelvetSignal as compatibleSignal } from './sdkTransport';

export type { GeneratedAsset, GeneratedAssetJob, GeneratedAssetStatus, MediaCapability };
export type { MediaDevice, MediaDeviceGraph, MediaDeviceLost };
export type { LibraryFingerprintOperation, LibraryFingerprintStatus };
export type { ClipGenerationRequest };
export type { TranscodedRenditionRequest };
export type { SeekAssetGenerationRequest, SeekAssetType, ThumbnailGenerationRequest };
export type { ArtworkRole, ArtworkTargetKind, CatalogArtwork, CatalogArtworkJob };
export type { ArtworkUploadRequest };

export interface ArtworkTarget {
  libraryId: string;
  targetKind: ArtworkTargetKind;
  targetId: string;
  role: ArtworkRole;
}

const artworkPath = ({ libraryId, targetKind, targetId, role }: ArtworkTarget) => ({
  libraryId,
  targetKind,
  targetId,
  role,
});

export const getCatalogArtwork = (
  target: ArtworkTarget,
  signal?: AbortSignal,
  priority?: RequestPriority
): Promise<CatalogArtwork> =>
  call(() =>
    sdkGetCatalogArtwork({
      ...(priority ? { priority } : {}),
      path: artworkPath(target),
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );

export const generateCatalogArtwork = (
  target: ArtworkTarget,
  idempotencyKey: string,
  frame?: { renditionId: string; timestampMs: number }
): Promise<CatalogArtworkJob> =>
  call(() =>
    sdkGenerateCatalogArtwork({
      path: artworkPath(target),
      body: { idempotencyKey, ...frame },
      throwOnError: true,
    })
  );

/**
 * Rejects the emblem the server cut from a studio's logo as its square mark:
 * the mark falls back to a provider's square image or none,
 * and no emblem is cut for the studio again until the rejection is undone.
 */
export const rejectStudioMarkCrop = (
  libraryId: string,
  studioId: string
): Promise<CatalogArtwork> =>
  call(() => sdkRejectStudioMarkCrop({ path: { libraryId, studioId }, throwOnError: true }));

/** Lets the server cut an emblem from the studio's logo again. */
export const undoStudioMarkCropRejection = (
  libraryId: string,
  studioId: string
): Promise<CatalogArtwork> =>
  call(() => sdkUndoStudioMarkCropRejection({ path: { libraryId, studioId }, throwOnError: true }));

export const selectCatalogArtwork = (
  target: ArtworkTarget,
  assetId: string
): Promise<CatalogArtwork> =>
  call(() =>
    sdkSelectCatalogArtwork({
      path: artworkPath(target),
      body: { assetId },
      throwOnError: true,
    })
  );

export const resetCatalogArtwork = (target: ArtworkTarget): Promise<void> =>
  call(() => sdkResetCatalogArtwork({ path: artworkPath(target), throwOnError: true }));

export const uploadCatalogArtwork = (
  target: ArtworkTarget,
  body: ArtworkUploadRequest
): Promise<CatalogArtworkJob> =>
  call(() => sdkUploadCatalogArtwork({ path: artworkPath(target), body, throwOnError: true }));

export const listGeneratedAssets = (
  libraryId: string,
  status?: GeneratedAssetStatus,
  signal?: AbortSignal
): Promise<{ items: GeneratedAsset[] }> =>
  call(() =>
    sdkListGeneratedAssets({
      path: { libraryId },
      query: { limit: 100, ...(status ? { status } : {}) },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );

export const getGeneratedAsset = (
  libraryId: string,
  assetId: string,
  signal?: AbortSignal
): Promise<GeneratedAsset> =>
  call(() =>
    sdkGetGeneratedAsset({
      path: { libraryId, assetId },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );

export const listMediaCapabilities = (
  signal?: AbortSignal
): Promise<{ items: MediaCapability[] }> =>
  call(() =>
    sdkListMediaCapabilities({
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  ).then((page) => ({
    items: page.items.map((capability) => ({
      ...capability,
      reasonCodes: Array.isArray(capability.reasonCodes) ? capability.reasonCodes : [],
    })),
  }));

export const startThumbnailGeneration = (
  libraryId: string,
  request: ThumbnailGenerationRequest
): Promise<GeneratedAssetJob> =>
  call(() =>
    sdkStartThumbnailGeneration({
      path: { libraryId },
      body: request,
      throwOnError: true,
    })
  );

export const startClipGeneration = (
  libraryId: string,
  request: ClipGenerationRequest
): Promise<GeneratedAssetJob> =>
  call(() =>
    sdkStartClipGeneration({
      path: { libraryId },
      body: request,
      throwOnError: true,
    })
  );

export const startSeekAssetGeneration = (
  libraryId: string,
  request: SeekAssetGenerationRequest
): Promise<GeneratedAssetJob> =>
  call(() =>
    sdkStartSeekAssetGeneration({
      path: { libraryId },
      body: request,
      throwOnError: true,
    })
  );

export const startTranscodedRendition = (
  libraryId: string,
  renditionId: string,
  request: TranscodedRenditionRequest
): Promise<GeneratedAssetJob> =>
  call(() =>
    sdkStartTranscodedRendition({
      path: { libraryId, renditionId },
      body: request,
      throwOnError: true,
    })
  );

export const regenerateGeneratedAsset = (
  libraryId: string,
  assetId: string,
  idempotencyKey: string
): Promise<GeneratedAssetJob> =>
  call(() =>
    sdkRegenerateGeneratedAsset({
      path: { libraryId, assetId },
      body: { idempotencyKey },
      throwOnError: true,
    })
  );

export const getLibraryFingerprints = (
  libraryId: string,
  signal?: AbortSignal
): Promise<LibraryFingerprintStatus> =>
  call(() =>
    sdkGetLibraryFingerprints({
      path: { libraryId },
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  );

/** Starts, or returns the already running, library-wide fingerprint operation. */
export const startLibraryFingerprintOperation = (
  libraryId: string,
  operation: 'queue-missing' | 'retry-failed',
  reason?: string
): Promise<LibraryFingerprintOperation> =>
  call(() =>
    operation === 'queue-missing'
      ? sdkQueueMissingLibraryFingerprints({ path: { libraryId }, throwOnError: true })
      : sdkRetryFailedLibraryFingerprints({
          query: reason ? { reason } : undefined,
          path: { libraryId },
          throwOnError: true,
        })
  );

/** Every media device (each GPU of every vendor, then the CPU) and its graph per operation. */
export const listMediaDevices = (
  signal?: AbortSignal
): Promise<{ items: MediaDevice[]; lostDevices: MediaDeviceLost[] }> =>
  call(() =>
    sdkListMediaDevices({
      signal: compatibleSignal(signal),
      throwOnError: true,
    })
  ).then((page) => ({
    items: (page.items ?? []).map((device) => ({
      ...device,
      graphs: (Array.isArray(device.graphs) ? device.graphs : []).map((graph) => ({
        ...graph,
        notes: Array.isArray(graph.notes) ? graph.notes : [],
        background: {
          path: graph.background?.path ?? 'gpu',
          reason: graph.background?.reason ?? 'no_measurement',
          measurements: Array.isArray(graph.background?.measurements)
            ? graph.background.measurements
            : [],
        },
      })),
    })),
    lostDevices: Array.isArray(page.lostDevices) ? page.lostDevices : [],
  }));

/** Re-runs every GPU's probes in the background (a busy GPU once it is idle). */
export const reprobeMediaDevices = (): Promise<void> =>
  call(() => sdkReprobeMediaDevices({ throwOnError: true })).then(() => undefined);
