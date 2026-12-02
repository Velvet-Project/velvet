/**
 * Root-level Jellyfin/Emby compatibility.
 *
 * Some clients are configured with the bare server origin (`http://host:3000`) instead of the
 * `/jellyfin` prefix. This dispatcher forwards those requests to the Jellyfin router, but only
 * when the plugin is enabled and only for the Jellyfin API surface: Web API, auth, protocol
 * adapters, static assets and SPA routes are never shadowed.
 */

// First path segments owned by Web, other protocol adapters, static files or SPA pages.
const RESERVED_SEGMENTS = new Set([
  'api',
  'auth',
  'callback',
  'login',
  'logout',
  'media',
  'healthz',
  'hub',
  'deovr',
  'heresphere',
  'jellyfin',
  'emby',
  'jellyfin-login',
  'tv',
  'assets',
  '_stats',
]);

// Jellyfin/Emby API roots served by the compatibility router.
const JELLYFIN_SEGMENTS = new Set([
  'system',
  'users',
  'branding',
  'quickconnect',
  'items',
  'videos',
  'sessions',
  'shows',
  'displaypreferences',
  'plugins',
  'search',
  'web',
  'streamyfin',
  'userviews',
  'useritems',
  'library',
  'genres',
  'persons',
  'studios',
  'playback',
  'sync',
]);

// Jellyfin roots whose bare path is also an SPA page (`/search`, `/studios`). The bare path
// goes to Jellyfin only for an identified protocol client; sub-paths (`/Search/Hints`) always do.
const SPA_OVERLAP_SEGMENTS = new Set(['search', 'studios']);

const JELLYFIN_USER_AGENT = /\b(?:Jellyfin|Emby|Infuse)\b/i;

export const hasJellyfinClientSignal = (req) => {
  const headers = req?.headers || {};
  return Boolean(
    headers['x-emby-authorization'] ||
      headers['x-emby-token'] ||
      headers['x-mediabrowser-token'] ||
      /^MediaBrowser\s/i.test(String(headers.authorization || '')) ||
      JELLYFIN_USER_AGENT.test(String(headers['user-agent'] || ''))
  );
};

export function shouldDispatchToJellyfin(req) {
  const path = String(req?.path || '/');
  const segments = path.split('/').filter(Boolean);
  const first = (segments[0] || '').toLowerCase();

  if (!first) {
    // `/` doubles as Jellyfin server discovery for identified clients and their WebViews.
    return hasJellyfinClientSignal(req);
  }
  if (RESERVED_SEGMENTS.has(first) || first.includes('.')) return false;
  if (!JELLYFIN_SEGMENTS.has(first)) return false;
  if (SPA_OVERLAP_SEGMENTS.has(first) && segments.length === 1) {
    return hasJellyfinClientSignal(req);
  }
  return true;
}

export function createJellyfinRootDispatcher({ enabled, router }) {
  return (req, res, next) => {
    if (!enabled || !router || !shouldDispatchToJellyfin(req)) return next();
    return router(req, res, next);
  };
}
