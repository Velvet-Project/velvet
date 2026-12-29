import type {
  FragmentLoaderConstructor,
  FragmentLoaderContext,
  HlsConfig,
  LoaderCallbacks,
  LoaderConfiguration,
  PlaylistLoaderConstructor,
  PlaylistLoaderContext,
} from 'hls.js';
import { claimOpening } from './openingFragments';
import { lookup, forget, claimPlaylist, activateReadyManifest } from './readyManifest';

export function installReadyManifest(config: HlsConfig) {
  if (!config?.loader || config.pLoader) return;
  installOpeningFragments(config);
  const defaultPrefetch = config.startFragPrefetch;
  const Base = config.loader as PlaylistLoaderConstructor;
  config.pLoader = class extends Base {
    #handoffAborted = false;

    override abort() {
      this.#handoffAborted = true;
      super.abort();
    }

    override destroy() {
      this.#handoffAborted = true;
      super.destroy();
    }

    override load(
      context: PlaylistLoaderContext,
      options: LoaderConfiguration,
      callbacks: LoaderCallbacks<PlaylistLoaderContext>
    ) {
      this.#handoffAborted = false;
      if (context.type === 'manifest') {
        const entry = lookup(context.url);
        // A prepared playlist can beat MediaSource attachment. Let hls.js request
        // the fragment at its selected start position without waiting for its
        // 100 ms tick. A reused player must revert to its default on a cache miss.
        config.startFragPrefetch = defaultPrefetch || !!entry;
        if (!entry) return super.load(context, options, callbacks);
        activateReadyManifest(entry.url);
        forget(entry.url);
        this.context = context;
        const now = performance.now();
        Object.assign(this.stats.loading, { start: now, first: now, end: now });
        this.stats.loaded = this.stats.total = entry.data.length;
        queueMicrotask(() => {
          if (
            !this.#handoffAborted &&
            this.context === context &&
            this.stats &&
            !this.stats.aborted &&
            !entry.signal?.aborted
          )
            callbacks.onSuccess(
              { url: entry.url, data: entry.data, code: 200 },
              this.stats,
              context,
              null
            );
        });
        return;
      }
      if (context.type === 'level') {
        const playlist = claimPlaylist(context.url);
        if (!playlist) return super.load(context, options, callbacks);
        this.context = context;
        void playlist.promise.then((result) => {
          if (
            this.#handoffAborted ||
            this.context !== context ||
            !this.stats ||
            this.stats.aborted ||
            playlist.signal?.aborted
          )
            return;
          if (!result) {
            super.load(context, options, callbacks);
            return;
          }
          Object.assign(this.stats.loading, {
            start: playlist.start,
            first: result.first,
            end: result.end,
          });
          this.stats.loaded = this.stats.total = result.data.length;
          callbacks.onSuccess(
            { url: result.url, data: result.data, code: 200 },
            this.stats,
            context,
            null
          );
        });
        return;
      }
      return super.load(context, options, callbacks);
    }
  };
}

function installOpeningFragments(config: HlsConfig) {
  if (config.fLoader) return;
  const Base = config.loader as FragmentLoaderConstructor;
  config.fLoader = class extends Base {
    #cancel?: () => void;
    override abort() {
      if (this.#cancel) this.#cancel();
      else super.abort();
    }
    override destroy() {
      this.#cancel = undefined;
      super.destroy();
    }
    override load(
      context: FragmentLoaderContext,
      options: LoaderConfiguration,
      callbacks: LoaderCallbacks<FragmentLoaderContext>
    ) {
      if (
        context.responseType !== 'arraybuffer' ||
        context.rangeStart ||
        context.rangeEnd ||
        context.part ||
        context.resetIV ||
        Object.keys(context.headers ?? {}).length
      )
        return super.load(context, options, callbacks);
      const entry = claimOpening(context.url);
      if (!entry) return super.load(context, options, callbacks);
      this.context = context;
      this.#cancel = () => {
        this.#cancel = undefined;
        this.stats.aborted = true;
        callbacks.onAbort?.(this.stats, context, null);
      };
      void entry.promise.then((result) => {
        if (!this.#cancel) return;
        if (entry.cancelled()) return this.abort();
        if (!result) {
          this.#cancel = undefined;
          return super.load(context, options, callbacks);
        }
        const { data, first, end } = result;
        Object.assign(this.stats.loading, { start: entry.start, first, end });
        this.stats.loaded = this.stats.total = data.byteLength;
        this.stats.bwEstimate = (data.byteLength * 8000) / Math.max(1, end - first);
        callbacks.onProgress?.(this.stats, context, data, null);
        if (!this.#cancel) return;
        this.#cancel = undefined;
        callbacks.onSuccess({ url: context.url, data, code: 200 }, this.stats, context, null);
      });
    }
  };
}
