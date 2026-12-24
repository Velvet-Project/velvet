import { playbackTimer } from '../performance/playbackTiming';
import type {
  HlsConfig,
  LoaderCallbacks,
  LoaderConfiguration,
  PlaylistLoaderConstructor,
  PlaylistLoaderContext,
} from 'hls.js';
import { isSafariUserAgent } from '../../utils/safariUserAgent';

// Keep one handoff per URL so a late speculative response cannot replace the active master.
const MAX_MASTERS = 4;
const MASTER_TTL_MS = 5000;
const MAX_PLAYLIST_BYTES = 2_097_152;
const RESOURCE_ID_RE = /^[a-f0-9]{32}$/;

type ReadyManifest = {
  url: string;
  data: string;
  vod: boolean;
  mediaPlaylist?: string | null;
  init?: string | null;
  segment?: string | null;
  signal?: AbortSignal;
  expires: number;
  timer: ReturnType<typeof setTimeout>;
};

type ReadyPlaylistResult = {
  url: string;
  data: string;
  first: number;
  end: number;
};

type ReadyPlaylist = {
  url: string;
  start: number;
  promise: Promise<ReadyPlaylistResult | null>;
  signal?: AbortSignal;
  expires: number;
  timer: ReturnType<typeof setTimeout>;
};

const prepared = new Map<string, ReadyManifest>();
const preparedPlaylists = new Map<string, ReadyPlaylist>();

function forget(url: string) {
  clearTimeout(prepared.get(url)?.timer);
  prepared.delete(url);
}

function forgetPlaylist(url: string) {
  clearTimeout(preparedPlaylists.get(url)?.timer);
  preparedPlaylists.delete(url);
}

export function clearReadyManifests() {
  for (const url of prepared.keys()) forget(url);
  for (const url of preparedPlaylists.keys()) forgetPlaylist(url);
}

function lookup(url: string) {
  const entry = prepared.get(new URL(url, document.baseURI).href);
  if (entry && (entry.signal?.aborted || Date.now() >= entry.expires)) {
    forget(entry.url);
    return;
  }
  return entry;
}

function lookupPlaylist(url: string) {
  const entry = preparedPlaylists.get(new URL(url, document.baseURI).href);
  if (entry && (entry.signal?.aborted || Date.now() >= entry.expires)) {
    forgetPlaylist(entry.url);
    return;
  }
  return entry;
}

// Velvet master playlists point to one same-origin session media playlist under resources/<id>.
// Ignore multi-variant, cross-origin, or out-of-session URIs so only the active session warms.
function singleSessionMediaPlaylist(masterHref: string, data: string): string | null {
  const lines = data.split(/\r?\n/);
  let variantUri: string | null = null;
  let expectingUri = false;
  for (const raw of lines) {
    const line = raw.trim();
    if (!line) continue;
    if (line.startsWith('#EXT-X-STREAM-INF:')) {
      expectingUri = true;
      continue;
    }
    if (line.startsWith('#')) continue;
    if (!expectingUri) continue;
    expectingUri = false;
    if (variantUri !== null) return null;
    variantUri = line;
  }
  if (!variantUri) return null;
  try {
    const master = new URL(masterHref);
    const resolved = new URL(variantUri, master);
    const resourcesPrefix = new URL('resources/', master).pathname;
    if (
      resolved.origin !== master.origin ||
      resolved.search !== '' ||
      resolved.hash !== '' ||
      !resolved.pathname.startsWith(resourcesPrefix)
    ) {
      return null;
    }
    const id = resolved.pathname.slice(resourcesPrefix.length);
    if (!RESOURCE_ID_RE.test(id)) return null;
    return resolved.href;
  } catch {
    return null;
  }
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
    mediaPlaylist: singleSessionMediaPlaylist(href, data),
    init: headers?.get('Velvet-Playback-Init'),
    segment: headers?.get('Velvet-Playback-Segment'),
    signal,
    expires: Date.now() + MASTER_TTL_MS,
    timer: setTimeout(() => forget(href), MASTER_TTL_MS),
  });
}

// An active lease can start the media playlist and immutable downloads before the player attaches.
// Consume all hints once, even when a new seek makes the original segment irrelevant.
export function activateReadyManifest(url: string, skipSegment = false) {
  const entry = lookup(url);
  if (!entry) return;
  const playlistHref = entry.mediaPlaylist;
  entry.mediaPlaylist = null;
  if (playlistHref && !isSafariUserAgent(navigator.userAgent)) {
    forgetPlaylist(playlistHref);
    if (preparedPlaylists.size >= MAX_MASTERS)
      forgetPlaylist(preparedPlaylists.keys().next().value!);
    const start = performance.now();
    // Once hls.js claims this request the map timer no longer applies. Bound the
    // fetch itself so a stalled connection returns control to the normal loader.
    const deadline = AbortSignal.timeout(MASTER_TTL_MS);
    const playlistReady = playbackTimer('playlist');
    const promise = fetch(playlistHref, {
      mode: 'same-origin',
      credentials: 'same-origin',
      redirect: 'error',
      signal: entry.signal ? AbortSignal.any([entry.signal, deadline]) : deadline,
    })
      .then(async (response) => {
        if (response.status !== 200) return null;
        const first = performance.now();
        const data = await response.text();
        if (!data.startsWith('#EXTM3U') || data.length > MAX_PLAYLIST_BYTES) return null;
        if (!entry.signal?.aborted) playlistReady();
        return { url: response.url || playlistHref, data, first, end: performance.now() };
      })
      .catch(() => null);
    preparedPlaylists.set(playlistHref, {
      url: playlistHref,
      start,
      promise,
      signal: entry.signal,
      expires: Date.now() + MASTER_TTL_MS,
      timer: setTimeout(() => forgetPlaylist(playlistHref), MASTER_TTL_MS),
    });
  }
  const init = entry.init;
  const ids = new Set([init, skipSegment ? null : entry.segment]);
  entry.init = entry.segment = null;
  for (const id of ids) {
    if (!id || !RESOURCE_ID_RE.test(id)) continue;
    const finish = playbackTimer(id === init ? 'init' : 'segment');
    void fetch(new URL('resources/' + id, entry.url), {
      mode: 'same-origin',
      signal: entry.signal,
    })
      .then(async (response) => {
        await response.blob();
        if (response.ok && !entry.signal?.aborted) finish();
      })
      .catch(() => {
        // The normal fragment loader still owns retries and playback errors.
      });
  }
}

export function installReadyManifest(config: HlsConfig) {
  if (!config?.loader || config.pLoader) return;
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
        const playlist = lookupPlaylist(context.url);
        if (!playlist) return super.load(context, options, callbacks);
        forgetPlaylist(playlist.url);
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
