import { CUSTOM_LOGO_ROUTE } from './custom-logo.js';

// Device verification pages come from deployment config, never from a browser or TV request.
// The web issuer is the trust boundary. Providers with a different origin keep their direct QR flow.
function activationConfig(env) {
  const raw = env.VELVET_DEVICE_VERIFICATION_URI;
  if (!raw || env.VITE_DISABLE_AUTH === 'true') return {};
  try {
    const issuer = new URL(env.VITE_OIDC_AUTHORITY);
    const page = new URL(raw);
    if (
      page.protocol !== 'https:' ||
      page.origin !== issuer.origin ||
      page.username ||
      page.password ||
      page.hash ||
      page.href !== raw
    )
      return {};
    const key = env.VELVET_DEVICE_CODE_PARAMETER;
    return {
      VELVET_DEVICE_VERIFICATION_URI: page.href,
      VELVET_DEVICE_CODE_PARAMETER: ['user_code', 'userCode', 'code'].includes(key) ? key : '',
    };
  } catch {
    return {};
  }
}

// `customLogo` is the result of loadCustomLogo(). Only its content-hash version reaches the
// browser; the configured file path (VELVET_CUSTOM_LOGO) is never published.
export function buildRuntimeConfig(env = process.env, { customLogo = null } = {}) {
  return {
    // Core
    VITE_APP_NAME: env.VITE_APP_NAME || 'Velvet',
    VITE_CUSTOM_APP_NAME: env.VITE_CUSTOM_APP_NAME || '',
    VITE_CUSTOM_LOGO_URL: customLogo ? `${CUSTOM_LOGO_ROUTE}?v=${customLogo.version}` : '',
    ...activationConfig(env),
    // Auth
    VITE_OIDC_AUTHORITY: env.VITE_OIDC_AUTHORITY || 'https://auth.example.com',
    VITE_OIDC_CLIENT_ID: env.VITE_OIDC_CLIENT_ID || 'velvet',
    VITE_OIDC_AUTO_REDIRECT: env.VITE_OIDC_AUTO_REDIRECT || 'false',
    VITE_DISABLE_AUTH: env.VITE_DISABLE_AUTH || 'false',
    VITE_HIDE_LOGOUT_BUTTON: env.VITE_HIDE_LOGOUT_BUTTON === 'true',
    // Feature flags
    VITE_ENABLE_DOWNLOADS: env.VITE_ENABLE_DOWNLOADS === 'true',
    VITE_ENABLE_HELP: env.VITE_ENABLE_HELP === 'true',
    VITE_SAVE_ALL_TIMESTAMPS: env.VITE_SAVE_ALL_TIMESTAMPS === 'true',
    VITE_SHOW_VIDEO_LIST_COUNTS: env.VITE_SHOW_VIDEO_LIST_COUNTS === 'true',
  };
}
