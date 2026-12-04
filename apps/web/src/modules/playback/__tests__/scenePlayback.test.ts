import { afterEach, describe, expect, it, vi } from 'vitest';

import {
  loadSessionStrokeScript,
  sceneChapters,
  startPositionSeconds,
  xrStereoLayout,
} from '../scenePlayback';
import { headsetChapters } from '../../webxr/server/headset-scene-extras.js';
import type { CanonicalScene, SceneMarker } from '../../../platform/velvet/canonicalScenesSdk';

vi.mock('../../../platform/velvet/timedActionsSdk', () => ({
  getPlaybackSessionManifest: vi.fn(),
}));

import { getPlaybackSessionManifest } from '../../../platform/velvet/timedActionsSdk';

const sceneWith = (
  presentations: Array<{
    kind: string;
    projection: string;
    stereoLayout: string;
    available?: boolean;
  }>
): CanonicalScene =>
  ({
    id: 'scene',
    editions: [
      {
        id: 'edition',
        presentations: presentations.map((presentation, index) => ({
          id: `presentation-${index}`,
          ...presentation,
          renditions: [
            {
              id: `rendition-${index}`,
              availability: [{ available: presentation.available ?? true }],
            },
          ],
        })),
      },
    ],
  }) as never;

const marker = (id: string, startMs: number, endMs: number | null, title = id): SceneMarker =>
  ({
    id,
    sceneId: 'scene',
    title,
    startMs,
    endMs,
    tags: [],
    artwork: { id: '', status: 'missing', url: '' },
    editionTimings: [],
    createdAt: '2026-10-09T00:00:00Z',
    updatedAt: '2026-10-09T00:00:00Z',
  }) as SceneMarker;

describe('xrStereoLayout', () => {
  it('reads top-bottom packing from Core presentation data', () => {
    expect(
      xrStereoLayout(
        sceneWith([
          { kind: 'vr180', projection: 'equirectangular_180', stereoLayout: 'top_bottom' },
        ])
      )
    ).toEqual({ immersive: true, monoLayout: 'tb' });
  });

  it('plays a scene Core describes as flat as flat video', () => {
    expect(
      xrStereoLayout(sceneWith([{ kind: 'flat', projection: 'rectilinear', stereoLayout: 'mono' }]))
    ).toEqual({ immersive: false, monoLayout: 'sbs' });
  });

  it('uses the first presentation that can actually play', () => {
    expect(
      xrStereoLayout(
        sceneWith([
          { kind: 'flat', projection: 'rectilinear', stereoLayout: 'mono', available: false },
          { kind: 'vr180', projection: 'equirectangular_180', stereoLayout: 'side_by_side' },
        ])
      )
    ).toEqual({ immersive: true, monoLayout: 'sbs' });
  });
});

describe('sceneChapters', () => {
  it('orders markers by base start and keeps open-ended ranges open', () => {
    expect(
      sceneChapters([marker('b', 90_000, 120_000, 'Second'), marker('a', 0, null, 'First')])
    ).toEqual([
      { id: 'a', title: 'First', startTime: 0, endTime: undefined, thumbnailUrl: undefined },
      { id: 'b', title: 'Second', startTime: 90, endTime: 120, thumbnailUrl: undefined },
    ]);
  });

  it('uses timing for the selected edition and orders the resulting chapters', () => {
    const first = marker('first', 10_000, 20_000, 'First');
    first.editionTimings = [{ editionId: 'alternate', startMs: 90_000, endMs: 100_000 }];
    const second = marker('second', 30_000, null, 'Second');
    second.editionTimings = [{ editionId: 'alternate', startMs: 15_000, endMs: null }];
    expect(
      sceneChapters([first, second], 'alternate').map((chapter) => [
        chapter.title,
        chapter.startTime,
        chapter.endTime,
      ])
    ).toEqual([
      ['Second', 15, undefined],
      ['First', 90, 100],
    ]);
  });

  it('matches the headset API’s chapters (headset-scene-extras.js)', () => {
    const first = marker('first', 10_000, 20_000, 'First');
    first.editionTimings = [{ editionId: 'alternate', startMs: 90_000, endMs: 100_000 }];
    const markers = [first, marker('second', 30_000, null, 'Second'), marker('a', 30_000, 40_000)];
    for (const editionId of [undefined, 'alternate']) {
      expect(headsetChapters(markers, editionId)).toEqual(
        sceneChapters(markers, editionId).map((chapter) => ({
          startMs: chapter.startTime * 1000,
          endMs: chapter.endTime === undefined ? null : chapter.endTime * 1000,
          title: chapter.title,
        }))
      );
    }
  });
});

describe('startPositionSeconds', () => {
  it('prefers the mini-player handoff over the saved resume point', () => {
    expect(
      startPositionSeconds({ handoffSeconds: 42, savedSeconds: 300, durationSeconds: 600 })
    ).toBe(42);
  });

  it('resumes from the saved point when there is no handoff', () => {
    expect(startPositionSeconds({ savedSeconds: 300, durationSeconds: 600 })).toBe(300);
  });

  it('starts over when the saved point is in the final five percent', () => {
    expect(startPositionSeconds({ savedSeconds: 590, durationSeconds: 600 })).toBeUndefined();
  });

  it('starts at the beginning without any saved point', () => {
    expect(startPositionSeconds({ savedSeconds: null, durationSeconds: 600 })).toBeUndefined();
  });
});

describe('loadSessionStrokeScript', () => {
  afterEach(() => {
    vi.unstubAllGlobals();
    vi.mocked(getPlaybackSessionManifest).mockReset();
  });

  it('turns the session stroke track into a funscript on the media timeline', async () => {
    vi.mocked(getPlaybackSessionManifest).mockResolvedValue({
      status: 'ready',
      timedActions: [
        {
          assetId: 'vibrate',
          axis: 'vibrate',
          url: '/vibrate',
          contentType: 'application/prs.funscript+json',
          bindingOffsetMs: 0,
        },
        {
          assetId: 'stroke',
          axis: 'stroke',
          url: '/stroke',
          contentType: 'application/prs.funscript+json',
          bindingOffsetMs: 500,
        },
      ],
    } as never);
    const fetchMock = vi.fn(
      async () =>
        new Response(
          JSON.stringify({
            actions: [
              { at: 250, pos: 10 },
              { at: 1500, pos: 90 },
            ],
          })
        )
    );
    vi.stubGlobal('fetch', fetchMock);

    const script = await loadSessionStrokeScript(
      '/api/v1/playback-sessions/session-1/master.m3u8',
      new AbortController().signal
    );

    expect(getPlaybackSessionManifest).toHaveBeenCalledWith('session-1', expect.any(AbortSignal));
    expect(fetchMock).toHaveBeenCalledTimes(1);
    expect(String((fetchMock.mock.calls[0] as unknown[])[0])).toBe('/stroke');
    expect(script).toEqual({ actions: [{ at: 1000, pos: 90 }] });
  });

  it('has nothing to load for a source that is not a playback session', async () => {
    await expect(
      loadSessionStrokeScript('/media/file.mp4', new AbortController().signal)
    ).resolves.toBeNull();
    expect(getPlaybackSessionManifest).not.toHaveBeenCalled();
  });
});
