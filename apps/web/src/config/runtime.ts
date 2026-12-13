interface RuntimeConfig {
  VELVET_DEVICE_VERIFICATION_URI?: string;
  VELVET_DEVICE_CODE_PARAMETER?: string;
  VITE_APP_NAME: string;
  VITE_CUSTOM_APP_NAME: string;
  VITE_CUSTOM_LOGO_URL: string;
  VITE_OIDC_AUTHORITY: string;
  VITE_OIDC_CLIENT_ID: string;
  VITE_OIDC_AUTO_REDIRECT: string;
  VITE_DISABLE_AUTH: string;
  VITE_HIDE_LOGOUT_BUTTON: boolean;
  VITE_ENABLE_DOWNLOADS: boolean;
  VITE_ENABLE_HELP: boolean;
  VITE_SAVE_ALL_TIMESTAMPS: boolean;
  VITE_SHOW_VIDEO_LIST_COUNTS: boolean;
}

type RuntimeStringKey =
  | 'VITE_APP_NAME'
  | 'VITE_CUSTOM_APP_NAME'
  | 'VITE_CUSTOM_LOGO_URL'
  | 'VITE_OIDC_AUTHORITY'
  | 'VITE_OIDC_CLIENT_ID'
  | 'VITE_OIDC_AUTO_REDIRECT'
  | 'VITE_DISABLE_AUTH';

type RuntimeBooleanKey =
  | 'VITE_HIDE_LOGOUT_BUTTON'
  | 'VITE_ENABLE_DOWNLOADS'
  | 'VITE_ENABLE_HELP'
  | 'VITE_SAVE_ALL_TIMESTAMPS'
  | 'VITE_SHOW_VIDEO_LIST_COUNTS';

declare global {
  interface Window {
    __velvetRuntimeConfig?: RuntimeConfig;
    __velvetRuntimeConfigPromise?: Promise<RuntimeConfig>;
  }
}

const isRecord = (value: unknown): value is Record<string, unknown> =>
  typeof value === 'object' && value !== null;

const FALLBACK_STRING_VALUES: Pick<RuntimeConfig, RuntimeStringKey> = {
  VITE_APP_NAME: import.meta.env.VITE_APP_NAME || 'Velvet',
  VITE_CUSTOM_APP_NAME: import.meta.env.VITE_CUSTOM_APP_NAME || '',
  // Published only by the gateway after it validated VELVET_CUSTOM_LOGO; never a build-time value.
  VITE_CUSTOM_LOGO_URL: '',
  VITE_OIDC_AUTHORITY: import.meta.env.VITE_OIDC_AUTHORITY || 'https://auth.example.com',
  VITE_OIDC_CLIENT_ID: import.meta.env.VITE_OIDC_CLIENT_ID || 'velvet',
  VITE_OIDC_AUTO_REDIRECT: import.meta.env.VITE_OIDC_AUTO_REDIRECT || 'false',
  VITE_DISABLE_AUTH: import.meta.env.VITE_DISABLE_AUTH || 'false',
};

const FALLBACK_BOOLEAN_VALUES: Pick<RuntimeConfig, RuntimeBooleanKey> = {
  VITE_HIDE_LOGOUT_BUTTON: import.meta.env.VITE_HIDE_LOGOUT_BUTTON === 'true',
  VITE_ENABLE_DOWNLOADS: import.meta.env.VITE_ENABLE_DOWNLOADS === 'true',
  VITE_ENABLE_HELP: import.meta.env.VITE_ENABLE_HELP === 'true',
  VITE_SAVE_ALL_TIMESTAMPS: import.meta.env.VITE_SAVE_ALL_TIMESTAMPS === 'true',
  VITE_SHOW_VIDEO_LIST_COUNTS: import.meta.env.VITE_SHOW_VIDEO_LIST_COUNTS === 'true',
};

const buildFallback = (): RuntimeConfig => ({
  ...FALLBACK_STRING_VALUES,
  ...FALLBACK_BOOLEAN_VALUES,
});

const parseRuntimeString = (value: unknown, fallback: string): string =>
  typeof value === 'string' ? value : fallback;

const parseRuntimeBoolean = (value: unknown, fallback: boolean): boolean =>
  typeof value === 'boolean' ? value : fallback;

// Only the gateway's fixed, content-versioned logo route is accepted; never a remote URL.
const CUSTOM_LOGO_URL_PATTERN = /^\/branding\/logo\?v=[0-9a-f]{16}$/;

const parseCustomLogoUrl = (value: unknown): string =>
  typeof value === 'string' && CUSTOM_LOGO_URL_PATTERN.test(value) ? value : '';

