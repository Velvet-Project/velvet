import { describe, expect, it, vi } from 'vitest';
import {
  fetchEffectiveClientPolicy,
  isClientPolicyFresh,
  parseEffectiveClientPolicy,
  resolveBrowserDeviceClass,
} from './clientPolicy';

const fixture = (overrides: Record<string, unknown> = {}) => ({
  version: 'v1',
  environment: 'production',
  revision: 12,
  expiresAt: new Date(Date.now() + 60_000).toISOString(),
  cacheTtlSeconds: 60,
  appliedScopes: ['built_in:default', 'role:user'],
  rules: {
    imagesAllowed: false,
    galleriesAllowed: false,
    originalMediaAllowed: true,
    downloadsAllowed: true,
    offlineStorageAllowed: false,
    castingAllowed: false,
    externalPlaybackAllowed: false,
    immersivePlaybackAllowed: true,
    passthroughAllowed: false,
    mixedRealityAllowed: false,
    spatialSensingAllowed: false,
    interactiveDevicesAllowed: false,
    maxDownloadItems: 4,
    maxDownloadBytes: 1024,
    downloadRetentionHours: 24,
    maxPlaybackWidth: 1920,
    maxPlaybackHeight: 1080,
    maxPlaybackBitrate: 10_000_000,
    allowedRenditionClasses: ['stream', 'original'],
  },
  ...overrides,
});

describe('server-managed client policy', () => {
  it('accepts the bounded v1 contract and fails closed after expiry', () => {
    const policy = parseEffectiveClientPolicy(fixture());
    expect(policy.rules.imagesAllowed).toBe(false);
    expect(policy.rules.immersivePlaybackAllowed).toBe(true);
    expect(isClientPolicyFresh(policy)).toBe(true);
    expect(
      isClientPolicyFresh(
        parseEffectiveClientPolicy(fixture({ expiresAt: '2020-01-01T00:00:00Z' }))
      )
    ).toBe(false);
  });

  it('rejects malformed policy rather than inventing permissive defaults', () => {
    expect(() => parseEffectiveClientPolicy(fixture({ cacheTtlSeconds: 301 }))).toThrow();
    expect(() =>
      parseEffectiveClientPolicy({
        ...fixture(),
        rules: { ...fixture().rules, imagesAllowed: 'yes' },
      })
    ).toThrow();
  });

  // Core's revision is its clock in nanoseconds, above Number.MAX_SAFE_INTEGER. The second one is
  // no whole microsecond, so JSON.parse rounds it.
  it.each(['0', '1798288354950374000', '1798288354950374123'])(
    'accepts revision %s from Core',
    (revision) => {
      const body = JSON.stringify(fixture()).replace('"revision":12', `"revision":${revision}`);
      const policy = parseEffectiveClientPolicy(JSON.parse(body));
      expect(policy.revision).toBe(Number(revision));
      expect(isClientPolicyFresh(policy)).toBe(true);
    }
  );

  it.each([undefined, null, '1798288354950374000', 1.5, -1, NaN, Infinity])(
    'rejects revision %s',
    (revision) => {
      expect(() => parseEffectiveClientPolicy(fixture({ revision }))).toThrow();
    }
  );

  // Web has no TV, /vr or /hub surface; native apps report their own device classes.
  it('reports the web device class for every browser page', () => {
    expect(resolveBrowserDeviceClass()).toBe('web');
  });

  it('sends the scoped library and device class in both the query and header', async () => {
    const fetchMock = vi
      .spyOn(globalThis, 'fetch')
      .mockResolvedValue(new Response(JSON.stringify(fixture()), { status: 200 }));

    await fetchEffectiveClientPolicy('library-1', undefined, 'xr');

    expect(fetchMock).toHaveBeenCalledWith(
      '/api/v1/client-policy?deviceClass=xr&libraryId=library-1',
      expect.objectContaining({
        headers: { Accept: 'application/json', 'Velvet-Device-Class': 'xr' },
      })
    );
    fetchMock.mockRestore();
  });
});
