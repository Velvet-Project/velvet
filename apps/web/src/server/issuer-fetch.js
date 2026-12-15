import { Agent } from 'undici';

// Discovery, grants and UserInfo share connections per origin. Keep idle sockets
// through the discovery refresh interval when the provider permits it. No timers
// issuing extra requests, credential caching or retries of rotating grants.
export const createIssuerFetch = () => {
  const dispatcher = new Agent({
    connections: 8,
    keepAliveTimeout: 300_000,
    keepAliveMaxTimeout: 300_000,
  });
  return (url, options) => fetch(url, { ...options, dispatcher });
};
