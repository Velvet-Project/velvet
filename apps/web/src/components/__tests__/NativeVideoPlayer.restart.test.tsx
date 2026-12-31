import React from 'react';
import { act, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, expect, it, vi } from 'vitest';
import NativeVideoPlayer from '../NativeVideoPlayer';
import type { PlaybackPlan } from '../../platform/velvet/canonicalScenesSdk';

// hls.js as Quest Browser runs it: the player registers an ERROR handler, and a 409 on the
// playlist is a fatal network error that never reaches video.error.
interface HlsRecord {
  source: string;
  config?: { startPosition?: number };
  onError?: (event: string, data: unknown) => void;
}
const hls = vi.hoisted(() => ({
  instances: [] as HlsRecord[],
}));
vi.mock('hls.js', () => {
  class FakeHls {
    static Events = { ERROR: 'hlsError' };
    static ErrorTypes = { NETWORK_ERROR: 'networkError', MEDIA_ERROR: 'mediaError' };
    static isSupported = () => true;
    record: HlsRecord = { source: '' };
    constructor(config?: { startPosition?: number }) {
      this.record.config = config;
      hls.instances.push(this.record);
    }
    on(event: string, handler: (event: string, data: unknown) => void) {
      if (event === 'hlsError') this.record.onError = handler;
    }
    loadSource(source: string) {
      this.record.source = source;
    }
    attachMedia() {}
    destroy() {}
  }
  return { default: FakeHls };
});

const source = vi.hoisted(() => ({
  handleSourceFailure: vi.fn<() => Promise<boolean>>(),
  current: 'session-1',
  streamStart: 0,
  startPosition: undefined as number | undefined,
  presentation: undefined as
    Pick<PlaybackPlan['presentation'], 'projection' | 'stereoLayout' | 'viewMode'> | undefined,
}));
vi.mock('../../hooks/useCanonicalPlaybackSource', () => ({
  useCanonicalPlaybackSource: () => ({
    plan: {
      sessionId: source.current,
      masterManifestUrl: `/api/v1/playback-sessions/${source.current}/master.m3u8`,
      rendition: { durationMs: 600_000 },
      presentation: source.presentation,
    },
    source: `/api/v1/playback-sessions/${source.current}/master.m3u8`,
    failed: false,
    retry: vi.fn(),
    handleSourceFailure: source.handleSourceFailure,
    streamStart: source.streamStart,
    startPosition: source.startPosition,
  }),
}));

beforeEach(() => {
  hls.instances.length = 0;
  source.current = 'session-1';
  source.streamStart = 0;
  source.startPosition = undefined;
  source.presentation = undefined;
  source.handleSourceFailure.mockReset();
  vi.spyOn(HTMLMediaElement.prototype, 'canPlayType').mockReturnValue('');
  vi.spyOn(HTMLMediaElement.prototype, 'load').mockImplementation(() => undefined);
  vi.spyOn(HTMLMediaElement.prototype, 'play').mockResolvedValue(undefined);
});

afterEach(() => {
  vi.restoreAllMocks();
});

it('replaces the session when hls.js reports a fatal 409', async () => {
  source.handleSourceFailure.mockResolvedValue(true);
  render(<NativeVideoPlayer src="" sceneId="scene-vr" autoPlay />);
  await waitFor(() => expect(hls.instances[0]?.onError).toBeDefined());

  act(() =>
    hls.instances[0].onError?.('hlsError', {
      fatal: true,
      type: 'networkError',
      details: 'levelLoadError',
      response: { code: 409, text: 'Conflict' },
    })
  );

  await waitFor(() => expect(source.handleSourceFailure).toHaveBeenCalledTimes(1));
  // Nothing played yet: 0 is no place to go on from.
  expect(source.handleSourceFailure).toHaveBeenCalledWith(undefined);
  expect(screen.queryByText('Playback interrupted')).toBeNull();
});

it('opens full-frame VR HLS with a larger forward buffer', async () => {
  source.presentation = {
    projection: 'equirectangular_180',
    stereoLayout: 'side_by_side',
    viewMode: 'immersive',
  };
  render(<NativeVideoPlayer src="" sceneId="scene-vr" autoPlay />);
  await waitFor(() =>
    expect(hls.instances[0]?.config).toMatchObject({
      maxBufferLength: 45,
      maxBufferSize: 90_000_000,
    })
  );
});

it('ignores non-fatal hls.js errors and shows a fatal one that is not a restart', async () => {
  source.handleSourceFailure.mockResolvedValue(false);
  render(<NativeVideoPlayer src="" sceneId="scene-vr" autoPlay />);
  await waitFor(() => expect(hls.instances[0]?.onError).toBeDefined());

  act(() => hls.instances[0].onError?.('hlsError', { fatal: false, type: 'networkError' }));
  expect(source.handleSourceFailure).not.toHaveBeenCalled();

  act(() => hls.instances[0].onError?.('hlsError', { fatal: true, type: 'networkError' }));
  await waitFor(() => expect(source.handleSourceFailure).toHaveBeenCalledTimes(1));
  expect(await screen.findByText(/Playback interrupted/)).toBeTruthy();
});

it('starts hls.js at the stream start of an offset session, and at 0 otherwise', async () => {
  source.streamStart = 1800;
  source.startPosition = 1800;
  const { unmount } = render(<NativeVideoPlayer src="" sceneId="scene-vr" autoPlay />);
  await waitFor(() => expect(hls.instances[0]).toBeDefined());
  expect(hls.instances[0].config?.startPosition).toBe(1800);
  unmount();

  source.streamStart = 0;
  source.startPosition = undefined;
  render(<NativeVideoPlayer src="" sceneId="scene-vr" autoPlay />);
  await waitFor(() => expect(hls.instances[1]).toBeDefined());
  expect(hls.instances[1].config?.startPosition).toBe(0);
});

it('takes autoplay off the element when a resume target becomes pending', () => {
  const { container, rerender } = render(<NativeVideoPlayer src="" sceneId="scene-vr" autoPlay />);
  const video = container.querySelector('video') as HTMLVideoElement;
  expect(video.autoplay).toBe(true);

  source.startPosition = 600;
  rerender(<NativeVideoPlayer src="" sceneId="scene-vr" autoPlay />);
  expect(video.autoplay).toBe(false);
  expect(video.hasAttribute('autoplay')).toBe(false);
});
