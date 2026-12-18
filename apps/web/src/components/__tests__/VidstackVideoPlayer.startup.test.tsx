import React from 'react';
import { act, cleanup, render } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

const fakeHlsState = vi.hoisted(() => {
  // Vidstack evaluates HLSProviderLoader.supported at module import time.
  if (typeof globalThis.MediaSource === 'undefined') {
    Object.defineProperty(globalThis, 'MediaSource', {
      configurable: true,
      value: { isTypeSupported: () => true },
    });
  }
  return {
    attachMedia: vi.fn(),
    loadSource: vi.fn(),
    destroy: vi.fn(),
  };
});

class FakeHls {
  static Events = {
    ERROR: 'hlsError',
    AUDIO_TRACK_SWITCHED: 'hlsAudioTrackSwitched',
    LEVEL_SWITCHED: 'hlsLevelSwitched',
    LEVEL_LOADED: 'hlsLevelLoaded',
    LEVEL_UPDATED: 'hlsLevelUpdated',
    NON_NATIVE_TEXT_TRACKS_FOUND: 'hlsNonNativeTextTracksFound',
    CUES_PARSED: 'hlsCuesParsed',
  };
  static isSupported() {
    return true;
  }
  config: Record<string, unknown>;
  constructor(config: Record<string, unknown> = {}) {
    this.config = config;
  }
  on() {}
  attachMedia(video: HTMLMediaElement) {
    fakeHlsState.attachMedia(video);
  }
  loadSource(url: string) {
    fakeHlsState.loadSource(url);
  }
  destroy() {
    fakeHlsState.destroy();
  }
}

class InertObserver {
  observe() {}
  unobserve() {}
  disconnect() {}
  takeRecords() {
    return [];
  }
}

import {
  MediaPlayer,
  MediaProvider,
  isHLSProvider,
  type MediaPlayerInstance,
  type MediaProviderAdapter,
} from '@vidstack/react';

const flushMicrotasks = async (turns = 12) => {
  for (let i = 0; i < turns; i += 1) {
    await Promise.resolve();
  }
};

describe('Vidstack HLS provider startup scheduling', () => {
  beforeEach(() => {
    vi.useFakeTimers();
    fakeHlsState.attachMedia.mockClear();
    fakeHlsState.loadSource.mockClear();
    fakeHlsState.destroy.mockClear();
    vi.stubGlobal('IntersectionObserver', InertObserver);
    vi.stubGlobal('ResizeObserver', InertObserver);
    vi.stubGlobal('matchMedia', (media: string) => ({
      matches: false,
      media,
      onchange: null,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
      dispatchEvent: () => false,
    }));
    // Never fire animation frames: provider connect and load must not wait on paint/rAF.
    vi.stubGlobal(
      'requestAnimationFrame',
      vi.fn(() => 1)
    );
    vi.stubGlobal('cancelAnimationFrame', vi.fn());
  });

  afterEach(() => {
    cleanup();
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it('connects and starts hls.js on microtasks without waiting for setTimeout or requestAnimationFrame', async () => {
    const masterUrl = '/api/v1/playback-sessions/session-fast/master.m3u8';
    const onProviderChange = (provider: MediaProviderAdapter | null) => {
      if (isHLSProvider(provider)) {
        provider.library = () => Promise.resolve({ default: FakeHls } as never);
      }
    };

    render(
      <MediaPlayer
        src={{ src: masterUrl, type: 'application/vnd.apple.mpegurl' }}
        load="eager"
        preferNativeHLS={false}
        onProviderChange={onProviderChange}
      >
        <MediaProvider />
      </MediaPlayer>
    );

    await act(async () => {
      await flushMicrotasks();
    });

    expect(fakeHlsState.attachMedia).toHaveBeenCalledTimes(1);
    expect(fakeHlsState.loadSource).toHaveBeenCalledWith(masterUrl);
  });

  it('cancels pending microtask connect cleanly when unmounted immediately', async () => {
    const masterUrl = '/api/v1/playback-sessions/session-cancel/master.m3u8';
    const onProviderChange = (provider: MediaProviderAdapter | null) => {
      if (isHLSProvider(provider)) {
        provider.library = () => Promise.resolve({ default: FakeHls } as never);
      }
    };

    const view = render(
      <MediaPlayer
        src={{ src: masterUrl, type: 'application/vnd.apple.mpegurl' }}
        load="eager"
        preferNativeHLS={false}
        onProviderChange={onProviderChange}
      >
        <MediaProvider />
      </MediaPlayer>
    );
    view.unmount();

    await act(async () => {
      await flushMicrotasks();
    });

    expect(fakeHlsState.attachMedia).not.toHaveBeenCalled();
    expect(fakeHlsState.loadSource).not.toHaveBeenCalled();
  });

  it('holds hls.js while load="custom" and starts on microtasks as soon as startLoading fires', async () => {
    const masterUrl = '/api/v1/playback-sessions/session-prepared/master.m3u8';
    const playerRef = React.createRef<MediaPlayerInstance>();
    const onProviderChange = (provider: MediaProviderAdapter | null) => {
      if (isHLSProvider(provider)) {
        provider.library = () => Promise.resolve({ default: FakeHls } as never);
      }
    };

    render(
      <MediaPlayer
        ref={playerRef}
        src={{ src: masterUrl, type: 'application/vnd.apple.mpegurl' }}
        load="custom"
        preferNativeHLS={false}
        onProviderChange={onProviderChange}
      >
        <MediaProvider />
      </MediaPlayer>
    );

    await act(async () => {
      await flushMicrotasks();
    });
    expect(fakeHlsState.attachMedia).not.toHaveBeenCalled();
    expect(fakeHlsState.loadSource).not.toHaveBeenCalled();

    await act(async () => {
      playerRef.current?.startLoading();
      await flushMicrotasks();
    });

    expect(fakeHlsState.attachMedia).toHaveBeenCalledTimes(1);
    expect(fakeHlsState.loadSource).toHaveBeenCalledWith(masterUrl);
  });
});
