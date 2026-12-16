import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const serverSource = fs.readFileSync(path.resolve(__dirname, '../server.js'), 'utf8');
const ROUTE_REGISTRATION =
  'app.get(CUSTOM_LOGO_ROUTE, apiRateLimiter, createCustomLogoRoute(customLogo));';
const LOGO_IMPORT =
  "import { CUSTOM_LOGO_ROUTE, createCustomLogoRoute, loadCustomLogo } from './custom-logo.js';";

describe('custom logo gateway wiring', () => {
  it('validates VELVET_CUSTOM_LOGO from configuration once at startup', () => {
    expect(serverSource).toContain(LOGO_IMPORT);
    expect(serverSource).toContain(
      'const customLogo = loadCustomLogo(process.env.VELVET_CUSTOM_LOGO, {'
    );
    expect(serverSource.indexOf('const customLogo = loadCustomLogo(')).toBeLessThan(
      serverSource.indexOf(ROUTE_REGISTRATION)
    );
  });

  it('serves the logo publicly before the login redirect, static files, and SPA fallback', () => {
    const route = serverSource.indexOf(ROUTE_REGISTRATION);
    const loginRedirect = serverSource.indexOf(
      'const returnTo = getOidcBrowserLoginReturnTo(req, sanitizeAuthReturnTo);'
    );

    expect(route).toBeGreaterThan(-1);
    expect(loginRedirect).toBeGreaterThan(-1);
    expect(route).toBeLessThan(loginRedirect);
    expect(route).toBeLessThan(serverSource.indexOf('app.use(staticFileMiddleware);'));
    expect(route).toBeLessThan(
      serverSource.indexOf(
        "app.get('/{*splat}', createSpaFallbackHandler(distPath, publicConfig));"
      )
    );
    expect(serverSource.indexOf('const apiRateLimiter = createApiRateLimiter()')).toBeLessThan(
      route
    );
  });

  it('tells the browser about the logo only through runtime config', () => {
    expect(serverSource).toMatch(
      /const publicConfig = buildRuntimeConfig\(process\.env, \{\s*customLogo\s*\}\)/
    );
    expect(serverSource).toContain('res.json(publicConfig);');
  });
});
