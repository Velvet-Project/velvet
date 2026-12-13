const BROWSER_ENTRY_PATH_PREFIXES = [
  '/api/',
  '/auth/',
  '/media/',
  '/deovr',
  '/heresphere',
  '/jellyfin',
  '/emby',
];

const TRUSTED_ORIGIN = 'https://velvet.invalid';

const hasUnsafeCharacter = (value) =>
  [...value].some((character) => {
    const codePoint = character.codePointAt(0) ?? 0;
    return character === '\\' || codePoint <= 0x1f || codePoint === 0x7f;
  });

// A safe destination is a single-slash, same-origin path: no scheme, no authority, no
// backslash and no control characters — in both its raw and its percent-decoded form.
const isSafeLocalPath = (value) => {
  if (typeof value !== 'string' || !value.startsWith('/') || value.startsWith('//')) {
    return false;
  }
  if (hasUnsafeCharacter(value)) return false;
  let decoded;
  try {
    decoded = decodeURIComponent(value);
  } catch {
    return false;
  }
  return !decoded.startsWith('//') && !hasUnsafeCharacter(decoded);
};

export const sanitizeAuthReturnTo = (value) => {
  if (!isSafeLocalPath(value)) {
    return '/';
  }

  try {
    const target = new URL(value, TRUSTED_ORIGIN);
    const pathname = target.pathname.toLowerCase();
    if (
      target.origin !== TRUSTED_ORIGIN ||
      pathname === '/login' ||
      pathname.startsWith('/login/') ||
      pathname === '/auth' ||
      pathname.startsWith('/auth/')
    ) {
      return '/';
    }

    // URL normalization resolves dot segments (`/.//x`, `/a/..//x`, `/%2E//x`) and can
    // produce a protocol-relative `//host` path. Re-validate the exact string we redirect to.
    const normalized = `${target.pathname}${target.search}${target.hash}`;
    if (!isSafeLocalPath(normalized)) {
      return '/';
    }
    const reparsed = new URL(normalized, TRUSTED_ORIGIN);
    return reparsed.origin === TRUSTED_ORIGIN ? normalized : '/';
  } catch {
    return '/';
  }
};

export const isBrowserEntryRequest = (req) => {
  if (req.method !== 'GET') {
    return false;
  }

  // A TV sign-in goes to the device provider even when the browser has no Velvet session.
  if (/^\/activate\/?$/.test(req.path)) return false;

  // Express also serves this process-health route with a trailing slash or different case.
  if (/^\/healthz\/?$/i.test(req.path)) {
    return false;
  }

  if (BROWSER_ENTRY_PATH_PREFIXES.some((prefix) => req.path.startsWith(prefix))) {
    return false;
  }

  return !/\.[a-z0-9]+$/i.test(req.path);
};

export const getOidcBrowserLoginReturnTo = (req, sanitizeReturnTo) => {
  if (req.path === '/login') {
    return sanitizeReturnTo(req.query.returnTo);
  }

  return sanitizeReturnTo(req.originalUrl);
};
