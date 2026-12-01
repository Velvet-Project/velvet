import { readFileSync } from 'node:fs';
import { join } from 'node:path';
import Hls, { Events, TimelineController } from 'hls.js';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import { hlsStartPosition } from '../hlsStartPosition';

// Captions of a session that starts at 6 s, through hls.js itself: its playlist loader,
// its fMP4 passthrough remuxer (which picks initPTS from the track that starts first), and its
// TimelineController. Nothing here assumes an offset.
//
// fixtures/offset/scene-time is the init and first real segment the server's
// TestOffsetPackageAudioAndVideoStartOnSceneTime produces (VELVET_OFFSET_FIXTURE_DIR): a 12 s
// H.264 source with a 10 s GOP and AAC audio, started at 6 s. copied-audio is the same package
// with its audio copied, as in older builds: the audio keeps the GOP's packets from 0.
// copied-video is TestOffsetCopyPackageIsOnSceneTime's (VELVET_OFFSET_COPY_FIXTURE_DIR): a direct
// session of a 3 s GOP source with B-frames, video and audio copied from the keyframe at 6 s.
const fixture = (variant: string, name: string) => {
  const bytes = readFileSync(join(__dirname, 'fixtures', 'offset', variant, name));
  return bytes.buffer.slice(bytes.byteOffset, bytes.byteOffset + bytes.byteLength);
};

const START = 6;
const MASTER = [
  '#EXTM3U',
  '#EXT-X-VERSION:7',
  '#EXT-X-STREAM-INF:BANDWIDTH=800000,RESOLUTION=160x90,CODECS="avc1.64000b,mp4a.40.2"',
  'media.m3u8',
].join('\n');
// The media playlist as the server rewrites it: gaps from 0 to the start, then the segment.
const MEDIA = [
  '#EXTM3U',
  `#EXT-X-START:TIME-OFFSET=${START.toFixed(3)},PRECISE=YES`,
  '#EXT-X-VERSION:7',
  '#EXT-X-TARGETDURATION:2',
  '#EXT-X-MEDIA-SEQUENCE:0',
  '#EXT-X-PLAYLIST-TYPE:EVENT',
  '#EXT-X-MAP:URI="init.mp4"',
  ...Array.from({ length: START / 2 }, () => [
    '#EXTINF:2.000,',
    '#EXT-X-GAP',
    '/api/v1/playback-sessions/session-1/resources/gap',
  ]).flat(),
  '#EXTINF:2.000,',
  'segment-6s.m4s',
  '#EXT-X-ENDLIST',
].join('\n');
// The server's caption track: one WebVTT segment from 0 on scene time, no X-TIMESTAMP-MAP.
const CAPTIONS = 'WEBVTT\n\n00:07.000 --> 00:07.800\nScene time seven\n';

const loaderFor = (variant: string) =>
  class FixtureLoader {
    context: unknown = null;
    stats = {
      aborted: false,
      loaded: 0,
      retry: 0,
      total: 0,
      chunkCount: 0,
      bwEstimate: 0,
      loading: { start: 0, first: 0, end: 0 },
      parsing: { start: 0, end: 0 },
      buffering: { start: 0, first: 0, end: 0 },
    };
    load(
      context: { url: string; responseType?: string },
      _config: unknown,
      callbacks: {
        onSuccess: (response: unknown, stats: unknown, context: unknown, details: null) => void;
      }
    ) {
      this.context = context;
      const name = context.url.split('/').pop() ?? '';
      let data: string | ArrayBuffer | null = null;
      if (name === 'master.m3u8') data = MASTER;
      else if (name === 'media.m3u8') data = MEDIA;
      else if (name === 'init.mp4' || name === 'segment-6s.m4s') data = fixture(variant, name);
      if (data === null) return;
      const now = performance.now();
      const size = typeof data === 'string' ? data.length : data.byteLength;
      this.stats.loading = { start: now, first: now, end: now };
      this.stats.loaded = this.stats.total = size;
      setTimeout(() => callbacks.onSuccess({ url: context.url, data }, this.stats, context, null));
    }
    abort() {}
    destroy() {}
  };

const players: Hls[] = [];
const cueDisplayTime = (variant: string) =>
  new Promise<number>((resolve, reject) => {
    const hls = new Hls({
      enableWorker: false,
      renderTextTracksNatively: false,
      startFragPrefetch: true,
      startPosition: hlsStartPosition(START),
      loader: loaderFor(variant) as unknown as typeof Hls.DefaultConfig.loader,
    });
    players.push(hls);
    const timeline = new TimelineController(hls);
    hls.on(Events.CUES_PARSED, (_event, data) => resolve(data.cues[0].startTime));
    hls.on(Events.ERROR, (_event, data) => {
      if (data.fatal) reject(new Error(data.details));
    });
    // The caption fragment arrives once hls.js has remuxed the first media segment and found
    // its initPTS, as the subtitle stream controller would deliver it.
    hls.once(Events.INIT_PTS_FOUND, () => {
      // (Loading the manifest reset the controller's tracks, as it does for a new source.)
      timeline.onSubtitleTracksUpdated(Events.SUBTITLE_TRACKS_UPDATED, {
        subtitleTracks: [
          { id: 0, name: 'Captions', type: 'SUBTITLES', default: true, groupId: 'subs' },
        ],
      } as never);
      timeline.onFragLoaded(Events.FRAG_LOADED, {
        frag: { type: 'subtitle', level: 0, cc: 0, sn: 0, start: 0, decryptdata: null },
        payload: new TextEncoder().encode(CAPTIONS).buffer,
      } as never);
    });
    hls.loadSource('https://velvet.test/api/v1/playback-sessions/session-1/master.m3u8');
  });

describe('captions of a stream that starts later, through hls.js', () => {
  beforeEach(() => {
    // jsdom has no MSE; hls.js only asks whether the codecs are supported before it loads.
    vi.stubGlobal('MediaSource', { isTypeSupported: () => true });
  });

  afterEach(() => {
    vi.unstubAllGlobals();
    players.splice(0).forEach((hls) => hls.destroy());
  });

  it('shows a cue at scene time 7 s at currentTime 7 s', async () => {
    const shown = await cueDisplayTime('scene-time');
    expect(Math.abs(shown - 7)).toBeLessThanOrEqual(0.05);
  });

  it('shows it at 7 s in a direct session started at the keyframe at 6 s', async () => {
    const shown = await cueDisplayTime('copied-video');
    expect(Math.abs(shown - 7)).toBeLessThanOrEqual(0.05);
  });

  it('would show it 6 s late with the audio copied (the package before round 5)', async () => {
    const shown = await cueDisplayTime('copied-audio');
    expect(shown).toBeGreaterThan(12.9);
  });
});
