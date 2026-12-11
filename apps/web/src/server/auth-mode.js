export function resolveAuthMode(env = process.env) {
  const authDisabled = env.VITE_DISABLE_AUTH === 'true';
  const development = env.NODE_ENV === 'development';

  if (!authDisabled) {
    return { authDisabled: false, startupError: null, warning: null };
  }

  if (!development) {
    return {
      authDisabled: true,
      startupError:
        'Refusing to start: VITE_DISABLE_AUTH=true is allowed only with NODE_ENV=development. ' +
        'Configure an administrator or OIDC for normal deployments.',
      warning: null,
    };
  }

  return {
    authDisabled: true,
    startupError: null,
    warning:
      'AUTHENTICATION IS DISABLED: every request acts as the local development user with ' +
      'gateway administrator authority. Do not expose this instance to untrusted networks.',
  };
}
