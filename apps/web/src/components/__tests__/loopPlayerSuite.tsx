import { act, cleanup, render, screen, waitFor } from '@testing-library/react';
import { afterEach, beforeEach, describe, expect, it, vi } from 'vitest';
import type VidstackVideoPlayerType from '../VidstackVideoPlayer';

// The A-B loop against the real, patched Vidstack; only the media element is simulated. Vidstack
// counts every seek from the clip's start, so a scene time handed to it is off by that start.
// patches/@vidstack+react+1.15.7.patch corrects Vidstack's own scene times.

interface SimulatedMedia {
  time: number;
  paused: boolean;
  /** Every position the media was sent to, in order. */
  seeks: number[];
}

const DURATION = 180;

const simulateMedia = () => {
  const states = new WeakMap<HTMLMediaElement, SimulatedMedia>();
  const stateOf = (media: HTMLMediaElement) => {
    let state = states.get(media);
    if (!state) states.set(media, (state = { time: 0, paused: true, seeks: [] }));
    return state;
  };
  const media = HTMLMediaElement.prototype;
  vi.spyOn(media, 'currentTime', 'get').mockImplementation(function (this: HTMLMediaElement) {
    return stateOf(this).time;
  });
  vi.spyOn(media, 'currentTime', 'set').mockImplementation(function (
    this: HTMLMediaElement,
    seconds: number
  ) {
    const state = stateOf(this);
    state.time = seconds;
    state.seeks.push(seconds);
    this.dispatchEvent(new Event('seeking'));
    setTimeout(() => this.dispatchEvent(new Event('seeked')), 0);
  });
  vi.spyOn(media, 'paused', 'get').mockImplementation(function (this: HTMLMediaElement) {
    return stateOf(this).paused;
  });
  vi.spyOn(media, 'duration', 'get').mockReturnValue(DURATION);
  vi.spyOn(media, 'readyState', 'get').mockReturnValue(4);
  vi.spyOn(media, 'seekable', 'get').mockReturnValue({
    length: 1,
    start: () => 0,
    end: () => DURATION,
  });
  vi.spyOn(media, 'load').mockImplementation(() => undefined);
  vi.spyOn(media, 'play').mockImplementation(async function (this: HTMLMediaElement) {
    const state = stateOf(this);
    if (!state.paused) return;
    state.paused = false;
    this.dispatchEvent(new Event('play'));
    this.dispatchEvent(new Event('playing'));
  });
  vi.spyOn(media, 'pause').mockImplementation(function (this: HTMLMediaElement) {
    const state = stateOf(this);
    if (state.paused) return;
    state.paused = true;
    this.dispatchEvent(new Event('pause'));
  });
  return stateOf;
};

const stubEnvironment = () => {
  vi.stubGlobal('PointerEvent', MouseEvent);
  vi.stubGlobal('VTTCue', class {});
  vi.stubGlobal('matchMedia', (query: string) => ({
    media: query,
    matches: false,
    addEventListener() {},
    removeEventListener() {},
    addListener() {},
    removeListener() {},
  }));
  const Observer = class {
    observe() {}
    unobserve() {}
    disconnect() {}
  };
  vi.stubGlobal('ResizeObserver', Observer);
  vi.stubGlobal('IntersectionObserver', Observer);
};

const settle = () => act(() => new Promise<void>((resolve) => setTimeout(resolve, 60)));

