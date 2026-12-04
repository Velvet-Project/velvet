// @vitest-environment node
import { execFileSync } from 'node:child_process';

import { describe, expect, it } from 'vitest';

import { fixtureSeekTimeline } from './headset-catalog.fixture.js';
import {
  headsetChapters,
  headsetFeedbackDismissed,
  headsetFeedbackOrder,
  headsetSeekSheet,
  headsetSeekTimeline,
} from './headset-scene-extras.js';

const TIMELINE = '/api/v1/libraries/lib/generated-assets/vtt-1/content';
const SHEET = {
  url: '/api/v1/libraries/lib/generated-assets/sprite-1/content',
  intervalMs: 10_000,
  columns: 4,
  rows: 2,
  tileWidth: 160,
  tileHeight: 90,
};
const rendition = (height, seekAssets, available = true) => ({
  height,
  availability: [{ available }],
  seekAssets,
});
const vtt = (url = TIMELINE) => ({ type: 'vtt', status: 'ready', url });

describe('headsetSeekSheet', () => {
  it('reads one evenly tiled sheet from a generated timeline', () => {
    expect(headsetSeekSheet(fixtureSeekTimeline(6, 4), TIMELINE)).toEqual(SHEET);
  });

  it('keeps a short last tile, as Core cuts it at the scene’s end', () => {
    expect(headsetSeekSheet(fixtureSeekTimeline(6, 4, { lastEndMs: 55_500 }), TIMELINE)).toEqual(
      SHEET
    );
  });

  it('names only the columns a one-row sheet uses', () => {
    expect(headsetSeekSheet(fixtureSeekTimeline(3, 5), TIMELINE)).toMatchObject({
      columns: 3,
      rows: 1,
    });
  });

  it('answers null for anything but one evenly tiled sheet in the timeline’s library', () => {
    const text = fixtureSeekTimeline(6, 4);
    for (const source of [
      '',
      'WEBVTT\n\n',
      text.replace('../sprite-1/content#xywh=160,0', '../sprite-2/content#xywh=160,0'),
      text.replace('#xywh=0,90', '#xywh=160,90'),
      text.replace(/\.\.\/sprite-1\/content/g, '../../../other/generated-assets/s/content'),
      text.replace(/\.\.\/sprite-1\/content/g, 'https://elsewhere.example/a/content'),
    ]) {
      expect(headsetSeekSheet(source, TIMELINE)).toBeNull();
    }
  });

  it('runs in plain Node, as the production server loads it', () => {
    const script = `
      const { headsetSeekSheet } = await import(${JSON.stringify(
        new URL('./headset-scene-extras.js', import.meta.url).href
      )});
      process.stdout.write(JSON.stringify(headsetSeekSheet(${JSON.stringify(
        fixtureSeekTimeline(6, 4)
      )}, ${JSON.stringify(TIMELINE)})));
    `;
    const output = execFileSync(process.execPath, ['--input-type=module', '-e', script], {
      encoding: 'utf8',
    });
    expect(JSON.parse(output)).toEqual(SHEET);
  });
});

describe('headsetSeekTimeline', () => {
  it('takes the tallest available rendition with a ready generated timeline', () => {
    const other = '/api/v1/libraries/lib/generated-assets/vtt-2/content';
    expect(
      headsetSeekTimeline({
        renditions: [
          rendition(1080, [vtt(other)]),
          rendition(2160, []),
          rendition(2880, [vtt()], false),
          rendition(1440, [vtt()]),
        ],
      })
    ).toBe(TIMELINE);
  });

  it('answers empty for none, one not ready, or one outside generated content', () => {
    expect(headsetSeekTimeline(null)).toBe('');
    expect(
      headsetSeekTimeline({ renditions: [rendition(1080, [{ ...vtt(), status: 'running' }])] })
    ).toBe('');
    expect(headsetSeekTimeline({ renditions: [rendition(1080, [vtt('/media/x.vtt')])] })).toBe('');
  });
});

describe('headsetChapters', () => {
  it('orders by the edition’s timing, keeps open ranges open and skips untitled markers', () => {
    expect(
      headsetChapters(
        [
          { id: 'b', title: 'Second', startMs: 90_000, endMs: null },
          {
            id: 'a',
            title: 'Intro',
            startMs: 0,
            endMs: 45_500,
            editionTimings: [{ editionId: 'e2', startMs: 120_000, endMs: 130_000 }],
          },
          { id: 'c', title: '', startMs: 5000, endMs: 6000 },
        ],
        'e2'
      )
    ).toEqual([
      { startMs: 90_000, endMs: null, title: 'Second' },
      { startMs: 120_000, endMs: 130_000, title: 'Intro' },
    ]);
    expect(headsetChapters(undefined, 'e2')).toEqual([]);
  });
});

describe('recommendation feedback', () => {
  const scene = (id) => ({ id, libraryId: 'lib', studios: [] });
  const row = (action, id) => ({ action, kind: 'scene', id, libraryId: 'lib' });

  it('drops dismissed scenes and sinks "less", as Web’s related section', () => {
    const feedback = [row('dismiss', 'a'), row('less', 'b')];
    const kept = ['a', 'b', 'c'].map(scene).filter((s) => !headsetFeedbackDismissed(s, feedback));
    expect(headsetFeedbackOrder(kept, feedback).map((s) => s.id)).toEqual(['c', 'b']);
    expect(headsetFeedbackOrder(kept, undefined).map((s) => s.id)).toEqual(['b', 'c']);
  });
});
