import { vi } from 'vitest';

const matchMedia = window.matchMedia.bind(window);

// jsdom evaluates media queries against a fixed 1024px screen even after
// innerWidth changes. Pin only the width breakpoints used by our responsive fixtures.
export function mockViewportWidth(width: number) {
  vi.spyOn(window, 'matchMedia').mockImplementation((query) => {
    const list = matchMedia(query);
    const range = /^\((min|max)-width:\s*(\d+)px\)$/.exec(query);
    if (range) {
      const limit = Number(range[2]);
      Object.defineProperty(list, 'matches', {
        value: range[1] === 'min' ? width >= limit : width <= limit,
      });
    }
    return list;
  });
}
