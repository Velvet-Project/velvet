import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  clearMetadataOverride,
  createMetadataProvider,
  forceStudioMetadataRefresh,
  getMetadataComparison,
  listMetadataProviderEvents,
  listMetadataMatchCandidates,
  listProviderMarkers,
  queueMetadataProviderRefresh,
  reviewProviderMarkers,
  listMetadataProviders,
  metadataProviderPluginNeed,
  runMetadataProvider,
  setMetadataOverride,
  updateMetadataProviderPolicy,
} from '../metadataApi';

const provider = {
  id: 'provider-1',
  libraryId: 'library-1',
  key: 'local-index',
  name: 'Local index',
  version: '1',
  adapter: 'stash_box' as const,
  pluginId: null,
  plugin: null,
  contentProfile: 'adult' as const,
  endpoint: 'https://metadata.example/claims',
  allowedFields: ['name'],
  imageHosts: [],
  enabled: true,
  outboundEnabled: false,
  includeDrafts: false,
  includeFingerprints: false,
  secretConfigured: true,
  timeoutMs: 5000,
  maxRetries: 0,
  maxResultBytes: 65536,
  requestBudget: 25,
  autoGalleryPull: false,
  refreshIntervalHours: 24,
  retentionPolicy: 'permanent',
  termsAcceptedAt: null,
  attribution: 'Metadata supplied by Local index.',
  createdAt: '2026-08-10T12:00:00Z',
  updatedAt: '2026-08-10T12:00:00Z',
};

const resolution = {
  entityId: 'entity-1',
  field: 'name',
  source: 'provider_claim',
  providerKey: 'local-index',
  providerVersion: '1',
  claimId: 'claim-1',
  overrideId: null,
  value: 'Provider title',
  confidence: 0.9,
  authority: 10,
  candidateCount: 1,
  observedAt: '2026-08-10T12:00:00Z',
  reason: 'Selected the strongest provider claim.',
};

