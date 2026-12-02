// @vitest-environment node
import fs from 'node:fs';

import { describe, expect, it } from 'vitest';

const source = fs.readFileSync(new URL('../server.js', import.meta.url), 'utf8');

describe('headset protocol mounts', () => {
  it('mounts HereSphere beside DeoVR, behind VR_ENABLED, with one grant key', () => {
    const start = source.indexOf('if (VR_ENABLED && webxrCatalog) {');
    expect(start).toBeGreaterThan(-1);
    const block = source.slice(start, source.indexOf('} else if (VR_ENABLED) {', start));
    expect(block).toContain("'/heresphere',");
    expect(block).toContain('createHereSphereRouter({');
    expect(block.match(/grants: headsetGrants,/g)).toHaveLength(2);
  });

  it('keeps HereSphere paths away from static files', () => {
    expect(source).toContain("if (VR_ENABLED && req.path.startsWith('/heresphere/')) {");
  });
});