const parseRuntimeConfig = (value: unknown): RuntimeConfig => {
  const fallback = buildFallback();

  if (!isRecord(value)) {
    return fallback;
  }

  return {
    VELVET_DEVICE_VERIFICATION_URI: parseRuntimeString(value.VELVET_DEVICE_VERIFICATION_URI, ''),
    VELVET_DEVICE_CODE_PARAMETER: parseRuntimeString(value.VELVET_DEVICE_CODE_PARAMETER, ''),
    VITE_APP_NAME: parseRuntimeString(value.VITE_APP_NAME, fallback.VITE_APP_NAME),
    VITE_CUSTOM_APP_NAME: parseRuntimeString(
      value.VITE_CUSTOM_APP_NAME,
      fallback.VITE_CUSTOM_APP_NAME
    ),
    VITE_CUSTOM_LOGO_URL: parseCustomLogoUrl(value.VITE_CUSTOM_LOGO_URL),
    VITE_OIDC_AUTHORITY: parseRuntimeString(
      value.VITE_OIDC_AUTHORITY,
      fallback.VITE_OIDC_AUTHORITY
    ),
    VITE_OIDC_CLIENT_ID: parseRuntimeString(
      value.VITE_OIDC_CLIENT_ID,
      fallback.VITE_OIDC_CLIENT_ID
    ),
    VITE_OIDC_AUTO_REDIRECT: parseRuntimeString(
      value.VITE_OIDC_AUTO_REDIRECT,
      fallback.VITE_OIDC_AUTO_REDIRECT
    ),
    VITE_DISABLE_AUTH: parseRuntimeString(value.VITE_DISABLE_AUTH, fallback.VITE_DISABLE_AUTH),
    VITE_HIDE_LOGOUT_BUTTON: parseRuntimeBoolean(
      value.VITE_HIDE_LOGOUT_BUTTON,
      fallback.VITE_HIDE_LOGOUT_BUTTON
    ),
    VITE_ENABLE_DOWNLOADS: parseRuntimeBoolean(
      value.VITE_ENABLE_DOWNLOADS,
      fallback.VITE_ENABLE_DOWNLOADS
    ),
    VITE_ENABLE_HELP: parseRuntimeBoolean(value.VITE_ENABLE_HELP, fallback.VITE_ENABLE_HELP),
    VITE_SAVE_ALL_TIMESTAMPS: parseRuntimeBoolean(
      value.VITE_SAVE_ALL_TIMESTAMPS,
      fallback.VITE_SAVE_ALL_TIMESTAMPS
    ),
    VITE_SHOW_VIDEO_LIST_COUNTS: parseRuntimeBoolean(
      value.VITE_SHOW_VIDEO_LIST_COUNTS,
      fallback.VITE_SHOW_VIDEO_LIST_COUNTS
    ),
  };
};

class ConfigService {
  private config: RuntimeConfig | null = null;
  private loading: Promise<RuntimeConfig> | null = null;

  async getConfig(): Promise<RuntimeConfig> {
    if (this.config) return this.config;
    if (this.loading) return this.loading;

    this.loading = this.fetchConfig();
    this.config = await this.loading;
    this.loading = null;
    return this.config;
  }

  getConfigSync(): RuntimeConfig {
    return this.config ?? buildFallback();
  }

  async preload(): Promise<void> {
    await this.getConfig();
  }

  private async fetchConfig(): Promise<RuntimeConfig> {
    if (typeof window !== 'undefined') {
      if (window.__velvetRuntimeConfig) {
        return parseRuntimeConfig(window.__velvetRuntimeConfig);
      }

      if (window.__velvetRuntimeConfigPromise) {
        return window.__velvetRuntimeConfigPromise;
      }
    }

    try {
      const configPromise = fetch('/api/config')
        .then(async (response) => {
          if (!response.ok) {
            throw new Error(`Config fetch failed: ${response.status}`);
          }

          return parseRuntimeConfig(await response.json());
        })
        .then((runtimeConfig) => {
          if (typeof window !== 'undefined') {
            window.__velvetRuntimeConfig = runtimeConfig;
          }

          return runtimeConfig;
        });

      if (typeof window !== 'undefined') {
        window.__velvetRuntimeConfigPromise = configPromise;
      }

      return await configPromise;
    } catch (error) {
      console.error('Failed to load runtime config, using build-time fallbacks:', error);
      return buildFallback();
    } finally {
      if (typeof window !== 'undefined') {
        window.__velvetRuntimeConfigPromise = undefined;
      }
    }
  }

  async getAppName(): Promise<string> {
    return (await this.getConfig()).VITE_APP_NAME;
  }
  async isAuthDisabled(): Promise<boolean> {
    return (await this.getConfig()).VITE_DISABLE_AUTH === 'true';
  }
  async shouldAutoRedirect(): Promise<boolean> {
    return (await this.getConfig()).VITE_OIDC_AUTO_REDIRECT === 'true';
  }
}

export const configService = new ConfigService();
export type { RuntimeConfig };
