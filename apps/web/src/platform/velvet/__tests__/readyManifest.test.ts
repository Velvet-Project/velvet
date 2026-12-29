import { installReadyManifest } from '../readyManifestLoader';
import { afterEach, expect, it, vi } from 'vitest';
import Hls, {
  type PlaylistLoaderContext,
  type LoaderConfiguration,
  type LoaderCallbacks,
} from 'hls.js';
import {
  activateReadyManifest,
  clearReadyManifests,
  hasReadyVodManifest,
  rememberManifest,
} from '../readyManifest';

afterEach(() => {
  clearReadyManifests();
  vi.useRealTimers();
  vi.unstubAllGlobals();
});

const hints = new Headers({
  'Velvet-Playback-Vod': '1',
  'Velvet-Playback-Init': 'a'.repeat(32),
  'Velvet-Playback-Segment': 'b'.repeat(32),
});

function load(url: string, onSuccess = vi.fn(), type: PlaylistLoaderContext['type'] = 'manifest') {
  const config = { ...Hls.DefaultConfig };
  installReadyManifest(config);
  const loader = new config.pLoader!(config);
  loader.load(
    { url, type } as PlaylistLoaderContext,
    {} as LoaderConfiguration,
    { onSuccess } as unknown as LoaderCallbacks<PlaylistLoaderContext>
  );
  return Object.assign(onSuccess, { loader });
}

it('starts the requested fragment on playlist handoff before MediaSource attaches', async () => {
  vi.useFakeTimers();
  const root = new URL('/api/v1/playback-sessions/preloaded/', document.baseURI).href;
  const master = root + 'master.m3u8';
  const playlist = root + 'resources/' + 'a'.repeat(32);
  const opening = root + 'resources/' + 'b'.repeat(32);
  const resumed = root + 'resources/' + 'c'.repeat(32);
  const fetchPlaylist = vi
    .fn()
    .mockResolvedValue(
      new Response(
        [
          '#EXTM3U',
          '#EXT-X-TARGETDURATION:4',
          '#EXTINF:4,',
          opening,
          '#EXTINF:4,',
          resumed,
          '#EXT-X-ENDLIST',
        ].join('\n')
      )
    );
  vi.stubGlobal('fetch', fetchPlaylist);
  const fragment = vi
    .spyOn(Hls.DefaultConfig.loader.prototype, 'load')
    .mockImplementation(() => {});
  const hls = new Hls({ startPosition: 4 });
  try {
    installReadyManifest(hls.config);
    rememberManifest(master, '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000000\n' + playlist + '\n');
    await vi.advanceTimersByTimeAsync(0);
    expect(fetchPlaylist).not.toHaveBeenCalled();
    expect(fragment).not.toHaveBeenCalled();

    hls.loadSource(master);
    await vi.advanceTimersByTimeAsync(0);
    expect(hls.media).toBeNull();
    expect(fetchPlaylist).toHaveBeenCalledTimes(1);
    expect(fragment).toHaveBeenCalledTimes(1);
    expect(fragment.mock.calls[0][0].url).toBe(resumed);

    hls.loadSource(root + 'uncached.m3u8');
    expect(hls.config.startFragPrefetch).toBe(false);
  } finally {
    hls.destroy();
    fragment.mockRestore();
  }
});

it('hands a ready master to the matching loader once and ignores aborted sessions', async () => {
  const fallback = vi
    .spyOn(Hls.DefaultConfig.loader.prototype, 'load')
    .mockImplementation(() => {});
  try {
    const url = new URL('/master.m3u8', document.baseURI).href;
    const onSuccess = vi.fn();
    rememberManifest(url, '#EXTM3U');
    load(url + '?different', onSuccess);
    load('/master.m3u8', onSuccess);
    load('/master.m3u8', onSuccess);
    const controller = new AbortController();
    rememberManifest(url, '#EXTM3U', controller.signal);
    controller.abort();
    load('/master.m3u8', onSuccess);
    await Promise.resolve();
    expect(onSuccess).toHaveBeenCalledTimes(1);
    expect(onSuccess.mock.calls[0][0]).toEqual({ url, data: '#EXTM3U', code: 200 });
    expect(fallback).toHaveBeenCalledTimes(3);
  } finally {
    fallback.mockRestore();
  }
});

