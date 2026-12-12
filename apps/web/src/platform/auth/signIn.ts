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

// Keep credentials out of query and mutation caches. Never retry a login.
export const signInAdministrator = async (username: string, password: string) => {
  const response = await fetch('/auth/administrator', {
    method: 'POST',
    headers: { 'Content-Type': 'application/json' },
    body: JSON.stringify({ username, password }),
  });
  if (response.ok) return 'signed-in';
  return response.status === 401 ? 'unauthorized' : 'unavailable';
};
