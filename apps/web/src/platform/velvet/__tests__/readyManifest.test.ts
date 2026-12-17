import { expect, it, vi } from 'vitest';
import Hls, {
  type PlaylistLoaderContext,
  type LoaderConfiguration,
  type LoaderCallbacks,
} from 'hls.js';
import { installReadyManifest, rememberManifest } from '../readyManifest';

it('hands a ready master to the matching loader once and ignores aborted sessions', async () => {
  const config = { ...Hls.DefaultConfig };
  const fallback = vi.spyOn(config.loader.prototype, 'load').mockImplementation(() => {});
  try {
    installReadyManifest(config);
    const url = new URL('/master.m3u8', document.baseURI).href;
    const onSuccess = vi.fn();
    function load(source: string) {
      const loader = new config.pLoader!(config);
      loader.load(
        { url: source, type: 'manifest' } as PlaylistLoaderContext,
        {} as LoaderConfiguration,
        { onSuccess } as unknown as LoaderCallbacks<PlaylistLoaderContext>
      );
    }
    rememberManifest(url, '#EXTM3U');
    load(url + '?different');
    load('/master.m3u8');
    load('/master.m3u8');
    const controller = new AbortController();
    rememberManifest(url, '#EXTM3U', controller.signal);
    controller.abort();
    load('/master.m3u8');
    await Promise.resolve();
    expect(onSuccess).toHaveBeenCalledTimes(1);
    expect(onSuccess.mock.calls[0][0]).toEqual({ url, data: '#EXTM3U', code: 200 });
    expect(fallback).toHaveBeenCalledTimes(3);
  } finally {
    fallback.mockRestore();
  }
});
