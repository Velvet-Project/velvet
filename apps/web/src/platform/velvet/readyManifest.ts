import type {
  HlsConfig,
  LoaderCallbacks,
  LoaderConfiguration,
  PlaylistLoaderConstructor,
  PlaylistLoaderContext,
} from 'hls.js';

// Keep one handoff per URL so a late speculative response cannot replace the active master.
const MAX_MASTERS = 4;
const MASTER_TTL_MS = 5000;
type ReadyManifest = {
  url: string;
  data: string;
  vod: boolean;
  init?: string | null;
  segment?: string | null;
  signal?: AbortSignal;
  expires: number;
  timer: ReturnType<typeof setTimeout>;
};
const prepared = new Map<string, ReadyManifest>();

function forget(url: string) {
  clearTimeout(prepared.get(url)?.timer);
  prepared.delete(url);
}

export function clearReadyManifests() {
  for (const url of prepared.keys()) forget(url);
}

function lookup(url: string) {
  const entry = prepared.get(new URL(url, document.baseURI).href);
  if (entry && (entry.signal?.aborted || Date.now() >= entry.expires)) {
    forget(entry.url);
    return;
  }
  return entry;
}

export function hasReadyVodManifest(url: string) {
  return lookup(url)?.vod === true;
}

export function rememberManifest(
  url: string,
  data: string,
  signal?: AbortSignal,
  headers?: Headers
) {
  if (signal?.aborted || !data.startsWith('#EXTM3U') || data.length > 65536) return;
  const href = new URL(url, document.baseURI).href;
  forget(href);
  if (prepared.size >= MAX_MASTERS) forget(prepared.keys().next().value!);
  prepared.set(href, {
    url: href,
    data,
    vod: headers?.get('Velvet-Playback-Vod') === '1',
    init: headers?.get('Velvet-Playback-Init'),
    segment: headers?.get('Velvet-Playback-Segment'),
    signal,
    expires: Date.now() + MASTER_TTL_MS,
    timer: setTimeout(() => forget(href), MASTER_TTL_MS),
  });
}

// An active lease can start the immutable downloads before the player attaches.
// Consume both hints once, even when a new seek makes the original segment irrelevant.
export function activateReadyManifest(url: string, skipSegment = false) {
  const entry = lookup(url);
  if (!entry) return;
  const ids = new Set([entry.init, skipSegment ? null : entry.segment]);
  entry.init = entry.segment = null;
  for (const id of ids) {
    if (!id || !/^[a-f0-9]{32}$/.test(id)) continue;
    void fetch(new URL('resources/' + id, entry.url), {
      mode: 'same-origin',
      signal: entry.signal,
    })
      .then((response) => response.blob())
      .catch(() => {
        // The normal fragment loader still owns retries and playback errors.
      });
  }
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
      const entry = context.type === 'manifest' && lookup(context.url);
      if (!entry) return super.load(context, options, callbacks);
      activateReadyManifest(entry.url);
      forget(entry.url);
      this.context = context;
      const now = performance.now();
      Object.assign(this.stats.loading, { start: now, first: now, end: now });
      this.stats.loaded = this.stats.total = entry.data.length;
      queueMicrotask(() => {
        if (this.context === context && !this.stats.aborted && !entry.signal?.aborted)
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
