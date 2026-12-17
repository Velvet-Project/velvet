import { afterEach, describe, expect, it, vi } from 'vitest';

import { getCatalogVisibility } from '../canonicalScenesSdk';
import { getGeneratedAssetContent } from '../generated';
import { callVelvetSdk, gatedFetchOptions, VelvetSdkError } from '../sdkTransport';
import {
  setDiagnosticsSink,
  type DiagnosticsSink,
} from '../../../modules/diagnostics/diagnosticsSink';

const captureDiagnostics = () => {
  const sink = {
    recordDiagnosticError: vi.fn(),
    notePlaybackSession: vi.fn(),
    notePlaybackState: vi.fn(),
    logDiagnosticEvent: vi.fn(),
  };
  setDiagnosticsSink(sink as unknown as DiagnosticsSink);
  return sink;
};

const fetchAsset = () =>
  callVelvetSdk(() =>
    getGeneratedAssetContent({
      path: { libraryId: 'library-1', assetId: 'asset-1' },
      throwOnError: true,
    })
  ).catch(() => undefined);

describe('Velvet SDK transport', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    setDiagnosticsSink(null);
  });

  it('checks both destinations through one library request without reading cards', async () => {
    const result = { scenes: false, films: true };
    const send = vi
      .fn<(request: Request) => Promise<Response>>()
      .mockResolvedValue(Response.json(result));
    vi.stubGlobal('fetch', send);
    expect(await getCatalogVisibility('library-1')).toEqual(result);
    expect(send).toHaveBeenCalledOnce();
    expect(new URL(send.mock.calls[0][0].url).pathname).toBe(
      '/api/v1/libraries/library-1/catalog-visibility'
    );
  });

  it('sends the scoped request once and preserves the body, headers and cancellation', async () => {
    const send = vi
      .fn<(request: Request) => Promise<Response>>()
      .mockResolvedValue(new Response(null, { status: 204 }));
    vi.stubGlobal('fetch', send);
    const controller = new AbortController();
    const request = new Request('http://localhost/api/v1/test', {
      method: 'POST',
      headers: { 'Velvet-API-Version': 'v1' },
      body: 'payload',
      signal: controller.signal,
    });
    await gatedFetchOptions(
      () => true,
      () => new Error('refused')
    ).fetch(request);
    expect(send).toHaveBeenCalledOnce();
    const sent = send.mock.calls[0][0];
    expect(sent.headers.get('Velvet-API-Version')).toBe('v1');
    expect(sent.headers.get('Velvet-Device-Class')).toBeTruthy();
    expect(request.headers.has('Velvet-Device-Class')).toBe(false);
    expect(await sent.text()).toBe('payload');
    controller.abort();
    expect(sent.signal.aborted).toBe(true);
  });

  // A report names Core's own diagnostic id, never an id a client chose, and the
  // route as the operation's pattern, never the concrete path.
  it("reports an API error with Core's diagnostic id and the route pattern", async () => {
    const sink = captureDiagnostics();
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        Response.json(
          { error: { message: 'No such asset in alice-library', code: 'not_found' } },
          {
            status: 404,
            headers: {
              'X-Request-ID': 'alice-private-token',
              'Velvet-Diagnostic-ID': 'd1a2b3c4d5e6f708a1b2c3d4e5f60718',
            },
          }
        )
      )
    );
    await fetchAsset();
    expect(sink.recordDiagnosticError).toHaveBeenCalledTimes(1);
    const [reported] = sink.recordDiagnosticError.mock.calls[0];
    expect(reported).toMatchObject({
      source: 'server',
      code: 'not_found',
      status: 404,
      requestId: 'd1a2b3c4d5e6f708a1b2c3d4e5f60718',
    });
    expect(reported.route).toMatch(/^GET \/api\/v1\/[^?]*\{assetId\}/);
    expect(JSON.stringify(reported)).not.toMatch(/alice|asset-1|library-1/);
  });

  it('reports a fetch that never got an answer, with a closed reason', async () => {
    const sink = captureDiagnostics();
    vi.stubGlobal(
      'fetch',
      vi.fn().mockRejectedValue(new TypeError('Failed to fetch nas.alice.example'))
    );
    await fetchAsset();
    vi.stubGlobal('navigator', { ...navigator, onLine: false });
    await fetchAsset();
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(new DOMException('slow', 'TimeoutError')));
    await fetchAsset();
    const events = sink.logDiagnosticEvent.mock.calls.map(([event, fields]) => [
      event,
      fields.reason,
    ]);
    expect(events).toEqual([
      ['api.network_failed', 'other'],
      ['api.network_failed', 'offline'],
      ['api.network_failed', 'timeout'],
    ]);
    expect(sink.logDiagnosticEvent.mock.calls[0][1].route).toMatch(/^GET \/api\/v1\//);
    expect(JSON.stringify(sink.logDiagnosticEvent.mock.calls)).not.toContain('alice');
    expect(sink.recordDiagnosticError).not.toHaveBeenCalled();
  });

  it('shows the time to retry a rate-limited request without exposing protocol wording', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn(async () =>
        Response.json(
          { error: { message: 'Retry-After delay', code: 'rate_limited' } },
          { status: 429, headers: { 'Retry-After': '3' } }
        )
      )
    );
    await expect(
      callVelvetSdk(() =>
        getGeneratedAssetContent({
          path: { libraryId: 'library-1', assetId: 'asset-1' },
          throwOnError: true,
        })
      )
    ).rejects.toMatchObject({
      message: 'Too many requests. Try again in 3 seconds.',
      status: 429,
      retryAfterMs: 3000,
    });
  });

  it('retains status, method, and retry timing on typed HTTP errors', async () => {
    vi.stubGlobal(
      'fetch',
      vi
        .fn()
        .mockResolvedValue(
          Response.json(
            { error: { message: 'Server busy', code: 'overloaded' } },
            { status: 503, headers: { 'Retry-After': '2' } }
          )
        )
    );
    const result = callVelvetSdk(() =>
      getGeneratedAssetContent({
        path: { libraryId: 'library-1', assetId: 'asset-1' },
        throwOnError: true,
      })
    );
    await expect(result).rejects.toBeInstanceOf(VelvetSdkError);
    await expect(result).rejects.toMatchObject({
      message: 'Server busy',
      code: 'overloaded',
      status: 503,
      method: 'GET',
      retryAfterMs: 2000,
    });
  });

  it('retains overload metadata without exposing a non-JSON upstream error body', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response('private upstream stack', {
          status: 502,
          headers: { 'Retry-After': 'malformed' },
        })
      )
    );
    await expect(
      callVelvetSdk(() =>
        getGeneratedAssetContent({
          path: { libraryId: 'library-1', assetId: 'asset-1' },
          throwOnError: true,
        })
      )
    ).rejects.toMatchObject({
      message: 'Velvet Server could not complete the request.',
      status: 502,
      retryAfterMs: undefined,
      method: 'GET',
    });
  });

  it('preserves cancellation as AbortError', async () => {
    const cancellation = new DOMException('Canceled', 'AbortError');
    vi.stubGlobal('fetch', vi.fn().mockRejectedValue(cancellation));
    await expect(
      callVelvetSdk(() =>
        getGeneratedAssetContent({
          path: { libraryId: 'library-1', assetId: 'asset-1' },
          throwOnError: true,
        })
      )
    ).rejects.toBe(cancellation);
  });

  it('preserves binary generated-asset responses as blobs', async () => {
    vi.stubGlobal(
      'fetch',
      vi.fn().mockResolvedValue(
        new Response(new Uint8Array([0xff, 0xd8, 0xff]), {
          headers: { 'Content-Type': 'image/jpeg' },
        })
      )
    );
    const response = await getGeneratedAssetContent({
      path: { libraryId: 'library-1', assetId: 'asset-1' },
      throwOnError: true,
    });
    expect(response.data).toBeInstanceOf(Blob);
    expect(response.data).toMatchObject({ size: 3, type: 'image/jpeg' });
  });
});
