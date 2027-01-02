// @vitest-environment node
import fs from 'node:fs';

import { describe, expect, it } from 'vitest';

const source = fs.readFileSync(new URL('../server.js', import.meta.url), 'utf8');

const vrBlock = () => {
  const start = source.indexOf('if (VR_ENABLED && webxrCatalog) {');
  expect(start).toBeGreaterThan(-1);
  return source.slice(start, source.indexOf('} else if (VR_ENABLED) {', start));
};

describe('headset protocol mounts', () => {
  it('mounts HereSphere and the headset API v1 beside DeoVR, behind VR_ENABLED, with one grant key', () => {
    const block = vrBlock();
    expect(block).toContain("'/heresphere',");
    expect(block).toContain('createHereSphereRouter({');
    expect(block.match(/grants: headsetGrants,/g)).toHaveLength(3);
  });

  it('mounts /api/headset/v1 inside the grant-key block, after /heresphere', () => {
    const block = vrBlock();
    const grantBlock = block.indexOf('if (headsetGrantKey) {');
    const heresphere = block.indexOf("'/heresphere',");
    const v1 = block.indexOf("'/api/headset/v1',");
    expect(grantBlock).toBeGreaterThan(-1);
    expect(heresphere).toBeGreaterThan(grantBlock);
    expect(v1).toBeGreaterThan(heresphere);
    expect(block).toContain('createHeadsetApiRouter({');
    expect(block).toContain('createHeadsetSessionCore({');
    expect(block).toContain('expireSession: endBrowserSession,');
  });

  it('gives headset media the browser session’s own Core access, the service only with auth off', () => {
    const block = vrBlock();
    expect(block).toContain('createHeadsetSessionMedia({');
    expect(block.match(/sessionMedia: headsetSessionMedia,/g)).toHaveLength(2);
    expect(block).toContain('authDisabled: AUTH_DISABLED,\n      })\n    : null;');
    expect(block.match(/expireSession: endBrowserSession,/g)).toHaveLength(2);
    expect(
      block.match(/refreshSessionAccessToken: oidcSessionRenewal.refreshAccessToken,/g)
    ).toHaveLength(2);
  });

  it('answers other /api/headset paths with JSON (vr_disabled when off), before the SPA fallback', () => {
    const fallback = source.indexOf("app.use('/api/headset', (_req, res) =>");
    expect(fallback).toBeGreaterThan(source.indexOf('createHeadsetApiRouter({'));
    expect(fallback).toBeLessThan(source.indexOf("app.get('/{*splat}'"));
    expect(source.slice(fallback, source.indexOf(');', fallback))).toContain(
      "res.status(404).json({ error: headsetGrantKey ? 'not_found' : 'vr_disabled' })"
    );
  });

  it('parses headset API bodies with their own small parser before the global one', () => {
    const own = source.indexOf("app.use('/api/headset/v1', ...createHeadsetApiBodyParser());");
    expect(own).toBeGreaterThan(-1);
    expect(own).toBeLessThan(source.indexOf("app.use(express.json({ limit: '10mb'"));
  });

  it('serves the Hub only when its API can mount: the grant key and the protocol token', () => {
    const enabled = source.slice(source.indexOf('contractEnabled: (contract) =>'));
    const rule = enabled.slice(0, enabled.indexOf('})'));
    expect(rule).toContain('Boolean(headsetGrantKey)');
    expect(rule).toContain('Boolean(VELVET_PROTOCOL_SERVICE_TOKEN)');
    expect(source.indexOf('const headsetGrantKey =')).toBeLessThan(
      source.indexOf('const clientPluginHost =')
    );
  });

  it('keeps the headset API under the cross-site guard', () => {
    const exempt = source.slice(source.indexOf('isExempt: (req) =>'));
    expect(exempt).toContain('/^\\/(?:jellyfin|emby|deovr|heresphere)(?:\\/|$)/.test(req.path)');
    expect(exempt.slice(0, exempt.indexOf('})'))).not.toContain('api/headset');
  });

  it('keeps HereSphere paths away from static files', () => {
    expect(source).toContain("if (VR_ENABLED && req.path.startsWith('/heresphere/')) {");
  });
});
