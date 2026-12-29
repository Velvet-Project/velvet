import { linkAbortSignals } from '../../utils/linkAbortSignals';
import { clearOpeningFragments, warmOpeningFragment } from './openingFragments';
import { playbackTimer } from '../performance/playbackTiming';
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

export function forget(url: string) {
  clearTimeout(prepared.get(url)?.timer);
  prepared.delete(url);
}

function forgetPlaylist(url: string) {
  clearTimeout(preparedPlaylists.get(url)?.timer);
  preparedPlaylists.delete(url);
}

export function clearReadyManifests() {
  clearOpeningFragments();
  for (const url of prepared.keys()) forget(url);
  for (const url of preparedPlaylists.keys()) forgetPlaylist(url);
}

export function lookup(url: string) {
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
    const promise = (async () => {
      const link = linkAbortSignals(AbortSignal.timeout(MASTER_TTL_MS), entry.signal);
      const playlistReady = playbackTimer('playlist');
      try {
        const response = await fetch(playlistHref, {
          mode: 'same-origin',
          credentials: 'same-origin',
          redirect: 'error',
          signal: link.signal,
        });
        if (response.status !== 200) return null;
        const first = performance.now();
        const data = await response.text();
        if (link.signal.aborted || !data.startsWith('#EXTM3U') || data.length > MAX_PLAYLIST_BYTES)
          return null;
        playlistReady();
        return { url: response.url || playlistHref, data, first, end: performance.now() };
      } finally {
        link.dispose();
      }
    })().catch(() => null);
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
    warmOpeningFragment(
      new URL('resources/' + id, entry.url),
      id === init ? 'init' : 'segment',
      MASTER_TTL_MS,
      entry.signal
    );
  }
}

export function claimPlaylist(url: string) {
  const playlist = lookupPlaylist(url);
  if (playlist) forgetPlaylist(playlist.url);
  return playlist;
}
