import type {
  HlsConfig,
  LoaderCallbacks,
  LoaderConfiguration,
  PlaylistLoaderConstructor,
  PlaylistLoaderContext,
} from 'hls.js';

// Hand the held readiness response to the first matching player. A concurrent
// preparation can replace it safely, since the normal HLS loader is the fallback.
let prepared: { url: string; data: string; signal?: AbortSignal; expires: number } | undefined;

export function rememberManifest(url: string, data: string, signal?: AbortSignal) {
  if (signal?.aborted || !data.startsWith('#EXTM3U') || data.length > 65536) return;
  const entry = {
    url: new URL(url, document.baseURI).href,
    data,
    signal,
    expires: Date.now() + 5000,
  };
  prepared = entry;
  setTimeout(() => {
    if (prepared === entry) prepared = undefined;
  }, 5000);
}

export function installReadyManifest(config: HlsConfig) {
  if (!config?.loader || config.pLoader) return;
  const Base = config.loader as PlaylistLoaderConstructor;
  config.pLoader = class extends Base {
    override load(
      context: PlaylistLoaderContext,
      options: LoaderConfiguration,
      callbacks: LoaderCallbacks<PlaylistLoaderContext>
    ) {
      const entry = prepared;
      if (
        context.type !== 'manifest' ||
        !entry ||
        entry.url !== new URL(context.url, document.baseURI).href ||
        entry.signal?.aborted ||
        Date.now() >= entry.expires
      ) {
        return super.load(context, options, callbacks);
      }
      prepared = undefined;
      this.context = context;
      const now = performance.now();
      Object.assign(this.stats.loading, { start: now, first: now, end: now });
      this.stats.loaded = this.stats.total = entry.data.length;
      queueMicrotask(() => {
        if (this.context === context && !this.stats.aborted)
          callbacks.onSuccess(
            { url: entry.url, data: entry.data, code: 200 },
            this.stats,
            context,
            null
          );
      });
    }
  };
}