it('warms only valid session resources when the player consumes the master', async () => {
  const fetchMock = vi.fn().mockRejectedValue(new Error('offline'));
  vi.stubGlobal('fetch', fetchMock);
  const url = '/api/v1/playback-sessions/session-1/master.m3u8';
  const headers = new Headers(hints);
  headers.set('Velvet-Playback-Segment', '../other');
  rememberManifest(url, '#EXTM3U', undefined, headers);
  expect(fetchMock).not.toHaveBeenCalled();
  const onSuccess = load(url);
  await Promise.resolve();
  expect(fetchMock.mock.calls.map(([u]) => u.pathname)).toEqual([
    '/api/v1/playback-sessions/session-1/resources/' + 'a'.repeat(32),
  ]);
  expect(onSuccess).toHaveBeenCalledTimes(1);
});

it('overlaps active downloads with player setup and keeps a later warm master separate', async () => {
  const fetchMock = vi.fn().mockImplementation(async () => new Response('media'));
  vi.stubGlobal('fetch', fetchMock);
  const active = '/active/master.m3u8';
  const warm = '/warm/master.m3u8';
  const controller = new AbortController();
  rememberManifest(active, '#EXTM3U', controller.signal, hints);
  rememberManifest(warm, '#EXTM3U', undefined, hints);
  expect(fetchMock).not.toHaveBeenCalled();
  activateReadyManifest(active);
  expect(fetchMock.mock.calls.map(([url]) => url.pathname)).toEqual([
    '/active/resources/' + 'a'.repeat(32),
    '/active/resources/' + 'b'.repeat(32),
  ]);
  expect(fetchMock.mock.calls[0][1]).toMatchObject({
    mode: 'same-origin',
    priority: 'high',
    redirect: 'error',
  });
  activateReadyManifest(active);
  const onSuccess = load(active);
  await Promise.resolve();
  expect(onSuccess).toHaveBeenCalledTimes(1);
  expect(fetchMock).toHaveBeenCalledTimes(2);
  expect(hasReadyVodManifest(active)).toBe(false);
  expect(hasReadyVodManifest(warm)).toBe(true);
  clearReadyManifests();
  activateReadyManifest(warm);
  expect(fetchMock).toHaveBeenCalledTimes(2);
  expect(hasReadyVodManifest(warm)).toBe(false);
});

it('consumes a stale opening segment hint without fetching it on a seek', async () => {
  const fetchMock = vi.fn().mockRejectedValue(new Error('offline'));
  vi.stubGlobal('fetch', fetchMock);
  const url = '/seek/master.m3u8';
  rememberManifest(url, '#EXTM3U', undefined, hints);
  activateReadyManifest(url, true);
  const onSuccess = load(url);
  await Promise.resolve();
  expect(onSuccess).toHaveBeenCalledTimes(1);
  expect(fetchMock.mock.calls.map(([url]) => url.pathname)).toEqual([
    '/seek/resources/' + 'a'.repeat(32),
  ]);
});

it('bounds handoffs, expires them independently and ignores aborted or non-VOD entries', () => {
  vi.useFakeTimers();
  const fetchMock = vi.fn();
  vi.stubGlobal('fetch', fetchMock);
  for (let i = 0; i < 5; i++) rememberManifest('/' + i, '#EXTM3U', undefined, hints);
  expect(hasReadyVodManifest('/0')).toBe(false);
  expect(hasReadyVodManifest('/1')).toBe(true);
  vi.advanceTimersByTime(4000);
  rememberManifest('/1', '#EXTM3U', undefined, hints);
  vi.advanceTimersByTime(1000);
  expect(hasReadyVodManifest('/1')).toBe(true);
  expect(hasReadyVodManifest('/2')).toBe(false);
  const controller = new AbortController();
  rememberManifest('/aborted', '#EXTM3U', controller.signal, hints);
  controller.abort();
  activateReadyManifest('/aborted');
  expect(hasReadyVodManifest('/aborted')).toBe(false);
  expect(fetchMock).not.toHaveBeenCalled();
  rememberManifest('/event', '#EXTM3U', undefined, new Headers({ 'Velvet-Playback-Vod': 'true' }));
  expect(hasReadyVodManifest('/event')).toBe(false);
});

