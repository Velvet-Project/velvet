import React from 'react';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { Navigate, useMatch, useRouter } from '@tanstack/react-router';
import { configService } from '../../config/runtime';
import { resolveBranding, VELVET_PRODUCT_NAME } from '../../config/branding';
import {
  clearLoginAttempt,
  readRecentLoginAttempt,
  recordLoginAttempt,
} from '../../platform/auth/loginAttempt';
import { sanitizeBrowserReturnTo } from '../../platform/auth/returnTo';
import { t } from '@lingui/core/macro';

// OIDC redirects need neither a credential form nor interactive retry controls.
const InteractiveSignIn = React.lazy(() => import('./InteractiveSignIn'));

const Login: React.FC = () => {
  const { isAuthenticated, login, isLoading } = useSessionAuth();
  const { search, loaderData: methods } = useMatch({ from: '/login' });
  const router = useRouter();
  const config = configService.getConfigSync();
  const branding = resolveBranding(config);
  const safeReturnTo = sanitizeBrowserReturnTo(search.returnTo);
  const [hasRecentAttempt] = React.useState(() => readRecentLoginAttempt(safeReturnTo));
  const authDisabled = config.VITE_DISABLE_AUTH === 'true';
  const interactive = methods?.administrator || hasRecentAttempt;
  const beginLogin = React.useCallback(() => {
    recordLoginAttempt(safeReturnTo);
    login(safeReturnTo);
  }, [login, safeReturnTo]);

  React.useEffect(() => {
    if (authDisabled || isLoading) return;
    if (isAuthenticated) {
      clearLoginAttempt();
      router.history.replace(safeReturnTo);
    } else if (methods?.oidc && !interactive) {
      beginLogin();
    }
  }, [
    authDisabled,
    isLoading,
    isAuthenticated,
    router.history,
    methods,
    interactive,
    safeReturnTo,
    beginLogin,
  ]);

  if (authDisabled) return <Navigate to="/" replace />;
  if (isAuthenticated) return null;

  const loading = (
    <p role="status" className="text-sm text-pearl-200">{t`Loading sign-in options…`}</p>
  );
  return (
    <div className="sign-in-page">
      <div className="sign-in-panel">
        <div className="p-6 sm:p-8">
          <div className="mb-6 flex items-center gap-3">
            {branding.logoUrl ? (
              <img
                src={branding.logoUrl}
                alt=""
                className="h-8 w-auto max-w-[8rem] object-contain"
              />
            ) : (
              <div className="h-8 w-8 rounded-md border border-crimson-600/40 bg-crimson-600/10" />
            )}
            <p className="font-display text-lg text-pearl-50">{branding.appName}</p>
          </div>

          {isLoading ? (
            loading
          ) : !methods ? (
            <p role="alert" className="mb-4 text-sm text-crimson-400">
              {t`Sign-in is temporarily unavailable. Refresh this page to try again.`}
            </p>
          ) : interactive ? (
            <React.Suspense fallback={loading}>
              <InteractiveSignIn
                methods={methods}
                safeReturnTo={safeReturnTo}
                retryLogin={beginLogin}
                onSignedIn={clearLoginAttempt}
              />
            </React.Suspense>
          ) : (
            <div role="status" className="sign-in-status">
              <div>
                <p className="text-sm text-pearl-100">{t`Signing you in`}</p>
                <p className="text-xs text-pearl-500">
                  {t`If nothing opens, refresh this page and try again.`}
                </p>
              </div>
            </div>
          )}
        </div>
        {branding.isCustom ? (
          <p className="sign-in-attribution">{t`Powered by ${VELVET_PRODUCT_NAME}`}</p>
        ) : null}
      </div>
    </div>
  );
};

export default Login;
