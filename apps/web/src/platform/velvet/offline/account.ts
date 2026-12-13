import { OfflineDownloadManager } from './downloads.js';
import type { OfflineScope } from './scope.js';
import type { OfflineDocumentStorage } from './storage.js';
import { OfflineSyncSession } from './syncSession.js';
export { OfflineAccountError } from './syncSession.js';

export class OfflineAccountSession extends OfflineSyncSession {
  readonly downloads: OfflineDownloadManager;
  constructor(
    scope: OfflineScope,
    storage: OfflineDocumentStorage,
    options: {
      clock?: () => number;
      cacheBytes?: number;
      cacheEntries?: number;
      downloadBytes?: number;
      downloadItems?: number;
    } = {}
  ) {
    super(scope, storage, options);
    this.downloads = new OfflineDownloadManager(this.scope, storage, {
      clock: options.clock,
      maximumBytes: options.downloadBytes,
      maximumItems: options.downloadItems,
    });
  }
  override retire(): void {
    super.retire();
    this.downloads.retire();
  }
}
