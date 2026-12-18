// Video player code (Vidstack, hls.js) is the largest part of the web bundle, so it is only
// fetched when playback UI is needed. Lazy components and pre-intent prefetch share these
// loaders so a warmed chunk is never requested twice.
import { isSafariUserAgent } from '../utils/safariUserAgent';

type VidstackModule = typeof import('./VidstackVideoPlayer');
type ConditionalModule = typeof import('./ConditionalVideoPlayer');
type NativeModule = typeof import('./NativeVideoPlayer');
type StreamPreviewModule = typeof import('./SceneStreamPreview');
type HlsModule = typeof import('hls.js');

let vidstackPlayer: Promise<VidstackModule> | undefined;
let loadedVidstackPlayer: VidstackModule | undefined;
let conditionalPlayer: Promise<ConditionalModule> | undefined;
let loadedConditionalPlayer: ConditionalModule | undefined;
let nativePlayer: Promise<NativeModule> | undefined;
let hlsLibrary: Promise<HlsModule> | undefined;

const retryable = <T>(load: () => Promise<T>, clear: () => void): Promise<T> =>
  load().catch((error: unknown) => {
    // A failed chunk fetch must not poison later attempts.
    clear();
    throw error;
  });

export const loadVidstackVideoPlayer = (): Promise<VidstackModule> => {
  vidstackPlayer ??= retryable(
    () =>
      import('./VidstackVideoPlayer').then((module) => {
        loadedVidstackPlayer = module;
        return module;
      }),
    () => {
      vidstackPlayer = undefined;
    }
  );
  return vidstackPlayer;
};

export const loadConditionalVideoPlayer = (): Promise<ConditionalModule> => {
  conditionalPlayer ??= retryable(
    () =>
      import('./ConditionalVideoPlayer').then((module) => {
        loadedConditionalPlayer = module;
        return module;
      }),
    () => {
      conditionalPlayer = undefined;
    }
  );
  return conditionalPlayer;
};

export const loadNativeVideoPlayer = (): Promise<NativeModule> => {
  nativePlayer ??= retryable(
    () => import('./NativeVideoPlayer'),
    () => {
      nativePlayer = undefined;
    }
  );
  return nativePlayer;
};

/**
 * The bundled hls.js (Vidstack would otherwise fetch it from a CDN the gateway CSP blocks).
 * Shared so a prefetched copy is the one the player uses.
 */
export const loadHlsLibrary = (): Promise<HlsModule> => {
  hlsLibrary ??= retryable(
    () => import('hls.js'),
    () => {
      hlsLibrary = undefined;
    }
  );
  return hlsLibrary;
};

/** The scrubbed-position stream preview, which cards load on hover. */
export const loadSceneStreamPreview = (): Promise<StreamPreviewModule> =>
  import('./SceneStreamPreview');

/** The Vidstack player module when it has already loaded, so callers can skip Suspense. */
export const peekVidstackVideoPlayer = (): VidstackModule | undefined => loadedVidstackPlayer;

/** The conditional player module when it has already loaded, so callers can skip Suspense. */
export const peekConditionalVideoPlayer = (): ConditionalModule | undefined =>
  loadedConditionalPlayer;

/**
 * Best-effort warm of the canonical scene player chunk and, where the browser plays HLS through
 * it, hls.js: on pre-intent (hover/focus dwell) and from the scene route's loader.
 */
export const prefetchPlaybackPlayer = (): void => {
  loadVidstackVideoPlayer().catch(() => undefined);
  if (typeof navigator !== 'undefined' && !isSafariUserAgent(navigator.userAgent)) {
    loadHlsLibrary().catch(() => undefined);
  }
};

export const resetPlayerChunksForTests = (): void => {
  vidstackPlayer = undefined;
  loadedVidstackPlayer = undefined;
  conditionalPlayer = undefined;
  loadedConditionalPlayer = undefined;
  nativePlayer = undefined;
  hlsLibrary = undefined;
};
