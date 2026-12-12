export interface SignInMethods {
  administrator: boolean;
  oidc: boolean;
}

// The gateway marks this bootstrap response no-store. Ask again on each visit
// so a method turned off between sessions cannot trigger a stale redirect.
export const readSignInMethods = async (signal: AbortSignal): Promise<SignInMethods> => {
  const response = await fetch('/auth/methods', { signal, cache: 'no-store' });
  if (!response.ok) throw new Error('Sign-in methods unavailable.');
  const methods = await response.json();
  if (
    typeof methods?.administrator !== 'boolean' ||
    typeof methods?.oidc !== 'boolean' ||
    (!methods.administrator && !methods.oidc)
  ) {
    throw new Error('No sign-in method available.');
  }
  return { administrator: methods.administrator, oidc: methods.oidc };
};

// Load in parallel with the lazy route. A failed lookup leaves the branded
// login screen in control of the error and must never trigger a redirect.
export const loadSignInMethods = ({ abortController }: { abortController: AbortController }) =>
  readSignInMethods(abortController.signal).catch(() => null);
