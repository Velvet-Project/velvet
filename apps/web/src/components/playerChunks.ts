// Video player code (Vidstack, hls.js) is the largest part of the web bundle, so it is only
// fetched when playback UI is needed. Lazy components and pre-intent prefetch share these
// loaders so a warmed chunk is never requested twice.
type VidstackModule = typeof import('./VidstackVideoPlayer');
type ConditionalModule = typeof import('./ConditionalVideoPlayer');
type NativeModule = typeof import('./NativeVideoPlayer');
type StreamPreviewModule = typeof import('./SceneStreamPreview');

let vidstackPlayer: Promise<VidstackModule> | undefined;
let conditionalPlayer: Promise<ConditionalModule> | undefined;
let loadedConditionalPlayer: ConditionalModule | undefined;
let nativePlayer: Promise<NativeModule> | undefined;

const retryable = <T>(load: () => Promise<T>, clear: () => void): Promise<T> =>
  load().catch((error: unknown) => {
    // A failed chunk fetch must not poison later attempts.
    clear();
    throw error;
  });

export const loadVidstackVideoPlayer = (): Promise<VidstackModule> => {
  vidstackPlayer ??= retryable(
    () => import('./VidstackVideoPlayer'),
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

/** The scrubbed-position stream preview, which cards load on hover. */
export const loadSceneStreamPreview = (): Promise<StreamPreviewModule> =>
  import('./SceneStreamPreview');

/** The conditional player module when it has already loaded, so callers can skip Suspense. */
export const peekConditionalVideoPlayer = (): ConditionalModule | undefined =>
  loadedConditionalPlayer;

/** Best-effort warm of the canonical scene player chunk on pre-intent (hover/focus dwell). */
export const prefetchPlaybackPlayer = (): void => {
  loadVidstackVideoPlayer().catch(() => undefined);
};

export const resetPlayerChunksForTests = (): void => {
  vidstackPlayer = undefined;
  conditionalPlayer = undefined;
  loadedConditionalPlayer = undefined;
  nativePlayer = undefined;
};
