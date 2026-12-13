import { describe, expect, it } from 'vitest';
import { buildRuntimeConfig } from '../runtime-config.js';

describe('server runtime config', () => {
  it('does not expose server plugin configuration or credentials', () => {
    const config = buildRuntimeConfig({
      VITE_ENABLE_PLUGINS: 'true',
      VELVET_PLUGINS_DIR: '/plugins',
      VELVET_PLUGIN_DATA_DIR: '/app/data/plugins',
      VITE_PLUGIN_SOURCES_JSON:
        '{"plugins":{"velvet-user-data":{"kind":"path","path":"/plugins/velvet-user-data/current","package":"@velvet-project/velvet-user-data","version":"0.1.4"}}}',
      PLUGIN_GIT_CREDENTIAL_HOMELAB_GIT_KEY_PATH: '/run/secrets/plugin_deploy_key',
      HOMELAB_PLUGIN_SSH_KEY: 'secret-key',
      GITHUB_PACKAGE_TOKEN: 'secret-token',
    });

    expect(config).not.toHaveProperty('VITE_ENABLE_PLUGINS');
    expect(config).not.toHaveProperty('VITE_PLUGINS_DIR');
    expect(config).not.toHaveProperty('VELVET_PLUGIN_DATA_DIR');
    expect(config).not.toHaveProperty('VITE_PLUGIN_SOURCES_JSON');
    expect(JSON.stringify(config)).not.toContain('secret-key');
    expect(JSON.stringify(config)).not.toContain('secret-token');
    expect(JSON.stringify(config)).not.toContain('/run/secrets/plugin_deploy_key');
  });

  it('publishes only a versioned gateway URL for a validated custom logo', () => {
    const config = buildRuntimeConfig(
      { VELVET_CUSTOM_LOGO: '/branding/customer-logo.svg' },
      { customLogo: { version: '0123456789abcdef' } }
    );

    expect(config.VITE_CUSTOM_LOGO_URL).toBe('/branding/logo?v=0123456789abcdef');
    expect(config).not.toHaveProperty('VELVET_CUSTOM_LOGO');
    expect(JSON.stringify(config)).not.toContain('customer-logo.svg');
  });

  it('publishes no logo URL when the custom logo is unset or was rejected', () => {
    expect(
      buildRuntimeConfig({ VELVET_CUSTOM_LOGO: '/branding/customer-logo.svg' }).VITE_CUSTOM_LOGO_URL
    ).toBe('');
    expect(buildRuntimeConfig({}, { customLogo: null }).VITE_CUSTOM_LOGO_URL).toBe('');
  });
});

describe('device authorization configuration', () => {
  const env = {
    VITE_OIDC_AUTHORITY: 'https://id.example/issuer',
    VELVET_DEVICE_VERIFICATION_URI: 'https://id.example/device',
    VELVET_DEVICE_CODE_PARAMETER: 'user_code',
  };
  it('publishes only a configured issuer-origin page and an approved parameter name', () => {
    expect(buildRuntimeConfig(env)).toMatchObject(env);
    expect(
      buildRuntimeConfig({ ...env, VELVET_DEVICE_CODE_PARAMETER: 'redirect_uri' })
        .VELVET_DEVICE_CODE_PARAMETER
    ).toBe('');
  });
  it.each([
    'http://id.example/device',
    'https://id.example.evil/device',
    'https://secret@id.example/device',
    '/device',
    'https://id.example/#x',
  ])('rejects %s', (url) => {
    expect(buildRuntimeConfig({ ...env, VELVET_DEVICE_VERIFICATION_URI: url })).not.toHaveProperty(
      'VELVET_DEVICE_VERIFICATION_URI'
    );
  });
});
