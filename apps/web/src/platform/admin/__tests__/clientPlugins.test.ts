import { describe, expect, it } from 'vitest';
import { isClientPlugin } from '../clientPlugins';
import { pluginErrorCodeMessage } from '../pluginSourcesApi';

describe('client plugins', () => {
  it('recognizes the client-plugin distribution only', () => {
    expect(isClientPlugin({ distribution: 'client-plugin' })).toBe(true);
    expect(isClientPlugin({})).toBe(false);
    expect(isClientPlugin({ distribution: null })).toBe(false);
  });

  it('explains the client plugin error codes', () => {
    expect(pluginErrorCodeMessage('client_plugin_official_only')).toBe(
      'Client apps install only from the official source with a verified signature.'
    );
    expect(pluginErrorCodeMessage('client_plugin_slug_taken')).toBe(
      'Another enabled app uses this address. Turn the other app off first.'
    );
    expect(pluginErrorCodeMessage('client_plugin_api_unsupported')).toBe(
      'This server does not support this version of the app. Update Velvet.'
    );
  });
});