it('overlaps the single-variant media playlist with active setup and hands it off once', async () => {
  const mediaId = 'c'.repeat(32);
  const masterUrl = '/api/v1/playback-sessions/session-1/master.m3u8';
  const mediaUrl = `/api/v1/playback-sessions/session-1/resources/${mediaId}`;
  const masterBody = [
    '#EXTM3U',
    '#EXT-X-VERSION:7',
    '#EXT-X-STREAM-INF:BANDWIDTH=4000000,CODECS="avc1.640028,mp4a.40.2"',
    mediaUrl,
  ].join('\n');
  const mediaBody = '#EXTM3U\n#EXT-X-TARGETDURATION:2\n#EXTINF:2.0,\nresources/seg.m4s\n';
  const fetchMock = vi.fn().mockImplementation(async (input: string | URL) => {
    const pathname = new URL(String(input), document.baseURI).pathname;
    return new Response(pathname === mediaUrl ? mediaBody : 'media', { status: 200 });
  });
  vi.stubGlobal('fetch', fetchMock);
  const fallback = vi
    .spyOn(Hls.DefaultConfig.loader.prototype, 'load')
    .mockImplementation(() => {});
  try {
    const controller = new AbortController();
    rememberManifest(masterUrl, masterBody, controller.signal, hints);
    // Speculative remember never fetches the media playlist or fragments.
    expect(fetchMock).not.toHaveBeenCalled();

    // Resumed VOD skips the opening segment hint but still overlaps media playlist + init.
    activateReadyManifest(masterUrl, true);
    expect(
      fetchMock.mock.calls.map(([u]) => new URL(String(u), document.baseURI).pathname)
    ).toEqual([mediaUrl, `/api/v1/playback-sessions/session-1/resources/${'a'.repeat(32)}`]);
    expect(fetchMock.mock.calls[0][1]).toEqual({
      mode: 'same-origin',
      credentials: 'same-origin',
      redirect: 'error',
      signal: expect.any(AbortSignal),
    });

    const onLevel = load(mediaUrl, vi.fn(), 'level');
    await vi.waitFor(() => expect(onLevel).toHaveBeenCalledTimes(1));
    expect(onLevel.mock.calls[0][0]).toEqual({
      url: new URL(mediaUrl, document.baseURI).href,
      data: mediaBody,
      code: 200,
    });
    expect(fallback).not.toHaveBeenCalled();

    controller.abort();
    expect(fetchMock.mock.calls[0][1].signal.aborted).toBe(true);

    // Subsequent EVENT refreshes fall through to the normal loader.
    load(mediaUrl, vi.fn(), 'level');
    expect(fallback).toHaveBeenCalledTimes(1);
  } finally {
    fallback.mockRestore();
  }
});

it('falls back to the normal loader on media playlist failure, abort, or unsafe URIs', async () => {
  const mediaId = 'd'.repeat(32);
  const masterUrl = '/api/v1/playback-sessions/session-2/master.m3u8';
  const mediaUrl = `/api/v1/playback-sessions/session-2/resources/${mediaId}`;
  const masterBody = `#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n${mediaUrl}\n`;
  const fetchMock = vi.fn().mockResolvedValue(new Response('gone', { status: 409 }));
  vi.stubGlobal('fetch', fetchMock);
  const fallback = vi
    .spyOn(Hls.DefaultConfig.loader.prototype, 'load')
    .mockImplementation(() => {});
  try {
    rememberManifest(masterUrl, masterBody);
    activateReadyManifest(masterUrl);
    const onLevel = load(mediaUrl, vi.fn(), 'level');
    await vi.waitFor(() => expect(fallback).toHaveBeenCalledTimes(1));
    expect(onLevel).not.toHaveBeenCalled();

    // Aborting while an overlapped playlist is in flight suppresses both success and fallback.
    let resolvePending!: (response: Response) => void;
    fetchMock.mockReturnValueOnce(
      new Promise<Response>((resolve) => {
        resolvePending = resolve;
      })
    );
    rememberManifest(masterUrl, masterBody);
    activateReadyManifest(masterUrl);
    const aborted = load(mediaUrl, vi.fn(), 'level');
    aborted.loader.abort();
    resolvePending(new Response('#EXTM3U\n', { status: 200 }));
    await Promise.resolve();
    await Promise.resolve();
    expect(aborted).not.toHaveBeenCalled();
    expect(fallback).toHaveBeenCalledTimes(1);

    // Cross-session, cross-origin, and multi-variant manifests are never prefetched.
    fetchMock.mockClear();
    rememberManifest(
      masterUrl,
      `#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n/api/v1/playback-sessions/other/resources/${mediaId}\n`
    );
    activateReadyManifest(masterUrl);
    rememberManifest(
      masterUrl,
      `#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nhttps://evil.example/resources/${mediaId}\n`
    );
    activateReadyManifest(masterUrl);
    rememberManifest(
      masterUrl,
      `#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n${mediaUrl}\n#EXT-X-STREAM-INF:BANDWIDTH=2000\n/api/v1/playback-sessions/session-2/resources/${'e'.repeat(32)}\n`
    );
    activateReadyManifest(masterUrl);
    expect(fetchMock).not.toHaveBeenCalled();
  } finally {
    fallback.mockRestore();
  }
});

