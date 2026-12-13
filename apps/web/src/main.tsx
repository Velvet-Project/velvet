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
// so it downloads with the shell (preloadAppShell) and runs at the same step as before.
const locateUserData = async (): Promise<void> => {
  try {
    const { bootstrapUserDataModule } = await import('./modules/user-data/module');
    await bootstrapUserDataModule();
  } catch {
    // The module could not load: the same as user data that could not be located.
    console.warn('User data could not be located; this browser keeps it for now.');
  }
};

installSessionExpiryFetchGuard();

installVitePreloadErrorRecovery({
  appVersion: import.meta.env.VITE_APP_VERSION || import.meta.env.MODE || 'unknown',
});

// Pre-load runtime config before rendering so feature flags are available synchronously
const bootstrap = async (): Promise<void> => {
  // Download the app shell alongside startup; it is evaluated only after startup completes.
  const activating = /^\/activate\/?$/.test(window.location.pathname);
  if (!activating) preloadAppShell();
  if (window.location.pathname === '/') {
    // Generic placeholders only. Never render a cached account before authority resolves.
    document
      .getElementById('root')
      ?.append(
        document.querySelector<HTMLTemplateElement>('#home-loading')?.content.cloneNode(true) ?? ''
      );
  }
  const configReady = configService.preload().catch(() => undefined);
  await activateInitialLocale();
  await configReady;

  if (activating) {
    const { default: ActivateTV } = await import('./app/pages/ActivateTV');
    createRoot(document.getElementById('root')!).render(
      <ActivateTV config={configService.getConfigSync()} />
    );
    return;
  }

  // Locate the session's account and its user data before rendering.
  await locateUserData();

  const { default: App } = await import('./app/App');

  createRoot(document.getElementById('root')!).render(
    <StrictMode>
      <App />
    </StrictMode>
  );
};

void bootstrap();
