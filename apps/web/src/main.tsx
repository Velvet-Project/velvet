import { appVersion } from './config/build';
import { StrictMode } from 'react';
import { createRoot } from 'react-dom/client';
import './index.css';
import { preloadAppShell } from './app/appShellPreload';
import { installVitePreloadErrorRecovery } from './app/preloadErrorRecovery';
import { configService } from './config/runtime';
import { activateInitialLocale } from './i18n/runtime';
import { installSessionExpiryFetchGuard } from './platform/auth/sessionExpiry';

// The module file, not the user-data index: the index also loads TanStack DB collections. It is
// imported where startup locates the account, not with the entry: the app shell imports it too,
// so discovery can run while the locale and runtime config are loading.
const locateUserData = async () => {
  try {
    const { bootstrapUserDataModule, warmHomeQueries } = await import('./modules/user-data/module');
    // Home can mount with verified identity while storage-dependent sections
    // are pending. Other routes still wait for their synchronous storage readers.
    if (window.location.pathname === '/') {
      await new Promise<void>((ready, reject) => {
        bootstrapUserDataModule(ready).then(() => ready(), reject);
      });
    } else {
      await bootstrapUserDataModule();
    }
    return warmHomeQueries;
  } catch {
    // The module could not load: the same as user data that could not be located.
    console.warn('User data could not be located; this browser keeps it for now.');
  }
};

installSessionExpiryFetchGuard();

installVitePreloadErrorRecovery({
  appVersion,
});

// Pre-load runtime config before rendering so feature flags are available synchronously
const bootstrap = async (): Promise<void> => {
  // Download the app shell alongside startup; it is evaluated only after startup completes.
  const activating = /^\/activate\/?$/.test(window.location.pathname);
  if (window.location.pathname === '/') {
    // Generic placeholders only. Never render a cached account before authority resolves.
    document
      .getElementById('root')
      ?.append(
        document.querySelector<HTMLTemplateElement>('#home-loading')?.content.cloneNode(true) ?? ''
      );
  }
  const configReady = configService.preload().catch(() => undefined);
  // Account discovery uses same-origin endpoints and no translated UI. Keep the
  // render barrier, but don't serialize those reads behind the locale download.
  const accountReady = activating ? undefined : locateUserData();
  // Queue blocking imports before the dozens of speculative shell and Home chunks.
  const localeReady = activateInitialLocale();
  if (!activating) preloadAppShell();
  if (window.location.pathname === '/') {
    // Library discovery needs config and account authority, but no translated UI.
    void Promise.all([accountReady, configReady]).then(([warmHome]) => {
      if (configService.getConfigSync().VITE_DISABLE_AUTH !== 'true') void warmHome?.();
    });
  }
  await Promise.all([accountReady, localeReady, configReady]);

  if (activating) {
    const { default: ActivateTV } = await import('./app/pages/ActivateTV');
    createRoot(document.getElementById('root')!).render(
      <ActivateTV config={configService.getConfigSync()} />
    );
    return;
  }

  const { default: App } = await import('./app/App');

  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <App />
    </StrictMode>
  );
};

void bootstrap();
