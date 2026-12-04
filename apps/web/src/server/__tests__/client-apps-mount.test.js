// @vitest-environment node
import fs from 'node:fs';
import { describe, expect, it } from 'vitest';

const source = fs.readFileSync(new URL('../server.js', import.meta.url), 'utf8');
const at = (text) => {
  const index = source.indexOf(text);
  expect(index, text).toBeGreaterThan(-1);
  return index;
};

describe('client app mounts', () => {
  it('builds /apps with its own CSP after Helmet and before static files and the SPA fallback', () => {
    const stack = at('const clientApps = Router();');
    expect(source.slice(stack, stack + 500)).toContain('buildClientAppContentSecurityDirectives');
    const mount = at("app.use('/apps',");
    expect(stack).toBeGreaterThan(at('app.use(\n  helmet(buildHelmetOptions('));
    expect(mount).toBeGreaterThan(stack);
    expect(mount).toBeLessThan(at('app.use(staticFileMiddleware);'));
    expect(source.search(/app\.get\(\s*'\/api\/client-apps'/)).toBeLessThan(
      at("app.get('/{*splat}'")
    );
  });

  it('gives the router and the CSP exactly the lowercase /apps paths', () => {
    const mount = at("app.use('/apps',");
    expect(source.slice(mount, mount + 200)).toContain("req.originalUrl.startsWith('/apps')");
    expect(source.match(/clientApps\(req, res, next\)/g)).toHaveLength(1);
  });

  it('serves the WebXR player contract only where its API mounts and its media can play', () => {
    expect(source.replace(/\s+/g, ' ')).toContain(
      "contract === 'webxr-player-v1' && VR_ENABLED && Boolean(webxrCatalog) && " +
        'Boolean(headsetGrantKey) && Boolean(VELVET_PROTOCOL_SERVICE_TOKEN)'
    );
  });
});
