/*
This oracle owns when a viewer's seek starts a new playback session, checked on the answer of
`shouldRestartPlaybackForSeek` for a seek target on a stream. It owns
`src/platform/velvet/playbackRestart.ts#shouldRestartPlaybackForSeek`.

```ts
shouldRestartPlaybackForSeek(target, start, media, transcoded, playlist) // → false when target is in the stream's own media
shouldRestartPlaybackForSeek(5, 600, media, false) // → true: nothing before the stream start
shouldRestartPlaybackForSeek(900, 600, media, true, { edge: 700, live: false }) // → false: a complete playlist lists it
shouldRestartPlaybackForSeek(900, 600, media, true, { edge: 700, live: true }) // → true: past a growing edge
```

Why does a seek far ahead keep the session on one transcode and not on another? A transcoded
session that started late has nothing before its start, and while it encodes its playlist ends
at an edge. A seek outside either needs a new session; anything the stream already lists or has
buffered does not.

The stream start, the buffered ranges and the listed edge are the moving parts. A complete
(VOD) playlist lists the whole movie, so nothing after the start is outside it.

For every finite target at or after the stream start (less 0.25 s of tolerance): a direct or
remuxed stream never restarts; a transcoded stream does not restart when the target is buffered,
when its playlist is complete, or when it is within 2 s of a growing playlist's edge. For every
finite target before the start, a new session starts. Source: playbackRestart.ts comments and
the web playback brief of 2026-12-05 ("a seek within the playlist never starts a new
session"). The 0.25 s before the start is tolerance, not a seek outside the stream.

The model reads only the target, the start, the buffered ranges, the playlist and the seekable
end, and answers the promise directly. Histories cover targets on each side of every boundary.

Limits: negative or non-finite targets are not seeks and are left out.
*/
import fc from 'fast-check';
import { differs, oracleProperty, pass } from '@tanstack/oracles';

import { shouldRestartPlaybackForSeek } from '../playbackRestart';

// Histories are whole quarter-seconds, so they shrink, replay exactly and reach the 0.25 s
// tolerance; `seek` reads them.
interface SeekHistory {
  targetQuarters: number;
  startQuarters: number;
  transcoded: boolean;
  buffered: Array<[number, number]>;
  playlist?: { edgeQuarters: number; live: boolean };
  seekableQuarters?: number;
}

interface Seek {
  target: number;
  start: number;
  transcoded: boolean;
  buffered: Array<[number, number]>;
  playlist?: { edge: number; live: boolean };
  seekableEnd?: number;
}

const seek = (h: SeekHistory): Seek => ({
  target: h.targetQuarters / 4,
  start: h.startQuarters / 4,
  transcoded: h.transcoded,
  buffered: h.buffered.map(([at, span]) => [at / 4, at / 4 + span / 4]),
  playlist: h.playlist && { edge: h.playlist.edgeQuarters / 4, live: h.playlist.live },
  seekableEnd: h.seekableQuarters === undefined ? undefined : h.seekableQuarters / 4,
});

// Like the browser's TimeRanges: an index outside the ranges throws.
const ranges = (spans: Array<[number, number]>) => {
  const at = (index: number) => {
    if (!Number.isInteger(index) || index < 0 || index >= spans.length)
      throw new DOMException('Index out of range', 'IndexSizeError');
    return spans[index];
  };
  return {
    length: spans.length,
    start: (index: number) => at(index)[0],
    end: (index: number) => at(index)[1],
  };
};

const quarters = fc.integer({ min: 0, max: 28_800 });
const history: fc.Arbitrary<SeekHistory> = fc.record({
  targetQuarters: quarters,
  startQuarters: fc.oneof(fc.constant(0), quarters),
  transcoded: fc.boolean(),
  buffered: fc.array(fc.tuple(quarters, fc.integer({ min: 0, max: 480 })), { maxLength: 3 }),
  playlist: fc.option(fc.record({ edgeQuarters: quarters, live: fc.boolean() }), {
    nil: undefined,
  }),
  seekableQuarters: fc.option(quarters, { nil: undefined }),
});

// The promise, stated directly: is the target outside the media this stream can play now?
const model = (h: SeekHistory): boolean => {
  const s = seek(h);
  if (s.target < s.start - 0.25) return true;
  if (!s.transcoded) return false;
  if (s.buffered.some(([from, to]) => s.target >= from && s.target <= to)) return false;
  if (s.playlist && !s.playlist.live) return false;
  const edge = s.playlist?.edge ?? s.seekableEnd;
  return edge !== undefined && s.target > edge + 2;
};

