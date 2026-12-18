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
  installReadyManifest,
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

function load(url: string, onSuccess = vi.fn()) {
  const config = { ...Hls.DefaultConfig };
  installReadyManifest(config);
  new config.pLoader!(config).load(
    { url, type: 'manifest' } as PlaylistLoaderContext,
    {} as LoaderConfiguration,
    { onSuccess } as unknown as LoaderCallbacks<PlaylistLoaderContext>
  );
  return onSuccess;
}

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
  expect(fetchMock.mock.calls[0][1]).toEqual({ mode: 'same-origin', signal: controller.signal });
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
