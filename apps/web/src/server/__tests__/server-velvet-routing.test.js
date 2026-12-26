import fs from 'node:fs';
import path from 'node:path';
import { fileURLToPath } from 'node:url';

import { describe, expect, it } from 'vitest';

import { browserGatewayTier } from '../velvet-gateway-routes.js';

const __dirname = path.dirname(fileURLToPath(import.meta.url));
const serverSource = fs.readFileSync(path.resolve(__dirname, '../server.js'), 'utf8');

describe('Velvet Server route composition', () => {
  it('mounts stateless native API transport before Web sessions and body parsing', () => {
    const nativeMount = serverSource.indexOf(
      'createNativeApiProxy({\n    origin: VELVET_SERVER_URL,'
    );
    expect(nativeMount).toBeGreaterThan(-1);
    expect(nativeMount).toBeLessThan(
      serverSource.indexOf('return sessionMiddleware(req, res, next)')
    );
    expect(nativeMount).toBeLessThan(serverSource.indexOf("express.json({ limit: '10mb'"));
  });

  it('admits native passthrough through the API limiter and invalidates the catalog cache', () => {
    const nativeBlock = serverSource.slice(
      serverSource.indexOf('createNativeApiProxy({\n    origin: VELVET_SERVER_URL,'),
      serverSource.indexOf('// Apply Web session middleware globally')
    );
    expect(nativeBlock).toContain('admission: apiRateLimiter');
    expect(nativeBlock).toContain('invalidateCatalog: () => nativeCatalogCache.invalidate()');
    expect(serverSource.indexOf('const apiRateLimiter = createApiRateLimiter()')).toBeLessThan(
      serverSource.indexOf('createNativeApiProxy({\n    origin: VELVET_SERVER_URL,')
    );
  });

  it('never flushes the whole Valkey database and requires an administrator to clear caches', () => {
    expect(serverSource).not.toContain('flushAll');
    expect(serverSource).toContain(
      "app.post('/api/cache/clear', requireAuth, requireAdmin, adminRateLimiter"
    );
  });

  it('refuses unsafe auth-disabled production startup and never reflects arbitrary origins', () => {
    expect(serverSource).toContain('const authMode = resolveAuthMode(process.env)');
    expect(serverSource).toContain('process.exit(1)');
    expect(serverSource).not.toContain("origin || '*'");
    expect(serverSource).toContain('createCorsHeaderSetter({ allowedOrigins: ALLOWED_ORIGINS })');
  });

  it('mounts every browser Velvet Server API request through the gateway route table', () => {
    expect(serverSource).toMatch(
      /app\.use\(\s*createBrowserGatewayRoutes\(\{\s*requireAuth,\s*requireAdmin,\s*admission: apiRateLimiter,\s*gateway: velvetServerGateway,/
    );
    expect(serverSource).not.toMatch(/app\.(?:get|head|post|put|patch|delete|use)\(\s*'\/api\/v1/);
  });

  it.each([
    ['GET', '/api/v1/libraries/library-1/entities'],
    ['GET', '/api/v1/libraries/library-1/entity-directory'],
    ['GET', '/api/v1/libraries/library-1/entities/resolve?kind=tag&name=x'],
    ['GET', '/api/v1/libraries/library-1/entities/entity-1'],
    ['GET', '/api/v1/libraries/library-1/images'],
    ['GET', '/api/v1/libraries/library-1/images/image-1'],
    ['GET', '/api/v1/libraries/library-1/images/image-1/original'],
    ['HEAD', '/api/v1/libraries/library-1/images/image-1/original'],
    ['GET', '/api/v1/libraries/library-1/galleries'],
    ['GET', '/api/v1/libraries/library-1/galleries/gallery-1'],
    ['GET', '/api/v1/libraries/library-1/statistics'],
    ['GET', '/api/v1/scenes/scene-1/renditions/rendition-1/original'],
    ['GET', '/api/v1/libraries/library-1/generated-assets/asset-1/content'],
    ['HEAD', '/api/v1/libraries/library-1/generated-assets/asset-1/content'],
    // The backup still shown while a scene's cover is held.
    ['GET', '/api/v1/libraries/library-1/generated-assets/sprite-1/backup-still?v=abc123'],
    // A clip's thumbnail, by scene and moment.
    ['GET', '/api/v1/scenes/scene-1/clip-thumbnails/0'],
    ['GET', '/api/v1/scenes/scene-1/clip-thumbnails/83251'],
  ])('serves the catalog read %s %s in the reader tier', (method, originalUrl) => {
    expect(browserGatewayTier({ method, originalUrl })).toBe('read');
  });

  it.each([
    ['POST', '/api/v1/libraries/library-1/entities'],
    ['PATCH', '/api/v1/scenes/scene-1'],
    ['GET', '/api/v1/libraries/library-1/generated-assets/asset-1'],
    ['POST', '/api/v1/libraries/library-1/generated-assets/asset-1/regenerate'],
    // Unknown operations under administrative scopes are refused only after an admin check.
    ['GET', '/api/v1/libraries/library-1/unknown'],
    ['DELETE', '/api/v1/scenes/scene-1/renditions/rendition-1/original'],
  ])('serves %s %s in the administrator tier', (method, originalUrl) => {
    expect(browserGatewayTier({ method, originalUrl })).toBe('admin');
  });

  it('never forwards a caller bearer token through the migration bridge', () => {
    expect(serverSource).not.toContain('context.authorization');
    expect(serverSource).not.toContain('requestAuthorization');
    expect(serverSource).toContain(
      'Authorization: `Bearer ${stashMigrationBoundary.serviceToken}`'
    );
  });

  it('publishes allowlisted token authority through the authenticated session user', () => {
    expect(serverSource).toContain('permissions: extractSessionPermissions(tokens)');
  });
});
