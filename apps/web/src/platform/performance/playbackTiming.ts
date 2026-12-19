// Local DevTools measurements. Each request owns its timestamp, including
// overlapping switches. Keep only one entry per phase, without URLs or IDs.
type Phase = 'lease-to-master' | 'playlist' | 'init' | 'segment' | 'decoded-to-frame';
export function playbackTimer(phase: Phase) {
  const start = performance.now();
  return () => {
    try {
      const name = 'velvet:playback:' + phase;
      performance.clearMeasures(name);
      performance.measure(name, { start });
    } catch {
      // User Timing is optional.
    }
  };
}
