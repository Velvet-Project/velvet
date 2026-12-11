import { describe, expect, it } from 'vitest';

import { resolveAuthMode } from '../auth-mode.js';
import { createCorsHeaderSetter, parseAllowedOrigins } from '../cors.js';

describe('resolveAuthMode', () => {
  it('keeps authentication enabled by default', () => {
    expect(resolveAuthMode({ NODE_ENV: 'production' })).toEqual({
      authDisabled: false,
      startupError: null,
      warning: null,
    });
  });

  it.each(['production', 'test', undefined])(
    'refuses bypass outside explicit development (%s)',
    (nodeEnv) => {
      const refused = resolveAuthMode({
        NODE_ENV: nodeEnv,
        VITE_DISABLE_AUTH: 'true',
        VELVET_ALLOW_INSECURE_DEV_AUTH: 'true',
      });
      expect(refused.startupError).toMatch(/only with NODE_ENV=development/);
    }
  );

  it('allows auth-disabled development with a loud warning', () => {
    const mode = resolveAuthMode({ NODE_ENV: 'development', VITE_DISABLE_AUTH: 'true' });
    expect(mode.authDisabled).toBe(true);
    expect(mode.startupError).toBeNull();
    expect(mode.warning).toBeTruthy();
  });
});

describe('createCorsHeaderSetter', () => {
  const run = (setter, origin) => {
    const headers = {};
    setter(
      { headers: origin ? { origin } : {} },
      { setHeader: (name, value) => (headers[name] = value) }
    );
    return headers;
  };

  it('never reflects an arbitrary origin, even with no configured origins', () => {
    const headers = run(createCorsHeaderSetter({ allowedOrigins: [] }), 'https://evil.example');
    expect(headers['Access-Control-Allow-Origin']).toBeUndefined();
    expect(headers['Access-Control-Allow-Credentials']).toBeUndefined();
  });

  it('reflects only configured origins with credentials', () => {
    const setter = createCorsHeaderSetter({
      allowedOrigins: parseAllowedOrigins(' https://app.example , https://tv.example'),
    });
    expect(run(setter, 'https://tv.example')).toMatchObject({
      'Access-Control-Allow-Origin': 'https://tv.example',
      'Access-Control-Allow-Credentials': 'true',
      Vary: 'Origin',
    });
    expect(run(setter, 'https://evil.example')['Access-Control-Allow-Origin']).toBeUndefined();
  });
});
