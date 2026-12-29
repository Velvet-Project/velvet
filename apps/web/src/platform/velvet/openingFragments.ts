import { linkAbortSignals } from '../../utils/linkAbortSignals';
import { playbackTimer } from '../performance/playbackTiming';
import { isSafariUserAgent } from '../../utils/safariUserAgent';

type Opening = {
  start: number;
  expires: number;
  signal?: AbortSignal;
  timer: ReturnType<typeof setTimeout>;
  promise: Promise<{ data: ArrayBuffer; first: number; end: number } | null>;
};

// Retain only the latest active opening pair. Older players still have their
// normal HTTP cache. A claimed buffer belongs to exactly one hls.js loader.
const prepared = new Map<string, Opening>();
let generation = 0;

function forget(url: string) {
  clearTimeout(prepared.get(url)?.timer);
  prepared.delete(url);
}

export function clearOpeningFragments() {
  generation++;
  for (const url of prepared.keys()) forget(url);
}

export function warmOpeningFragment(
  url: URL,
  kind: 'init' | 'segment',
  ttl: number,
  signal?: AbortSignal
) {
  if (url.origin !== location.origin || signal?.aborted) return;
  const start = performance.now();
  const finish = playbackTimer(kind);
  const native = isSafariUserAgent(navigator.userAgent);
  const limit = (kind === 'init' ? 1 : 12) * 1024 * 1024;
  // Keep the handoff window short. Once headers have arrived, allow a
  // bounded body transfer to finish instead of downloading the piece twice.
  const promise = (async () => {
    const deadline = new AbortController();
    const link = linkAbortSignals(deadline.signal, signal);
    let timer = setTimeout(() => deadline.abort(), ttl);
    try {
      const response = await fetch(url, {
        mode: 'same-origin',
        credentials: 'same-origin',
        redirect: 'error',
        priority: 'high',
        signal: link.signal,
      });
      clearTimeout(timer);
      if (link.signal.aborted) return null;
      timer = setTimeout(() => deadline.abort(), 30_000);
      if (
        response.status !== 200 ||
        response.redirected ||
        (response.url && response.url !== url.href)
      )
        return null;
      const first = performance.now();
      const size = Number(response.headers.get('content-length'));
      const mime = response.headers.get('content-type')?.split(';')[0];
      if (
        native ||
        !Number.isSafeInteger(size) ||
        size <= 0 ||
        size > limit ||
        response.headers.has('content-encoding') ||
        mime !== (kind === 'init' ? 'video/mp4' : 'video/iso.segment')
      ) {
        // Preserve the browser's cache warm without retaining a JS copy.
        await response.body?.pipeTo(new WritableStream());
        if (!link.signal.aborted) finish();
        return null;
      }
      const data = await response.arrayBuffer();
      if (link.signal.aborted || data.byteLength !== size) return null;
      finish();
      return { data, first, end: performance.now() };
    } finally {
      clearTimeout(timer);
      link.dispose();
    }
  })().catch(() => null);
  if (native) return;
  forget(url.href);
  if (prepared.size >= 2) forget(prepared.keys().next().value!);
  prepared.set(url.href, {
    start,
    promise,
    signal,
    expires: Date.now() + ttl,
    timer: setTimeout(() => forget(url.href), ttl),
  });
}

export function claimOpening(url: string) {
  const entry = prepared.get(url);
  if (!entry) return;
  forget(url);
  if (entry.signal?.aborted || Date.now() >= entry.expires) return;
  const active = generation;
  return { ...entry, cancelled: () => active !== generation || entry.signal?.aborted };
}
