import type { OfflineScope } from './scope.js';
import type { OfflineDocumentStorage } from './storage.js';

export type OfflineDownloadFailure =
  | 'network'
  | 'authentication'
  | 'permission'
  | 'server'
  | 'range'
  | 'integrity'
  | 'storage'
  | 'expired'
  | 'authorization'
  | 'clock';
export class OfflineDownloadError extends Error {
  readonly code:
    | 'invalid'
    | 'closed'
    | 'corrupt'
    | 'contention'
    | 'clock'
    | 'denied'
    | 'quota'
    | 'unavailable'
    | 'identity'
    | OfflineDownloadFailure;
  constructor(code: OfflineDownloadError['code']) {
    super(`Offline download: ${code}`);
    this.code = code;
  }
}

export const downloadStorageKey = (scope: OfflineScope) =>
  JSON.stringify([scope.server, scope.environment, scope.account]);

// Sign-out must also clear bytes left by a previous version, even when this
// client has no download UI. Never depend on importing a player to erase them.
export async function clearDownloads(
  scope: OfflineScope,
  storage: OfflineDocumentStorage,
  clock: () => number
) {
  const key = downloadStorageKey(scope);
  for (let attempt = 0; attempt < 32; attempt++) {
    const { revision } = await storage.read(key, 'downloads');
    if (!Number.isSafeInteger(revision) || revision < 0) throw new OfflineDownloadError('corrupt');
    const now = clock();
    const data = new TextEncoder().encode(
      JSON.stringify({
        version: 1,
        retired: true,
        scope,
        lastTime: Number.isSafeInteger(now) && now >= 0 ? now : 0,
        context: null,
        jobs: [],
      })
    );
    if (await storage.replace(key, 'downloads', revision, data, new Map(), new Set())) return;
  }
  throw new OfflineDownloadError('contention');
}
