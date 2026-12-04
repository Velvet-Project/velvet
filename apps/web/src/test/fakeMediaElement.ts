import { vi } from 'vitest';

export interface FakeMediaState {
  paused: boolean;
  seeking: boolean;
  readyState: number;
  currentTime: number;
  bufferedEnd: number;
}

/** A controllable video element for tests with fake timers. */
export function fakeMediaElement() {
  const video = document.createElement('video');
  const state: FakeMediaState = {
    paused: true,
    seeking: false,
    readyState: 0,
    currentTime: 0,
    bufferedEnd: 0,
  };
  Object.defineProperty(video, 'paused', { get: () => state.paused });
  Object.defineProperty(video, 'seeking', { get: () => state.seeking });
  Object.defineProperty(video, 'readyState', { get: () => state.readyState });
  Object.defineProperty(video, 'currentTime', { get: () => state.currentTime });
  Object.defineProperty(video, 'buffered', {
    get: () => ({
      length: state.bufferedEnd > 0 ? 1 : 0,
      start: () => 0,
      end: () => state.bufferedEnd,
    }),
  });
  const fire = (name: string): void => {
    video.dispatchEvent(new Event(name));
  };
  return {
    video,
    state,
    fire,
    /** Starts playing: play, then playing with data. */
    start: () => {
      state.paused = false;
      fire('play');
      state.readyState = 4;
      fire('playing');
    },
    /** A mid-play wait of ms, then playing again. */
    wait: (ms: number) => {
      state.readyState = 2;
      fire('waiting');
      vi.advanceTimersByTime(ms);
      state.readyState = 4;
      fire('playing');
    },
  };
}
