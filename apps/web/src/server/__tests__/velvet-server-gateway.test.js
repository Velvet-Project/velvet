import { describe, expect, it, vi } from 'vitest';
import { PassThrough, Readable } from 'node:stream';

import {
  createVelvetServerGateway,
  createVelvetServerGatewayRequest,
  getVelvetServerOrigin,
} from '../velvet-server-gateway.js';
import { invalidatesCatalogReads, isCacheableCatalogRead } from '../velvet-api-cache.js';

describe('Velvet Server gateway', () => {
  it('suppresses legacy server-wide sync during a rolling upgrade', async () => {
    const response = {
      status: vi.fn().mockReturnThis(),
      send: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      once: vi.fn(),
      off: vi.fn(),
    };
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl: async () =>
        Response.json({
          serverName: 'Example',
          userData: { enabled: true, available: true, syncAvailable: true },
        }),
    });
    await gateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/system/info',
        headers: {},
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );
    expect(JSON.parse(response.send.mock.calls[0][0].toString())).toEqual({
      serverName: 'Example',
      userData: { enabled: true, available: false },
    });
  });

  it('admits external target discovery, launch and revoke with only their declared methods', () => {
    for (const [method, path] of [
      ['GET', '/api/v1/playback-targets'],
      ['GET', '/api/v1/external-playback'],
      ['POST', '/api/v1/scenes/scene-1/external-playback'],
      ['DELETE', '/api/v1/external-playback/grant-1'],
    ]) {
      const request = createVelvetServerGatewayRequest(
        { method, originalUrl: path, headers: {} },
        'https://server.example',
        'Bearer viewer'
      );
      expect(request.headers.get('authorization')).toBe('Bearer viewer');
      for (const wrongMethod of ['GET', 'POST', 'PUT', 'DELETE'].filter(
        (value) => value !== method
      )) {
        expect(() =>
          createVelvetServerGatewayRequest(
            { method: wrongMethod, originalUrl: path, headers: {} },
            'https://server.example'
          )
        ).toThrow();
      }
    }
  });
  it('forwards the catalog entity directory and rejects writes to it', () => {
    const originalUrl = '/api/v1/libraries/library-1/entity-directory?kind=studio';
    const request = createVelvetServerGatewayRequest(
      { method: 'GET', originalUrl, headers: {} },
      'https://velvet-server.example',
      'Bearer viewer'
    );
    expect(request.method).toBe('GET');
    expect(request.url).toBe(`https://velvet-server.example${originalUrl}`);
    expect(request.headers.get('authorization')).toBe('Bearer viewer');
    expect(() =>
      createVelvetServerGatewayRequest(
        { method: 'POST', originalUrl, headers: {} },
        'https://velvet-server.example'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('forwards processing status and targeted inspection retry through the admin gateway', () => {
    const sceneFiles = '/api/v1/scenes/scene-1/files';
    expect(
      createVelvetServerGatewayRequest(
        { method: 'GET', originalUrl: sceneFiles, headers: {} },
        'https://velvet-server.example'
      ).method
    ).toBe('GET');
    expect(() =>
      createVelvetServerGatewayRequest(
        { method: 'POST', originalUrl: sceneFiles, headers: {} },
        'https://velvet-server.example'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
    for (const [method, path] of [
      ['GET', 'processing'],
      ['GET', 'files?limit=200'],
      ['POST', 'processing/inspections/blob-1/retry'],
    ]) {
      const request = createVelvetServerGatewayRequest(
        { method, originalUrl: `/api/v1/libraries/library-1/${path}`, headers: {} },
        'https://velvet-server.example'
      );
      expect(request.method).toBe(method);
    }
    for (const [method, path] of [
      ['POST', 'processing'],
      ['POST', 'files'],
      ['GET', 'processing/inspections/blob-1/retry'],
      ['DELETE', 'processing/inspections/blob-1/retry'],
      ['POST', 'processing/inspections/blob-1'],
      ['GET', 'processing/unrecognized'],
    ]) {
      expect(() =>
        createVelvetServerGatewayRequest(
          { method, originalUrl: `/api/v1/libraries/library-1/${path}`, headers: {} },
          'https://velvet-server.example'
        )
      ).toThrow('Unsupported Velvet Server gateway request');
    }
  });

  it('forwards generated preview GET and HEAD range reads without allowing media writes', () => {
    const originalUrl = '/api/v1/libraries/library-1/generated-assets/preview-1/content';
    for (const method of ['GET', 'HEAD']) {
      const request = createVelvetServerGatewayRequest(
        { method, originalUrl, headers: { range: 'bytes=0-1023', cookie: 'private=session' } },
        'https://velvet-server.example'
      );
      expect(request.method).toBe(method);
      expect(request.headers.get('cookie')).toBeNull();
    }
    for (const method of ['POST', 'PUT', 'DELETE']) {
      expect(() =>
        createVelvetServerGatewayRequest(
          { method, originalUrl, headers: {} },
          'https://velvet-server.example'
        )
      ).toThrow('Unsupported Velvet Server gateway request');
    }
  });

  it('forwards rendition timed-action reads and admin binding writes', async () => {
    const read = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/renditions/rendition-1/timed-actions',
        headers: {},
      },
      'https://velvet-server.example'
    );
    const write = createVelvetServerGatewayRequest(
      {
        method: 'PUT',
        originalUrl: '/api/v1/libraries/library-1/renditions/rendition-1/timed-actions',
        headers: {},
        body: { assetId: 'asset-1', axis: 'stroke', bindingOffsetMs: 20, enabled: true },
      },
      'https://velvet-server.example'
    );

    expect(read.method).toBe('GET');
    expect(write.method).toBe('PUT');
    await expect(write.json()).resolves.toMatchObject({ axis: 'stroke', bindingOffsetMs: 20 });
  });

  it('forwards owner-scoped playback session manifests', () => {
    const request = createVelvetServerGatewayRequest(
      { method: 'GET', originalUrl: '/api/v1/playback-sessions/session-1', headers: {} },
      'https://velvet-server.example'
    );
    expect(request.method).toBe('GET');
    const resource = createVelvetServerGatewayRequest(
      {
        method: 'HEAD',
        originalUrl: '/api/v1/playback-sessions/session-1/resources/resource-1',
        headers: { 'if-none-match': '"digest"' },
      },
      'https://velvet-server.example'
    );
    expect(resource.method).toBe('HEAD');
    expect(resource.headers.get('if-none-match')).toBe('"digest"');
  });

  it('forwards only POST for owner-scoped playback activity', async () => {
    const request = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/playback-sessions/session-1/activity',
        headers: {},
        body: { eventId: 'event-1', sequence: 1, kind: 'started' },
      },
      'https://velvet-server.example'
    );
    expect(request.method).toBe('POST');
    await expect(request.json()).resolves.toMatchObject({ kind: 'started' });
    expect(() =>
      createVelvetServerGatewayRequest(
        { method: 'GET', originalUrl: '/api/v1/playback-sessions/session-1/activity', headers: {} },
        'https://velvet-server.example'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('builds a bounded upstream request without forwarding browser credentials', () => {
    const request = createVelvetServerGatewayRequest(
      {
        method: 'PATCH',
        originalUrl: '/api/v1/library-sources/source-1',
        headers: {
          accept: 'application/json',
          authorization: 'Bearer browser-token',
          cookie: 'velvet.session=secret',
        },
        body: { enabled: false },
      },
      'http://127.0.0.1:8080'
    );

    expect(request.url).toBe('http://127.0.0.1:8080/api/v1/library-sources/source-1');
    expect(request.headers.get('authorization')).toBeNull();
    expect(request.headers.get('cookie')).toBeNull();
    expect(request.headers.get('content-type')).toBe('application/json');
  });

  it('forwards the public host only where Core redacts it, and the account pin of every send', () => {
    const send = (method, originalUrl) =>
      createVelvetServerGatewayRequest(
        {
          method,
          originalUrl,
          hostname: 'velvet.test',
          headers: { host: 'velvet.test' },
          body: {},
        },
        'http://127.0.0.1:8080'
      );
    const pin = 'a'.repeat(64);
    const report = '0195f3a2-1111-7000-8000-000000000001';
    expect(send('POST', '/api/v1/problem-reports').headers.get('velvet-public-host')).toBe(
      'velvet.test'
    );
    const finish = send('POST', `/api/v1/problem-reports/${report}/finish?expectedAccount=${pin}`);
    expect(finish.url).toContain(`expectedAccount=${pin}`);
    expect(finish.headers.get('velvet-public-host')).toBe('velvet.test');
    expect(
      send('DELETE', `/api/v1/problem-reports/VLV-7K2M-9QXD?expectedAccount=${pin}`).url
    ).toContain(`expectedAccount=${pin}`);
    expect(
      send('PATCH', '/api/v1/library-sources/source-1').headers.get('velvet-public-host')
    ).toBeNull();
  });

  it('forwards only a recognized server-policy device class', () => {
    const xrRequest = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/scenes/scene-1/playback-plans',
        headers: { 'velvet-device-class': 'xr' },
        body: { client: { deviceClass: 'xr' } },
      },
      'http://127.0.0.1:8080'
    );
    const rejected = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/client-policy?deviceClass=web',
        headers: { 'velvet-device-class': 'not-a-device' },
      },
      'http://127.0.0.1:8080'
    );

    expect(xrRequest.headers.get('velvet-device-class')).toBe('xr');
    expect(rejected.headers.get('velvet-device-class')).toBeNull();
  });

  it('forwards macos as a recognized server-policy device class', () => {
    const macosRequest = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/scenes/scene-1/playback-plans',
        headers: { 'velvet-device-class': 'macos' },
        body: { client: { deviceClass: 'macos' } },
      },
      'http://127.0.0.1:8080'
    );
    const webRequest = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/scenes/scene-1/playback-plans',
        headers: { 'velvet-device-class': 'web' },
        body: { client: { deviceClass: 'web' } },
      },
      'http://127.0.0.1:8080'
    );

    expect(macosRequest.headers.get('velvet-device-class')).toBe('macos');
    expect(webRequest.headers.get('velvet-device-class')).toBe('web');
  });

  it('forwards signed-in continue, favorites, and scene resume writes', async () => {
    const continueWatching = createVelvetServerGatewayRequest(
      { method: 'GET', originalUrl: '/api/v1/continue?limit=20', headers: {} },
      'http://127.0.0.1:8080'
    );
    const favorites = createVelvetServerGatewayRequest(
      { method: 'GET', originalUrl: '/api/v1/favorites', headers: {} },
      'http://127.0.0.1:8080'
    );
    const resume = createVelvetServerGatewayRequest(
      {
        method: 'PUT',
        originalUrl: '/api/v1/libraries/library-1/scenes/scene-1/resume',
        headers: {},
        body: { positionMs: 15000, durationMs: 120000 },
      },
      'http://127.0.0.1:8080'
    );
    const resumeRead = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/scenes/scene-1/resume',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );
    const favorite = createVelvetServerGatewayRequest(
      {
        method: 'PUT',
        originalUrl: '/api/v1/libraries/library-1/scenes/scene-1/favorite',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );
    const unfavorite = createVelvetServerGatewayRequest(
      {
        method: 'DELETE',
        originalUrl: '/api/v1/libraries/library-1/scenes/scene-1/favorite',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );

    expect(continueWatching.url).toContain('/api/v1/continue?limit=20');
    expect(favorites.url).toContain('/api/v1/favorites');
    expect(resume.method).toBe('PUT');
    expect(resumeRead.method).toBe('GET');
    expect(resumeRead.url).toContain('/api/v1/libraries/library-1/scenes/scene-1/resume');
    await expect(resume.json()).resolves.toMatchObject({ positionMs: 15000, durationMs: 120000 });
    expect(favorite.method).toBe('PUT');
    expect(unfavorite.method).toBe('DELETE');
  });

  it('forwards Continue removal and its account guards as a private playback write', () => {
    const method = 'DELETE';
    const path = '/api/v1/libraries/library-1/continue/scene-1';
    const originalUrl = path + '?clearGeneration=42&expectedAccount=' + 'a'.repeat(64);
    const request = createVelvetServerGatewayRequest(
      { method, originalUrl, headers: {} },
      'http://127.0.0.1:8080'
    );
    expect(request.method).toBe(method);
    expect(request.url).toBe('http://127.0.0.1:8080' + originalUrl);
    expect(invalidatesCatalogReads({ method, originalUrl }, 204)).toBe(false);
  });

  it('caches a scene list, but never one without the caller’s watched scenes', () => {
    const scenes = '/api/v1/libraries/library-1/scenes';
    expect(isCacheableCatalogRead({ method: 'GET', originalUrl: scenes + '?limit=50' })).toBe(true);
    for (const query of [
      '?watched=hide',
      '?limit=50&watched=hide',
      '?watched',
      '?%77atched=hide',
    ]) {
      expect(isCacheableCatalogRead({ method: 'GET', originalUrl: scenes + query }), query).toBe(
        false
      );
    }
    const removal = { method: 'DELETE', originalUrl: '/api/v1/history/scene-1?clearGeneration=4' };
    expect(invalidatesCatalogReads(removal, 204)).toBe(false);
  });

  it('never caches per-person rails or lets rail writes invalidate catalog reads', () => {
    for (const originalUrl of ['/api/v1/continue', '/api/v1/favorites?limit=20']) {
      expect(isCacheableCatalogRead({ method: 'GET', originalUrl }), originalUrl).toBe(false);
    }
    for (const method of ['PUT', 'DELETE']) {
      for (const originalUrl of [
        '/api/v1/libraries/library-1/scenes/scene-1/resume',
        '/api/v1/libraries/library-1/scenes/scene-1/favorite',
      ]) {
        expect(invalidatesCatalogReads({ method, originalUrl }, 204), originalUrl).toBe(false);
      }
    }
  });

  it('rejects unsupported methods on continue, favorites, and scene rail routes', () => {
    for (const [method, originalUrl] of [
      ['POST', '/api/v1/continue'],
      ['DELETE', '/api/v1/favorites'],
      ['POST', '/api/v1/libraries/library-1/scenes/scene-1/resume'],
      ['GET', '/api/v1/libraries/library-1/scenes/scene-1/favorite'],
      ['POST', '/api/v1/libraries/library-1/scenes/scene-1/favorite'],
    ]) {
      expect(
        () =>
          createVelvetServerGatewayRequest(
            { method, originalUrl, headers: {} },
            'http://127.0.0.1:8080'
          ),
        `${method} ${originalUrl}`
      ).toThrow();
    }
  });

  it('allows a source operation nested under its logical library', () => {
    const request = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/sources',
        headers: { accept: 'application/json' },
        body: { name: 'NAS 4K', kind: 'filesystem', locator: '/media/4k', enabled: true },
      },
      'http://127.0.0.1:8080'
    );

    expect(request.url).toBe('http://127.0.0.1:8080/api/v1/libraries/library-1/sources');
    expect(request.method).toBe('POST');
  });

  it('allows only POST for the bounded Stash migration seam', async () => {
    const testConnection = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/stash-imports/connection/test',
        headers: {},
        body: { endpoint: 'https://stash.example.test', apiKey: 'secret' },
      },
      'http://127.0.0.1:8080'
    );

    expect(testConnection.method).toBe('POST');
    expect(testConnection.url).toBe(
      'http://127.0.0.1:8080/api/v1/libraries/library-1/stash-imports/connection/test'
    );
    await expect(testConnection.json()).resolves.toEqual({
      endpoint: 'https://stash.example.test',
      apiKey: 'secret',
    });
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/libraries/library-1/stash-imports/connection/test',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows bounded discovery and statistics reads', () => {
    const search = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/search?q=noir&kind=scene',
        headers: { accept: 'application/json' },
      },
      'http://127.0.0.1:8080'
    );
    const statistics = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/statistics',
        headers: { accept: 'application/json' },
      },
      'http://127.0.0.1:8080'
    );
    expect(search.url).toContain('/search?q=noir&kind=scene');
    expect(statistics.url).toContain('/statistics');
  });

  it('allows only the fixed user-data extension resource seam for ordinary users', async () => {
    const read = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/extensions/app.velvetproject.user-data/resources/state',
        headers: { cookie: 'private=session' },
      },
      'http://127.0.0.1:8080'
    );
    const write = createVelvetServerGatewayRequest(
      {
        method: 'PUT',
        originalUrl: '/api/v1/extensions/app.velvetproject.user-data/resources/state',
        headers: {},
        body: { payload: { operation: 'usage' } },
      },
      'http://127.0.0.1:8080'
    );

    expect(read.method).toBe('GET');
    expect(read.headers.get('cookie')).toBeNull();
    expect(write.method).toBe('PUT');
    await expect(write.json()).resolves.toEqual({ payload: { operation: 'usage' } });
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'PUT',
          originalUrl: '/api/v1/extensions/app.velvetproject.other/resources/state/raw',
          headers: {},
          body: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows only the generated asset management methods', () => {
    const create = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/generated-assets/thumbnails',
        headers: {},
        body: { blobId: 'blob-1', width: 640, height: 360, timestampMs: 0 },
      },
      'http://127.0.0.1:8080'
    );
    const list = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/generated-assets?status=failed',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );
    const seek = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/generated-assets/seek',
        headers: {},
        body: {
          blobId: 'blob-1',
          renditionId: 'rendition-1',
          type: 'heatmap',
          idempotencyKey: 'heatmap-1',
        },
      },
      'http://127.0.0.1:8080'
    );
    const capabilities = createVelvetServerGatewayRequest(
      { method: 'GET', originalUrl: '/api/v1/system/media-capabilities', headers: {} },
      'http://127.0.0.1:8080'
    );
    const sourceDirectories = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/system/source-directories?path=%2Fmedia',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );
    const sceneRescan = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/scenes/scene-1/rescan',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );
    const transcode = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/renditions/rendition-1/transcodes',
        headers: {},
        body: { idempotencyKey: 'transcode-1', capabilities: {} },
      },
      'http://127.0.0.1:8080'
    );
    expect(create.method).toBe('POST');
    expect(seek.method).toBe('POST');
    expect(list.method).toBe('GET');
    expect(capabilities.method).toBe('GET');
    expect(sourceDirectories.method).toBe('GET');
    expect(sceneRescan.method).toBe('POST');
    expect(transcode.method).toBe('POST');
    expect(sourceDirectories.url).toBe(
      'http://127.0.0.1:8080/api/v1/system/source-directories?path=%2Fmedia'
    );
    expect(() =>
      createVelvetServerGatewayRequest(
        { method: 'POST', originalUrl: '/api/v1/system/media-capabilities', headers: {} },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'DELETE',
          originalUrl: '/api/v1/libraries/library-1/generated-assets/asset-1',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows scene matching evidence and admin-forced fingerprint requests', () => {
    const evidence = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/metadata/scenes/scene-1/match-evidence',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );
    const fingerprint = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/metadata/scenes/scene-1/fingerprint',
        headers: {},
        body: {},
      },
      'http://127.0.0.1:8080'
    );

    expect(evidence.method).toBe('GET');
    expect(fingerprint.method).toBe('POST');
  });

  it('allows the bounded catalog artwork lifecycle and forwards write bodies', async () => {
    const generate = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/artwork/scene/scene-1/cover',
        headers: {},
        body: { idempotencyKey: 'cover-1' },
      },
      'http://127.0.0.1:8080'
    );
    const inspect = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/artwork/gallery/gallery-1/cover',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );
    const selectPortrait = createVelvetServerGatewayRequest(
      {
        method: 'PUT',
        originalUrl: '/api/v1/libraries/library-1/artwork/performer/performer-1/portrait',
        headers: {},
        body: { assetId: 'portrait-asset-1' },
      },
      'http://127.0.0.1:8080'
    );
    const upload = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/artwork/scene/scene-1/cover/upload',
        headers: {},
        body: { url: 'https://images.example/cover.jpg' },
      },
      'http://127.0.0.1:8080'
    );

    expect(generate.method).toBe('POST');
    await expect(generate.json()).resolves.toEqual({ idempotencyKey: 'cover-1' });
    expect(inspect.method).toBe('GET');
    expect(selectPortrait.method).toBe('PUT');
    await expect(selectPortrait.json()).resolves.toEqual({ assetId: 'portrait-asset-1' });
    await expect(upload.json()).resolves.toEqual({ url: 'https://images.example/cover.jpg' });
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/libraries/library-1/artwork/scene/scene-1/cover/upload',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/libraries/library-1/artwork/file/file-1/path',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows bounded image and gallery catalog routes without exposing arbitrary server paths', async () => {
    const original = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/images/image-1/original',
        headers: {
          accept: 'image/avif,image/webp,*/*',
          range: 'bytes=10-19',
          cookie: 'session=private',
        },
      },
      'http://127.0.0.1:8080'
    );
    const bulk = createVelvetServerGatewayRequest(
      {
        method: 'PATCH',
        originalUrl: '/api/v1/libraries/library-1/galleries/bulk',
        headers: {},
        body: { items: [{ id: 'gallery-1', name: 'Edited' }] },
      },
      'http://127.0.0.1:8080'
    );
    const clip = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/generated-assets/clips',
        headers: {},
        body: {
          blobId: 'blob-1',
          idempotencyKey: 'clip-1',
          width: 640,
          height: 360,
          startMs: 0,
          durationMs: 2000,
        },
      },
      'http://127.0.0.1:8080'
    );

    expect(original.headers.get('accept')).toBe('image/avif,image/webp,*/*');
    expect(original.headers.get('cookie')).toBeNull();
    expect(bulk.method).toBe('PATCH');
    expect(clip.method).toBe('POST');
    expect(await bulk.json()).toEqual({ items: [{ id: 'gallery-1', name: 'Edited' }] });
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/libraries/library-1/images/image-1/source-path',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows only opaque playback resources and forwards media request headers', async () => {
    const plan = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/scenes/scene-1/playback-plans',
        headers: {},
        body: { capabilities: { containers: ['mp4'] } },
      },
      'http://127.0.0.1:8080'
    );
    const segment = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/playback-sessions/session-1/resources/resource-1',
        headers: { range: 'bytes=0-9', 'if-none-match': '"segment"', cookie: 'private' },
      },
      'http://127.0.0.1:8080'
    );
    const head = createVelvetServerGatewayRequest(
      {
        method: 'HEAD',
        originalUrl: '/api/v1/playback-sessions/session-1/master.m3u8',
        headers: {},
      },
      'http://127.0.0.1:8080'
    );

    expect(plan.method).toBe('POST');
    expect(await plan.json()).toEqual({ capabilities: { containers: ['mp4'] } });
    expect(segment.url).toBe(
      'http://127.0.0.1:8080/api/v1/playback-sessions/session-1/resources/resource-1'
    );
    expect(segment.headers.get('cookie')).toBeNull();
    expect(head.method).toBe('HEAD');
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'POST',
          originalUrl: '/api/v1/playback-sessions/session-1/resources/resource-1',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/playback-sessions/session-1/resources/../secret',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('streams bounded media while preserving range and cache response headers', async () => {
    const response = new PassThrough();
    const chunks = [];
    const headers = new Map();
    response.on('data', (chunk) => chunks.push(chunk));
    response.status = vi.fn((status) => {
      response.statusCode = status;
      return response;
    });
    response.setHeader = vi.fn((name, value) => headers.set(name.toLowerCase(), value));
    response.once = vi.fn(response.once.bind(response));
    response.off = vi.fn(response.off.bind(response));
    const fetchImpl = vi.fn().mockResolvedValue(
      new Response('partial-image', {
        status: 206,
        headers: {
          'content-type': 'image/jpeg',
          'content-range': 'bytes 10-22/100',
          'cache-control': 'private, max-age=300',
          etag: '"image-v1"',
        },
      })
    );
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl,
      maxMediaResponseBytes: 64,
    });

    await gateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/images/image-1/original',
        headers: { range: 'bytes=10-22' },
        requestId: 'request-media',
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );

    expect(response.status).toHaveBeenCalledWith(206);
    expect(fetchImpl.mock.calls[0][1].headers.range).toBe('bytes=10-22');
    expect(Buffer.concat(chunks).toString()).toBe('partial-image');
    expect(headers.get('content-range')).toBe('bytes 10-22/100');
    expect(headers.get('cache-control')).toBe('private, max-age=300');
    expect(headers.get('etag')).toBe('"image-v1"');
  });

  it('serves original HEAD metadata without applying the response-body ceiling', async () => {
    const response = new PassThrough();
    const headers = new Map();
    response.status = vi.fn((status) => {
      response.statusCode = status;
      return response;
    });
    response.setHeader = vi.fn((name, value) => headers.set(name.toLowerCase(), value));
    response.once = vi.fn(response.once.bind(response));
    response.off = vi.fn(response.off.bind(response));
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      maxMediaResponseBytes: 64,
      fetchImpl: vi.fn().mockResolvedValue(
        new Response(null, {
          status: 200,
          headers: { 'content-type': 'video/mp4', 'content-length': String(80 * 1024 ** 3) },
        })
      ),
    });

    await gateway(
      {
        method: 'HEAD',
        originalUrl: '/api/v1/scenes/scene-1/renditions/rendition-1/original',
        headers: {},
        requestId: 'request-original-head',
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );

    expect(response.status).toHaveBeenCalledWith(200);
    expect(headers.get('content-length')).toBe(String(80 * 1024 ** 3));
    expect(headers.get('content-type')).toBe('video/mp4');
  });

  it('streams an authorized video original without applying the small media-response ceiling', async () => {
    const response = new PassThrough();
    const chunks = [];
    response.on('data', (chunk) => chunks.push(chunk));
    response.status = vi.fn((status) => {
      response.statusCode = status;
      return response;
    });
    response.setHeader = vi.fn();
    response.once = vi.fn(response.once.bind(response));
    response.off = vi.fn(response.off.bind(response));
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      maxMediaResponseBytes: 4,
      fetchImpl: vi.fn().mockResolvedValue(
        new Response('original-video', {
          status: 200,
          headers: { 'content-type': 'video/mp4' },
        })
      ),
    });

    await gateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/scenes/scene-1/renditions/rendition-1/original',
        headers: {},
        requestId: 'request-original-get',
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );

    expect(response.status).toHaveBeenCalledWith(200);
    expect(Buffer.concat(chunks).toString()).toBe('original-video');
  });

  it('uses the gateway timeout only to establish an original download response', async () => {
    const response = new PassThrough();
    const chunks = [];
    response.on('data', (chunk) => chunks.push(chunk));
    response.status = vi.fn((status) => {
      response.statusCode = status;
      return response;
    });
    response.setHeader = vi.fn();
    response.once = vi.fn(response.once.bind(response));
    response.off = vi.fn(response.off.bind(response));
    const fetchImpl = vi.fn((_request, init) =>
      Promise.resolve(
        new Response(
          new ReadableStream({
            start(controller) {
              const timer = setTimeout(() => {
                controller.enqueue(new TextEncoder().encode('slow-original'));
                controller.close();
              }, 25);
              init.signal.addEventListener(
                'abort',
                () => {
                  clearTimeout(timer);
                  controller.error(init.signal.reason);
                },
                { once: true }
              );
            },
          }),
          { status: 200, headers: { 'content-type': 'video/mp4' } }
        )
      )
    );
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl,
      timeoutMs: 5,
    });

    await gateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/scenes/scene-1/renditions/rendition-1/original',
        headers: {},
        requestId: 'request-slow-original',
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );

    expect(Buffer.concat(chunks).toString()).toBe('slow-original');
  });

  it('allows bounded catalog entity routes and forwards only the server-side OIDC token', async () => {
    const request = createVelvetServerGatewayRequest(
      {
        method: 'PUT',
        originalUrl: '/api/v1/scenes/scene-1/relationships/tag',
        headers: { authorization: 'Bearer browser-supplied-token', cookie: 'session=secret' },
        body: { ids: ['tag-1'] },
      },
      'http://127.0.0.1:8080',
      'Bearer server-session-token'
    );

    expect(request.method).toBe('PUT');
    expect(request.headers.get('authorization')).toBe('Bearer server-session-token');
    expect(request.headers.get('cookie')).toBeNull();
    expect(request.url).toBe('http://127.0.0.1:8080/api/v1/scenes/scene-1/relationships/tag');

    const canonicalScene = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/scenes/scene-1',
        headers: {},
      },
      'http://127.0.0.1:8080',
      'Bearer server-session-token'
    );
    expect(canonicalScene.url).toBe('http://127.0.0.1:8080/api/v1/scenes/scene-1');

    const bulkDelete = createVelvetServerGatewayRequest(
      {
        method: 'DELETE',
        originalUrl: '/api/v1/scenes/scene-1/markers/bulk',
        headers: {},
        body: { ids: ['marker-1'] },
      },
      'http://127.0.0.1:8080',
      'Bearer server-session-token'
    );
    expect(bulkDelete.method).toBe('DELETE');
    expect(bulkDelete.url).toBe('http://127.0.0.1:8080/api/v1/scenes/scene-1/markers/bulk');
    expect(bulkDelete.headers.get('content-type')).toBe('application/json');
    await expect(bulkDelete.json()).resolves.toEqual({ ids: ['marker-1'] });
  });

  it('allows canonical scene browse, alias resolution, and edit routes', async () => {
    const browse = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries/library-1/scenes?limit=50',
        headers: {},
      },
      'http://127.0.0.1:8080',
      'Bearer user-token'
    );
    const resolve = createVelvetServerGatewayRequest(
      {
        method: 'GET',
        originalUrl: '/api/v1/scenes/resolve?namespace=stash&externalId=42',
        headers: {},
      },
      'http://127.0.0.1:8080',
      'Bearer user-token'
    );
    const edit = createVelvetServerGatewayRequest(
      {
        method: 'PATCH',
        originalUrl: '/api/v1/scenes/scene-1',
        headers: {},
        body: { title: 'Canonical title' },
      },
      'http://127.0.0.1:8080',
      'Bearer admin-token'
    );

    expect(browse.url).toBe('http://127.0.0.1:8080/api/v1/libraries/library-1/scenes?limit=50');
    expect(resolve.url).toBe(
      'http://127.0.0.1:8080/api/v1/scenes/resolve?namespace=stash&externalId=42'
    );
    await expect(edit.json()).resolves.toEqual({ title: 'Canonical title' });
  });

  it('allows the bounded scan lifecycle and preserves location scope without opening arbitrary server paths', async () => {
    const start = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/scans',
        headers: { accept: 'application/json' },
        body: { sourceId: 'source-1' },
      },
      'http://127.0.0.1:8080'
    );
    const cancel = createVelvetServerGatewayRequest(
      {
        method: 'DELETE',
        originalUrl: '/api/v1/libraries/library-1/scans/scan-1',
        headers: { accept: 'application/json' },
      },
      'http://127.0.0.1:8080'
    );

    expect(start.url).toBe('http://127.0.0.1:8080/api/v1/libraries/library-1/scans');
    await expect(start.json()).resolves.toEqual({ sourceId: 'source-1' });
    expect(cancel.url).toBe('http://127.0.0.1:8080/api/v1/libraries/library-1/scans/scan-1');
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/system/configuration',
          headers: { accept: 'application/json' },
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows only the bounded durable job lifecycle', async () => {
    const started = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/jobs/synthetic-media',
        headers: {},
        body: { idempotencyKey: 'request-1' },
      },
      'http://127.0.0.1:8080',
      'Bearer server-session-token'
    );
    expect(started.headers.get('authorization')).toBe('Bearer server-session-token');
    await expect(started.json()).resolves.toEqual({ idempotencyKey: 'request-1' });

    for (const [method, path] of [
      ['GET', '/api/v1/libraries/library-1/jobs?limit=20'],
      ['GET', '/api/v1/libraries/library-1/jobs/job-1'],
      ['DELETE', '/api/v1/libraries/library-1/jobs/job-1'],
      ['GET', '/api/v1/libraries/library-1/jobs/job-1/events?after=4'],
    ]) {
      expect(
        createVelvetServerGatewayRequest(
          { method, originalUrl: path, headers: {} },
          'http://127.0.0.1:8080'
        ).url
      ).toBe(`http://127.0.0.1:8080${path}`);
    }
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'POST',
          originalUrl: '/api/v1/libraries/library-1/jobs/job-1',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'DELETE',
          originalUrl: '/api/v1/libraries/library-1/jobs/job-1/events',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows only bounded metadata provider, comparison, run, and override routes', () => {
    const paths = [
      ['/api/v1/libraries/library-1/metadata/providers', 'GET'],
      ['/api/v1/libraries/library-1/metadata/providers/provider-1/credential/reveal', 'POST'],
      ['/api/v1/libraries/library-1/metadata/providers/provider-1/policy', 'PATCH'],
      ['/api/v1/libraries/library-1/metadata/providers/provider-1/events', 'GET'],
      ['/api/v1/libraries/library-1/metadata/providers/provider-1/runs', 'POST'],
      [
        '/api/v1/libraries/library-1/metadata/providers/provider-1/matches?entityId=entity-1',
        'GET',
      ],
      [
        '/api/v1/libraries/library-1/metadata/providers/provider-1/matches/candidate-1/review',
        'POST',
      ],
      [
        '/api/v1/libraries/library-1/metadata/providers/provider-1/matches/candidate-1/image',
        'GET',
      ],
      [
        '/api/v1/libraries/library-1/metadata/providers/provider-1/scenes/scene-1/markers?status=pending&limit=200',
        'GET',
      ],
      [
        '/api/v1/libraries/library-1/metadata/providers/provider-1/scenes/scene-1/markers/review',
        'POST',
      ],
      ['/api/v1/libraries/library-1/entities/entity-1/metadata?field=name', 'GET'],
      ['/api/v1/libraries/library-1/entities/entity-1/metadata/override/release_date', 'PUT'],
    ];

    for (const [originalUrl, method] of paths) {
      const request = createVelvetServerGatewayRequest(
        {
          method,
          originalUrl,
          headers: {},
        },
        'http://127.0.0.1:8080',
        'Bearer server-session-token'
      );
      expect(request.url).toBe(`http://127.0.0.1:8080${originalUrl}`);
    }
    for (const [method, originalUrl] of [
      ['GET', '/api/v1/libraries/library-1/metadata/secrets'],
      // Only published methods are forwarded; an override is written or cleared, never read.
      ['GET', '/api/v1/libraries/library-1/entities/entity-1/metadata/override/release_date'],
    ]) {
      expect(() =>
        createVelvetServerGatewayRequest(
          { method, originalUrl, headers: {} },
          'http://127.0.0.1:8080'
        )
      ).toThrow('Unsupported Velvet Server gateway request');
    }
  });

  it('forwards a studio metadata refresh and rejects other methods', () => {
    const refresh = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/studios/studio-1/metadata/refreshes',
        headers: { accept: 'application/json' },
      },
      'http://127.0.0.1:8080'
    );
    expect(refresh.method).toBe('POST');
    expect(refresh.url).toBe(
      'http://127.0.0.1:8080/api/v1/libraries/library-1/studios/studio-1/metadata/refreshes'
    );
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/libraries/library-1/studios/studio-1/metadata/refreshes',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('forwards a studio fingerprint queue and rejects other methods', () => {
    const refresh = createVelvetServerGatewayRequest(
      {
        method: 'POST',
        originalUrl: '/api/v1/libraries/library-1/studios/studio-1/fingerprints',
        headers: { accept: 'application/json' },
      },
      'http://127.0.0.1:8080'
    );
    expect(refresh.method).toBe('POST');
    expect(refresh.url).toBe(
      'http://127.0.0.1:8080/api/v1/libraries/library-1/studios/studio-1/fingerprints'
    );
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/libraries/library-1/studios/studio-1/fingerprints',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('forwards the bounded metadata provider setup operations', async () => {
    for (const originalUrl of [
      '/api/v1/libraries/library-1/metadata/providers/setup/test',
      '/api/v1/libraries/library-1/metadata/providers/setup',
    ]) {
      const request = createVelvetServerGatewayRequest(
        {
          method: 'POST',
          originalUrl,
          headers: {},
          body: {
            provider: 'stashdb',
            apiKey: 'test-key-that-must-remain-in-the-request-body',
            endpoint: '',
          },
        },
        'http://127.0.0.1:8080',
        'Bearer server-session-token'
      );

      expect(request.url).toBe(`http://127.0.0.1:8080${originalUrl}`);
      expect(request.method).toBe('POST');
      await expect(request.json()).resolves.toEqual({
        provider: 'stashdb',
        apiKey: 'test-key-that-must-remain-in-the-request-body',
        endpoint: '',
      });
    }

    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'GET',
          originalUrl: '/api/v1/libraries/library-1/metadata/providers/setup/test',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows only bounded dedupe discovery, candidate, review, and history routes', () => {
    const paths = [
      ['/api/v1/libraries/library-1/dedupe/discover', 'POST'],
      ['/api/v1/libraries/library-1/dedupe/candidates?status=pending&limit=20', 'GET'],
      ['/api/v1/libraries/library-1/dedupe/candidates/candidate-1', 'GET'],
      ['/api/v1/libraries/library-1/dedupe/candidates/candidate-1/review', 'POST'],
      ['/api/v1/libraries/library-1/dedupe/candidates/candidate-1/decisions', 'GET'],
    ];
    for (const [originalUrl, method] of paths) {
      const request = createVelvetServerGatewayRequest(
        { method, originalUrl, headers: {}, body: method === 'POST' ? {} : undefined },
        'http://127.0.0.1:8080',
        'Bearer server-session-token'
      );
      expect(request.url).toBe(`http://127.0.0.1:8080${originalUrl}`);
    }
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'DELETE',
          originalUrl: '/api/v1/libraries/library-1/dedupe/candidates/candidate-1',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('allows only the bounded assisted preview and apply workflow', async () => {
    const paths = [
      ['/api/v1/libraries/library-1/assisted/filename-previews', 'POST'],
      ['/api/v1/libraries/library-1/assisted/auto-tag-previews', 'POST'],
      ['/api/v1/libraries/library-1/assisted/previews/preview-1', 'GET'],
      ['/api/v1/libraries/library-1/assisted/previews/preview-1/apply', 'POST'],
    ];
    for (const [originalUrl, method] of paths) {
      const request = createVelvetServerGatewayRequest(
        {
          method,
          originalUrl,
          headers: {},
          body: method === 'POST' ? { sceneIds: ['scene-1'] } : undefined,
        },
        'http://127.0.0.1:8080',
        'Bearer server-session-token'
      );
      expect(request.url).toBe(`http://127.0.0.1:8080${originalUrl}`);
      if (method === 'POST')
        await expect(request.json()).resolves.toEqual({ sceneIds: ['scene-1'] });
    }
    expect(() =>
      createVelvetServerGatewayRequest(
        {
          method: 'DELETE',
          originalUrl: '/api/v1/libraries/library-1/assisted/previews/preview-1',
          headers: {},
        },
        'http://127.0.0.1:8080'
      )
    ).toThrow('Unsupported Velvet Server gateway request');
  });

  it('rejects malformed or credential-bearing server origins', () => {
    expect(() => getVelvetServerOrigin('https://user:secret@example.com')).toThrow();
    expect(() => getVelvetServerOrigin('ftp://example.com')).toThrow();
  });

  it('returns a safe unavailable response when no server is configured', async () => {
    const response = {
      status: vi.fn().mockReturnThis(),
      json: vi.fn().mockReturnThis(),
    };
    const gateway = createVelvetServerGateway({ origin: '', fetchImpl: vi.fn() });

    await gateway({ requestId: 'request-1' }, response);

    expect(response.status).toHaveBeenCalledWith(503);
    expect(response.json).toHaveBeenCalledWith({
      error: {
        code: 'velvet_server_unavailable',
        message: 'Velvet Server is not configured.',
        requestId: 'request-1',
      },
    });
  });

  it('extends only connected Stash migration previews beyond the default timeout', async () => {
    const createResponse = () => ({
      status: vi.fn().mockReturnThis(),
      json: vi.fn().mockReturnThis(),
      send: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      once: vi.fn(),
      off: vi.fn(),
    });
    const delayedFetch = vi.fn(
      (_request, init) =>
        new Promise((resolve, reject) => {
          const timer = setTimeout(
            () =>
              resolve(
                new Response('{"digest":"preview"}', {
                  status: 200,
                  headers: { 'content-type': 'application/json' },
                })
              ),
            20
          );
          init.signal.addEventListener(
            'abort',
            () => {
              clearTimeout(timer);
              reject(init.signal.reason);
            },
            { once: true }
          );
        })
    );
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl: delayedFetch,
      timeoutMs: 5,
      stashImportTimeoutMs: 50,
      stashImportApplyTimeoutMs: 50,
    });
    const invoke = async (originalUrl, requestId) => {
      const response = createResponse();
      await gateway(
        {
          method: 'POST',
          originalUrl,
          headers: {},
          body: { endpoint: 'https://stash.example.test', apiKey: 'secret' },
          requestId,
          once: vi.fn(),
          off: vi.fn(),
        },
        response
      );
      return response;
    };

    const connectedPreview = await invoke(
      '/api/v1/libraries/library-1/stash-imports/connection/plan',
      'request-connected-preview'
    );
    expect(connectedPreview.status).toHaveBeenCalledWith(200);

    const connectedApply = await invoke(
      '/api/v1/libraries/library-1/stash-imports/connection/apply',
      'request-connected-apply'
    );
    expect(connectedApply.status).toHaveBeenCalledWith(200);

    const archivePreview = await invoke(
      '/api/v1/libraries/library-1/stash-imports/plan',
      'request-archive-preview'
    );
    expect(archivePreview.status).toHaveBeenCalledWith(504);

    const applyImport = await invoke(
      '/api/v1/libraries/library-1/stash-imports',
      'request-apply-import'
    );
    expect(applyImport.status).toHaveBeenCalledWith(504);
  });

  it('passes the clear generations and account headers through on user-data answers, and no other upstream header', async () => {
    const header =
      'resume=0, scene_favorites=2, entity_favorites.performers=0, entity_favorites.studios=0, ' +
      'entity_favorites.tags=1, playlists=0, history=3, settings=0, recommendation_feedback=0, release_following=0';
    for (const [method, originalUrl, status, body] of [
      ['GET', '/api/v1/user-data', 200, '{"clearGenerations":{}}'],
      ['DELETE', '/api/v1/history', 204, null],
      [
        'PUT',
        '/api/v1/history/scene-1?clearGeneration=3',
        409,
        '{"error":{"code":"user_data_erased"}}',
      ],
    ]) {
      const response = {
        status: vi.fn().mockReturnThis(),
        json: vi.fn().mockReturnThis(),
        send: vi.fn().mockReturnThis(),
        setHeader: vi.fn(),
        once: vi.fn(),
        off: vi.fn(),
      };
      const gateway = createVelvetServerGateway({
        origin: 'http://127.0.0.1:8080',
        fetchImpl: vi.fn().mockResolvedValue(
          new Response(body, {
            status,
            headers: {
              'content-type': 'application/json',
              'velvet-clear-generations': header,
              'velvet-account': 'a'.repeat(64),
              'velvet-diagnostic-id': 'd1a2b3c4d5e6f708a1b2c3d4e5f60718',
              'set-cookie': 'upstream=secret',
            },
          })
        ),
      });
      await gateway(
        {
          method,
          originalUrl,
          headers: {},
          body: method === 'PUT' ? { plays: 1, watchedSeconds: 1 } : undefined,
          requestId: 'request-generations',
          once: vi.fn(),
          off: vi.fn(),
        },
        response
      );
      expect(response.status).toHaveBeenCalledWith(status);
      expect(response.setHeader).toHaveBeenCalledWith('velvet-clear-generations', header);
      expect(response.setHeader).toHaveBeenCalledWith('velvet-account', 'a'.repeat(64));
      // Core's own diagnostic id, which problem reports name.
      expect(response.setHeader).toHaveBeenCalledWith(
        'velvet-diagnostic-id',
        'd1a2b3c4d5e6f708a1b2c3d4e5f60718'
      );
      expect(response.setHeader.mock.calls.map(([name]) => name.toLowerCase())).not.toContain(
        'set-cookie'
      );
    }
  });

  it('bounds the time and size of upstream responses', async () => {
    const response = {
      status: vi.fn().mockReturnThis(),
      json: vi.fn().mockReturnThis(),
      send: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      once: vi.fn(),
      off: vi.fn(),
    };
    const timedOutFetch = vi.fn(
      (_request, init) =>
        new Promise((_resolve, reject) => {
          init.signal.addEventListener('abort', () => reject(init.signal.reason), { once: true });
        })
    );
    const timeoutGateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl: timedOutFetch,
      timeoutMs: 5,
    });

    await timeoutGateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries',
        headers: {},
        requestId: 'request-timeout',
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );
    expect(response.status).toHaveBeenCalledWith(504);

    const oversizedGateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl: vi.fn().mockResolvedValue(new Response('response exceeds limit')),
      maxResponseBytes: 8,
    });
    await oversizedGateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries',
        headers: {},
        requestId: 'request-large',
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );
    expect(response.status).toHaveBeenLastCalledWith(502);

    const cancelBody = vi.fn().mockResolvedValue(undefined);
    const declaredOversizedGateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl: vi.fn().mockResolvedValue({
        headers: new Headers({ 'content-length': '64' }),
        body: { cancel: cancelBody },
      }),
      maxResponseBytes: 8,
    });
    await declaredOversizedGateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries',
        headers: {},
        requestId: 'request-declared-large',
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );
    expect(cancelBody).toHaveBeenCalledTimes(1);
  });

  it('keeps connected Stash preview and apply responses inside the ordinary gateway bound', async () => {
    const createResponse = () => ({
      status: vi.fn().mockReturnThis(),
      json: vi.fn().mockReturnThis(),
      send: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      once: vi.fn(),
      off: vi.fn(),
    });
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl: vi.fn().mockImplementation(() =>
        Promise.resolve(
          new Response('connected-preview', {
            status: 200,
            headers: { 'Content-Type': 'application/json' },
          })
        )
      ),
      maxResponseBytes: 8,
    });
    const invoke = async (originalUrl) => {
      const response = createResponse();
      await gateway(
        {
          method: 'POST',
          originalUrl,
          headers: {},
          body: {},
          requestId: 'request-stash-response-envelope',
          once: vi.fn(),
          off: vi.fn(),
        },
        response
      );
      return response;
    };

    const connectedPreview = await invoke(
      '/api/v1/libraries/library-1/stash-imports/connection/plan'
    );
    expect(connectedPreview.status).toHaveBeenLastCalledWith(502);

    const connectedApply = await invoke(
      '/api/v1/libraries/library-1/stash-imports/connection/apply'
    );
    expect(connectedApply.status).toHaveBeenLastCalledWith(502);

    const archive = await invoke('/api/v1/libraries/library-1/stash-imports/plan');
    expect(archive.status).toHaveBeenLastCalledWith(502);

    const apply = await invoke('/api/v1/libraries/library-1/stash-imports');
    expect(apply.status).toHaveBeenLastCalledWith(502);
  });

  it('aborts upstream work when the browser disconnects', async () => {
    let disconnect;
    const request = {
      method: 'GET',
      originalUrl: '/api/v1/libraries',
      headers: {},
      requestId: 'request-disconnected',
      once: vi.fn((event, handler) => {
        if (event === 'aborted') disconnect = handler;
      }),
      off: vi.fn(),
    };
    const response = {
      status: vi.fn().mockReturnThis(),
      json: vi.fn().mockReturnThis(),
      once: vi.fn(),
      off: vi.fn(),
    };
    const fetchImpl = vi.fn(
      (_upstream, init) =>
        new Promise((_resolve, reject) => {
          init.signal.addEventListener('abort', () => reject(init.signal.reason), { once: true });
        })
    );
    const gateway = createVelvetServerGateway({
      origin: 'http://127.0.0.1:8080',
      fetchImpl,
      timeoutMs: 1000,
    });

    const pending = gateway(request, response);
    await vi.waitFor(() => expect(fetchImpl).toHaveBeenCalledTimes(1));
    disconnect();
    await pending;

    expect(response.status).not.toHaveBeenCalled();
  });
});

