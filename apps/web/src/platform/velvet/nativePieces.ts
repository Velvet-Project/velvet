/** Lists and start files are smaller, and too short to tell the speed of a line. */
const MIN_PIECE_BYTES = 100_000;
const KEPT_PIECES = 50;
/** On time, the server takes a few hundredths of a piece's time. Converting too late, about half. */
const LATE_SHARE = 0.25;
/** Only a line below this share of what is needed is too slow: a margin for measuring errors. */
const TOO_SLOW_SHARE = 0.9;

interface Piece {
  url: string;
  bytes: number;
  /** From its first byte to its last, in performance time. What came before was the server's. */
  start: number;
  end: number;
  /** How long the server took before that first byte, in ms. */
  wait: number;
}

/** What the line carried while this piece arrived, in kbit/s: others that came beside it count. */
const lineSpeed = (piece: Piece, pieces: Piece[]) => {
  let bytes = 0;
  for (const other of pieces) {
    const together = Math.min(piece.end, other.end) - Math.max(piece.start, other.start);
    if (together > 0) bytes += (other.bytes * together) / (other.end - other.start);
  }
  return (bytes * 8) / (piece.end - piece.start);
};

/** Converted video comes in pieces of at most this long. */
const LONGEST_PIECE_SECONDS = 2;

/**
 * How many seconds of film the first piece of a stream holds, from the buffered range around the
 * position. The position can lie anywhere in the piece, as after a step down, so what is left of it
 * says nothing. A range that begins about at the position may be cut there: then the piece counts
 * as a long one, and rather a slow line goes unnoticed than a fast one is blamed. So it does
 * without a range there: WebKit can have the first picture and name none for as long as the start
 * takes.
 */
export function firstPieceSeconds(video: HTMLMediaElement): number {
  const { buffered: ranges, currentTime: time } = video;
  for (let index = 0; index < ranges.length; index += 1) {
    const start = ranges.start(index);
    const length = ranges.end(index) - start;
    if (start > time + 0.1 || start + length < time) continue;
    return start < time - 0.1 ? length : Math.max(length, LONGEST_PIECE_SECONDS);
  }
  return LONGEST_PIECE_SECONDS;
}

export interface NativePieces {
  /**
   * The highest speed at which pieces of a stream arrived within the last `ms`, in kbit/s. A single
   * one can read far too low, and too low a speed costs quality for long; too high a one does no
   * harm, since a step down is at least half.
   */
  fastest: (master: string, ms?: number) => number | undefined;
  /**
   * Whether the line carries less than the stream needs, by the pieces that arrived within the last
   * `ms`: at its best speed even the smallest takes longer to arrive than its `seconds` of film take
   * to play. Pieces are of one length. False when none arrived.
   */
  tooSlow: (master: string, seconds: number, ms: number) => boolean;
  /**
   * The speed of the piece that arrived last, if within the last `ms`. For a line so slow that the
   * next one takes long: a faster line would have brought it by now. One that began before the line
   * became slow reads too high, never too low.
   */
  newest: (master: string, ms: number) => number | undefined;
  /**
   * Whether a piece that arrived within the last `ms` waited for the server for much of its time, and
   * then came faster than it plays.
   */
  serverLate: (master: string, ms: number) => boolean;
  stop: () => void;
}

/**
 * The transfers of the pieces WebKit's own HLS player loads, from the browser's resource timing.
 * The player itself tells no speed. Pieces it broke off or still loads are missing. An observer
 * goes on being told when the browser's own list is full or was cleared, and changes nothing in it.
 */
export function watchNativePieces(): NativePieces {
  let pieces: Piece[] = [];
  let observer: PerformanceObserver | undefined;
  try {
    observer = new PerformanceObserver((list) => {
      for (const entry of list.getEntries() as PerformanceResourceTiming[]) {
        const { name: url, requestStart, responseStart: start, responseEnd: end } = entry;
        // 0 from the browser's cache, and without a start where a browser or a proxy tells neither.
        const bytes = entry.transferSize;
        if (!url.includes('/playback-sessions/')) continue;
        if (bytes >= MIN_PIECE_BYTES && start > 0 && end > start)
          pieces.push({
            url,
            bytes,
            start,
            end,
            wait: requestStart > 0 ? start - requestStart : 0,
          });
      }
      pieces = pieces.slice(-KEPT_PIECES);
    });
    observer.observe({ type: 'resource', buffered: true });
  } catch {
    // Without it there is no speed.
  }
  const resourcesOf = (master: string) => {
    try {
      return new URL('resources/', new URL(master, document.baseURI)).href;
    } catch {
      // hls.js plays from a blob: address, which has none.
      return undefined;
    }
  };
  const of = (master: string, ms = Infinity) => {
    const resources = resourcesOf(master);
    if (!resources) return [];
    const since = performance.now() - ms;
    return pieces.filter((piece) => piece.end >= since && piece.url.startsWith(resources));
  };
  const best = (found: Piece[]) =>
    found.length
      ? Math.round(Math.max(...found.map((piece) => lineSpeed(piece, pieces))))
      : undefined;
  return {
    fastest: (master, ms) => best(of(master, ms)),
    tooSlow: (master, seconds, ms) => {
      const found = of(master, ms);
      const speed = best(found);
      if (speed === undefined || seconds <= 0) return false;
      const needed = (Math.min(...found.map(({ bytes }) => bytes)) * 8) / 1000 / seconds;
      return speed < TOO_SLOW_SHARE * needed;
    },
    newest: (master, ms) => {
      const last = of(master)
        .sort((a, b) => a.end - b.end)
        .at(-1);
      return last && last.end >= performance.now() - ms ? best([last]) : undefined;
    },
    serverLate: (master, ms) =>
      of(master).some(
        ({ start, end, wait }) =>
          end >= performance.now() - ms &&
          // On a line that is too slow a piece can wait behind another one, for the line.
          end - start < LONGEST_PIECE_SECONDS * 1_000 &&
          wait > LATE_SHARE * (wait + end - start)
      ),
    stop: () => observer?.disconnect(),
  };
}
