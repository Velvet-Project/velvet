import { describe, expect, it } from 'vitest';

import { createListPositions } from './scene-list-memory.js';

describe('list positions', () => {
  it('gives the closest one before, for its own list, while it is fresh', () => {
    let time = 0;
    const positions = createListPositions({ ttlMs: 1000, now: () => time });
    positions.set('a', 50, 'fifty');
    time = 600;
    positions.set('a', 100, 'hundred');
    expect(positions.nearest('a', 49)).toBeNull();
    expect(positions.nearest('a', 99)).toEqual([50, 'fifty']);
    expect(positions.nearest('a', 500)).toEqual([100, 'hundred']);
    expect(positions.nearest('b', 500)).toBeNull();
    time = 1100;
    expect(positions.nearest('a', 99)).toBeNull();
    expect(positions.nearest('a', 100)).toEqual([100, 'hundred']);
    positions.forget('a');
    expect(positions.nearest('a', 100)).toBeNull();
  });

  it('keeps a bounded number of lists and positions, the latest used', () => {
    const positions = createListPositions({ maxLists: 2, maxPerList: 2 });
    for (const offset of [50, 100, 150]) positions.set('a', offset, `a${offset}`);
    expect(positions.nearest('a', 99)).toBeNull();
    expect(positions.nearest('a', 149)).toEqual([100, 'a100']);
    positions.set('b', 50, 'b50');
    positions.set('a', 200, 'a200');
    positions.set('c', 50, 'c50');
    expect(positions.nearest('b', 50)).toBeNull();
    expect(positions.nearest('a', 200)).toEqual([200, 'a200']);
  });
});
