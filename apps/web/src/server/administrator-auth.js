// Core owns credentials and sessions. The browser receives only its HttpOnly Web cookie.
export function createAdministratorAuth({ baseUrl, fetchImpl = fetch }) {
  const call = (path, { token, body, method = 'GET' } = {}) =>
    fetchImpl(new URL(path, baseUrl), {
      method,
      redirect: 'error',
      signal: AbortSignal.timeout(5000),
      headers: {
        Accept: 'application/json',
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
        ...(body ? { 'Content-Type': 'application/json' } : {}),
      },
      ...(body ? { body: JSON.stringify(body) } : {}),
    });
  return {
    async configured() {
      const response = await call('/api/v1/system/info');
      if (!response.ok) throw new Error('Core authentication discovery is unavailable');
      return (await response.json()).authentication;
    },
    login: (body) => call('/api/v1/auth/administrator', { method: 'POST', body }),
    session: (token) => call('/api/v1/auth/administrator/session', { token }),
    async revoke(token) {
      const response = await call('/api/v1/auth/administrator/session', {
        method: 'DELETE',
        token,
      });
      if (!response.ok && response.status !== 401) throw new Error('Core sign-out is unavailable');
      await response.body?.cancel();
    },
  };
}

const sessionAction = (request, method) =>
  new Promise((resolve, reject) =>
    request.session[method]((error) => (error ? reject(error) : resolve()))
  );

export function administratorLoginHandler({ core }) {
  return async (req, res) => {
    res.set('Cache-Control', 'no-store');
    const { username, password } = req.body || {};
    if (
      typeof username !== 'string' ||
      typeof password !== 'string' ||
      username.length > 64 ||
      password.length > 1024
    ) {
      return res.status(400).json({ error: 'Enter your username and password.' });
    }
    let token;
    try {
      const response = await core.login({ username, password });
      if (!response.ok) {
        await response.body?.cancel();
        const status = [400, 401, 429].includes(response.status) ? response.status : 503;
        if (response.headers.get('retry-after'))
          res.set('Retry-After', response.headers.get('retry-after'));
        return res
          .status(status)
          .json({
            error:
              status === 401
                ? 'The username or password is incorrect.'
                : 'Sign-in is temporarily unavailable. Try again later.',
          });
      }
      const { accessToken, ...identity } = await response.json();
      token = accessToken;
      // Rotate the cookie before attaching authority, and durably save before reporting success.
      if (req.session.administratorSession) await core.revoke(req.session.tokens.access_token);
      await sessionAction(req, 'regenerate');
      req.session.user = {
        id: identity.subject,
        issuer: identity.issuer,
        name: identity.username,
        profile: { roles: identity.roles },
      };
      req.session.tokens = { access_token: token };
      req.session.administratorSession = identity;
      req.session.cookie.maxAge = Math.max(0, Date.parse(identity.expiresAt) - Date.now());
      await sessionAction(req, 'save');
      return res.json({ authenticated: true });
    } catch {
      if (token) await core.revoke(token).catch(() => {});
      // Do not let Express response-end saving preserve a half-created login.
      if (req.session) {
        delete req.session.user;
        delete req.session.tokens;
        delete req.session.administratorSession;
      }
      return res
        .status(503)
        .json({ error: 'Sign-in is temporarily unavailable. Try again later.' });
    }
  };
}

export function administratorSessionMiddleware({ core }) {
  return async (req, res, next) => {
    if (!req.session?.administratorSession || req.path.startsWith('/assets/')) return next();
    try {
      const response = await core.session(req.session.tokens?.access_token);
      await response.body?.cancel();
      if (response.ok) return next();
      if (response.status !== 401) throw new Error('Core unavailable');
      await sessionAction(req, 'regenerate');
      res.set('X-Velvet-Session-Expired', 'true');
      return next();
    } catch {
      return res.status(503).json({ error: 'Sign-in verification is temporarily unavailable.' });
    }
  };
}
