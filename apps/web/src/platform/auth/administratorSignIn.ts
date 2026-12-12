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
