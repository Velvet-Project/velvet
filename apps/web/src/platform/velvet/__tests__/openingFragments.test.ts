import { installReadyManifest } from '../readyManifestLoader';
import Hls, { type FragmentLoaderContext, type LoaderConfiguration } from 'hls.js';
import { afterEach, expect, it, vi } from 'vitest';
import { activateReadyManifest, clearReadyManifests, rememberManifest } from '../readyManifest';

const master = new URL('/active/master.m3u8', document.baseURI);
const segment = 'b'.repeat(32);
const url = new URL('resources/' + segment, master).href;

function warm(response: Response | Promise<Response>, signal?: AbortSignal) {
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => response)
  );
  rememberManifest(
    master.href,
    '#EXTM3U',
    signal,
    new Headers({ 'Velvet-Playback-Segment': segment })
  );
  activateReadyManifest(master.href);
}

function request(overrides: Partial<FragmentLoaderContext> = {}) {
  const config = { ...Hls.DefaultConfig };
  installReadyManifest(config);
  const loader = new config.fLoader!(config);
  const callbacks = {
    onProgress: vi.fn(),
    onSuccess: vi.fn(),
    onError: vi.fn(),
    onTimeout: vi.fn(),
    onAbort: vi.fn(),
  };
  loader.load(
    {
      url,
      responseType: 'arraybuffer',
      rangeStart: 0,
      rangeEnd: 0,
      part: null,
      headers: {},
      ...overrides,
    } as FragmentLoaderContext,
    {} as LoaderConfiguration,
    callbacks
  );
  return { loader, ...callbacks };
}

const media = (size = 4) =>
  new Response('data', {
    headers: { 'Content-Type': 'video/iso.segment', 'Content-Length': String(size) },
  });
function fallback() {
  return vi.spyOn(Hls.DefaultConfig.loader.prototype, 'load').mockImplementation(() => {});
}

afterEach(() => {
  clearReadyManifests();
  vi.restoreAllMocks();
  vi.unstubAllGlobals();
});

it('hands a complete matching segment to hls.js exactly once, including progress and timing', async () => {
  const normal = fallback();
  warm(media());
  request({ rangeEnd: 1 });
  request({ url: url + '?other' });
  request({ url: url.replace('/active/', '/other/') });
  request({ headers: { Range: 'bytes=2-3' } });
  expect(normal).toHaveBeenCalledTimes(4);
  const req = request();
  await vi.waitFor(() => expect(req.onSuccess).toHaveBeenCalledOnce());
  expect(req.onProgress).toHaveBeenCalledOnce();
  expect(req.loader.stats.loaded).toBe(4);
  expect(new TextDecoder().decode(req.onSuccess.mock.calls[0][0].data)).toBe('data');
  expect(req.loader.stats.loading.end).toBeGreaterThanOrEqual(req.loader.stats.loading.start);
  request();
  expect(normal).toHaveBeenCalledTimes(5);
  expect(fetch).toHaveBeenCalledOnce();
});

it.each(['partial', 'oversize', 'truncated', 'wrong type'])(
  'uses the normal loader for %s responses',
  async (reason) => {
    const normal = fallback();
    warm(
      reason === 'partial'
        ? new Response('', { status: 206 })
        : reason === 'wrong type'
          ? new Response('html')
          : media(reason === 'oversize' ? 15 << 20 : 10)
    );
    const req = request();
    await vi.waitFor(() => expect(normal).toHaveBeenCalledOnce());
    expect(req.loader.stats.loading.start).toBe(0);
    expect(req.onSuccess).not.toHaveBeenCalled();
  }
);

it.each(['abort', 'destroy', 'clear', 'logout'])('prevents stale delivery on %s', async (mode) => {
  const normal = fallback();
  const controller = new AbortController();
  let finish!: (value: Response) => void;
  warm(
    new Promise<Response>((resolve) => {
      finish = resolve;
    }),
    controller.signal
  );
  const req = request();
  if (mode === 'clear') clearReadyManifests();
  else if (mode === 'logout') controller.abort();
  else if (mode === 'abort') req.loader.abort();
  else req.loader.destroy();
  finish(media());
  await new Promise((resolve) => setTimeout(resolve, 10));
  expect(req.onAbort).toHaveBeenCalledTimes(mode === 'destroy' ? 0 : 1);
  expect(req.onSuccess).not.toHaveBeenCalled();
  expect(req.onProgress).not.toHaveBeenCalled();
  expect(normal).not.toHaveBeenCalled();
});

it('leaves custom fragment loaders in place', () => {
  const config = { ...Hls.DefaultConfig, fLoader: Hls.DefaultConfig.loader };
  installReadyManifest(config);
  expect(config.fLoader).toBe(Hls.DefaultConfig.loader);
});
