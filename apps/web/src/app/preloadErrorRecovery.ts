import { signingOut } from '../modules/user-data/accountState';
import { VelvetSdkError } from '../platform/velvet/velvetSdkError';

interface PreloadErrorStorage {
  getItem(key: string): string | null;
  setItem(key: string, value: string): void;
}

interface PreloadErrorRecoveryOptions {
  appVersion?: string;
  addEventListener?: Window['addEventListener'];
  removeEventListener?: Window['removeEventListener'];
  reload?: () => void;
  leaving?: () => boolean;
  storage?: PreloadErrorStorage;
}

// Loads whose caller shows its own message when the file is missing.
let ownLoads = 0;
const ownFailures = new WeakSet<object>();

/** Runs a dynamic import that rejects when its file cannot load, instead of reloading the page. */
export async function loadWithoutReload<T>(load: () => Promise<T>): Promise<T> {
  ownLoads += 1;
  try {
    return await load();
  } catch (error) {
    if (typeof error === 'object' && error) ownFailures.add(error);
    throw error;
  } finally {
    ownLoads -= 1;
  }
}

const PRELOAD_RELOAD_KEY_PREFIX = 'velvet:vite-preload-reloaded';

export function installVitePreloadErrorRecovery({
  appVersion = 'unknown',
  addEventListener = window.addEventListener.bind(window),
  removeEventListener = window.removeEventListener.bind(window),
  reload = () => window.location.reload(),
  leaving = signingOut,
  storage = window.sessionStorage,
}: PreloadErrorRecoveryOptions = {}): () => void {
  const reloadKey = `${PRELOAD_RELOAD_KEY_PREFIX}:${appVersion}`;

  const recover = (): void => {
    // Leaving the page fails the chunks it was loading; a reload now would cancel the sign-out.
    if (leaving()) return;

    if (storage.getItem(reloadKey) === 'true') {
      return;
    }

    storage.setItem(reloadKey, 'true');
    reload();
  };

  const handlePreloadError = (event: Event): void => {
    const { payload } = event as Event & { payload?: object };
    // A server answer is no missing file: its caller gets the error, and the page stays.
    if (payload instanceof VelvetSdkError) return;
    if (ownLoads === 0) {
      event.preventDefault();
      recover();
      return;
    }
    // The event does not say which file failed. Let the import reject, then see who caught it:
    // the failure of any other file still reloads the page.
    setTimeout(() => {
      if (!payload || !ownFailures.has(payload)) recover();
    });
  };

  addEventListener('vite:preloadError', handlePreloadError);

  return () => removeEventListener('vite:preloadError', handlePreloadError);
}