describe('Velvet Server people-identification gateway', () => {
  it.each([
    ['GET', '/api/v1/plugin-sources'],
    ['GET', '/api/v1/system/info'],
    ['POST', '/api/v1/plugin-sources'],
    ['PATCH', '/api/v1/plugin-sources/community'],
    ['DELETE', '/api/v1/plugin-sources/community'],
    ['GET', '/api/v1/plugins'],
    ['POST', '/api/v1/plugins/install'],
    ['GET', '/api/v1/extensions'],
    ['GET', '/api/v1/extensions/app.velvetproject.people-identification/resources/admin'],
    ['PUT', '/api/v1/extensions/app.velvetproject.people-identification/resources/clusters'],
    ['POST', '/api/v1/extensions/app.velvetproject.people-identification/tasks/seed-identity'],
    ['GET', '/api/v1/libraries/library-1/extension-relationship-proposals?status=review_required'],
    ['POST', '/api/v1/libraries/library-1/extension-relationship-proposals/proposal-1/review'],
    ['GET', '/api/v1/libraries/library-1/provider-portrait-candidates'],
    ['GET', '/api/v1/libraries/library-1/jobs?type=extension_task&limit=20'],
    ['DELETE', '/api/v1/libraries/library-1/jobs/job-1'],
    ['POST', '/api/v1/libraries/library-1/jobs/job-1/retry'],
    ['GET', '/api/v1/client-policy?deviceClass=web'],
    ['GET', '/api/v1/client-policy/scopes'],
    ['PUT', '/api/v1/client-policy/scopes/installation/default'],
    ['POST', '/api/v1/client-policy/preview'],
  ])('allows the exact reviewed %s %s seam', (method, originalUrl) => {
    const request = createVelvetServerGatewayRequest(
      { method, originalUrl, headers: {}, body: { payload: {} }, requestId: 'request-1' },
      'http://velvet-server:8080',
      'Bearer oidc-token'
    );
    expect(request.url).toBe(`http://velvet-server:8080${originalUrl}`);
    expect(request.headers.get('authorization')).toBe('Bearer oidc-token');
    expect(request.headers.get('velvet-api-version')).toBe('v1');
  });

  it('streams a protected restore archive without JSON serialization', async () => {
    const archive = Buffer.from('PK\u0003\u0004protected-extension-data');
    const incoming = Readable.from([archive]);
    Object.assign(incoming, {
      method: 'POST',
      originalUrl:
        '/api/v1/extensions/app.velvetproject.people-identification/restore?includeSensitiveData=true',
      headers: { 'content-type': 'application/zip' },
    });

    const request = createVelvetServerGatewayRequest(
      incoming,
      'http://velvet-server:8080',
      'Bearer oidc-token'
    );
    expect(request.headers.get('content-type')).toBe('application/zip');
    expect(Buffer.from(await request.arrayBuffer())).toEqual(archive);
  });

  it('streams a problem report chunk untouched, as octet-stream', async () => {
    const chunk = Buffer.from([0x89, 0x50, 0x4e, 0x47, 0x00, 0xff, 0x7b, 0x22]);
    const incoming = Readable.from([chunk]);
    Object.assign(incoming, {
      method: 'PUT',
      originalUrl:
        '/api/v1/problem-reports/0195f3a2-1111-7000-8000-000000000001/parts/screenshot?offset=0',
      headers: { 'content-type': 'application/octet-stream' },
    });
    const request = createVelvetServerGatewayRequest(
      incoming,
      'http://velvet-server:8080',
      'Bearer oidc-token'
    );
    expect(request.headers.get('content-type')).toBe('application/octet-stream');
    expect(Buffer.from(await request.arrayBuffer())).toEqual(chunk);
  });

  it('terminates a failed protected export after headers without appending JSON', async () => {
    const upstreamBody = new ReadableStream({
      start(controller) {
        controller.enqueue(new TextEncoder().encode('partial archive'));
        controller.error(new Error('upstream failed mid-stream'));
      },
    });
    const response = new PassThrough();
    response.status = vi.fn(function status(value) {
      this.statusCode = value;
      this.headersSent = true;
      return this;
    });
    response.setHeader = vi.fn();
    response.send = vi.fn();
    response.json = vi.fn();
    response.on('error', () => {});

    await createVelvetServerGateway({
      origin: 'http://velvet-server:8080',
      fetchImpl: vi.fn(async () => ({
        status: 200,
        headers: new Headers({ 'content-type': 'application/zip' }),
        body: upstreamBody,
      })),
      logger: { error: vi.fn() },
    })(
      {
        method: 'GET',
        originalUrl:
          '/api/v1/extensions/app.velvetproject.people-identification/export?includeSensitiveData=true',
        headers: {},
        session: { tokens: { access_token: 'session-token' } },
        once() {},
        off() {},
      },
      response
    );

    expect(response.destroyed).toBe(true);
    expect(response.send).not.toHaveBeenCalled();
    expect(response.json).not.toHaveBeenCalled();
  });

  it('uses an explicit local service token only when no browser token exists', async () => {
    const fetchImpl = vi.fn().mockResolvedValue(
      new Response(JSON.stringify({ items: [] }), {
        status: 200,
        headers: { 'content-type': 'application/json' },
      })
    );
    const gateway = createVelvetServerGateway({
      origin: 'http://velvet-server:8080',
      serviceToken: 'local-bootstrap-token',
      fetchImpl,
    });
    const response = {
      status: vi.fn().mockReturnThis(),
      json: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      once: vi.fn(),
      off: vi.fn(),
    };

    await gateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries',
        headers: {},
        session: {},
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );
    expect(fetchImpl.mock.calls[0][0].headers.get('authorization')).toBe(
      'Bearer local-bootstrap-token'
    );

    await gateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries',
        headers: {},
        session: { tokens: { access_token: 'browser-token' } },
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );
    expect(fetchImpl.mock.calls[1][0].headers.get('authorization')).toBe('Bearer browser-token');
  });

  it('refreshes an expired browser token and retries the protected request once', async () => {
    const fetchImpl = vi
      .fn()
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ error: 'expired token' }), {
          status: 401,
          headers: { 'content-type': 'application/json' },
        })
      )
      .mockResolvedValueOnce(
        new Response(JSON.stringify({ items: [{ id: 'library-1' }] }), {
          status: 200,
          headers: { 'content-type': 'application/json' },
        })
      );
    const refreshSessionAccessToken = vi.fn(async (request) => {
      request.session.tokens.access_token = 'refreshed-browser-token';
      return 'refreshed-browser-token';
    });
    const gateway = createVelvetServerGateway({
      origin: 'http://velvet-server:8080',
      fetchImpl,
      refreshSessionAccessToken,
    });
    const response = {
      status: vi.fn().mockReturnThis(),
      send: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      once: vi.fn(),
      off: vi.fn(),
    };

    await gateway(
      {
        method: 'GET',
        originalUrl: '/api/v1/libraries',
        headers: {},
        session: {
          tokens: {
            access_token: 'expired-browser-token',
            refresh_token: 'refresh-token',
          },
        },
        once: vi.fn(),
        off: vi.fn(),
      },
      response
    );

    expect(refreshSessionAccessToken).toHaveBeenCalledOnce();
    expect(fetchImpl).toHaveBeenCalledTimes(2);
    expect(fetchImpl.mock.calls[0][0].headers.get('authorization')).toBe(
      'Bearer expired-browser-token'
    );
    expect(fetchImpl.mock.calls[1][0].headers.get('authorization')).toBe(
      'Bearer refreshed-browser-token'
    );
    expect(response.status).toHaveBeenCalledWith(200);
  });

  it('expires the browser session when a protected request remains unauthorized', async () => {
    const expireSession = vi.fn();
    const gateway = createVelvetServerGateway({
      origin: 'http://velvet-server:8080',
      fetchImpl: vi
        .fn()
        .mockResolvedValue(
          Response.json(
            { error: { code: 'authentication_required', message: 'Authentication required.' } },
            { status: 401 }
          )
        ),
      refreshSessionAccessToken: vi
        .fn()
        .mockRejectedValue(
          Object.assign(new Error('OAuth response error'), { error: 'invalid_grant' })
        ),
      expireSession,
      logger: { warn: vi.fn() },
    });
    const response = {
      status: vi.fn().mockReturnThis(),
      send: vi.fn().mockReturnThis(),
      setHeader: vi.fn(),
      once: vi.fn(),
      off: vi.fn(),
    };
    const request = {
      method: 'GET',
      originalUrl: '/api/v1/libraries',
      headers: {},
      session: {
        tokens: { access_token: 'expired-token', refresh_token: 'expired-refresh-token' },
      },
      once: vi.fn(),
      off: vi.fn(),
    };

    await gateway(request, response);

    expect(expireSession).toHaveBeenCalledWith(request);
    expect(response.setHeader).toHaveBeenCalledWith('X-Velvet-Session-Expired', 'true');
    expect(response.status).toHaveBeenCalledWith(401);
  });
});
