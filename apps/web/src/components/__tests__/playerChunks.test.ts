// @vitest-environment node
import { beforeEach, describe, expect, it, vi } from 'vitest';

const vidstackModule = vi.hoisted(() => ({ loads: 0 }));

vi.mock('../VidstackVideoPlayer', () => {
  vidstackModule.loads += 1;
  return { default: () => null };
});

const hlsModule = vi.hoisted(() => ({ loads: 0 }));
vi.mock('hls.js', () => {
  hlsModule.loads += 1;
  return { default: class {} };
});

vi.mock('../ConditionalVideoPlayer', () => ({ default: () => null }));
vi.mock('../NativeVideoPlayer', () => ({ default: () => null }));

import {
  loadConditionalVideoPlayer,
  loadHlsLibrary,
  loadNativeVideoPlayer,
  loadVidstackVideoPlayer,
  peekVidstackVideoPlayer,
  prefetchPlaybackPlayer,
  resetPlayerChunksForTests,
} from '../playerChunks';

describe('player chunk loading', () => {
  beforeEach(() => {
    resetPlayerChunksForTests();
    vi.unstubAllGlobals();
  });

  it('leaves hls.js alone where the browser plays HLS natively', async () => {
    vi.stubGlobal('navigator', {
      userAgent: 'Mozilla/5.0 (Macintosh; Intel Mac OS X 15_0) Version/18.0 Safari/605.1.15',
    });
    prefetchPlaybackPlayer();
    await loadVidstackVideoPlayer();
    // Runs before any test imports hls.js, so a prefetch would have counted.
    expect(hlsModule.loads).toBe(0);
  });

  it('warms hls.js with the player where it plays HLS, and hands the player the same import', async () => {
    vi.stubGlobal('navigator', { userAgent: 'Mozilla/5.0 (X11; Linux x86_64) Chrome/140.0' });
    prefetchPlaybackPlayer();
    const library = loadHlsLibrary();
    expect(loadHlsLibrary()).toBe(library);
    await expect(library).resolves.toHaveProperty('default');
    expect(hlsModule.loads).toBe(1);
  });

  it('shares one in-flight import between prefetch and the lazy player', async () => {
    expect(peekVidstackVideoPlayer()).toBeUndefined();
    prefetchPlaybackPlayer();
    const first = loadVidstackVideoPlayer();
    const second = loadVidstackVideoPlayer();

    expect(first).toBe(second);
    const loaded = await first;
    expect(loaded).toHaveProperty('default');
    expect(peekVidstackVideoPlayer()).toBe(loaded);
    expect(vidstackModule.loads).toBe(1);
    resetPlayerChunksForTests();
    expect(peekVidstackVideoPlayer()).toBeUndefined();
  });

  it('loads the conditional player for the mini player on demand', async () => {
    await expect(loadConditionalVideoPlayer()).resolves.toHaveProperty('default');
  });

  it('shares one native player import between a prefetch and the lazy player', async () => {
    const first = loadNativeVideoPlayer();
    expect(loadNativeVideoPlayer()).toBe(first);
    await expect(first).resolves.toHaveProperty('default');
  });

  it('never throws from a prefetch', () => {
    expect(() => prefetchPlaybackPlayer()).not.toThrow();
  });
});
