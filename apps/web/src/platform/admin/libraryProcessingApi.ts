import {
  getLibraryProcessing,
  regenerateGeneratedAsset,
  retryLibraryInspection,
  type LibraryProcessingSummary,
  type ProcessingFailure,
} from '../velvet/generated';
import { callVelvetSdk, compatibleVelvetSignal } from '../velvet/sdkTransport';
import { randomUUID } from '../../utils/randomUUID';

export type { LibraryProcessingSummary, ProcessingFailure };

export const loadLibraryProcessing = async (
  libraryId: string,
  signal?: AbortSignal
): Promise<LibraryProcessingSummary> =>
  callVelvetSdk(() =>
    getLibraryProcessing({
      path: { libraryId },
      signal: compatibleVelvetSignal(signal),
      throwOnError: true,
    })
  );

export const retryProcessingFailure = async (
  libraryId: string,
  failure: ProcessingFailure
): Promise<void> => {
  if (failure.kind === 'inspection') {
    await callVelvetSdk(() =>
      retryLibraryInspection({ path: { libraryId, blobId: failure.id }, throwOnError: true })
    );
  } else {
    await callVelvetSdk(() =>
      regenerateGeneratedAsset({
        path: { libraryId, assetId: failure.id },
        body: { idempotencyKey: randomUUID() },
        throwOnError: true,
      })
    );
  }
};
