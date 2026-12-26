import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  listClientPolicyScopes,
  previewClientPolicy,
  updateClientPolicyScope,
} from '../clientPolicyApi';
import { VelvetSdkError } from '../../velvet/sdkTransport';

const json = (body: unknown, status = 200) =>
  new Response(JSON.stringify(body), { status, headers: { 'content-type': 'application/json' } });

const scope = {
  environment: 'production' as const,
  kind: 'installation' as const,
  id: 'default',
  policy: { downloadsAllowed: false },
  revision: 3,
  createdAt: '2026-10-01T00:00:00Z',
  updatedAt: '2026-10-01T00:00:00Z',
};

const effective = {
  version: 'v1',
  environment: 'production',
  revision: 3,
  expiresAt: '2026-10-01T00:05:00Z',
  cacheTtlSeconds: 300,
  appliedScopes: ['installation:default'],
  rules: {
    imagesAllowed: true,
    galleriesAllowed: true,
    originalMediaAllowed: false,
    downloadsAllowed: false,
    offlineStorageAllowed: false,
    castingAllowed: true,
    externalPlaybackAllowed: true,
    immersivePlaybackAllowed: true,
    passthroughAllowed: false,
    mixedRealityAllowed: false,
    spatialSensingAllowed: false,
    interactiveDevicesAllowed: false,
    maxDownloadItems: 1,
    maxDownloadBytes: 1,
    downloadRetentionHours: 1,
    maxPlaybackWidth: 3840,
    maxPlaybackHeight: 2160,
    maxPlaybackBitrate: 80_000_000,
    allowedRenditionClasses: ['stream'],
  },
};

const requestAt = (fetchMock: { mock: { calls: unknown[][] } }, index: number): Request =>
  fetchMock.mock.calls[index][0] as Request;

describe('clientPolicyApi', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('uses the generated client-policy operations with the device-class header', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(json({ items: [scope] }))
      .mockResolvedValueOnce(json({ ...scope, revision: 4 }))
      .mockResolvedValueOnce(json(effective));
    vi.stubGlobal('fetch', fetchMock);

    await expect(listClientPolicyScopes()).resolves.toEqual([scope]);
    await expect(
      updateClientPolicyScope('installation', 'default', { downloadsAllowed: false }, 3)
    ).resolves.toMatchObject({ revision: 4 });
    await expect(
      previewClientPolicy({ roles: ['user'], deviceClass: 'xr' })
    ).resolves.toMatchObject({ revision: 3, rules: { downloadsAllowed: false } });

    const list = requestAt(fetchMock, 0);
    expect(new URL(list.url).pathname).toBe('/api/v1/client-policy/scopes');
    expect(list.headers.get('Velvet-Device-Class')).toBe('web');
    const update = requestAt(fetchMock, 1);
    expect(update.method).toBe('PUT');
    expect(new URL(update.url).pathname).toBe('/api/v1/client-policy/scopes/installation/default');
    expect(await update.json()).toEqual({
      expectedRevision: 3,
      policy: { downloadsAllowed: false },
    });
    const preview = requestAt(fetchMock, 2);
    expect(preview.method).toBe('POST');
    expect(await preview.json()).toEqual({ roles: ['user'], deviceClass: 'xr' });
  });

  it("sends Core's revision back digit for digit", async () => {
    const revision = '1798288354950374000';
    const listed = JSON.stringify({ items: [scope] }).replace(
      '"revision":3',
      `"revision":${revision}`
    );
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(listed, { headers: { 'content-type': 'application/json' } })
      )
      .mockResolvedValueOnce(json(scope));
    vi.stubGlobal('fetch', fetchMock);

    const [read] = await listClientPolicyScopes();
    await updateClientPolicyScope('installation', 'default', {}, read.revision);

    expect(await requestAt(fetchMock, 1).text()).toContain(`"expectedRevision":${revision}`);
  });

  it('maps server error envelopes to VelvetSdkError', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        json({ error: { code: 'job_conflict', message: 'The policy revision changed.' } }, 409)
      )
    );
    const failure = await updateClientPolicyScope('installation', 'default', {}, 1).catch(
      (error: unknown) => error
    );
    expect(failure).toBeInstanceOf(VelvetSdkError);
    expect(failure).toMatchObject({
      message: 'The policy revision changed.',
      code: 'job_conflict',
      status: 409,
      method: 'PUT',
    });
  });
});
