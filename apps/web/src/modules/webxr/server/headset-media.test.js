// @vitest-environment node
import { describe, expect, it } from 'vitest';

import { deovrDeviceProfile } from './deovr-devices.js';
import * as deovr from './deovr-transform.js';
import {
  chaptersOf,
  headsetCover,
  headsetDirectOriginal,
  hlsRungs,
  sceneScripts,
  scriptTitle,
  seekVideoState,
} from './headset-media.js';
import { headsetDelivery } from './headset-presentation.js';

const quest3 = deovrDeviceProfile('quest3');
const hevc = {
  container: 'mp4',
  videoCodec: 'hevc',
  width: 5760,
  height: 2880,
  frameRate: '60/1',
  nominalFrameRate: '60/1',
};

describe('headset media', () => {
  it('is the same code DeoVR uses', () => {
    expect(deovr.hlsRungs).toBe(hlsRungs);
    expect(deovr.seekVideoState).toBe(seekVideoState);
  });

  it('offers a right-first original only to a client that swaps eyes', () => {
    const rightFirst = {
      projection: 'equirectangular_180',
      stereoLayout: 'side_by_side',
      eyeOrder: 'right_first',
    };
    expect(headsetDirectOriginal(headsetDelivery(rightFirst), hevc, quest3)).toBeNull();
    expect(
      headsetDirectOriginal(headsetDelivery(rightFirst, { eyeOrder: true }), hevc, quest3)
    ).toEqual({ container: 'mp4', codec: 'h265' });
  });

  it('offers a cubemap original only to a client that draws cubemaps', () => {
    const cube = { projection: 'cubemap_360', stereoLayout: 'mono' };
    expect(headsetDirectOriginal(headsetDelivery(cube), hevc, quest3)).toBeNull();
    expect(headsetDirectOriginal(headsetDelivery(cube, { cubemap: true }), hevc, quest3)).toEqual({
      container: 'mp4',
      codec: 'h265',
    });
  });

  it('lists no scripts without a playable rendition', () => {
    const rendition = {
      id: 'r1',
      timedActions: [{ assetId: 'a', axis: 'stroke', status: 'playable', enabled: true }],
    };
    const presentation = { renditions: [rendition] };
    expect(sceneScripts(presentation, null)).toEqual([]);
    expect(sceneScripts(presentation, rendition)).toEqual([
      { rendition, axis: 'stroke', index: 1 },
    ]);
    expect(scriptTitle('Scene', 'twist', 2)).toBe('Scene.twist.2.funscript');
  });

  it('orders chapters and drops markers without a start', () => {
    expect(
      chaptersOf([{ title: 'b', startMs: 9 }, { title: 'x' }, { title: 'a', startMs: 1 }]).map(
        (marker) => marker.title
      )
    ).toEqual(['a', 'b']);
  });

  it('names a ready cover, else Core’s backup still, else nothing', () => {
    const access = { resource: (path, file) => `R:${path}:${file}` };
    expect(headsetCover({ artworkState: 'ready', artworkUrl: '/a' }, access)).toBe(
      'R:/a:cover.jpg'
    );
    const backupUrl = '/api/v1/libraries/lib-1/generated-assets/s-1/backup-still?v=3';
    expect(headsetCover({ artworkState: 'pending', artworkWaiting: { backupUrl } }, access)).toBe(
      `R:${backupUrl}:cover.jpg`
    );
    expect(
      headsetCover({ artworkState: 'pending', artworkWaiting: { backupUrl: '/elsewhere' } }, access)
    ).toBeNull();
    expect(headsetCover({ artworkState: 'missing' }, access)).toBeNull();
  });
});
