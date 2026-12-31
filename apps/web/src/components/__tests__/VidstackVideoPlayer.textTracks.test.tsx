import React from 'react';
import type { MediaPlayerInstance } from '@vidstack/react';
import { act, cleanup, render, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import VidstackVideoPlayer from '../VidstackVideoPlayer';

// The real Vidstack. Only what the browser does is simulated: WebKit's own HLS player adds a track
// for the subtitles inside a stream, and forgets it when the source goes, before `emptied`.

const held = vi.hoisted(() => ({ player: null as unknown }));
vi.mock('@vidstack/react', async (load) => {
  const real = await load<typeof import('@vidstack/react')>();
  const { MediaPlayer } = real;
  return {
    ...real,
    MediaPlayer: ({ ref, ...props }: React.ComponentProps<typeof MediaPlayer>) => (
      <MediaPlayer
        {...props}
        ref={(player) => {
          if (player) held.player = player;
          if (typeof ref === 'function') ref(player);
          else if (ref) (ref as { current: unknown }).current = player;
        }}
      />
    ),
  };
});
const tracks = () => (held.player as MediaPlayerInstance).textTracks.toArray();
const names = () => tracks().map((track) => `${track.label} ${track.mode}`);

const SAFARI = 'Mozilla/5.0 (Macintosh) AppleWebKit/605.1.15 Version/18.0 Safari/605.1.15';
const CHROME = 'Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 Chrome/152.0 Safari/537.36';

type Mode = 'disabled' | 'hidden' | 'showing';
interface NativeTrack {
  mode: Mode;
  label: string;
}
interface NativeList {
  inside: NativeTrack[];
  onaddtrack: ((event: unknown) => void) | null;
  onchange: ((event: unknown) => void) | null;
  [Symbol.iterator]: () => Iterator<NativeTrack>;
}
/** The text tracks of the media elements, which jsdom does not have. */
const simulateTextTracks = () => {
  let asked = 0;
  const lists = new WeakMap<Element, NativeList>();
  const listOf = (media: Element): NativeList => {
    let list = lists.get(media);
    if (!list) {
      const inside: NativeTrack[] = [];
      list = {
        inside,
        onaddtrack: null,
        onchange: null,
        [Symbol.iterator]: () => inside[Symbol.iterator](),
      };
      lists.set(media, list);
    }
    return list;
  };
  const nativeTrack = (label: string, first: Mode, list?: NativeList): NativeTrack => {
    let mode = first;
    const track = {
      id: label,
      kind: 'subtitles',
      label,
      language: 'en',
      cues: [],
      addCue() {},
      get mode() {
        // In a circle it is asked until the stack is full, and the test runner takes minutes over
        // the errors. So it ends before.
        asked += 1;
        return asked > 100 ? 'disabled' : mode;
      },
      set mode(next: Mode) {
        if (next === mode) return;
        mode = next;
        if (list?.inside.includes(track)) setTimeout(() => list.onchange?.(new Event('change')));
      },
    };
    return track;
  };
  Object.defineProperty(HTMLMediaElement.prototype, 'textTracks', {
    configurable: true,
    get(this: HTMLMediaElement) {
      return listOf(this);
    },
  });
  const beside = new WeakMap<Element, NativeTrack>();
  Object.defineProperty(HTMLTrackElement.prototype, 'track', {
    configurable: true,
    get(this: HTMLTrackElement) {
      if (!beside.has(this)) beside.set(this, nativeTrack(this.label, 'disabled'));
      return beside.get(this);
    },
  });
  return {
    ready: (video: HTMLVideoElement) => listOf(video).onaddtrack !== null,
    /** How often the tracks were asked whether they show, since the last load. */
    asked: () => asked,
    /** What WebKit does to load: the old tracks go, and the ones inside the new stream come. */
    load: (video: HTMLVideoElement, label: string, mode: Mode = 'showing') => {
      const list = listOf(video);
      asked = 0;
      list.inside.length = 0;
      video.dispatchEvent(new Event('emptied'));
      const track = nativeTrack(label, mode, list);
      list.inside.push(track);
      list.onaddtrack?.({ type: 'addtrack', track });
    },
  };
};

const source = (session: string) => `/api/v1/playback-sessions/${session}/master.m3u8`;
const beside = [
  {
    src: 'https://velvet.test/de.vtt',
    label: 'Deutsch',
    language: 'de',
    kind: 'subtitles' as const,
  },
];

describe('the text tracks through changes of the source', () => {
  let webkit: ReturnType<typeof simulateTextTracks>;
  const settle = (ms = 5) => act(() => new Promise<void>((resolve) => setTimeout(resolve, ms)));

  const open = async (agent: string, textTracks: typeof beside = []) => {
    vi.spyOn(navigator, 'userAgent', 'get').mockReturnValue(agent);
    const player = (session: string) => (
      <VidstackVideoPlayer
        src={source(session)}
        duration={180}
        autoPlay={false}
        load="eager"
        textTracks={textTracks}
      />
    );
    const view = render(player('s1'));
    const video = await waitFor(() => {
      const found = view.container.querySelector('video');
      expect(found).toBeTruthy();
      return found!;
    });
    await waitFor(() => expect(tracks()).toHaveLength(textTracks.length));
    if (agent === SAFARI) await waitFor(() => expect(webkit.ready(video)).toBe(true));
    await settle(60);
    return {
      ...view,
      video,
      /** A new source, or the same again, with subtitles inside it. */
      load: async (session: string, mode?: Mode) => {
        await act(async () => view.rerender(player(session)));
        act(() => webkit.load(video, `inside ${session}`, mode));
        await settle();
      },
    };
  };

  beforeEach(() => {
    const Observer = class {
      observe() {}
      unobserve() {}
      disconnect() {}
    };
    vi.stubGlobal('ResizeObserver', Observer);
    vi.stubGlobal('IntersectionObserver', Observer);
    vi.stubGlobal('PointerEvent', MouseEvent);
    vi.stubGlobal('VTTCue', class {});
    vi.stubGlobal('TextTrackCue', class {});
    vi.stubGlobal('matchMedia', (media: string) => ({
      media,
      matches: false,
      addEventListener() {},
      removeEventListener() {},
      addListener() {},
      removeListener() {},
    }));
    const media = HTMLMediaElement.prototype;
    vi.spyOn(media, 'load').mockImplementation(() => undefined);
    vi.spyOn(media, 'pause').mockImplementation(() => undefined);
    vi.spyOn(media, 'canPlayType').mockReturnValue('maybe');
    webkit = simulateTextTracks();
  });
  afterEach(async () => {
    await act(async () => cleanup());
    vi.restoreAllMocks();
    vi.unstubAllGlobals();
  });

  it('keeps one track inside the stream through thirty sources, without a circle', async () => {
    const { load } = await open(SAFARI);
    for (let count = 1; count <= 30; count += 1) {
      await load(`s${count}`);
      expect(webkit.asked()).toBeLessThan(50);
      expect(names()).toEqual([`inside s${count} showing`]);
    }
  });

  it('leaves subtitles the viewer turned off alone when a track is added', async () => {
    const player = (textTracks: React.ComponentProps<typeof VidstackVideoPlayer>['textTracks']) => (
      <VidstackVideoPlayer
        src={source('s1')}
        duration={180}
        autoPlay={false}
        load="eager"
        textTracks={textTracks}
      />
    );
    const view = render(player(beside));
    await waitFor(() => expect(tracks()).toHaveLength(1));
    // Vidstack looks for a track to show 300 ms after one was added.
    await settle(350);
    act(() => void (tracks()[0].mode = 'showing'));
    act(() => void (tracks()[0].mode = 'disabled'));
    const chapters = { src: 'https://velvet.test/c.vtt', label: 'Chapters', language: 'und' };
    view.rerender(player([...beside, { ...chapters, kind: 'chapters', default: true }]));
    await settle(350);
    expect(names()).toEqual(['Deutsch disabled', 'Chapters showing']);
  });

  it('keeps the subtitles beside the stream, and the choice of them', async () => {
    const { load } = await open(SAFARI, beside);
    await load('s1', 'disabled');
    act(() => {
      tracks().find(({ label }) => label === 'Deutsch')!.mode = 'showing';
    });
    for (const session of ['s2', 's3', 's4']) {
      await load(session, 'disabled');
      expect(names()).toEqual(['Deutsch showing', `inside ${session} disabled`]);
    }
    expect(webkit.asked()).toBeLessThan(50);
  });

  it('changes nothing at the first load, and the same source again leaves one track', async () => {
    const { load } = await open(SAFARI, beside);
    await load('s1');
    expect(names()).toEqual(['Deutsch disabled', 'inside s1 showing']);
    await load('s1');
    expect(names()).toEqual(['Deutsch disabled', 'inside s1 showing']);
    expect(webkit.asked()).toBeLessThan(50);
  });

  it('takes no track away when the player is left', async () => {
    const { load, unmount, video } = await open(SAFARI);
    await load('s1');
    const player = held.player as MediaPlayerInstance;
    const remove = vi.spyOn(player.textTracks, 'remove');
    await act(async () => unmount());
    video.dispatchEvent(new Event('emptied'));
    expect(remove).not.toHaveBeenCalled();
  });

  it('leaves the tracks of other browsers alone', async () => {
    const { video } = await open(CHROME, beside);
    const player = held.player as MediaPlayerInstance;
    player.textTracks.add({ kind: 'subtitles', label: 'from hls.js', language: 'en', type: 'vtt' });
    const remove = vi.spyOn(player.textTracks, 'remove');
    act(() => void video.dispatchEvent(new Event('emptied')));
    expect(remove).not.toHaveBeenCalled();
    expect(names()).toEqual(['Deutsch disabled', 'from hls.js disabled']);
  });
});
