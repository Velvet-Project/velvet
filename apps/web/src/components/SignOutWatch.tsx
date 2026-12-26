import React, { useEffect, useState } from 'react';
import { t } from '@lingui/core/macro';
import { clearBeforeSignOut } from '../modules/user-data/accountState';
import { reloadPage, submitLogout } from '../platform/auth/logout';

const SIGN_OUT_DEADLINE_MS = 10_000;

/**
 * A sign-out normally ends with this page gone. If the page is still here after the deadline
 * (offline, or no answer), it says so instead of looking signed out. Not lazy: a browser that is
 * leaving the page may refuse to load another chunk.
 */
const SignOutWatch: React.FC<{ leaving: boolean; children: React.ReactNode }> = ({
  leaving,
  children,
}) => {
  const [unfinished, setUnfinished] = useState(false);

  useEffect(() => {
    if (!leaving || unfinished) return;
    const timer = setTimeout(() => setUnfinished(true), SIGN_OUT_DEADLINE_MS);
    return () => clearTimeout(timer);
  }, [leaving, unfinished]);

  useEffect(() => {
    if (!leaving) return;
    // Going back can restore this page as it was when it left; the server knows the session.
    const restored = (event: PageTransitionEvent) => {
      if (event.persisted) reloadPage();
    };
    window.addEventListener('pageshow', restored);
    return () => window.removeEventListener('pageshow', restored);
  }, [leaving]);

  if (!unfinished) return <>{children}</>;
  return (
    <div className="flex min-h-screen flex-col items-center justify-center gap-4 p-6 text-center">
      <p role="alert" className="text-pearl-100">
        {t`Sign-out has not finished. You may still be signed in.`}
      </p>
      <div className="flex gap-3">
        <button
          type="button"
          onClick={() => {
            setUnfinished(false);
            void clearBeforeSignOut().then(submitLogout);
          }}
          className="min-h-11 rounded-md bg-crimson-600 px-4 text-sm font-medium text-white hover:bg-crimson-500 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          {t`Try again`}
        </button>
        <button
          type="button"
          onClick={reloadPage}
          className="min-h-11 rounded-md border border-noir-600 px-4 text-sm text-pearl-100 focus-visible:outline-none focus-visible:ring-2 focus-visible:ring-crimson-400"
        >
          {t`Reload page`}
        </button>
      </div>
    </div>
  );
};

export default SignOutWatch;