export const describeLoops = (
  build: string,
  VidstackVideoPlayer: typeof VidstackVideoPlayerType,
  saves: { saveProgress: ReturnType<typeof vi.fn>; stopped: ReturnType<typeof vi.fn> }
) =>
  describe(`A-B loops with Vidstack's ${build} build`, () => {
    let stateOf: ReturnType<typeof simulateMedia>;
    let actions: Map<string, (details: Record<string, unknown>) => void>;

    beforeEach(() => {
      saves.saveProgress.mockClear();
      saves.stopped.mockClear();
      stubEnvironment();
      stateOf = simulateMedia();
      actions = new Map();
      vi.stubGlobal('MediaMetadata', class {});
      Object.defineProperty(navigator, 'mediaSession', {
        configurable: true,
        value: { setActionHandler: (name: string, run: never) => actions.set(name, run) },
      });
    });

    afterEach(async () => {
      await act(async () => cleanup());
      Reflect.deleteProperty(navigator, 'mediaSession');
      vi.restoreAllMocks();
      vi.unstubAllGlobals();
    });

    const open = async (start: number, end: number, initialPosition = start) => {
      const { container } = render(
        <VidstackVideoPlayer
          src="/fixture.mp4"
          duration={DURATION}
          autoPlay={false}
          load="eager"
          reportingSceneId="scene-1"
          initialPosition={initialPosition}
          loopRequest={{ key: `route:${start}-${end}`, startSeconds: start, endSeconds: end }}
        />
      );
      const video = await waitFor(() => {
        const found = container.querySelector('video');
        expect(found?.getAttribute('src')).toContain('/fixture.mp4');
        return found!;
      });
      await act(async () => {
        for (const type of ['loadstart', 'loadedmetadata', 'canplay'])
          video.dispatchEvent(new Event(type));
      });
      await screen.findByRole('button', { name: 'Forward 10 seconds' });
      await settle();
      return { video, state: stateOf(video) };
    };

    const play = async (video: HTMLVideoElement) => {
      await act(async () => video.play());
      await settle();
    };
    const reach = async (video: HTMLVideoElement, seconds: number) => {
      await act(async () => {
        stateOf(video).time = seconds;
        video.dispatchEvent(new Event('timeupdate'));
      });
      await settle();
    };

    const finishLap = async (video: HTMLVideoElement, end: number) => {
      const state = stateOf(video);
      state.seeks.length = 0;
      await reach(video, end + 0.1);
      await waitFor(() => {
        expect(state.seeks).not.toHaveLength(0);
        expect(state.paused).toBe(false);
      });
      await settle();
    };

    it('opens a saved clip at its start, not at twice its start', async () => {
      const { video, state } = await open(64, 70);
      expect(state.time).toBe(64);
      expect(state.seeks).toEqual([64]);
      // With the range in the URL, WebKit also acts on it: it stops the loop at its end, or
      // seeks once more and never reports that it plays.
      expect(video.getAttribute('src')).toBe('/fixture.mp4');
    });

    it.each([
      ['at the beginning', 0, 5],
      ['early', 4, 12],
      ['in the middle', 64, 70],
      ['near the end', 170, 179],
      ['in the last seconds', 175, 178],
      ['up to the last second', 170, DURATION],
    ])('returns to the start of a loop %s and plays on', async (_name, start, end) => {
      const { video, state } = await open(start, end);
      await play(video);
      for (let lap = 0; lap < 3; lap += 1) {
        await finishLap(video, end);
        expect(state.seeks).toEqual([start]);
        expect(state.paused).toBe(false);
      }
    });

    it('does not save the pause and the seek that end each lap', async () => {
      const { video, state } = await open(64, 66);
      await play(video);
      saves.saveProgress.mockClear();
      for (let lap = 0; lap < 5; lap += 1) await finishLap(video, 66);
      expect(state.time).toBe(64);
      expect(saves.saveProgress).not.toHaveBeenCalled();
      expect(saves.stopped).not.toHaveBeenCalled();

      // The viewer's own pause inside the loop is saved, where they are.
      await reach(video, 65);
      await act(async () => video.pause());
      await settle();
      expect(saves.stopped).toHaveBeenCalledTimes(1);
      expect(saves.stopped.mock.calls[0]?.slice(0, 2)).toEqual(['scene-1', 65]);
    });

    it("saves the viewer's pause at the very end of the loop", async () => {
      const { video } = await open(64, 66);
      await play(video);
      saves.stopped.mockClear();
      // The media passed the end, and Vidstack has not seen it yet.
      stateOf(video).time = 66.02;
      await act(async () => video.pause());
      await settle();
      expect(saves.stopped).toHaveBeenCalledTimes(1);
      expect(saves.stopped.mock.calls[0]?.slice(0, 2)).toEqual(['scene-1', 66.02]);
    });

    it('seeks to the scene time a media key or lock screen names', async () => {
      const { video, state } = await open(64, 100);
      await play(video);
      await act(async () => actions.get('seekto')?.({ action: 'seekto', seekTime: 80 }));
      await settle();
      expect(state.time).toBe(80);
      await act(async () => actions.get('seekforward')?.({ action: 'seekforward' }));
      await settle();
      expect(state.time).toBe(90);
    });

    it('keeps a position inside the loop when the stream becomes ready', async () => {
      const { state } = await open(64, 90, 75);
      expect(state.time).toBe(75);
    });
  });