const driver = (h: SeekHistory, observe: (checkpoint: string, value: unknown) => void) => {
  const s = seek(h);
  const media = {
    buffered: ranges(s.buffered),
    seekable: ranges(s.seekableEnd === undefined ? [] : [[0, s.seekableEnd]]),
  } as unknown as HTMLMediaElement;
  // A throw is an answer too: the check owes none.
  try {
    observe(
      'restart',
      shouldRestartPlaybackForSeek(s.target, s.start, media, s.transcoded, s.playlist)
    );
  } catch (error) {
    observe('restart', `threw ${String(error)}`);
  }
};

oracleProperty({
  id: 'playback.seek.within-stream-keeps-session',
  owns: ['src/platform/velvet/playbackRestart.ts#shouldRestartPlaybackForSeek'],
  law: {
    statement:
      'For every finite seek target at or after the stream start, no new session starts when the stream is direct, the target is buffered, the playlist is complete, or the target is within 2 s of a growing edge.',
    authority:
      'Web playback brief 2026-12-05: "a seek within the playlist never starts a new session"; playbackRestart.ts.',
    limits: 'Negative and non-finite targets are not seeks.',
  },
  histories: {
    arbitrary: history.filter((h) => h.targetQuarters / 4 >= h.startQuarters / 4 - 0.25),
    runs: 300,
    fixedSeeds: [20261205],
    fixed: [
      {
        name: 'complete playlist far past its edge',
        history: {
          targetQuarters: 3_600,
          startQuarters: 2_400,
          transcoded: true,
          buffered: [],
          playlist: { edgeQuarters: 2_800, live: false },
          seekableQuarters: undefined,
        },
      },
      {
        name: 'exactly at the start tolerance',
        history: {
          targetQuarters: 2_399,
          startQuarters: 2_400,
          transcoded: false,
          buffered: [],
          playlist: undefined,
          seekableQuarters: undefined,
        },
      },
      {
        name: 'exactly at a buffered range start, past a growing edge',
        history: {
          targetQuarters: 4_000,
          startQuarters: 0,
          transcoded: true,
          buffered: [[4_000, 40]],
          playlist: { edgeQuarters: 400, live: true },
          seekableQuarters: undefined,
        },
      },
      {
        name: 'exactly at a buffered range end, past a growing edge',
        history: {
          targetQuarters: 4_040,
          startQuarters: 0,
          transcoded: true,
          buffered: [[4_000, 40]],
          playlist: { edgeQuarters: 400, live: true },
          seekableQuarters: undefined,
        },
      },
      {
        name: 'past the seekable end of a native stream with no playlist',
        history: {
          targetQuarters: 4_000,
          startQuarters: 0,
          transcoded: true,
          buffered: [[0, 40]],
          playlist: undefined,
          seekableQuarters: 400,
        },
      },
      {
        name: 'growing playlist just inside the margin',
        history: {
          targetQuarters: 2_808,
          startQuarters: 2_400,
          transcoded: true,
          buffered: [],
          playlist: { edgeQuarters: 2_800, live: true },
          seekableQuarters: undefined,
        },
      },
    ],
  },
  model: (h) => model(h),
  driver,
  check: (_h, observations, expected) => {
    const actual = observations.find((o) => o.checkpoint === 'restart')?.value;
    return actual === expected
      ? pass
      : differs('restart', 'within-stream-keeps-session', actual, expected);
  },
});

oracleProperty({
  id: 'playback.seek.before-start-restarts',
  owns: ['src/platform/velvet/playbackRestart.ts#shouldRestartPlaybackForSeek'],
  law: {
    statement:
      'For every finite seek target more than 0.25 s before the stream start, a new session starts.',
    authority:
      'playbackRestart.ts: "a transcode started at a resume or restart position has nothing before it".',
    limits: 'Negative and non-finite targets are not seeks.',
  },
  histories: {
    arbitrary: history.filter((h) => h.targetQuarters < h.startQuarters - 1),
    runs: 200,
    fixedSeeds: [20261205],
    fixed: [
      {
        name: 'just before the tolerance',
        history: {
          targetQuarters: 2_398,
          startQuarters: 2_400,
          transcoded: false,
          buffered: [],
          playlist: undefined,
          seekableQuarters: undefined,
        },
      },
    ],
  },
  model: (h) => model(h),
  driver,
  check: (_h, observations, expected) => {
    const actual = observations.find((o) => o.checkpoint === 'restart')?.value;
    return actual === expected && actual === true
      ? pass
      : differs('restart', 'before-start-restarts', actual, true);
  },
});
