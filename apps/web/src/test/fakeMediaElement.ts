import { vi } from 'vitest';

export interface FakeMediaState {
  paused: boolean;
  seeking: boolean;
  readyState: number;
  currentTime: number;
  bufferedStart: number;
  bufferedEnd: number;
  ended: boolean;
  /** Empty unless the test names one. */
  currentSrc: string;
}

/** A list that WebKit's own HLS player reads. */
export const NATIVE_HLS = 'https://velvet.test/api/v1/playback-sessions/s/master.m3u8';

/** A controllable video element for tests with fake timers. */
export function fakeMediaElement() {
  const video = document.createElement('video');
  const state: FakeMediaState = {
    paused: true,
    seeking: false,
    readyState: 0,
    currentTime: 0,
    bufferedStart: 0,
    bufferedEnd: 0,
    ended: false,
    currentSrc: '',
  };
  Object.defineProperty(video, 'ended', { get: () => state.ended });
  Object.defineProperty(video, 'currentSrc', { get: () => state.currentSrc });
  Object.defineProperty(video, 'paused', { get: () => state.paused });
  Object.defineProperty(video, 'seeking', { get: () => state.seeking });
  Object.defineProperty(video, 'readyState', { get: () => state.readyState });
  Object.defineProperty(video, 'currentTime', { get: () => state.currentTime });
  Object.defineProperty(video, 'buffered', {
    get: () => ({
      length: state.bufferedEnd > 0 ? 1 : 0,
      start: () => state.bufferedStart,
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
    /** Plays for ms: the position moves along. */
    play: (ms: number) => {
      for (let played = 0; played < ms; played += 250) {
        state.currentTime += 0.25;
        vi.advanceTimersByTime(250);
      }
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
