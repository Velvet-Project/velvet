// Local DevTools measurements. Each request owns its timestamp, including
// overlapping switches. Keep only one entry per phase, without URLs or IDs.
type RequestPhase = 'lease-to-master' | 'playlist' | 'init' | 'segment';
type FramePhase = 'decoded-to-frame' | 'decoded-to-display' | 'display-to-callback';
type Timing = Partial<Pick<Performance, 'clearMeasures' | 'measure'>>;

function record(
  perf: Timing,
  phase: RequestPhase | FramePhase,
  options?: PerformanceMeasureOptions
) {
  try {
    const name = 'velvet:playback:' + phase;
    perf.clearMeasures?.(name);
    if (options) perf.measure?.(name, options);
  } catch {
    // User Timing is optional.
  }
}

export function playbackTimer(phase: RequestPhase) {
  const start = performance.now();
  return () => record(performance, phase, { start });
}

export function recordFrameTiming(
  perf: Timing,
  decodedAt: number | undefined,
  displayAt: number | undefined,
  callbackAt: number
) {
  // The compositor can submit a frame before loadeddata runs. Clear any
  // previous sample rather than attributing a reversed interval to this play.
  const interval = (start?: number, end?: number) =>
    start !== undefined && end !== undefined && end >= start ? { start, end } : undefined;
  record(perf, 'decoded-to-frame', interval(decodedAt, callbackAt));
  record(perf, 'decoded-to-display', interval(decodedAt, displayAt));
  record(perf, 'display-to-callback', interval(displayAt, callbackAt));
}

// Read only completed network transfers for this session. A cached body, the
// page's protocol and the encoder's location cannot tell us how media arrived.
export function mediaProtocol(entry: PerformanceResourceTiming, origin: string, session: string) {
  if (!entry.transferSize || !entry.nextHopProtocol) return;
  const url = new URL(entry.name, origin);
  if (
    url.origin !== origin ||
    !url.pathname.startsWith('/api/v1/playback-sessions/' + session + '/resources/')
  )
    return;
  switch (entry.nextHopProtocol) {
    case 'h3':
      return 'HTTP/3';
    case 'h2':
      return 'HTTP/2';
    case 'http/1.1':
      return 'HTTP/1.1';
  }
}