describe('metadataApi', () => {
  afterEach(() => vi.unstubAllGlobals());

  it('shortens only the default TMDB plugin labels and keeps connection numbers', async () => {
    const tmdb = {
      ...provider,
      pluginId: 'app.velvetproject.metadata.tmdb',
      name: 'TMDB Metadata',
    };
    const items = [
      { ...tmdb, key: 'plugin-tmdb' },
      { ...tmdb, key: 'plugin-tmdb-2', name: 'TMDB Metadata 2' },
      { ...tmdb, key: 'plugin-tmdb-3', name: 'TMDB Metadata Archive' },
      { ...provider, name: 'TMDB Metadata' },
    ];
    vi.stubGlobal('fetch', vi.fn().mockResolvedValue(new Response(JSON.stringify({ items }))));
    expect(await listMetadataProviders('library-1')).toEqual([
      { ...items[0], name: 'TMDB' },
      { ...items[1], name: 'TMDB 2' },
      items[2],
      items[3],
    ]);
  });

  it('uses bounded versioned provider, resolution, run, and override routes', async () => {
    const fetchMock = vi
      .fn()
      .mockResolvedValueOnce(new Response(JSON.stringify({ items: [provider] })))
      .mockResolvedValueOnce(new Response(JSON.stringify(provider), { status: 201 }))
      .mockResolvedValueOnce(new Response(JSON.stringify({ ...provider, outboundEnabled: true })))
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            id: 'job-1',
            libraryId: 'library-1',
            type: 'metadata_provider',
            idempotencyKey: 'metadata-run-1',
            parentJobId: '',
            status: 'queued',
            progress: { current: 0, total: 1, unit: 'entity' },
            attempt: 0,
            maxAttempts: 3,
            cancellationRequestedAt: null,
            result: {},
            error: { code: '', message: '' },
            startedAt: null,
            completedAt: null,
            createdAt: provider.updatedAt,
            updatedAt: provider.updatedAt,
            subtasks: [],
          })
        )
      )
      .mockResolvedValueOnce(new Response(JSON.stringify({ items: [] })))
      .mockResolvedValueOnce(
        new Response(
          JSON.stringify({
            items: [
              {
                id: 'review-1',
                providerId: provider.id,
                sceneId: 'scene-1',
                externalId: 'marker-1',
                markerId: null,
                claimId: 'claim-1',
                title: 'Chapter',
                status: 'pending',
                policy: 'review',
                startMs: 1000,
                endMs: 2000,
                evidence: { pullOnly: true },
                observedAt: provider.updatedAt,
                reviewedAt: null,
                removedAt: null,
                reviewedBy: '',
              },
            ],
          })
        )
      )
      .mockResolvedValueOnce(new Response(JSON.stringify({ items: [] })))
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ claims: [], resolution, overrideHistory: [] }))
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ ...resolution, source: 'user_override' }))
      )
      .mockResolvedValueOnce(new Response(JSON.stringify(resolution)));
    vi.stubGlobal('fetch', fetchMock);

    await listMetadataProviders('library-1');
    await createMetadataProvider('library-1', {
      key: provider.key,
      name: provider.name,
      version: provider.version,
      adapter: provider.adapter,
      contentProfile: provider.contentProfile,
      endpoint: provider.endpoint,
      secretReference: 'VELVET_METADATA_LOCAL_INDEX',
      allowedFields: ['name'],
      imageHosts: [],
      timeoutMs: 5000,
      maxRetries: 0,
      maxResultBytes: 65536,
      requestBudget: 25,
      autoGalleryPull: false,
      refreshIntervalHours: 24,
      termsAcceptedAt: null,
      attribution: 'Metadata supplied by Local index.',
    });
    await updateMetadataProviderPolicy('library-1', provider.id, {
      outboundEnabled: true,
      includeDrafts: false,
      includeFingerprints: false,
      autoGalleryPull: false,
      refreshIntervalHours: 24,
      contentProfile: 'adult',
    });
    await runMetadataProvider('library-1', provider.id, 'entity-1', 'metadata-run-1');
    await listMetadataProviderEvents('library-1', provider.id);
    await listProviderMarkers('library-1', provider.id, 'scene-1');
    await reviewProviderMarkers('library-1', provider.id, 'scene-1', 'fill', ['marker-1']);
    await getMetadataComparison('library-1', 'entity-1', 'name');
    await setMetadataOverride('library-1', 'entity-1', 'name', 'Operator title');
    await clearMetadataOverride('library-1', 'entity-1', 'name');

    const requests = fetchMock.mock.calls.map(([request]) => request as Request);
    expect(new URL(requests[7].url).pathname + new URL(requests[7].url).search).toBe(
      '/api/v1/libraries/library-1/entities/entity-1/metadata?field=name'
    );
    expect(new URL(requests[8].url).pathname).toBe(
      '/api/v1/libraries/library-1/entities/entity-1/metadata/override/name'
    );
    expect(requests[8].method).toBe('PUT');
    await expect(requests[8].json()).resolves.toEqual({ value: 'Operator title' });
    expect(requests[9].method).toBe('DELETE');
  });

  it('reports no resolution when clearing leaves no eligible provider claim', async () => {
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValueOnce(new Response(JSON.stringify(resolution), { status: 200 }))
        .mockResolvedValueOnce(new Response(null, { status: 204 }))
        .mockResolvedValueOnce(
          new Response(null, { status: 204, headers: { 'Content-Type': 'application/json' } })
        )
    );

    await expect(clearMetadataOverride('library-1', 'entity-1', 'name')).resolves.toEqual(
      resolution
    );
    await expect(clearMetadataOverride('library-1', 'entity-1', 'overview')).resolves.toBeNull();
    await expect(clearMetadataOverride('library-1', 'entity-1', 'overview')).resolves.toBeNull();
  });

  it('queues a studio refresh through the generated studio refresh route', async () => {
    const queued = { studioId: 'studio-1', providerCount: 2, entityCount: 5, queued: 10 };
    const fetchMock = vi
      .fn()
      .mockResolvedValue(new Response(JSON.stringify(queued), { status: 202 }));
    vi.stubGlobal('fetch', fetchMock);

    await expect(forceStudioMetadataRefresh('library-1', 'studio-1')).resolves.toEqual(queued);
    const request = fetchMock.mock.calls[0][0] as Request;
    expect(request.method).toBe('POST');
    expect(new URL(request.url).pathname).toBe(
      '/api/v1/libraries/library-1/studios/studio-1/metadata/refreshes'
    );
  });

  it('queues an explicit library-wide refresh scope', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ scope: 'performer_galleries', providerCount: 2 }), {
        status: 202,
      })
    );
    vi.stubGlobal('fetch', fetchMock);

    await expect(queueMetadataProviderRefresh('library-1', 'performer_galleries')).resolves.toEqual(
      { scope: 'performer_galleries', providerCount: 2 }
    );
    const request = fetchMock.mock.calls[0][0] as Request;
    expect(new URL(request.url).pathname).toBe('/api/v1/libraries/library-1/metadata/refreshes');
    await expect(request.json()).resolves.toEqual({ scope: 'performer_galleries' });
  });

  it('bypasses the browser cache when loading provider match candidates', async () => {
    const fetchMock = vi.fn().mockResolvedValue(
      new Response(
        JSON.stringify({
          items: [
            {
              id: 'candidate-1',
              providerId: provider.id,
              libraryId: 'library-1',
              entityId: 'entity-1',
              entityKind: 'performer',
              externalId: 'external-1',
              displayName: 'Claudia Dee',
              status: 'pending',
              available: true,
              reviewedBy: '',
              evidence: { disambiguation: '2022, USA' },
              observedAt: provider.updatedAt,
              reviewedAt: null,
              updatedAt: provider.updatedAt,
            },
          ],
        })
      )
    );
    vi.stubGlobal('fetch', fetchMock);

    await listMetadataMatchCandidates('library-1', provider.id, 'entity-1');

    const request = fetchMock.mock.calls[0][0] as Request;
    expect(request.cache).toBe('no-store');
  });
});

describe('metadataProviderPluginNeed', () => {
  it('reports why a plugin-backed provider cannot run and nothing once its plugin is ready', () => {
    const backed = {
      ...provider,
      adapter: 'plugin' as const,
      pluginId: 'app.velvetproject.metadata.fixture',
    };
    expect(metadataProviderPluginNeed(provider)).toBeNull();
    expect(
      metadataProviderPluginNeed({
        ...backed,
        plugin: { id: 'app.velvetproject.metadata.fixture', state: 'disabled', version: '1.0.0' },
      })
    ).toEqual({ pluginId: 'app.velvetproject.metadata.fixture', state: 'disabled' });
    expect(
      metadataProviderPluginNeed({
        ...backed,
        plugin: { id: 'app.velvetproject.metadata.fixture', state: 'ready', version: '1.0.0' },
      })
    ).toBeNull();
  });
});
