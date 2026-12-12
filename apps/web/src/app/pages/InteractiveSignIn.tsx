import React from 'react';
import { t } from '@lingui/core/macro';
import { signInAdministrator } from '../../platform/auth/administratorSignIn';
import type { SignInMethods } from '../../platform/auth/signIn';

interface Props {
  methods: SignInMethods;
  safeReturnTo: string;
  retryLogin: () => void;
  onSignedIn: () => void;
}

export default function InteractiveSignIn({
  methods,
  safeReturnTo,
  retryLogin,
  onSignedIn,
}: Props) {
  const [username, setUsername] = React.useState('');
  const [password, setPassword] = React.useState('');
  const [error, setError] = React.useState('');
  const [submitting, setSubmitting] = React.useState(false);

  const submitAdministrator = async (event: React.FormEvent<HTMLFormElement>) => {
    event.preventDefault();
    setSubmitting(true);
    setError('');
    try {
      const result = await signInAdministrator(username, password);
      if (result !== 'signed-in') {
        setError(
          result === 'unauthorized'
            ? t`The username or password is incorrect.`
            : t`Sign-in is temporarily unavailable. Try again later.`
        );
        setPassword('');
        return;
      }
      onSignedIn();
      window.location.replace(safeReturnTo);
    } catch {
      setError(t`Could not reach the server. Try again.`);
    } finally {
      setSubmitting(false);
    }
  };

  if (!methods.administrator)
    return (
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
    );
  return (
    <>
      {error ? (
        <p role="alert" className="mb-4 text-sm text-crimson-400">
          {error}
        </p>
      ) : null}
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
    </>
  );
}
