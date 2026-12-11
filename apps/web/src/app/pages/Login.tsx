import React from 'react';
import { useSessionAuth } from '../context/SessionAuthProvider';
import { Navigate, useSearch, useRouter } from '@tanstack/react-router';
import { configService } from '../../config/runtime';
import { resolveBranding, VELVET_PRODUCT_NAME } from '../../config/branding';
import {
  clearLoginAttempt,
  readRecentLoginAttempt,
  recordLoginAttempt,
} from '../../platform/auth/loginAttempt';
import { sanitizeBrowserReturnTo } from '../../platform/auth/returnTo';
import { t } from '@lingui/core/macro';

const Login: React.FC = () => {
  const { isAuthenticated, login, isLoading } = useSessionAuth();
  const search = useSearch({ from: '/login' });
  const router = useRouter();
  const branding = resolveBranding(configService.getConfigSync());
  const appName = branding.appName;
  const returnTo = typeof search.returnTo === 'string' ? search.returnTo : '/';
  const safeReturnTo = sanitizeBrowserReturnTo(returnTo);
  const [hasRecentAttempt] = React.useState(() => readRecentLoginAttempt(safeReturnTo));

  const [methods, setMethods] = React.useState<{ administrator: boolean; oidc: boolean } | null>(
    null
  );
  const [username, setUsername] = React.useState('');
  const [password, setPassword] = React.useState('');
  const [error, setError] = React.useState('');
  const [submitting, setSubmitting] = React.useState(false);

  React.useEffect(() => {
    const controller = new AbortController();
    void fetch('/auth/methods', { signal: controller.signal, cache: 'no-store' })
      .then(async (response) => {
        if (!response.ok) throw new Error('unavailable');
        setMethods(await response.json());
      })
      .catch(() => {
        if (!controller.signal.aborted)
          setError(t`Sign-in is temporarily unavailable. Refresh this page to try again.`);
      });
    return () => controller.abort();
  }, []);

  const submitAdministrator = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setSubmitting(true);
    setError('');
    try {
      const response = await fetch('/auth/administrator', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ username, password }),
      });
      if (!response.ok) {
        setError(
          response.status === 401
            ? t`The username or password is incorrect.`
            : t`Sign-in is temporarily unavailable. Try again later.`
        );
        setPassword('');
        return;
      }
      clearLoginAttempt();
      window.location.replace(safeReturnTo);
    } catch {
      setError(t`Could not reach the server. Try again.`);
    } finally {
      setSubmitting(false);
    }
  };

  // Check if auth is disabled
  const authDisabled = configService.getConfigSync().VITE_DISABLE_AUTH === 'true';

  // Auto-redirect to OIDC login - hooks must be called before any early returns
  React.useEffect(() => {
    if (
      methods?.oidc &&
      !methods.administrator &&
      !authDisabled &&
      !isLoading &&
      !isAuthenticated &&
      !hasRecentAttempt
    ) {
      recordLoginAttempt(safeReturnTo);
      login(safeReturnTo);
    }
  }, [methods, login, authDisabled, hasRecentAttempt, isLoading, isAuthenticated, safeReturnTo]);

  React.useEffect(() => {
    if (!authDisabled && !isLoading && isAuthenticated) {
      clearLoginAttempt();
      router.history.replace(safeReturnTo);
    }
  }, [authDisabled, isAuthenticated, isLoading, router.history, safeReturnTo]);

  // If auth is disabled, redirect to homepage immediately
  if (authDisabled) {
    return <Navigate to="/" replace />;
  }

  if (isLoading) {
    return (
      <div className="min-h-screen bg-noir-950 flex items-center justify-center px-4">
        <div className="flex flex-col items-center gap-4 rounded-lg border border-noir-700 bg-noir-850 px-8 py-10 shadow-dropdown">
          <div className="h-10 w-10 animate-spin rounded-full border-2 border-noir-600 border-t-crimson-500" />
          <p className="font-display text-lg text-pearl-50">{appName}</p>
        </div>
      </div>
    );
  }

  if (isAuthenticated) return null;

  const retryLogin = () => {
    recordLoginAttempt(safeReturnTo);
    login(safeReturnTo);
  };

  return (
    <div className="min-h-screen bg-noir-950 flex items-center justify-center px-4 py-10">
      <div className="w-full max-w-sm rounded-lg border border-noir-700 bg-noir-850 shadow-dropdown">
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
            <p className="font-display text-lg text-pearl-50">{appName}</p>
          </div>

          {error ? (
            <p role="alert" className="mb-4 text-sm text-crimson-400">
              {error}
            </p>
          ) : null}
          {methods?.administrator ? (
            <form onSubmit={submitAdministrator} className="space-y-4">
              <h1 className="text-xl font-medium text-pearl-50">{t`Sign in`}</h1>
              <div>
                <label
                  htmlFor="administrator-username"
                  className="mb-1 block text-sm text-pearl-200"
                >{t`Username`}</label>
                <input
                  id="administrator-username"
                  name="username"
                  autoComplete="username"
                  autoCapitalize="none"
                  spellCheck={false}
                  required
                  maxLength={64}
                  value={username}
                  onChange={(event) => setUsername(event.target.value)}
                  className="min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                />
              </div>
              <div>
                <label
                  htmlFor="administrator-password"
                  className="mb-1 block text-sm text-pearl-200"
                >{t`Password`}</label>
                <input
                  id="administrator-password"
                  name="password"
                  type="password"
                  autoComplete="current-password"
                  required
                  maxLength={1024}
                  value={password}
                  onChange={(event) => setPassword(event.target.value)}
                  className="min-h-11 w-full rounded-md border border-noir-600 bg-noir-900 px-3 text-pearl-50 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                />
              </div>
              <button
                type="submit"
                disabled={submitting}
                className="min-h-11 w-full rounded-md bg-crimson-600 px-4 text-sm font-medium text-white hover:bg-crimson-500 disabled:opacity-60 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {submitting ? t`Signing in…` : t`Sign in`}
              </button>
              {methods.oidc ? (
                <a
                  href={`/auth/login?method=oidc&returnTo=${encodeURIComponent(safeReturnTo)}`}
                  className="flex min-h-11 items-center justify-center rounded-md border border-noir-600 px-4 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
                >{t`Sign in with your identity provider`}</a>
              ) : null}
            </form>
          ) : !methods || !methods.oidc ? (
            !error ? (
              <p role="status" className="text-sm text-pearl-200">{t`Loading sign-in options…`}</p>
            ) : null
          ) : hasRecentAttempt ? (
            <div
              role="alert"
              className="rounded-md border border-crimson-800 bg-crimson-950/30 px-4 py-3"
            >
              <p className="text-sm font-medium text-pearl-100">{t`Sign-in did not open`}</p>
              <p className="mt-1 text-xs leading-5 text-pearl-400">
                {t`The authentication service may be temporarily unavailable. Try again when it is ready.`}
              </p>
              <button
                type="button"
                onClick={retryLogin}
                className="mt-4 min-h-11 rounded-md bg-crimson-600 px-4 text-sm font-medium text-white hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
              >
                {t`Retry sign-in`}
              </button>
            </div>
          ) : (
            <div className="flex items-center gap-3 rounded-md border border-noir-700 bg-noir-800 px-4 py-3">
              <div className="h-5 w-5 flex-shrink-0 animate-spin rounded-full border-2 border-noir-600 border-t-crimson-500" />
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
          <p className="border-t border-noir-700 px-6 py-3 text-center text-xs text-pearl-500 sm:px-8">
            {t`Powered by ${VELVET_PRODUCT_NAME}`}
          </p>
        ) : null}
      </div>
    </div>
  );
};

export default Login;
