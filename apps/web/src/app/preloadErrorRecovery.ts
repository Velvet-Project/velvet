import { signingOut } from '../modules/user-data/accountState';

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

  const handlePreloadError = (event: Event): void => {
    event.preventDefault();

    // Leaving the page fails the chunks it was loading; a reload now would cancel the sign-out.
    if (leaving()) return;

    if (storage.getItem(reloadKey) === 'true') {
      return;
    }

    storage.setItem(reloadKey, 'true');
    reload();
  };

  addEventListener('vite:preloadError', handlePreloadError);

  return () => removeEventListener('vite:preloadError', handlePreloadError);
}