it('leaves media playlist requests to native Safari playback', () => {
  vi.stubGlobal('navigator', { userAgent: 'Version/18.0 Safari/605.1.15' });
  const fetchMock = vi.fn();
  vi.stubGlobal('fetch', fetchMock);
  const master = '/session/master.m3u8';
  rememberManifest(
    master,
    `#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nresources/${'a'.repeat(32)}`
  );
  activateReadyManifest(master);
  expect(fetchMock).not.toHaveBeenCalled();
});

it('returns a stalled playlist to the normal loader when its deadline expires', async () => {
  const deadline = new AbortController();
  const timeout = vi.spyOn(AbortSignal, 'timeout').mockReturnValue(deadline.signal);
  const fallback = vi
    .spyOn(Hls.DefaultConfig.loader.prototype, 'load')
    .mockImplementation(() => {});
  vi.stubGlobal(
    'fetch',
    (_url: string, { signal }: RequestInit) =>
      new Promise((_resolve, reject) =>
        signal?.addEventListener('abort', () => reject(signal.reason))
      )
  );
  try {
    const master = '/session/master.m3u8';
    const media = '/session/resources/' + 'a'.repeat(32);
    rememberManifest(
      master,
      `#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\n${media}`,
      new AbortController().signal
    );
    activateReadyManifest(master);
    const success = load(media, vi.fn(), 'level');
    deadline.abort();
    await vi.waitFor(() => expect(fallback).toHaveBeenCalledTimes(1));
    expect(success).not.toHaveBeenCalled();
  } finally {
    timeout.mockRestore();
    fallback.mockRestore();
  }
});

it('times only completed active hints without resource names or session IDs', async () => {
  const measure = vi.fn();
  vi.stubGlobal('performance', { now: () => 12, measure, clearMeasures: vi.fn() });
  vi.stubGlobal(
    'fetch',
    vi.fn(async () => new Response('fragment'))
  );
  const url = '/private-session/master.m3u8';
  rememberManifest(url, '#EXTM3U', undefined, hints);
  expect(measure).not.toHaveBeenCalled();
  activateReadyManifest(url, true);
  await vi.waitFor(() => expect(measure).toHaveBeenCalledOnce());
  expect(measure).toHaveBeenCalledWith('velvet:playback:init', { start: 12 });
});

it.each(['Safari', 'Chrome'])(
  'warms and cancels on %s without AbortSignal.any',
  async (browser) => {
    const controller = new AbortController();
    const call = vi.fn<(url: unknown, init: RequestInit) => Promise<Response>>(
      () => new Promise<Response>(() => {})
    );
    vi.stubGlobal('fetch', call);
    vi.stubGlobal('AbortSignal', class extends AbortSignal {});
    Object.defineProperty(AbortSignal, 'any', { value: undefined });
    const ua = vi
      .spyOn(navigator, 'userAgent', 'get')
      .mockReturnValue(
        browser === 'Safari' ? 'Version/16.6 Safari/605.1.15' : 'Chrome/115 Safari/537.36'
      );
    try {
      const url = '/session/master.m3u8';
      rememberManifest(
        url,
        '#EXTM3U\n#EXT-X-STREAM-INF:BANDWIDTH=1000\nresources/' + 'd'.repeat(32),
        controller.signal,
        hints
      );
      activateReadyManifest(url);
      expect(call).toHaveBeenCalledTimes(browser === 'Safari' ? 2 : 3);
      controller.abort();
      for (const [, init] of call.mock.calls) expect(init.signal?.aborted).toBe(true);
    } finally {
      ua.mockRestore();
    }
  }
);
