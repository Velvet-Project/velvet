import { expect, it, vi } from 'vitest';
import { observeArtwork } from '../observeArtwork';

it('shares a viewport and drops offscreen cards without loading them', () => {
  let intersect!: (entry: Partial<IntersectionObserverEntry>[]) => void;
  const disconnect = vi.fn();
  const Observer = vi.fn(
    class {
      constructor(callback: typeof intersect) {
        intersect = callback;
      }
      observe = vi.fn();
      unobserve = vi.fn();
      disconnect = disconnect;
    }
  );
  vi.stubGlobal('IntersectionObserver', Observer);
  try {
    const a = document.createElement('span'),
      b = document.createElement('span');
    const load = vi.fn(),
      skipped = vi.fn();
    observeArtwork(a, load);
    const cancel = observeArtwork(b, skipped);
    expect(Observer).toHaveBeenCalledTimes(1);
    cancel?.();
    intersect([{ target: a, isIntersecting: false }]);
    expect(load).not.toHaveBeenCalled();
    intersect([b, a, a].map((target) => ({ target, isIntersecting: true })));
    expect(load).toHaveBeenCalledTimes(1);
    expect(skipped).not.toHaveBeenCalled();
    expect(disconnect).toHaveBeenCalledTimes(1);
  } finally {
    vi.unstubAllGlobals();
  }
});
