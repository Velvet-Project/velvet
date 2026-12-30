import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';

import { fakeMediaElement } from '../../../test/fakeMediaElement';
import { fakeResourceTiming } from '../../../test/fakeResourceTiming';
import { firstPieceSeconds, watchNativePieces } from '../nativePieces';

const master = (session: string) =>
  `https://velvet.test/api/v1/playback-sessions/${session}/master.m3u8`;

describe('watchNativePieces', () => {
  let timing: ReturnType<typeof fakeResourceTiming>;
  beforeEach(() => {
    vi.useFakeTimers({ now: 1_000_000 });
    vi.advanceTimersByTime(100_000);
    timing = fakeResourceTiming();
  });
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.useRealTimers();
  });

  it('tells the fastest of the recent pieces of the stream', () => {
    timing.piece('a', { mbit: 76, ago: 9_000 });
    const pieces = watchNativePieces();
    timing.piece('a', { mbit: 2.6, ago: 3_000 });
    timing.piece('a', { mbit: 4.8, ago: 1_000 });
    timing.piece('b', { mbit: 40 });
    expect(pieces.fastest(master('a'), 8_000)).toBe(4_800);
    expect(pieces.fastest(master('a'))).toBe(76_000);
    expect(pieces.fastest(master('b'))).toBe(40_000);
  });

  it('tells nothing rather than an old speed', () => {
    const pieces = watchNativePieces();
    timing.piece('a', { mbit: 76, ago: 8_001 });
    expect(pieces.fastest(master('a'), 8_000)).toBeUndefined();
  });

  it('tells the piece of the stream that arrived last, until it is too old', () => {
    const pieces = watchNativePieces();
    expect(pieces.newest(master('a'), 30_000)).toBeUndefined();
    // The browser may tell of them in another order.
    timing.piece('a', { mbit: 12, ms: 8_000, ago: 9_000 });
    timing.piece('a', { mbit: 73, ago: 18_000 });
    timing.piece('b', { mbit: 40 });
    expect(pieces.newest(master('a'), 30_000)).toBe(12_000);
    vi.advanceTimersByTime(21_000);
    expect(pieces.newest(master('a'), 30_000)).toBe(12_000);
    vi.advanceTimersByTime(1);
    expect(pieces.newest(master('a'), 30_000)).toBeUndefined();
  });

  it.each([
    // As seen: 1.2 of 2.3 seconds, on a line that was fast enough.
    ['was late with a piece', { wait: 1_200, ms: 1_100 }, true],
    ['was on time on a fast line', { wait: 13, ms: 1_360 }, false],
    ['took a little on a slow line', { wait: 1_200, ms: 10_000 }, false],
    ['was late before that', { wait: 1_200, ms: 1_100, ago: 2_501 }, false],
    ['was late, on a line just fast enough', { wait: 9_000, ms: 1_999 }, true],
    ['seems late, but the line was slow', { wait: 9_000, ms: 2_000 }, false],
    ['does not tell when it was asked', { requestStart: 0 }, false],
  ])('tells whether the server %s', (_name, piece, late) => {
    const pieces = watchNativePieces();
    timing.piece('a', piece);
    timing.piece('b', { wait: 9_000 });
    expect(pieces.serverLate(master('a'), 2_500)).toBe(late);
  });

  it.each(['blob:https://velvet.test/1', 'data:video/mp4,', '', 'https://'])(
    'has no pieces for an address that is no list: %s',
    (address) => {
      const pieces = watchNativePieces();
      timing.piece('a', { wait: 9_000 });
      expect(pieces.fastest(address)).toBeUndefined();
      expect(pieces.newest(address, 30_000)).toBeUndefined();
      expect(pieces.tooSlow(address, 2, 60_000)).toBe(false);
      expect(pieces.serverLate(address, 30_000)).toBe(false);
    }
  );

  it('counts pieces that arrive beside each other together', () => {
    const pieces = watchNativePieces();
    timing.piece('a', { mbit: 2.5, ms: 4_000 });
    timing.piece('a', { mbit: 2.5, ms: 4_000 });
    expect(pieces.fastest(master('a'))).toBe(5_000);
    timing.piece('c', { mbit: 2, ms: 4_000, ago: 50_000 });
    // Beside it for half of its time only.
    timing.piece('c', { mbit: 2, ms: 2_000, ago: 50_000 });
    expect(pieces.fastest(master('c'))).toBe(4_000);
  });

  it.each([
    ['from the browser cache', { transferSize: 0 }],
    ['whose size a proxy or browser hides', { transferSize: 0, encodedBodySize: 0 }],
    ['whose start is hidden', { responseStart: 0 }],
    ['too small to tell', { transferSize: 99_999 }],
    ['without a duration', { ms: 0, transferSize: 1_000_000 }],
  ])('leaves out a piece %s', (_name, entry) => {
    const pieces = watchNativePieces();
    timing.piece('a', entry);
    expect(pieces.fastest(master('a'))).toBeUndefined();
    expect(pieces.tooSlow(master('a'), 2, 60_000)).toBe(false);
  });

  it('goes on when the list of the browser is full, and does not clear it', () => {
    const clear = vi.spyOn(performance, 'clearResourceTimings');
    for (let index = 0; index < 250; index += 1) timing.piece('old', { ago: 60_000 });
    const pieces = watchNativePieces();
    timing.piece('a', { mbit: 5 });
    expect(pieces.fastest(master('a'), 8_000)).toBe(5_000);
    expect(clear).not.toHaveBeenCalled();
  });

  it.each([
    ['of 52, enough', 48.4, false],
    ['of 44.8', 41, true],
    ['of 44.8, read lower', 40, true],
  ])('leaves a margin for measuring errors: a line %s', (_name, read, slow) => {
    const pieces = watchNativePieces();
    // Two seconds of film that needs 49.8 Mbit/s.
    timing.piece('a', { mbit: read, ms: (2_000 * 49.8) / read });
    expect(pieces.tooSlow(master('a'), 2, 12_000)).toBe(slow);
  });

  it('knows a line that is slower than the film from a server that converts slowly', () => {
    const pieces = watchNativePieces();
    // Two seconds of film that took ten to arrive.
    timing.piece('line', { mbit: 5, ms: 10_000 });
    expect(pieces.tooSlow(master('line'), 2, 60_000)).toBe(true);
    // Whatever the server took before the first byte, it then came in a second.
    timing.piece('server', { mbit: 50, ms: 1_000 });
    expect(pieces.tooSlow(master('server'), 2, 60_000)).toBe(false);
    // A single slow piece is no slow line.
    timing.piece('line', { mbit: 60, ms: 1_000 });
    expect(pieces.tooSlow(master('line'), 2, 60_000)).toBe(false);
  });

  it('does not need the very first piece to know it', () => {
    const pieces = watchNativePieces();
    // A heavy piece, then a light one that comes in time: the line is enough for some of it.
    timing.piece('a', { mbit: 5, ms: 10_000, ago: 40_000 });
    timing.piece('a', { mbit: 5, ms: 1_500, ago: 30_000 });
    expect(pieces.tooSlow(master('a'), 2, 60_000)).toBe(false);
    // The other way round it is the same.
    timing.piece('b', { mbit: 5, ms: 1_500, ago: 20_000 });
    timing.piece('b', { mbit: 5, ms: 10_000, ago: 5_000 });
    expect(pieces.tooSlow(master('b'), 2, 60_000)).toBe(false);
    timing.piece('c', { mbit: 5, ms: 3_000, ago: 3_000 });
    expect(pieces.tooSlow(master('c'), 2, 60_000)).toBe(true);
  });

  it('does not judge by old pieces', () => {
    const pieces = watchNativePieces();
    timing.piece('a', { mbit: 5, ms: 10_000, ago: 12_001 });
    expect(pieces.tooSlow(master('a'), 2, 12_000)).toBe(false);
    timing.piece('a', { mbit: 5, ms: 10_000 });
    expect(pieces.tooSlow(master('a'), 2, 12_000)).toBe(true);
  });

  it('is silent where the browser has no resource timing, and stops when told to', () => {
    watchNativePieces().stop();
    expect(timing.listeners.size).toBe(0);
    vi.stubGlobal('PerformanceObserver', undefined);
    expect(watchNativePieces().fastest(master('a'))).toBeUndefined();
  });

  it.each([
    ['near the end of the piece', 48, 50, 49.923, 2],
    ['in a short piece', 46, 47, 46.5, 1],
    ['at the start of the piece, or of a range cut there', 49.923, 50, 49.923, 2],
    ['in a range cut a hair before it', 49.92299, 50, 49.923, 2],
    ['just before the range', 48, 50, 47.95, 2],
    ['in a range elsewhere', 48, 50, 51, 2],
    ['with no range at all', 0, 0, 48.929, 2],
  ])('takes the whole length of the first piece: %s', (_name, start, end, position, seconds) => {
    const { video, state } = fakeMediaElement();
    Object.assign(state, { bufferedStart: start, bufferedEnd: end, currentTime: position });
    expect(firstPieceSeconds(video)).toBeCloseTo(seconds);
  });
});
