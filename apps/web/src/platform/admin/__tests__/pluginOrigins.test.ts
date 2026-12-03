import { describe, expect, it } from 'vitest';
import { sourceCanUpdate } from '../pluginOrigins';

const official = { official: true, bundled: false };
const bundled = { official: false, bundled: true };
const community = { official: false, bundled: false };

describe('sourceCanUpdate', () => {
  it('offers only sources of the installation origin class', () => {
    for (const kind of ['official', 'bundled'] as const) {
      const origin = { sourceId: kind, kind };
      expect(sourceCanUpdate(official, origin)).toBe(true);
      expect(sourceCanUpdate(bundled, origin)).toBe(true);
      expect(sourceCanUpdate(community, origin)).toBe(false);
    }
    const thirdParty = { sourceId: 'community', kind: 'third-party' as const };
    expect(sourceCanUpdate(community, thirdParty)).toBe(true);
    expect(sourceCanUpdate(official, thirdParty)).toBe(false);
  });
  it('offers nothing from a source it cannot classify yet', () => {
    expect(sourceCanUpdate(undefined, { sourceId: 'official', kind: 'official' })).toBe(false);
  });
});
